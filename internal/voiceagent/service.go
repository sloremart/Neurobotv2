package voiceagent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/repository/local"
	"github.com/neuro-bot/neuro-bot/internal/session"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

const (
	replyDeadline     = 18 * time.Second // lo que Do espera en total: menos que actionTimeout
	defaultWorkLimit  = 60 * time.Second // tope de una acción, que sigue en segundo plano
	maxReasonRunes    = 100              // ancho de voice_agent_calls.reason
	maxConversation   = 100              // ancho de voice_agent_calls.conversation_id
	defaultEndedGrace = 5 * time.Minute  // cuánto sigue en memoria una llamada terminada, para LinkConversation
)

// Lo que el servicio responde por su cuenta.
const (
	sayWorking      = "Sigo en eso, dame un momento."
	sayFailed       = "Tuve un problema con esa solicitud. Intentemos de nuevo."
	sayAnswerFailed = "Tuve un problema y no puedo asegurar que haya quedado hecho."
	sayNoCall       = "No puedo seguir con esta llamada. Por favor, llama de nuevo."
	sayUnavailable  = "Eso no lo puedo hacer en esta llamada."
	sayNoStep       = "Ahora no hay ninguna pregunta por responder. Dime qué necesitas y seguimos."
)

// Call es la llamada viva; el manejador la recibe con el candado tomado, así que puede leerla y cambiarla
// mientras corre, no después. Con Step = nil descarta la pregunta que esté abierta.
type Call struct {
	Start   CallStart
	Session *session.Session // en memoria: no entra a la tabla sessions
	Record  local.VoiceCall
	Step    *Step
}

// Step es la pregunta abierta; contestarla la gasta.
type Step struct {
	ID      string
	Options []Option
}

// HandlerFunc hace el trabajo de una acción. args es siempre un objeto JSON. Si la respuesta trae Options, abre
// un paso: el StepID lo pone el servicio.
type HandlerFunc func(ctx context.Context, c *Call, args json.RawMessage) (Reply, error)

// Store guarda las llamadas (lo cumple *local.VoiceAgentRepo).
type Store interface {
	Create(context.Context, local.VoiceCall) error
	Save(context.Context, local.VoiceCall) error
	Get(context.Context, string) (*local.VoiceCall, error)
	LogAction(ctx context.Context, callID, name, status string, took time.Duration) error
}

// Options configura el servicio. Open y HoursText son obligatorias y siguen el horario vivo.
type Options struct {
	Booking                       bool
	Open                          func() bool
	HoursText                     func() string
	MaxDuration                   time.Duration
	FallbackPhone, WhatsAppNumber string
	Forwarded                     []string // números desviados: no son el teléfono de quien llama
	Now                           func() time.Time
}

// Service lleva las llamadas vivas y cumple Agent.
type Service struct {
	store      Store
	o          Options
	newWait    func(context.Context) (context.Context, context.CancelFunc) // plazo de un Do
	workLimit  time.Duration
	endedGrace time.Duration // ver defaultEndedGrace

	mu       sync.Mutex // se puede tomar con liveCall.mu tomado, nunca al revés
	handlers map[string]HandlerFunc
	calls    map[string]*liveCall // por CallID
	ended    map[string]*liveCall // terminadas hace menos de endedGrace, por CallID
	tokens   map[string]string    // token → CallID
	closing  bool
	inFlight sync.WaitGroup
}

// NewService arma el servicio.
func NewService(store Store, o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Service{
		store: store, o: o, workLimit: defaultWorkLimit, endedGrace: defaultEndedGrace,
		newWait: func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithTimeout(ctx, replyDeadline) //nolint:gosec // G118: el cancel se devuelve; lo llama Do.
		},
		handlers: map[string]HandlerFunc{}, calls: map[string]*liveCall{}, ended: map[string]*liveCall{},
		tokens: map[string]string{},
	}
}

// Handle registra el manejador de una acción.
func (s *Service) Handle(action string, h HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handlers[action] = h
}

// CallIDByToken dice de qué llamada viva es el token.
func (s *Service) CallIDByToken(token string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.tokens[token]
	return id, ok
}

