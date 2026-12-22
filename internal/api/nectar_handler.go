package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
	"github.com/neuro-bot/neuro-bot/internal/notifications"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/statemachine/handlers"
	"github.com/neuro-bot/neuro-bot/internal/utils"
	"github.com/neuro-bot/neuro-bot/internal/worker"
)

// nectarInboxType es el msg_type con el que un aviso de Néctar se guarda en message_inbox.
// Existe porque los DOS replays del WAL (arranque y atascados, cmd/server) parsean raw_body como
// bird.WebhookEvent, y un cuerpo de Néctar ahí dentro deserializa EN CERO Y SIN ERROR — un mensaje
// sin teléfono encolado en silencio. Con esta marca el replay lo enruta por nectar.ParseNotice.
// Cabe en VARCHAR(20).
const nectarInboxType = "nectar_notice"

// nectarReplyToAgent es la respuesta del cuarto aviso: la conversación se queda con el agente.
// En Neuro es la ÚNICA respuesta posible: el bot nunca preabre una sesión a partir de una
// plantilla que abrió un agente, así que no hay decisión que tomar ni opener que consultar.
const nectarReplyToAgent = "agent"

// nectarDispatcher es lo que el manejador necesita del pool. Interfaz estrecha para poder
// contar en pruebas qué llegó a la cola sin arrancar workers.
type nectarDispatcher interface {
	Enqueue(msg bird.InboundMessage) bool
	EnqueueAgentCommand(cmd worker.AgentCommand) bool
}

// nectarNotifier es la parte del NotificationManager que clasifica un mensaje entrante como
// respuesta a una notificación proactiva (la misma que usa el camino de Bird). Interfaz estrecha
// para poder probar el enrutamiento con un fake; solo la usa el camino de Néctar.
type nectarNotifier interface {
	HasPending(phone string) bool
	// GoHandleResponse corre la respuesta en segundo plano, registrada para el apagado (D-10).
	GoHandleResponse(phone, payload, conversationID string)
	HandleInvalidInput(phone, conversationID string) bool
	AdoptPhonePending(contactPhone, sessionKey, conversationID, payload string) bool
	AcceptsPostback(phone, payload string) bool
	// LetMessagesThrough y PassesPostback: el paso desde una llamada con un aviso en espera.
	LetMessagesThrough(phone string)
	PassesPostback(phone, id string) bool
}

// nectarSeen es la memoria local de event_id vistos: segunda línea detrás del WAL (y la
// única cuando no hay BD). Un aviso reintentado por Néctar es byte a byte idéntico, con
// el mismo event_id; sin esto, el bot le contestaría dos veces al paciente.
type nectarSeen struct {
	mu   sync.Mutex
	ids  map[string]time.Time
	last time.Time
}

const nectarSeenTTL = 24 * time.Hour // la ventana de servicio: después, Néctar ya no reintenta

// claim registra el event_id y dice si es la primera vez que se ve.
func (s *nectarSeen) claim(id string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ids == nil {
		s.ids = map[string]time.Time{}
	}
	if now.Sub(s.last) > time.Hour {
		for k, at := range s.ids {
			if now.Sub(at) > nectarSeenTTL {
				delete(s.ids, k)
			}
		}
		s.last = now
	}
	if _, dup := s.ids[id]; dup {
		return false
	}
	s.ids[id] = now
	return true
}

// has dice si el event_id está anotado y sigue dentro de la ventana (no lo anota).
func (s *nectarSeen) has(id string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.ids[id]
	return ok && now.Sub(at) <= nectarSeenTTL
}

// nectarContactTTL es cuánto se recuerda el contacto de una conversación: la ventana de servicio.
// Pasado ese tiempo se vuelve a preguntar (el contacto de una conversación no cambia, pero la
// caché no debe crecer sin fin).
const nectarContactTTL = 24 * time.Hour

// nectarContactTimeout acota la pregunta por el contacto: corre antes de encolar el mensaje, y
// sin contacto el mensaje sigue igual, así que no vale la pena esperar más.
const nectarContactTimeout = 5 * time.Second

// nectarContactFailTTL es cuánto se recuerda un FALLO al leer el contacto (caché negativa): en
// ese tiempo no se vuelve a preguntar por esa conversación, y si el fallo fue de transporte
// (Néctar inalcanzable), por ninguna. Corto, porque el contacto es un dato de apoyo que conviene
// recuperar pronto; suficiente para que un Néctar colgado no cueste el timeout en cada mensaje ni
// en cada fila del replay de arranque, que corre antes de abrir el puerto.
const nectarContactFailTTL = time.Minute

// nectarLineLookupTimeout acota la lectura de la línea de una conversación (base local) al pedir su contacto.
const nectarLineLookupTimeout = 2 * time.Second

// nectarConvOrder pone en fila, por conversación, el despacho de los avisos: cada uno espera a
// que termine el anterior de SU conversación, en el orden en que llegaron. Hace falta desde que el
// despacho de un mensaje puede esperar al GET …/state: sin la fila, dos avisos seguidos se
// encolaban en el orden en que volvía su GET (un «hola» y la foto de la orden se cruzaban), y los
// dos preguntaban el contacto. Conversaciones distintas no se esperan entre sí.
type nectarConvOrder struct {
	mu    sync.Mutex
	convs map[int64]*nectarConvTurns
}

// nectarConvTurns es la fila de una conversación: el turno del último que llegó (se cierra cuando
// termina) y cuántos avisos hay en ella, contando el que se despacha.
type nectarConvTurns struct {
	last chan struct{}
	n    int
}

// enter pide turno para la conversación y espera a que terminen los que llegaron antes. done
// cierra el turno: hay que llamarlo siempre, una vez.
func (o *nectarConvOrder) enter(conversationID int64) (done func()) {
	o.mu.Lock()
	if o.convs == nil {
		o.convs = map[int64]*nectarConvTurns{}
	}
	q := o.convs[conversationID]
	if q == nil {
		q = &nectarConvTurns{}
		o.convs[conversationID] = q
	}
	prev, mine := q.last, make(chan struct{})
	q.last = mine
	q.n++
	o.mu.Unlock()

	if prev != nil {
		<-prev
	}
	return func() {
		close(mine)
		o.mu.Lock()
		defer o.mu.Unlock()
		if q.n--; q.n == 0 {
			delete(o.convs, conversationID)
		}
	}
}

// waiting dice cuántos avisos de la conversación están en fila (el que se despacha incluido).
func (o *nectarConvOrder) waiting(conversationID int64) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	if q := o.convs[conversationID]; q != nil {
		return q.n
	}
	return 0
}

// nectarContactCache recuerda a quién le habla el bot en cada conversación de Néctar
// (conversación → contacto), para preguntarlo UNA vez y no en cada mensaje. Solo en memoria: no
// va al WAL, y el replay tras una caída lo vuelve a pedir. Un fallo se recuerda poco
// (nectarContactFailTTL); un fallo de transporte, además, corta las preguntas de todas las
// conversaciones de su línea durante esa ventana.
type nectarContactCache struct {
	now              func() time.Time // reloj; nil = time.Now (las pruebas lo fijan)
	entries          sync.Map         // int64 → nectarContactEntry
	mu               sync.Mutex
	lastSweep        time.Time
	unreachableUntil map[nectar.Line]time.Time // protegido por mu; un corte por línea
}

type nectarContactEntry struct {
	contact bird.NectarContact
	at      time.Time
	failed  bool // caché negativa: el contacto no se pudo leer
}

func (c *nectarContactCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (e nectarContactEntry) expired(now time.Time) bool {
	ttl := nectarContactTTL
	if e.failed {
		ttl = nectarContactFailTTL
	}
	return now.Sub(e.at) > ttl
}

// get devuelve lo que se sabe de la conversación. ok=true también para un fallo reciente (con el
// contacto vacío): en ese caso no se vuelve a preguntar.
func (c *nectarContactCache) get(conversationID int64, now time.Time) (bird.NectarContact, bool) {
	v, ok := c.entries.Load(conversationID)
	if !ok {
		return bird.NectarContact{}, false
	}
	e := v.(nectarContactEntry)
	if e.expired(now) {
		c.entries.Delete(conversationID)
		return bird.NectarContact{}, false
	}
	return e.contact, true
}

func (c *nectarContactCache) put(conversationID int64, e nectarContactEntry) {
	c.entries.Store(conversationID, e)
	c.mu.Lock()
	defer c.mu.Unlock()
	if e.at.Sub(c.lastSweep) <= time.Hour {
		return
	}
	c.lastSweep = e.at
	c.entries.Range(func(k, v any) bool {
		if v.(nectarContactEntry).expired(e.at) {
			c.entries.Delete(k)
		}
		return true
	})
}

// unreachable dice si un fallo de transporte reciente de esa línea manda no preguntar por nadie de
// ella. El corte es por línea: la clave vieja rechazada no debe cortar los contactos de la nueva.
func (c *nectarContactCache) unreachable(line nectar.Line, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return now.Before(c.unreachableUntil[line])
}

func (c *nectarContactCache) markUnreachable(line nectar.Line, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.unreachableUntil == nil {
		c.unreachableUntil = map[nectar.Line]time.Time{}
	}
	c.unreachableUntil[line] = now.Add(nectarContactFailTTL)
}

// isNectarUnreachable reconoce un fallo de TRANSPORTE (conexión rechazada, DNS, timeout): Néctar
// no contestó, así que preguntar por otra conversación fallaría igual. Un error con respuesta
// (404, 5xx) es de esa conversación y no corta a las demás.
func isNectarUnreachable(err error) bool {
	var netErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr)
}

// nectarContact devuelve el contacto de la conversación: de la caché, o preguntándole a Néctar
// (GET …/state). Un fallo deja el contacto vacío —el mensaje sigue igual—, queda en la traza y se
// recuerda nectarContactFailTTL.
func (h *WebhookHandler) nectarContact(ctx context.Context, conversationID int64) bird.NectarContact {
	cache := &h.nectarContacts
	now := cache.clock()
	if c, ok := cache.get(conversationID, now); ok {
		return c
	}
	// Sin registro (sin línea vieja armada, main lo deja nil) todo es la principal: un solo corte, como
	// siempre y sin leer la BD.
	line := nectar.LineMain
	if h.nectarLines != nil {
		// Lectura de la base local con plazo propio: colgada, no se come el del GET de abajo.
		// Si la lectura falla (base local caída) no se pregunta: el GET volvería a leer la misma
		// tabla para elegir la clave, vencería su plazo y el fallo se le cargaría a Néctar (línea
		// inalcanzable 1 min para todos). El fallo no se cachea: el mensaje siguiente lo reintenta.
		lctx, lcancel := context.WithTimeout(ctx, nectarLineLookupTimeout)
		l, lerr := h.nectarLines.Lookup(lctx, conversationID)
		lcancel()
		if lerr != nil {
			slog.Warn("nectar: no se pudo leer la línea de la conversación; el mensaje sigue sin contacto",
				"conversation_id", conversationID, "error", lerr)
			return bird.NectarContact{}
		}
		line = l
	}
	if cache.unreachable(line, now) {
		return bird.NectarContact{} // Néctar no contesta: ni se pregunta (ya quedó en la traza)
	}
	key := nectar.SessionKey(conversationID)
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, nectarContactTimeout)
	defer cancel()
	c, ok, err := h.birdClient.NectarContact(ctx, key)
	if !ok {
		return bird.NectarContact{} // puente apagado: no hay a quién preguntar
	}
	if err != nil {
		slog.Warn("nectar: contacto no disponible; el mensaje sigue sin él",
			"conversation_id", conversationID, "error", err)
		observability.Emit(observability.TraceSession(key), "nectar", "contacto_no_disponible", observability.EmitOpts{})
		cache.put(conversationID, nectarContactEntry{at: now, failed: true})
		// Si lo que venció fue el plazo de quien llama, no dice nada de Néctar: marcar la línea
		// dejaría sin contacto a todos sus mensajes durante nectarContactFailTTL.
		if isNectarUnreachable(err) && parent.Err() == nil {
			cache.markUnreachable(line, now)
		}
		return bird.NectarContact{}
	}
	cache.put(conversationID, nectarContactEntry{contact: c, at: now})
	return c
}