// liveCall es una llamada viva y su candado: mientras job no es nil hay una acción corriendo y solo ella toca
// call; en reposo, call se lee con mu.
type liveCall struct {
	ready    chan struct{} // cerrado cuando Start terminó
	startErr error         // se lee tras ready
	briefing Briefing      // se lee tras ready

	mu       sync.Mutex
	call     *Call
	job      *job
	question Reply                 // la respuesta que abrió call.Step
	steps    int                   // pasos abiertos hasta ahora
	last     *remembered           // última acción general terminada
	answers  map[string]remembered // lo contestado, por StepID
	record   local.VoiceCall       // última foto de call.Record, la que se guarda
	end      *CallEnd              // no nil = terminada
	// conversation es la conversación en el proveedor (LinkConversation). Va aparte de record, que la acción en
	// vuelo reemplaza al terminar; finalRecord la pone en cada guardado.
	conversation string

	saveMu sync.Mutex // un guardado a la vez, siempre con la foto más nueva
}

// job es una acción en curso; reply se lee tras done.
type job struct {
	key   string
	done  chan struct{}
	reply Reply
}

// remembered es un resultado guardado: key es la acción o, en los pasos, la opción elegida.
type remembered struct {
	key   string
	reply Reply
}

// Start registra la llamada y devuelve con qué encender la IA. Repetido para una llamada viva, da lo mismo.
func (s *Service) Start(ctx context.Context, c CallStart) (Briefing, error) {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return Briefing{}, errors.New("voiceagent: apagando, no se aceptan llamadas")
	}
	if lc := s.calls[c.CallID]; lc != nil {
		s.mu.Unlock()
		if err := lc.waitReady(ctx); err != nil {
			return Briefing{}, err
		}
		return lc.briefing, nil
	}
	lc := &liveCall{ready: make(chan struct{}), answers: map[string]remembered{}}
	s.calls[c.CallID] = lc
	s.mu.Unlock()
	defer close(lc.ready)

	if c.StartedAt.IsZero() {
		c.StartedAt = s.o.Now()
	}
	c.CallerPhone = MobilePhone(c.CallerPhone, s.o.Forwarded) // un fijo, un oculto o un desviado cuenta como que no llegó
	sess := &session.Session{
		ID: "voz-" + randomHex(16), PhoneNumber: c.CallerPhone, Status: session.StatusActive,
		CreatedAt: c.StartedAt, LastActivity: c.StartedAt, Context: map[string]string{},
	}
	lc.record = local.VoiceCall{
		CallID: c.CallID, Provider: c.Provider, SessionID: sess.ID, Phone: c.CallerPhone, StartedAt: c.StartedAt,
	}
	lc.call = &Call{Start: c, Session: sess, Record: lc.record}

	if err := s.store.Create(ctx, lc.record); err != nil {
		lc.startErr = fmt.Errorf("registrar la llamada de voz: %w", err)
		s.mu.Lock()
		delete(s.calls, c.CallID)
		s.mu.Unlock()
		return Briefing{}, lc.startErr
	}
	open := s.o.Open()
	lc.briefing = Briefing{
		Greeting:     Greeting,
		Instructions: Instructions(s.o.Booking, open, s.o.HoursText(), s.o.FallbackPhone, s.o.WhatsAppNumber, c.CallerPhone),
		Actions:      Catalog(s.o.Booking, open),
		MaxDuration:  s.o.MaxDuration,
		Token:        randomHex(32),
	}
	s.mu.Lock()
	s.tokens[lc.briefing.Token] = c.CallID
	s.mu.Unlock()
	observability.Emit(observability.TraceSession(sess.ID), "voz", "call_started",
		observability.EmitOpts{Phone: c.CallerPhone})
	return lc.briefing, nil
}

// End termina la llamada: el token muere y nada nuevo se ejecuta. Si hay una acción en vuelo, su resultado se
// guarda al terminar. Repetido o de una llamada desconocida, no hace nada.
func (s *Service) End(ctx context.Context, callID string, e CallEnd) error {
	s.mu.Lock()
	lc := s.calls[callID]
	s.mu.Unlock()
	if lc == nil {
		return nil
	}
	if err := lc.waitReady(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.calls, callID)
	delete(s.tokens, lc.briefing.Token)
	s.ended[callID] = lc
	s.mu.Unlock()
	time.AfterFunc(s.endedGrace, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.ended, callID)
	})

	if e.EndedAt.IsZero() {
		e.EndedAt = s.o.Now()
	}
	lc.mu.Lock()
	if lc.end != nil {
		lc.mu.Unlock()
		return nil
	}
	lc.end = &e
	idle := lc.job == nil
	lc.mu.Unlock()
	if idle { // con una acción en vuelo lo emite ella, que conoce el desenlace
		lc.emitEnded()
	}
	return s.save(ctx, lc)
}