// nectarContactWhitelisted aplica TESTING_WHITELIST_PHONES al contacto de Néctar. La lista se
// escribe como se quiera («+57…» o «57…»): el contacto (E.164 sin «+») se compara tal cual, con «+»
// y en la forma de utils.ParseColombianPhone. Un contacto sin número (oculto, solo BSUID, o que no
// se pudo leer) PASA: lo que aísla al bot de pruebas es su propio workspace de Néctar (spec §7.2.6).
func (h *WebhookHandler) nectarContactWhitelisted(c bird.NectarContact) bool {
	if c.Identifier == "" {
		return true
	}
	return h.cfg.IsPhoneWhitelisted(c.Identifier) ||
		h.cfg.IsPhoneWhitelisted("+"+c.Identifier) ||
		h.cfg.IsPhoneWhitelisted(utils.ParseColombianPhone(c.Identifier))
}

// nectarContactIdentifier es lo que viaja en InboundMessage.ContactIdentifier: el número si
// Néctar lo publica, si no el BSUID.
func nectarContactIdentifier(c bird.NectarContact) string {
	if c.Identifier != "" {
		return c.Identifier
	}
	return c.BSUID
}

// metaUndeliverable es el código de Meta para «no se puede entregar a este número».
const metaUndeliverable = "131026"

// recordNectarDelivery lleva el estado de entrega de Néctar al contador que suspende los recordatorios
// a un teléfono. De los fallos cuenta solo metaUndeliverable: los demás (plantilla mal armada, ventana
// cerrada, topes de Meta, sin código) no dicen nada del número y bloquearían a pacientes que sí reciben.
func (h *WebhookHandler) recordNectarDelivery(ctx context.Context, n nectar.Notice) {
	d := n.Delivery
	if d == nil {
		return
	}
	level := slog.LevelDebug // uno por transición de cada mensaje: más alto llenaría el log
	if d.Status == "failed" {
		level = slog.LevelInfo
	}
	slog.Log(ctx, level, "nectar: estado de entrega", "event_id", n.EventID, "conversation_id", n.ConversationID,
		"message_id", string(d.MessageID), "status", d.Status, "reason", d.Reason, "meta_error_code", string(d.MetaErrorCode))

	if h.deliveryTracker == nil {
		return
	}
	switch d.Status {
	case "delivered", "read":
	case "failed":
		if string(d.MetaErrorCode) != metaUndeliverable {
			return
		}
	default:
		return
	}
	if contact := h.nectarContact(ctx, n.ConversationID); contact.Identifier != "" {
		h.recordDeliveryStatus(ctx, "nectar:"+string(d.MessageID), "+"+contact.Identifier, d.Status)
	}
}

const (
	// nectarDeliveryTimeout acota el trabajo de fondo de un estado de entrega. Mayor que
	// nectarContactTimeout a propósito: el GET del contacto debe poder vencer por su propio plazo.
	nectarDeliveryTimeout = 8 * time.Second
	// nectarDeliverySlots es cuántos estados de entrega se procesan a la vez; sin cupo se descartan.
	nectarDeliverySlots = 8
)

// handleDeliveryNotice acusa un estado de entrega con 200 y lo procesa en segundo plano. El acuse
// lleva Content-Length: 0 para que Néctar lea el fin del cuerpo y suelte su carril sin esperar.
// Con la base local caída o sin cupo se descarta: solo alimenta el contador de entregas.
func (h *WebhookHandler) handleDeliveryNotice(w http.ResponseWriter, r *http.Request, n nectar.Notice) {
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusOK)
	if !h.nectarSeenIDs.claim(n.EventID, time.Now()) || h.dbBreaker.Open() {
		return
	}
	select {
	case h.deliverySlots <- struct{}{}:
	default:
		return
	}
	base := context.WithoutCancel(r.Context())
	job := func() {
		defer func() { <-h.deliverySlots }()
		// Fuera del hilo de la petición nadie recupera un pánico: tumbaría el proceso.
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("nectar: pánico al anotar un estado de entrega", "event_id", n.EventID, "panic", fmt.Sprint(rec))
			}
		}()
		ctx, cancel := context.WithTimeout(base, nectarDeliveryTimeout)
		defer cancel()
		h.recordNectarDelivery(ctx, n)
	}
	if h.deliveryRun != nil {
		h.deliveryRun(job)
		return
	}
	go job()
}

// pendingChecker es la parte del WAL que dice si la fila de un aviso sigue sin procesar. Opcional:
// con un WAL que no la tiene, el reintento de un aviso guardado se acusa sin despachar.
type pendingChecker interface {
	IsPending(ctx context.Context, id string) (bool, error)
}

// nectarPendingCheckTimeout acota la consulta de si una fila sigue pendiente.
const nectarPendingCheckTimeout = 2 * time.Second

// noticeStillPending dice si la fila del aviso sigue pendiente. Ante la duda (sin consulta o con
// error), false: la fila la recoge el barredor, como siempre.
func (h *WebhookHandler) noticeStillPending(ctx context.Context, eventID string) bool {
	pc, ok := h.inboxRepo.(pendingChecker)
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), nectarPendingCheckTimeout)
	defer cancel()
	pending, err := pc.IsPending(ctx, eventID)
	if err != nil {
		slog.Warn("nectar: no se pudo consultar si el aviso sigue pendiente", "event_id", eventID, "error", err)
		return false
	}
	return pending
}

// SetNectarSink sustituye el destino de los avisos (por defecto, el pool de workers). Existe
// para que las pruebas cuenten lo que llegó a la cola sin arrancar workers.
func (h *WebhookHandler) SetNectarSink(sink nectarDispatcher) {
	h.nectarSink = sink
}

// SetNectarBridgeOn marca que el puente de Néctar está armado: main lo enciende solo si el puente
// se armó (NECTAR_BASE_URL y lo demás completos). Apagado —la vuelta a Bird—, HandleNectarNotice
// acusa y descarta cada aviso.
func (h *WebhookHandler) SetNectarBridgeOn(v bool) { h.nectarBridgeOn = v }

// SetNectarNotifier sustituye el NotificationManager del camino de Néctar (por defecto,
// notifyManager). Existe para las pruebas.
func (h *WebhookHandler) SetNectarNotifier(n nectarNotifier) {
	h.nectarNotify = n
}

// nectarNotifierOrNil devuelve el clasificador de notificaciones del camino de Néctar, o nil si el
// bot arrancó sin NotificationManager. Sin esto, un *NotificationManager nil metido en la interfaz
// no sería nil.
func (h *WebhookHandler) nectarNotifierOrNil() nectarNotifier {
	if h.nectarNotify != nil {
		return h.nectarNotify
	}
	if h.notifyManager != nil {
		return h.notifyManager
	}
	return nil
}

// HandleNectarNotice atiende POST /api/webhooks/nectar: los cuatro avisos de Néctar
// (PARA-EL-EQUIPO-DEL-BOT.md §1, contrato §8.6).
//
// Orden, y por qué: (1) verificar la firma ANTES de leer nada del cuerpo; (1b) con el puente
// apagado, acusar y descartar tras parsear (ver abajo); (2) persistir con
// dedupe por event_id ANTES de contestar 2xx — si el bot cae después, el replay del WAL lo
// recupera; si Néctar reintenta, el duplicado se reconoce y no se despacha; (3) 200;
// (4) despachar. Cualquier no-2xx lo reintenta Néctar, así que solo se contesta 5xx cuando
// reintentar tiene sentido (BD caída) y 4xx cuando el aviso es inutilizable de forma
// permanente.
func (h *WebhookHandler) HandleNectarNotice(w http.ResponseWriter, r *http.Request) {
	h.handleNectarNotice(w, r, nectar.LineMain)
}

// HandleNectarLegacyNotice atiende POST /api/webhooks/nectar/legacy: los mismos cuatro avisos, pero de
// la línea vieja, firmados con su propio secreto. Sin la línea vieja configurada (NECTAR_LEGACY_*) la
// ruta no existe para quien la sondee: 404. Configurada pero con el puente principal apagado (vuelta a
// Bird) o sin quedar armada (le falta, p. ej., el secreto de ida), se comporta como la ruta principal
// apagada: verifica la firma y acusa con 200 sin guardar ni despachar nada, porque no habría cómo contestar.
func (h *WebhookHandler) HandleNectarLegacyNotice(w http.ResponseWriter, r *http.Request) {
	if ok, _ := h.cfg.NectarLegacyConfigured(); !ok {
		http.NotFound(w, r)
		return
	}
	h.handleNectarNotice(w, r, nectar.LineLegacy)
}

// SetNectarLines conecta el registro de línea por conversación: cada aviso deja registrada la línea de
// su ruta ANTES de entrar al WAL. Sin registro (puente apagado, pruebas) no se registra nada.
func (h *WebhookHandler) SetNectarLines(reg *nectar.LineRegistry) { h.nectarLines = reg }

// noticeSecret es el secreto con el que Néctar firma los avisos de esa línea.
func (h *WebhookHandler) noticeSecret(line nectar.Line) string {
	if line == nectar.LineLegacy {
		return h.cfg.NectarLegacyNoticeSecret
	}
	return h.cfg.NectarNoticeSecret
}

// registerNoticeLine deja registrada la línea de la conversación si aún no se conoce. Debe correr antes
// de guardar el aviso en el WAL, y solo con la línea vieja armada (sin ella todo es main y no se escribe nada): el envío y el replay reparten por ese registro, y un aviso ya acusado
// con 200 no se vuelve a pedir. Un fallo se devuelve: el llamador contesta 5xx para que Néctar reintente.
//
// wrote dice si llegó a tocar MySQL: solo entonces su resultado dice algo de la base (disyuntor).
func (h *WebhookHandler) registerNoticeLine(ctx context.Context, conversationID int64, line nectar.Line) (wrote bool, err error) {
	if h.nectarLines == nil || !h.cfg.NectarLegacyArmed || h.nectarLines.Known(conversationID) {
		return false, nil
	}
	return true, h.nectarLines.Register(ctx, conversationID, line)
}

// nectarWriteDeadline es el plazo conjunto del registro de línea y el WAL de un aviso: fallan
// antes de que Néctar corte (10 s) y sin heredar su cancelación.
const nectarWriteDeadline = 3 * time.Second

func (h *WebhookHandler) writeTimeout() time.Duration {
	if h.nectarWriteTimeout > 0 {
		return h.nectarWriteTimeout
	}
	return nectarWriteDeadline
}

// noteBreakerRejected cuenta un aviso rechazado por el disyuntor y deja un Warn como mucho por
// minuto, con los rechazados desde el anterior.
func (h *WebhookHandler) noteBreakerRejected() {
	now := time.Now()
	if h.breakerWarnNow != nil {
		now = h.breakerWarnNow()
	}
	h.breakerWarnMu.Lock()
	h.breakerRejected++
	if !h.breakerWarnAt.IsZero() && now.Sub(h.breakerWarnAt) < time.Minute {
		h.breakerWarnMu.Unlock()
		return
	}
	n := h.breakerRejected
	h.breakerRejected, h.breakerWarnAt = 0, now
	h.breakerWarnMu.Unlock()
	slog.Warn("nectar: aviso rechazado, la base local no responde", "rejected", n)
}