// LinkConversation guarda en el registro de la llamada el id de su conversación en el proveedor, que el adaptador
// solo conoce al encender la IA; hace falta para borrar allá la transcripción. No espera a la acción en vuelo, sirve
// también si la llamada acaba de terminar (endedGrace) y repetido no estorba: vale el último. Si falla el
// guardado, devuelve el error y el id queda para el guardado siguiente de la llamada.
func (s *Service) LinkConversation(ctx context.Context, callID, conversationID string) error {
	if n := len([]rune(conversationID)); n == 0 || n > maxConversation { // uno que no cabe haría fallar todos los guardados
		return fmt.Errorf("voiceagent: id de conversación de %d caracteres", n)
	}
	s.mu.Lock()
	lc := s.calls[callID]
	if lc == nil {
		lc = s.ended[callID]
	}
	s.mu.Unlock()
	if lc == nil {
		return errors.New("voiceagent: conversación de una llamada desconocida")
	}
	if err := lc.waitReady(ctx); err != nil {
		return err
	}
	lc.mu.Lock()
	lc.conversation = conversationID
	lc.mu.Unlock()
	return s.save(ctx, lc)
}

// Shutdown deja de aceptar llamadas y acciones nuevas y espera las que están en vuelo, hasta que ctx termine.
func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	done := make(chan struct{})
	go func() {
		s.inFlight.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Do ejecuta una acción. Espera replyDeadline en total: si la acción va más lenta, sigue en segundo plano y la
// repetición entrega su resultado; si lo ocupado era el candado, responde StatusRetry y no se ejecuta después.
func (s *Service) Do(ctx context.Context, callID string, a Action) (Reply, error) {
	wait, cancel := s.newWait(ctx)
	defer cancel()
	s.mu.Lock()
	lc := s.calls[callID]
	s.mu.Unlock()
	if lc == nil || lc.waitReady(wait) != nil {
		return Reply{Status: StatusError, Say: sayNoCall}, nil
	}
	req := newRequest(a)
	for {
		busy, reply := s.claim(wait, lc, req)
		if busy == nil {
			return reply, nil
		}
		select {
		case <-busy.done:
		case <-wait.Done():
			return Reply{Status: StatusRetry, Say: sayWorking}, nil
		}
		if busy.key == req.key {
			return busy.reply, nil
		}
	}
}

// claim responde a req si ya se puede, o devuelve la acción que hay que esperar: la propia, recién iniciada o ya
// en vuelo, o la ajena que tiene el candado.
func (s *Service) claim(wait context.Context, lc *liveCall, req request) (*job, Reply) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	if lc.end != nil {
		return nil, Reply{Status: StatusError, Say: sayNoCall}
	}
	// El resultado de lo ya empezado se entrega aunque el horario haya cerrado después.
	if lc.job != nil && lc.job.key == req.key {
		return lc.job, Reply{}
	}
	if r, ok := lc.recall(req); ok {
		return nil, r
	}
	h, refusal := s.handlerFor(req)
	if h == nil {
		return nil, refusal
	}
	if lc.job != nil {
		return lc.job, Reply{}
	}
	if req.name == ActionAnswer && !lc.offers(req) {
		return nil, lc.openQuestion()
	}
	if wait.Err() != nil {
		return nil, Reply{Status: StatusRetry, Say: sayWorking}
	}
	if !s.enter() {
		return nil, Reply{Status: StatusError, Say: sayNoCall}
	}
	if req.name == ActionAnswer {
		lc.call.Step = nil // se gasta antes de correr
	}
	lc.job = &job{key: req.key, done: make(chan struct{})}
	go s.run(context.WithoutCancel(wait), lc, lc.job, req, h)
	return lc.job, Reply{}
}

// handlerFor devuelve el manejador de una acción vigente, o nil y la respuesta con que se rechaza.
func (s *Service) handlerFor(req request) (HandlerFunc, Reply) {
	offered := func(open bool) bool {
		return slices.ContainsFunc(Catalog(s.o.Booking, open), func(a ActionSpec) bool { return a.Name == req.name })
	}
	switch {
	case offered(s.o.Open()):
	case !offered(true):
		return nil, Reply{Status: StatusError, Say: sayUnavailable}
	case req.name == ActionHandoff:
		return nil, Reply{Status: StatusOK, Say: s.closedText()}
	default:
		return nil, Reply{Status: StatusError, Say: s.closedText()}
	}
	if req.malformed && req.name != ActionAnswer { // en responder_paso vale como un paso desconocido
		return nil, Reply{Status: StatusError, Say: sayFailed}
	}
	s.mu.Lock()
	h := s.handlers[req.name]
	s.mu.Unlock()
	if h == nil {
		slog.Error("voice agent: action without handler", "action", req.name)
	}
	return h, Reply{Status: StatusError, Say: sayUnavailable}
}