func (h *WebhookHandler) handleNectarNotice(w http.ResponseWriter, r *http.Request, line nectar.Line) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}

	// La firma se verifica SIEMPRE, también con el puente apagado: quien no firma no puede sondear si
	// el puente está apagado. Sin NECTAR_NOTICE_SECRET no hay firma válida posible → 401, igual que
	// antes de la transición (un bot que nunca tuvo Néctar no contesta otra cosa).
	requestURL := reconstructFullURL(r)
	if verr := nectar.VerifyNotice(h.noticeSecret(line),
		r.Header.Get(nectar.SignatureHeader), r.Header.Get(nectar.TimestampHeader),
		requestURL, body); verr != nil {
		sum := sha256.Sum256(body)
		//nolint:gosec // G706: la URL sale del Host/X-Forwarded-* de una conexión HTTP que Go ya valida y slog cita los valores; es justo el dato que hay que cotejar con Néctar.
		h.authLog.Warn("nectar: aviso rechazado", "reason", verr.Error(), "url", requestURL,
			"body_len", len(body), "body_sha256", hex.EncodeToString(sum[:])[:16])
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}

	n, err := nectar.ParseNotice(body)

	// PUENTE APAGADO (vuelta a Bird): el aviso se acusa y se DESCARTA sin persistir nada — ni WAL,
	// ni dedupe, ni pool. Sin puente el bot no tiene cómo contestarle a esa conversación, y
	// procesarla podría tocar SIESA (confirmar una cita) sin que el paciente reciba respuesta. 200
	// y no 503 (ni 400 si no se pudo leer): Néctar reintenta todo no-2xx sin corte mientras dura
	// la ventana de 24 h y, al volver el puente, entregaría el atraso entero (con mensajes viejos)
	// en tandas de 100. Esos pacientes los rescata a mano un supervisor. El cuarto aviso recibe su
	// respuesta de siempre («agent», la única de Neuro), porque Néctar la necesita para enrutar.
	if !h.nectarBridgeOn || (line == nectar.LineLegacy && !h.cfg.NectarLegacyArmed) {
		slog.Warn("nectar: aviso descartado, el puente está apagado", "reason", "bridge_off", "line", string(line))
		if err == nil && n.Kind == nectar.KindConversationOpenedByAgent {
			writeNectarReplyToAgent(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ignored","reason":"bridge_off"}`))
		return
	}

	if err != nil {
		// Firmado por Néctar pero inutilizable (sin event_id, sin conversación, JSON roto):
		// es un defecto de contrato, no de transporte. 400 en vez de 200 a propósito: el
		// reintento de Néctar acaba en alerta a su supervisor, que es quien puede arreglarlo.
		slog.Error("nectar: aviso inutilizable", "error", err, "body_len", len(body))
		http.Error(w, "bad notice", http.StatusBadRequest)
		return
	}

	// DESACUERDO DE VERSIÓN, dirección Néctar → bot: ALERTA Y 200, NUNCA 400. El aviso se procesa
	// igual —el lector es tolerante y lo que no conoce lo ignora—; lo que no se puede hacer es
	// rechazarlo, porque el buzón de Néctar reintenta con espera exponencial SIN CORTE y un 400
	// permanente reintentaría para siempre. El 400 sigue reservado a lo inutilizable de forma
	// permanente (arriba).
	if n.Protocol > nectar.ProtocolMax {
		slog.Error("nectar: aviso con una versión de protocolo desconocida; se procesa igual",
			"protocol", n.Protocol, "soportada", nectar.ProtocolMax,
			"kind", n.Kind, "event_id", n.EventID)
		observability.Emit(observability.TraceSession(nectar.SessionKey(n.ConversationID)),
			"protocolo", "version_desconocida", observability.EmitOpts{
				Attrs: map[string]interface{}{"protocol": n.Protocol, "soportada": nectar.ProtocolMax},
			})
	}

	// ESTADO DE ENTREGA: se acusa siempre y no pasa por el registro de línea ni por el WAL. Son la
	// mitad de los avisos y perder uno solo retrasa el contador de entregas; no merecen un 500.
	if n.Kind == nectar.KindDeliveryStatus {
		h.handleDeliveryNotice(w, r, n)
		return
	}

	// BASE LOCAL CAÍDA (disyuntor abierto): no se toca MySQL. El cuarto aviso recibe su respuesta
	// de siempre, que no depende de la base; los demás, 503: Néctar reintenta solo y cada aviso
	// rechazado así no deja una conexión colgada en el servidor.
	if !h.dbBreaker.Allow() {
		if n.Kind == nectar.KindConversationOpenedByAgent {
			writeNectarReplyToAgent(w)
			return
		}
		h.noteBreakerRejected()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"status":"retry","reason":"local_db_down"}`))
		return
	}

	// Las escrituras del aviso (línea y WAL) corren con su propio plazo y sin la cancelación del
	// cliente; su resultado alimenta el disyuntor.
	wctx, cancelWrites := context.WithTimeout(context.WithoutCancel(r.Context()), h.writeTimeout())
	defer cancelWrites()

	// La línea de la conversación se registra ANTES de tocar el WAL (también el cuarto aviso): el envío
	// y el replay reparten por ese registro. Si no se puede guardar, ni WAL ni 200: Néctar reintenta.
	wrote, rerr := h.registerNoticeLine(wctx, n.ConversationID, line)
	if wrote || rerr != nil {
		h.dbBreaker.Report(rerr)
	}
	if rerr != nil {
		slog.Error("nectar: no se pudo registrar la línea de la conversación",
			"conversation_id", n.ConversationID, "line", string(line), "error", rerr)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// EL CUARTO AVISO se resuelve de forma SÍNCRONA, a diferencia de los otros tres —que se
	// persisten, se acusan con un 200 VACÍO y se despachan aparte (dispatchNectar), sea por el
	// worker o por el replay del WAL—. Néctar necesita la decisión EN LA RESPUESTA de este mismo
	// request para saber con quién queda la conversación; por eso NUNCA pasa por dispatchNectar
	// ni por el sink.
	if n.Kind == nectar.KindConversationOpenedByAgent {
		h.handleOpenedByAgent(wctx, w, n, time.Now())
		return
	}

	key := nectar.SessionKey(n.ConversationID)
	now := time.Now()
	claimed := false // el reintento de una fila pendiente ya reclamó el event_id
	if h.inboxRepo != nil {
		inserted, ierr := h.inboxRepo.InsertIfNotExists(wctx, n.EventID, key, string(body), nectarInboxType, now)
		h.dbBreaker.Report(ierr)
		if ierr != nil {
			slog.Error("nectar: inbox persist failed", "event_id", n.EventID, "error", ierr)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !inserted {
			// REINTENTO de un aviso que ya está en el WAL. Si su fila sigue pendiente y nadie lo
			// tiene (ni el pool ni un despacho de este proceso), es un aviso que se guardó pero
			// nunca se despachó —el INSERT terminó tarde y su petición dio 500—: se despacha ya,
			// sin esperar al barredor. En cualquier otro caso se acusa y nada más.
			pending := h.noticeStillPending(r.Context(), n.EventID)
			dispatch := pending && !h.nectarNoticeInFlight(n.EventID) && h.nectarSeenIDs.claim(n.EventID, now)
			slog.Info("nectar: aviso duplicado (reintento)", "event_id", n.EventID, "kind", n.Kind,
				"pending", pending, "dispatched", dispatch)
			if !dispatch {
				w.WriteHeader(http.StatusOK)
				return
			}
			claimed = true
		}
	}
	if !claimed && !h.nectarSeenIDs.claim(n.EventID, now) {
		w.WriteHeader(http.StatusOK)
		return
	}

	w.WriteHeader(http.StatusOK)
	// El acuse sale YA: el despacho de un mensaje puede preguntar el contacto a Néctar (GET …/state)
	// y Néctar no tiene por qué esperar esa vuelta para dar el aviso por entregado.
	_ = http.NewResponseController(w).Flush() // sin soporte de Flush, el acuse sale al terminar
	// La whitelist de teléfonos no va aquí sino en dispatchNectar: el aviso no trae el número
	// (ámbito mínimo de Néctar), hay que preguntarlo, y así el replay del WAL la aplica también.
	if n.Kind == nectar.KindInboundMessage && h.birdClient != nil {
		h.birdClient.RecordInbound(key) // actividad real del paciente: resetea su cuota de salida
	}
	h.dispatchNectar(context.WithoutCancel(r.Context()), n)
}

// handleOpenedByAgent resuelve EL CUARTO AVISO (kind=conversacion_abierta_por_agente): dedup
// idempotente, WAL con el cuerpo ENMASCARADO (es el único de los cuatro avisos que trae PII del
// paciente en el sobre) y la respuesta con cuerpo que Néctar necesita para enrutar.
//
// En Neuro la respuesta es SIEMPRE "agent": la conversación se queda con quien la abrió. No se
// preabre ninguna sesión, así que el aviso solo deja rastro: el WAL (cerrado en el acto) y la
// traza de que Néctar preguntó.
func (h *WebhookHandler) handleOpenedByAgent(ctx context.Context, w http.ResponseWriter, n nectar.Notice, now time.Time) {
	// Un reintento (respuesta perdida, timeout de Néctar) recibe la misma respuesta sin repetir
	// el trabajo: es idempotente porque la respuesta no depende de nada.
	if !h.nectarSeenIDs.claim(n.EventID, now) {
		writeNectarReplyToAgent(w)
		return
	}

	// El cuerpo persistido en el WAL va ENMASCARADO: este es el ÚNICO aviso que trae PII del
	// paciente en el sobre (identificador de contacto, variables de la plantilla), y
	// message_inbox.raw_body no es sitio para guardarla en claro (Ley 1581,
	// Notice.MaskedForInbox). Un fallo enmascarando o persistiendo no bloquea la respuesta: el
	// WAL es para recuperación ante caída, no para decidir.
	if h.inboxRepo != nil {
		if masked, merr := n.MaskedForInbox(); merr != nil {
			slog.Error("nectar: no se pudo enmascarar el cuarto aviso para el WAL",
				"event_id", n.EventID, "error", merr)
		} else {
			_, ierr := h.inboxRepo.InsertIfNotExists(ctx, n.EventID, nectar.SessionKey(n.ConversationID),
				string(masked), nectarInboxType, now)
			h.dbBreaker.Report(ierr) // también el éxito: puede ser la prueba que cierra el disyuntor
			if ierr != nil {
				slog.Error("nectar: inbox persist failed (cuarto aviso)", "event_id", n.EventID, "error", ierr)
			}
		}
	}

	// La traza cuelga de la conversación: no hay sesión que la ancle, porque no se preabre ninguna.
	traceKey := observability.TraceSession(nectar.SessionKey(n.ConversationID))
	if !n.ValidOpening() {
		// `opened` ausente o sin template_name: no es una apertura legible. Se responde igual
		// (agent) y se traza como dato de contrato.
		observability.Emit(traceKey, "apertura", "aviso_invalido", observability.EmitOpts{})
	} else {
		// Solo la plantilla: el nombre del agente es dato de una persona y no entra al vocabulario
		// de attrs de la traza (§10.5); quien quiera saber quién abrió tiene la conversación.
		observability.Emit(traceKey, "apertura", "solo_traza", observability.EmitOpts{
			Attrs: map[string]interface{}{"plantilla": n.Opened.TemplateName},
		})
	}

	if h.inboxRepo != nil {
		if err := h.inboxRepo.MarkDone(ctx, n.EventID); err != nil {
			slog.Warn("nectar: mark done failed (cuarto aviso)", "event_id", n.EventID, "error", err)
		}
	}
	writeNectarReplyToAgent(w)
}

// writeNectarReplyToAgent responde el cuerpo que EL CUARTO AVISO necesita para que Néctar enrute:
// {"respuesta_va_a": "agent"}.
func writeNectarReplyToAgent(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]string{"respuesta_va_a": nectarReplyToAgent})
}

// dispatchNectar enruta un aviso ya verificado y deduplicado. Lo comparten el manejador
// HTTP y el replay del WAL (DispatchNectarNotice).
func (h *WebhookHandler) dispatchNectar(ctx context.Context, n nectar.Notice) {
	var sink nectarDispatcher = h.workerPool
	if h.nectarSink != nil {
		sink = h.nectarSink
	}
	key := nectar.SessionKey(n.ConversationID)

	// En fila por conversación, en orden de llegada: contacto → whitelist → enrutado → cola de un
	// aviso terminan antes de que empiece el siguiente de la misma conversación (nectarConvOrder).
	// Todos los kinds, no solo los mensajes: una resolución tampoco debe adelantar a un mensaje
	// que llegó antes y espera su GET …/state.
	done := h.nectarOrder.enter(n.ConversationID)
	defer done()

	// DESPACHO IDEMPOTENTE. Aquí llegan el camino HTTP, el reintento de una fila pendiente, el
	// barredor y el replay de arranque, y dentro de la fila van de uno en uno: si mientras este
	// esperaba otro despacho del mismo aviso ya lo dejó en el pool, o ya lo atendió del todo, no
	// se repite (contacto, lista blanca y enrutado podrían reenviar botones pagados).
	if h.nectarNoticeInFlight(n.EventID) {
		return // el pool lo tiene en memoria: él cierra la fila
	}
	now := time.Now()
	if h.nectarHandled.has(n.EventID, now) {
		h.markNoticeDone(ctx, n.EventID) // atendido antes; solo faltó cerrar la fila
		return
	}
	slog.Info("nectar: aviso", "kind", n.Kind, "event_id", n.EventID, "conversation_id", n.ConversationID)

	switch n.Kind {
	case nectar.KindInboundMessage:
		// La raíz de Néctar viaja para componer la URL del adjunto cuando el aviso trae solo
		// su `id` (§5.3): sin ella, ese mensaje llegaba al paso de la orden como una imagen
		// sin imagen.
		msg := n.ToInboundMessage(h.cfg.NectarBaseURL)
		// El contacto (D2) y la whitelist van ANTES de enrutar: lo descartado no llega ni al
		// NotificationManager ni al worker, como en Bird (webhook_handler.go, HandleWhatsApp).
		contact := h.nectarContact(ctx, n.ConversationID)
		if !h.nectarContactWhitelisted(contact) {
			slog.Debug("phone not whitelisted, ignoring", "phone", utils.MaskPhone(contact.Identifier))
			break // la fila del WAL se cierra abajo: el replay no debe volver a despacharlo
		}
		msg.ContactIdentifier = nectarContactIdentifier(contact)
		if contact.Identifier != "" {
			h.recordInboundDeliveryProof(ctx, "+"+contact.Identifier)
		}
		if h.routeNectarInbound(msg, contact) {
			// Lo consumió el NotificationManager: el worker no va a cerrar la fila, se cierra
			// aquí (como el replay de Bird) o el replay de arranque la volvería a despachar.
			break
		}
		// El worker marca la fila del WAL como done al terminar (msg.ID = event_id).
		sink.Enqueue(msg)
		return
	case nectar.KindConversationResolved:
		// El caso se cerró fuera del bot: soltar el estado de sesión (Complete). El motivo
		// (p. ej. cola_vencida) viaja para que el worker lo deje en la traza; sin motivo viaja el
		// centinela CloseReasonResolved, para que el worker no se despida ni cierre una
		// conversación que ya no es suya (el «cerrar» del menú de retornos va por otro camino).
		reason := n.Motivo
		if reason == "" {
			reason = worker.CloseReasonResolved
		} else {
			slog.Info("nectar: resuelta con motivo", "conversation_id", n.ConversationID, "motivo", n.Motivo)
		}
		enqueueNectarCommand(sink, n, worker.AgentCommand{
			Action: "close", Phone: key, Reason: reason,
			ResolvedBy: n.Actor.Label(), EscalatedBy: n.EscalatedBy.Label(),
		})
		return
	case nectar.KindConversationReturned:
		// Vuelve a ser del bot. Si el agente eligió una salida de NUESTRO menú, viaja aquí y
		// el worker ramifica por ella; ausente = devolución sin decisión, se retoma en
		// pre_escalation_state como siempre.
		//
		// Y desde v1 la decisión puede venir en la clave `retorno` —el token APARTE de los datos
		// escritos—, que viaja igual de entera al worker. La recepción de las dos formas está
		// SIEMPRE encendida: no depende de PROTOCOL_ESCALADO_VERSION, que gobierna solo lo que
		// el bot EMITE.
		value, chosen := n.ChosenReturnValue()
		cmd := worker.AgentCommand{Action: "resume", Phone: key, ReturnValue: value}
		if ret, v1 := n.V1Return(); v1 {
			cmd.ReturnV1 = &ret
			// `valores` NO se traza: puede llevar el documento del paciente.
			slog.Info("nectar: devuelta con retorno v1", "conversation_id", n.ConversationID,
				"opcion", ret.Option, "con_valores", len(ret.Values) > 0)
		} else if chosen {
			// El token se traza por su CLASE, no por su contenido: en el dialecto puede ser
			// `bot_dato:<lo que tecleó el agente>` —en ASK_DOCUMENT, el documento del paciente—.
			// Misma regla y misma función que el worker.
			slog.Info("nectar: devuelta con decisión del agente", "conversation_id", n.ConversationID,
				"return_value", statemachine.ReturnValueForLog(value))
		}
		enqueueNectarCommand(sink, n, cmd)
		return
	case nectar.KindConversationOpenedByAgent:
		// EL CUARTO AVISO llegando por el REPLAY (arranque tras una caída, o el barredor de
		// filas atascadas). Aquí ya no hay nada que hacer: su valor entero era la RESPUESTA
		// SÍNCRONA —`{"respuesta_va_a": …}` en el mismo request—, y ese request murió con el
		// proceso. Néctar ya decidió por su cuenta (agent), así que se acusa (MarkDone, abajo)
		// y se ignora, con traza para poder contarlo.
		//
		// Case EXPLÍCITO y no el `default` de kind desconocido: este kind se conoce de sobra, y
		// dejarlo caer ahí lo confundiría con un aviso del futuro que Néctar aún no despliega.
		slog.Warn("nectar: apertura por plantilla en replay — la respuesta síncrona ya se perdió; "+
			"se acusa y se ignora", "event_id", n.EventID, "conversation_id", n.ConversationID)
		observability.Emit(observability.TraceSession(key), "apertura", "replay_perdida", observability.EmitOpts{})
	case nectar.KindDeliveryStatus:
		h.recordNectarDelivery(ctx, n)
	default:
		slog.Warn("nectar: kind desconocido, acusado e ignorado", "kind", n.Kind, "event_id", n.EventID)
	}
	// Los avisos sin mensaje ni comando no pasan por el worker, que es quien cierra filas del WAL:
	// se cierran aquí o el replay de arranque los volvería a despachar en cada reinicio. Quedan
	// anotados como atendidos: si el cierre falla, el despacho siguiente solo reintenta cerrar.
	// Lo que se encola al pool (los return de arriba) NO se anota: si el pool lo suelta, el
	// barredor debe poder retomarlo. Un comando que el replay de arranque encoló no figura en vuelo
	// y su reintento puede encolarlo otra vez: el worker ignora el repetido.
	h.nectarHandled.claim(n.EventID, now)
	h.markNoticeDone(ctx, n.EventID)
}

// markNoticeDone cierra la fila del WAL de un aviso que no pasa por el worker.
func (h *WebhookHandler) markNoticeDone(ctx context.Context, eventID string) {
	if h.inboxRepo == nil {
		return
	}
	if err := h.inboxRepo.MarkDone(ctx, eventID); err != nil {
		slog.Warn("nectar: mark done failed", "event_id", eventID, "error", err)
	}
}

// enqueueNectarCommand encola el comando de una resuelta o devuelta con el event_id y el
// occurred_at del aviso: su fila del WAL la cierra el worker al terminar el comando (D-02), que
// ignora el aviso si es anterior a la escalación vigente. Si no se encoló (buffer lleno o
// bot apagándose) la fila queda 'pending' y la vuelve a despachar el replay de atascados o el de
// arranque; a Néctar ya se le acusó con 200.
func enqueueNectarCommand(sink nectarDispatcher, n nectar.Notice, cmd worker.AgentCommand) {
	cmd.EventID = n.EventID
	cmd.OccurredAt = n.OccurredAt.Time
	if !sink.EnqueueAgentCommand(cmd) {
		slog.Warn("nectar: comando no encolado, la fila queda para el replay",
			"kind", n.Kind, "event_id", n.EventID, "conversation_id", n.ConversationID)
	}
}

// routeNectarInbound es la clasificación de webhook_handler.go (HandleWhatsAppInbound) para un
// mensaje de Néctar: con una notificación pendiente, la pulsación de uno de sus botones va a
// HandleResponse y cualquier otra cosa a HandleInvalidInput (reenvía los botones). true = lo
// consumió el NotificationManager; false = sigue al worker.
//
// Diferencia con Bird, solo de transporte: Néctar manda como interactive_reply_id el TÍTULO del
// botón de la plantilla («Confirmar»), no su payload. Se traduce SOLO con pending: sin él, el
// postback sigue tal cual a la máquina de estados y los menús propios del bot no cambian. Una
// pulsación de plantilla que llega vacía (kind button sin interactive_reply_id, lo de hoy antes
// del arreglo de Néctar) no es postback y cae en HandleInvalidInput, como un texto libre.
//
// Sin pending bajo la conversación, la pulsación de un botón de la plantilla del recordatorio adopta
// el pending del teléfono del contacto («+57…», el que deja un recordatorio que no salió: la
// plantilla en duda sí llegó) y sigue el mismo camino. Cualquier otro mensaje (también el botón de
// otra plantilla) no adopta: sigue el flujo normal y el
// pending queda para el IVR (regla del dueño). El contacto es el que ya resolvió dispatchNectar (sin
// otra pregunta a Néctar); sin número (vacío o solo BSUID) no hay teléfono con qué buscar. La guarda
// de conversación con agente vive en AdoptPhonePending. Con un pending de recordatorio fallido bajo
// la conversación, ni un botón de otra plantilla (AcceptsPostback) ni HandleInvalidInput consumen el
// mensaje (false = al worker).
//
// El botón de la plantilla de una llamada (handlers.IsVoiceHandoff, solo con config.VoiceHandoffOn) va
// siempre al worker. Si hay un aviso en espera no lo resuelve: lo marca para que los mensajes siguientes pasen y
// el paciente pueda agendar; desde ahí solo lo resuelven sus propios botones (PassesPostback).
func (h *WebhookHandler) routeNectarInbound(msg bird.InboundMessage, contact bird.NectarContact) bool {
	notify := h.nectarNotifierOrNil()
	if notify == nil {
		return false
	}
	if h.cfg.VoiceHandoffOn() {
		if handlers.IsVoiceHandoff(msg) {
			notify.LetMessagesThrough(msg.Phone)
			return false
		}
		if msg.IsPostback && notify.HasPending(msg.Phone) && notify.PassesPostback(msg.Phone, msg.PostbackPayload) {
			return false
		}
	}
	payload, notifPostback := "", false
	if msg.IsPostback {
		payload = msg.PostbackPayload
		if p, ok := notifications.TemplateButtonPayload(payload); ok {
			payload = p
		}
		notifPostback = IsNotificationPostback(payload)
	}
	if !notify.HasPending(msg.Phone) &&
		(!notifPostback || contact.Identifier == "" ||
			!notify.AdoptPhonePending("+"+contact.Identifier, msg.Phone, msg.ConversationID, payload)) {
		return false
	}
	if notifPostback && notify.AcceptsPostback(msg.Phone, payload) {
		slog.Info("nectar: notification postback received",
			"phone", utils.MaskPhone(msg.Phone), "payload", payload)
		notify.GoHandleResponse(msg.Phone, payload, msg.ConversationID)
		return true
	}
	return notify.HandleInvalidInput(msg.Phone, msg.ConversationID)
}

// DispatchNectarNotice es la entrada del replay del WAL para filas con msg_type =
// nectar_notice: vuelve a parsear el aviso y lo despacha como si acabara de llegar.
//
// Con el puente apagado (vuelta a Bird) NO despacha nada, igual que HandleNectarNotice: procesar
// una fila vieja podría tocar SIESA sin que el paciente reciba respuesta. Devuelve
// bird.ErrNectarBridgeOff y el replay cierra la fila sin registrarla como error.
//
// Si el pool todavía tiene en memoria el mensaje o el comando de ese aviso (lo reencoló al perder el
// candado), no lo despacha y devuelve ErrNoticeInFlight: repetir el contacto, la whitelist y el
// enrutado antes del dedup podría reenviar botones pagados y cerrar la fila de una copia en curso.
// La fila la cierra esa copia; si se pierde, el replay siguiente la retoma.
func (h *WebhookHandler) DispatchNectarNotice(ctx context.Context, rawBody string) error {
	if !h.nectarBridgeOn {
		slog.Warn("nectar: fila del WAL descartada, el puente está apagado", "reason", "bridge_off")
		return bird.ErrNectarBridgeOff
	}
	n, err := nectar.ParseNotice([]byte(rawBody))
	if err != nil {
		return err
	}
	if h.nectarNoticeInFlight(n.EventID) {
		return ErrNoticeInFlight
	}
	h.dispatchNectar(ctx, n)
	return nil
}

// ErrNoticeInFlight dice que el aviso de la fila del WAL sigue en memoria en el pool (DispatchNectarNotice).
var ErrNoticeInFlight = errors.New("nectar: el aviso sigue en vuelo en el pool")

// inFlightChecker es lo que el replay pregunta al pool (worker.MessageWorkerPool.IsInFlight).
type inFlightChecker interface {
	IsInFlight(id string) bool
}

// La aserción de nectarNoticeInFlight falla en silencio: si el pool dejara de cumplirla, el replay
// perdería la protección sin aviso.
var _ inFlightChecker = (*worker.MessageWorkerPool)(nil)

// nectarNoticeInFlight dice si el pool que recibe los avisos tiene en memoria el de ese event_id.
func (h *WebhookHandler) nectarNoticeInFlight(eventID string) bool {
	var sink nectarDispatcher = h.workerPool
	if h.nectarSink != nil {
		sink = h.nectarSink
	}
	c, ok := sink.(inFlightChecker)
	return ok && eventID != "" && c.IsInFlight(eventID)
}

// IsNectarInboxRow dice si una fila del WAL es un aviso de Néctar (y no un webhook de Bird).
func IsNectarInboxRow(msgType string) bool { return msgType == nectarInboxType }