// closedText dice que está cerrado, cuándo abre y a qué teléfono llamar, con lo que haya configurado.
func (s *Service) closedText() string {
	text := "En este momento estamos fuera del horario de atención."
	if hours := s.o.HoursText(); hours != "" {
		text += " " + hoursSentence(hours)
	}
	if s.o.FallbackPhone != "" {
		text += " También puedes llamar al " + s.o.FallbackPhone + "."
	}
	return text
}

// enter cuenta una acción más en vuelo, salvo que el servicio se esté apagando.
func (s *Service) enter() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return false
	}
	s.inFlight.Add(1)
	return true
}

// run ejecuta la acción que tiene el candado, guarda su resultado y lo suelta.
func (s *Service) run(ctx context.Context, lc *liveCall, j *job, req request, h HandlerFunc) {
	defer s.inFlight.Done()
	started := time.Now()
	reply := s.invoke(ctx, lc.call, req, h)
	took := time.Since(started)

	lc.settle(&reply)
	_ = s.save(ctx, lc) // el fallo ya quedó en el log
	logCtx, cancel := utils.MarkContext(ctx)
	defer cancel()
	if err := s.store.LogAction(logCtx, lc.call.Start.CallID, req.name, reply.Status, took); err != nil {
		slog.Error("voice agent: log action", "session", lc.call.Session.ID, "action", req.name, "error", err)
	}

	if lc.release(req, reply) {
		lc.emitEnded()
	}
	j.reply = reply
	close(j.done)
}

// invoke llama al manejador con su tope de tiempo. Un error o un pánico se responden como StatusError; al log va
// solo su tipo, porque el texto puede llevar datos del paciente.
func (s *Service) invoke(ctx context.Context, c *Call, req request, h HandlerFunc) (reply Reply) {
	failed := Reply{Status: StatusError, Say: sayFailed}
	if req.name == ActionAnswer {
		failed.Say = sayAnswerFailed
	}
	ctx, cancel := context.WithTimeout(ctx, s.workLimit)
	defer cancel()
	defer func() {
		if p := recover(); p != nil {
			slog.Error("voice agent: action panic", "session", c.Session.ID, "action", req.name,
				"panic_type", fmt.Sprintf("%T", p), "stack", string(debug.Stack()))
			reply = failed
		}
	}()
	reply, err := h(ctx, c, req.args)
	if err != nil {
		slog.Error("voice agent: action failed", "session", c.Session.ID, "action", req.name,
			"error_type", fmt.Sprintf("%T", err), "timed_out", ctx.Err() != nil)
		return failed
	}
	return reply
}

// save guarda la última foto de la llamada. Los guardados van en fila y cada uno lleva la foto más nueva, así que
// el de End y el de una acción en vuelo no se pisan.
func (s *Service) save(ctx context.Context, lc *liveCall) error {
	lc.saveMu.Lock()
	defer lc.saveMu.Unlock()
	lc.mu.Lock()
	rec := lc.finalRecord()
	lc.mu.Unlock()
	ctx, cancel := utils.MarkContext(ctx)
	defer cancel()
	if err := s.store.Save(ctx, rec); err != nil {
		slog.Error("voice agent: save call", "session", rec.SessionID, "error", err)
		return fmt.Errorf("guardar la llamada de voz: %w", err)
	}
	return nil
}

// waitReady espera a que Start termine y devuelve su error; si ya terminó, no mira ctx.
func (lc *liveCall) waitReady(ctx context.Context) error {
	select {
	case <-lc.ready:
		return lc.startErr
	default:
	}
	select {
	case <-lc.ready:
		return lc.startErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

// recall busca el resultado ya guardado de req. Con mu tomado.
func (lc *liveCall) recall(req request) (Reply, bool) {
	if req.name == ActionAnswer {
		a, ok := lc.answers[req.step]
		return a.reply, ok && a.key == req.option
	}
	if lc.last != nil && lc.last.key == req.key {
		return lc.last.reply, true
	}
	return Reply{}, false
}

// offers dice si req contesta el paso abierto con una de sus opciones. Con mu tomado y sin acción en curso.
func (lc *liveCall) offers(req request) bool {
	step := lc.call.Step
	return step != nil && step.ID == req.step &&
		slices.ContainsFunc(step.Options, func(o Option) bool { return o.ID == req.option })
}

// openQuestion vuelve a dar el paso abierto. Con mu tomado y sin acción en curso.
func (lc *liveCall) openQuestion() Reply {
	if lc.call.Step == nil {
		return Reply{Status: StatusError, Say: sayNoStep}
	}
	return lc.question
}

// settle abre el paso que traiga la respuesta y toma la foto de la llamada para guardarla.
func (lc *liveCall) settle(reply *Reply) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	c := lc.call
	reply.StepID = ""
	if len(reply.Options) > 0 {
		// Lleva una parte al azar: la IA no puede adivinar el paso siguiente y contestarlo antes de leerlo.
		lc.steps++
		reply.StepID = fmt.Sprintf("p%d-%s", lc.steps, randomHex(3))
		c.Step = &Step{ID: reply.StepID, Options: slices.Clone(reply.Options)}
		lc.question = Reply{Status: StatusOK, Say: reply.Say, StepID: reply.StepID, Options: reply.Options}
	}
	c.Record.StepJSON = ""
	if c.Step != nil {
		c.Record.StepJSON = toJSON(c.Step)
	}
	c.Record.ContextJSON = toJSON(c.Session.Context)
	lc.record = c.Record
	lc.record.Created = slices.Clone(c.Record.Created)
	lc.record.Confirmed = slices.Clone(c.Record.Confirmed)
	lc.record.Cancelled = slices.Clone(c.Record.Cancelled)
}

// release recuerda el resultado y suelta el candado; dice si la llamada terminó mientras tanto.
func (lc *liveCall) release(req request, reply Reply) (ended bool) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	lc.last = nil
	if req.name == ActionAnswer {
		lc.answers[req.step] = remembered{key: req.option, reply: reply}
	} else if reply.Status != StatusError {
		lc.last = &remembered{key: req.key, reply: reply}
	}
	lc.job = nil
	return lc.end != nil
}

// finalRecord es la foto, con la conversación del proveedor y el fin de la llamada si ya se conocen. Con mu tomado.
func (lc *liveCall) finalRecord() local.VoiceCall {
	rec := lc.record
	if lc.conversation != "" {
		rec.ConversationID = lc.conversation
	}
	if lc.end == nil {
		return rec
	}
	rec.EndedAt = &lc.end.EndedAt
	if rec.Reason == "" {
		cause := []rune(lc.end.Cause)
		rec.Reason = string(cause[:min(len(cause), maxReasonRunes)])
	}
	return rec
}

// emitEnded deja el evento de fin, con el desenlace. Solo con la llamada ya terminada.
func (lc *liveCall) emitEnded() {
	lc.mu.Lock()
	rec := lc.finalRecord()
	lc.mu.Unlock()
	observability.Emit(observability.TraceSession(rec.SessionID), "voz", "call_ended", observability.EmitOpts{
		Reason: rec.Outcome, Attrs: map[string]interface{}{"duration_ms": rec.EndedAt.Sub(rec.StartedAt).Milliseconds()},
	})
}

// request es una acción ya leída. key identifica acciones iguales: mismo nombre y mismos argumentos, sin importar
// el orden ni los espacios.
type request struct {
	name, key    string
	args         json.RawMessage
	malformed    bool
	step, option string // solo responder_paso
}

func newRequest(a Action) request {
	args, ok := parseArgs(a.Args)
	req := request{name: a.Name, malformed: !ok}
	if a.Name == ActionAnswer {
		req.step, _ = args["paso"].(string)
		req.option, _ = args["opcion"].(string)
		args = map[string]any{"paso": req.step, "opcion": req.option}
	}
	req.args = json.RawMessage(toJSON(args))
	req.key = req.name + " " + string(req.args)
	if req.malformed {
		req.key = req.name + " ilegible" // nunca igual a una acción ejecutada
	}
	return req
}

// parseArgs lee los argumentos como objeto; vacíos o null valen por {}. Los números quedan como llegaron, para que
// un documento largo no pierda cifras.
func parseArgs(raw json.RawMessage) (args map[string]any, ok bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return map[string]any{}, true
	}
	if !json.Valid(raw) { // el Decoder no vería lo que sobre tras el objeto
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&args) != nil {
		return nil, false
	}
	return args, true
}

// toJSON serializa pasos, contexto y argumentos: textos, números, listas y mapas, que nunca fallan.
func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// randomHex da n bytes al azar en hexadecimal.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // crypto/rand.Read nunca falla desde Go 1.24
	return hex.EncodeToString(b)
}
