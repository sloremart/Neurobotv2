package birdvoice

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
)

// Options son los límites del motor; los ceros toman el valor por defecto.
type Options struct {
	Channels   []string                   // canales que atiende el bot (los demás se ignoran)
	Open       func(time.Time) bool       // horario de atención con festivos
	Hours      func() string              // las horas de atención dichas en voz alta, para la despedida de cerrado
	MaxQueue   int                        // llamadas esperando a la vez (10)
	MaxWait    time.Duration              // espera máxima desde que entró (10 min)
	Announce   time.Duration              // cada cuánto se le habla a quien espera (2 min)
	RingFor    time.Duration              // timbre por intento (30 s)
	RingGap    time.Duration              // descanso entre intentos sin respuesta (5 s)
	NoAgents   time.Duration              // sin nadie conectado durante la espera antes de despedir (1 min)
	Tick       time.Duration              // paso del bucle de cada llamada (1 s)
	Reconcile  time.Duration              // repaso de llamadas cuyo aviso se perdió (10 s)
	StuckAfter time.Duration              // «en llamada» sin llamada abierta (20 s)
	TalkTime   func(string) time.Duration // cuánto tarda en decirse un texto
	KeyWait    time.Duration              // espera de la tecla tras ofrecer WhatsApp (5 s)
	// Mobile deja el teléfono de quien llama listo para WhatsApp, o "" si no puede recibirlo (un fijo).
	Mobile func(string) string
	// WhatsApp escribe a quien oprimió 1 y dice qué pasó (va en Note.WhatsApp). nil = no se ofrece la tecla.
	WhatsApp func(ctx context.Context, callID, phone string) string
	// Note recibe lo que solo el motor sabe de la llamada, para las métricas. No debe bloquear. nil = no se anota.
	Note func(callID string, n Note)
}

// Note es un hecho que Bird no cuenta. Cada una trae un solo campo lleno.
type Note struct {
	Taken    bool          // el bot contestó y la atiende
	Answered bool          // contestó un asesor
	Reason   string        // por qué se despidió: closed, queue_full, no_agents, max_wait
	Greeting time.Duration // cuánto duró el saludo, antes del cual no se timbra
	KeyOne   bool          // eligió seguir por WhatsApp
	WhatsApp string        // qué pasó con ese mensaje (con KeyOne)
}

func (o *Options) defaults() {
	setInt := func(p *int, v int) {
		if *p <= 0 {
			*p = v
		}
	}
	setDur := func(p *time.Duration, v time.Duration) {
		if *p <= 0 {
			*p = v
		}
	}
	setInt(&o.MaxQueue, 10)
	setDur(&o.MaxWait, 10*time.Minute)
	setDur(&o.Announce, 2*time.Minute)
	setDur(&o.RingFor, 30*time.Second)
	setDur(&o.RingGap, 5*time.Second)
	setDur(&o.NoAgents, time.Minute)
	setDur(&o.Tick, time.Second)
	setDur(&o.Reconcile, 10*time.Second)
	setDur(&o.StuckAfter, 20*time.Second)
	setDur(&o.KeyWait, 5*time.Second)
	if o.Open == nil {
		o.Open = func(time.Time) bool { return true }
	}
	if o.Note == nil {
		o.Note = func(string, Note) {}
	}
	if o.Hours == nil {
		o.Hours = func() string { return "" }
	}
	if o.TalkTime == nil {
		// Medido con la voz de Bird: unos 14 caracteres por segundo, más el arranque.
		o.TalkTime = func(s string) time.Duration {
			return 2*time.Second + time.Duration(len([]rune(s)))*time.Second/14
		}
	}
}

// Event es el aviso voice.inbound de Bird.
type Event struct {
	CallID    string
	ChannelID string
	Type      string
	Direction string
	Status    string
	CreatedAt time.Time
}

// call es una llamada que el motor atiende.
type call struct {
	id, channel, conf string
	created           time.Time
	resumed           bool      // ya estaba contestada al conocerla (reinicio del bot)
	full              bool      // llegó con la fila llena
	greet             bool      // retomada tras un intento fallido: todavía no oyó el saludo
	noticed           bool      // ya se le dijo que se graba
	rung              bool      // ya se les timbró a los asesores por ella
	ringFailed        bool      // ya se avisó de un timbre fallido
	phone             string    // celular al que se le puede escribir; "" = no se le ofrece WhatsApp
	quietUntil        time.Time // Bird aún dice el aviso o la oferta, o espera la tecla: no se timbra ni se habla encima
	offerUntil        time.Time // hasta aquí Bird puede despedir y colgar por la tecla
	hungByBot         bool      // la colgó el motor, no la tecla
	failures          int       // fallos seguidos de Bird con ella
	skipUntil         time.Time // hasta aquí cede el turno (con el candado del motor)
	ended             chan struct{}
	endedAt           time.Time // cuándo se supo (reloj del servidor); se lee tras cerrarse ended
	endOnce           sync.Once
}

func (c *call) end() { c.endOnce.Do(func() { c.endedAt = time.Now(); close(c.ended) }) }

func (c *call) isEnded() bool {
	select {
	case <-c.ended:
		return true
	default:
		return false
	}
}

// Engine lleva la fila de llamadas entrantes: contesta, espera y reparte en orden de llegada.
type Engine struct {
	api      API
	opt      Options
	channels map[string]bool

	mu      sync.Mutex
	ctx     context.Context
	calls   map[string]*call     // todas las vivas que atiende el bot
	waiting []*call              // esperando asesor, por hora de llegada
	seen    map[string]time.Time // ids ya vistos: un aviso repetido no se atiende dos veces
	tries   map[string]int       // intentos fallidos de tomar una llamada
	ringing *call                // la única que timbra: así se respeta el orden
	wg      sync.WaitGroup

	agents *agentBoard
}

// NewEngine arma el motor; Start lo pone a andar.
func NewEngine(api API, opt Options) *Engine {
	opt.defaults()
	e := &Engine{api: api, opt: opt, channels: map[string]bool{}, calls: map[string]*call{}, seen: map[string]time.Time{}, tries: map[string]int{}}
	for _, c := range opt.Channels {
		e.channels[c] = true
	}
	e.agents = newAgentBoard(api, opt.StuckAfter)
	return e
}

// Start retoma las llamadas abiertas (p. ej. tras un reinicio) y arranca el repaso periódico. Termina con ctx.
func (e *Engine) Start(ctx context.Context) {
	e.mu.Lock()
	e.ctx = ctx
	e.mu.Unlock()
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		t := time.NewTicker(e.opt.Reconcile)
		defer t.Stop()
		for n := 0; ; n++ {
			e.reconcile(ctx)
			if n%6 == 0 && e.opt.Open(time.Now()) {
				e.agents.state(ctx) // cada minuto: corrige al asesor trabado aunque no haya llamadas
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// Wait espera a que las llamadas en curso suelten el motor al apagar (no las cuelga: siguen con música y
// el bot las retoma al volver).
func (e *Engine) Wait(timeout time.Duration) {
	done := make(chan struct{})
	go func() { e.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

// Handles dice si el canal lo atiende el bot.
func (e *Engine) Handles(channelID string) bool { return e.channels[channelID] }

// HandleEvent procesa un aviso de Bird. No bloquea.
func (e *Engine) HandleEvent(ev Event) {
	if !e.channels[ev.ChannelID] || ev.Type != "pstn" || ev.Direction != "incoming" || ev.CallID == "" {
		return
	}
	switch ev.Status {
	case "starting", "ringing":
		e.mu.Lock()
		ctx := e.ctx
		e.mu.Unlock()
		if ctx != nil { // sin arrancar todavía: la toma el primer repaso
			e.admit(ctx, ev, false)
		}
	case "completed", "failed", "no-answer", "cancelled", "canceled", "busy", "rejected", "timeout":
		e.mu.Lock()
		c := e.calls[ev.CallID]
		e.seen[ev.CallID] = time.Now() // un «starting» que llega después ya no se atiende
		e.mu.Unlock()
		if c != nil {
			c.end()
		}
	case "ongoing", "accepted", "queued", "in-progress":
	default: // un estado nuevo no puede dar por terminada una llamada viva; el repaso ve el fin real
		slog.Warn("voz entrante: estado de llamada desconocido", "status", ev.Status)
	}
}

func (e *Engine) admit(ctx context.Context, ev Event, resumed bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if ctx.Err() != nil {
		return // apagando: el repaso del próximo arranque la toma
	}
	if _, dup := e.seen[ev.CallID]; dup {
		return
	}
	e.seen[ev.CallID] = time.Now()
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now()
	}
	c := &call{id: ev.CallID, channel: ev.ChannelID, created: ev.CreatedAt, resumed: resumed, ended: make(chan struct{})}
	c.greet = resumed && e.tries[c.id] > 0
	c.full = !resumed && len(e.waiting) >= e.opt.MaxQueue
	e.calls[c.id] = c
	if !c.full {
		e.waiting = append(e.waiting, c)
		sort.SliceStable(e.waiting, func(i, j int) bool { return e.waiting[i].created.Before(e.waiting[j].created) })
	}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer func() {
			if r := recover(); r != nil { // un fallo del motor no puede tumbar también WhatsApp
				slog.Error("voz entrante: pánico atendiendo una llamada", "call_id", c.id, "panic", r)
			}
		}()
		func() {
			defer e.leave(c)
			e.run(ctx, c)
		}()
		e.checkKey(ctx, c)
	}()
}

// alertTries es en qué intento se avisa; maxSkips, cuántos fallos seguidos hacen ceder el turno.
const (
	alertTries = 5
	maxSkips   = 3
)

// retryLater suelta la llamada para que el repaso la vuelva a tomar: un fallo pasajero de Bird no puede dejar
// a un paciente en línea sin nadie que lo atienda. Insiste mientras la llamada siga viva, hasta pasado de largo el
// tope de espera.
func (e *Engine) retryLater(c *call, log *slog.Logger) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if c.isEnded() {
		return
	}
	if e.tries[c.id]++; e.tries[c.id] == alertTries {
		log.Error("voz entrante: no se pudo atender una llamada tras varios intentos; se sigue intentando")
	}
	if e.tries[c.id] > alertTries && time.Since(c.created) > 2*e.opt.MaxWait {
		return
	}
	delete(e.seen, c.id)
	delete(e.calls, c.id)
}

// verdict es cómo está la llamada según Bird.
type verdict int

const (
	unknown   verdict = iota // no se pudo leer
	waiting                  // sigue esperando
	connected                // ya habla con un asesor: el bot no la toca más
	gone                     // terminó
)

// look lee la conferencia. Todo lo que el paciente oiría (mensaje, música, colgar) pasa antes por aquí: un
// asesor puede haber contestado fuera del intento de timbre que el bot vigila.
func (e *Engine) look(ctx context.Context, c *call) (verdict, Conference) {
	if c.isEnded() {
		return gone, Conference{}
	}
	conf, err := e.api.GetConference(ctx, c.conf)
	switch {
	case err != nil:
		return unknown, conf
	case conf.Connected:
		return connected, conf
	case conf.Status == "ended":
		c.end()
		return gone, conf
	}
	return waiting, conf
}

// leave saca la llamada de la fila y, si era la que timbraba, deja el turno libre.
func (e *Engine) leave(c *call) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i, w := range e.waiting {
		if w == c {
			e.waiting = append(e.waiting[:i], e.waiting[i+1:]...)
			break
		}
	}
	if e.ringing == c {
		e.ringing = nil
	}
}

// ahead son las llamadas que van antes en la fila.
func (e *Engine) ahead(c *call) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i, w := range e.waiting {
		if w == c {
			return i
		}
	}
	return 0
}

// failed cuenta un fallo de Bird con la llamada: a los maxSkips seguidos cede el turno un rato sin perder su puesto,
// para que una que Bird rechaza no frene a las demás.
func (e *Engine) failed(c *call) {
	if c.failures++; c.failures >= maxSkips {
		c.failures = 0
		e.skip(c)
	}
}

func (e *Engine) skip(c *call) {
	e.mu.Lock()
	defer e.mu.Unlock()
	c.skipUntil = time.Now().Add(e.opt.RingFor)
}

// takeTurn da el turno de timbrar solo a la primera de la fila (sin contar las que lo cedieron) y si nadie más
// timbra.
func (e *Engine) takeTurn(c *call) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ringing != nil {
		return false
	}
	for _, w := range e.waiting {
		if time.Now().Before(w.skipUntil) {
			continue
		}
		if w == c {
			e.ringing = c
		}
		return w == c
	}
	return false
}

func (e *Engine) releaseTurn(c *call) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ringing == c {
		e.ringing = nil
	}
}

func (e *Engine) run(ctx context.Context, c *call) {
	log := slog.With("call_id", c.id)
	if !e.pickUp(ctx, c, log) {
		return
	}
	e.opt.Note(c.id, Note{Taken: true})
	var musicAt time.Time
	switch {
	case !e.opt.Open(time.Now()):
		e.farewell(ctx, c, log, "closed", message{plain: closedMessage(e.opt.Hours())})
		return
	case c.full:
		e.farewell(ctx, c, log, "queue_full", fullText)
		return
	case !c.resumed && e.agents.state(ctx) == nobody:
		e.farewell(ctx, c, log, "no_agents", noAgentsText)
		return
	case c.resumed && !c.greet:
		log.Info("voz entrante: llamada retomada", "ahead", e.ahead(c))
	default:
		musicAt = e.talk(ctx, c, log, greetingText)
		c.noticed = true
		// El asesor no contesta antes de que se oiga que se graba. Con la oferta de WhatsApp el silencio ya dura la
		// oferta y la tecla (offer); con el saludo simple (fijo, número oculto), hasta el fin del aviso, que va tras
		// la bienvenida: se timbra mientras se dice el resto.
		if notice := time.Now().Add(e.opt.TalkTime(welcomeNotice)); c.quietUntil.Before(notice) {
			c.quietUntil = notice
		}
		e.opt.Note(c.id, Note{Greeting: max(0, time.Until(c.quietUntil))})
	}
	if c.resumed && !c.greet {
		musicAt = time.Now() // el reinicio pudo caer antes de ponerla
	}

	announceAt := time.Now().Add(e.opt.Announce)
	var ringAfter, nobodySince, lookedAt time.Time
	for {
		now := time.Now()
		st := e.agents.state(ctx)
		musicDue := !musicAt.IsZero() && now.After(musicAt)
		quiet := now.Before(c.quietUntil)
		// Con un asesor libre primero se timbra: la oferta de WhatsApp lo frenaría unos 15 segundos. Si de tanto
		// timbrar sin respuesta el mensaje se atrasa, se dice igual.
		sayDue := !quiet && now.After(announceAt) && (st != free || now.After(announceAt.Add(e.opt.RingFor)))
		tooLong := !quiet && now.Sub(c.created) >= e.opt.MaxWait
		if st != nobody {
			nobodySince = time.Time{}
		} else if nobodySince.IsZero() {
			nobodySince = now
		}
		alone := !quiet && st == nobody && now.Sub(nobodySince) >= e.opt.NoAgents
		myTurn := !quiet && st == free && now.After(ringAfter) && e.takeTurn(c)

		if musicDue || sayDue || tooLong || alone || myTurn || now.Sub(lookedAt) >= 5*e.opt.Tick {
			lookedAt = now
			v, conf := e.look(ctx, c)
			switch {
			case v == connected:
				e.connected(ctx, c, log)
				return
			case v == gone:
			case v == unknown: // sin saber cómo está no se le habla ni se le cuelga
				e.releaseTurn(c)
				e.failed(c)
			case c.resumed && !c.rung && conf.agentOnIt():
				// Tras un reinicio: un asesor la tiene (en espera, o aún timbrando de antes). Ni se le habla ni se cuelga.
				e.releaseTurn(c)
				e.skip(c)
			case tooLong:
				e.farewell(ctx, c, log, "max_wait", maxWaitText)
				return
			case alone:
				e.farewell(ctx, c, log, "no_agents", noAgentsText)
				return
			case myTurn && !c.noticed: // retomada: no se sabe si alcanzó a oír el aviso
				e.releaseTurn(c)
				e.say(ctx, c, log, RecordedText)
				c.noticed, c.quietUntil = true, time.Now().Add(e.opt.TalkTime(RecordedText))
			case myTurn:
				if e.ring(ctx, c, log, conf, &musicAt) {
					e.connected(ctx, c, log)
					return
				}
				e.releaseTurn(c)
				e.agents.invalidate()
				ringAfter = time.Now().Add(e.opt.RingGap)
			case sayDue:
				musicAt = e.talk(ctx, c, log, busyText)
				announceAt = time.Now().Add(e.opt.Announce)
			case musicDue:
				musicAt = e.music(ctx, c, log, conf)
			}
		}
		if !e.sleep(ctx, c, e.opt.Tick) {
			if c.isEnded() {
				log.Info("voz entrante: terminó mientras esperaba", "waited_sec", int(time.Since(c.created).Seconds()))
			}
			return
		}
	}
}

func (e *Engine) connected(ctx context.Context, c *call, log *slog.Logger) {
	e.opt.Note(c.id, Note{Answered: true})
	e.agents.invalidate() // ese asesor ya no está libre para la siguiente
	log.Info("voz entrante: contestó un asesor", "waited_sec", int(time.Since(c.created).Seconds()))
	// Contestó mientras Bird despedía a quien oprimió 1 en el último segundo: la llamada se cortará sola y hay que
	// verlo para escribirle.
	if left := time.Until(c.offerUntil); left > 0 {
		e.leave(c)
		e.sleep(ctx, c, left)
	}
}

// talk le habla a quien espera, ofreciéndole WhatsApp si se le puede escribir, y dice cuándo poner la música.
func (e *Engine) talk(ctx context.Context, c *call, log *slog.Logger, t message) time.Time {
	pos := positionText(e.ahead(c))
	if e.offer(ctx, c, log, t.offer+pos) {
		return c.quietUntil.Add(-e.opt.KeyWait) // suena mientras se espera la tecla: en silencio parecería cortada
	}
	e.say(ctx, c, log, t.plain+pos)
	return time.Now().Add(e.opt.TalkTime(t.plain + pos))
}

// offer dice el texto y deja la tecla 1 armada. false = no se puede ofrecer o Bird falló (se dice el texto simple).
func (e *Engine) offer(ctx context.Context, c *call, log *slog.Logger, text string) bool {
	if e.opt.WhatsApp == nil || c.phone == "" || text == "" {
		return false
	}
	err := e.api.Offer(ctx, c.channel, c.id, text, AcceptedText, e.opt.KeyWait)
	var se *StatusError
	if errors.As(err, &se) {
		if !c.isEnded() {
			log.Warn("voz entrante: no se pudo ofrecer WhatsApp", "error", err)
		}
		return false
	}
	// Un corte de red no dice si la orden llegó: se trata como ofrecida, sin hablar encima.
	c.quietUntil = time.Now().Add(e.opt.TalkTime(text) + e.opt.KeyWait)
	c.offerUntil = c.quietUntil.Add(e.opt.TalkTime(AcceptedText))
	return true
}

// checkKey escribe por WhatsApp si la llamada terminó por la tecla: la colgó, durante la oferta, una orden que no
// fue del motor. El margen cubre un aviso de fin perdido (lo ve el repaso).
func (e *Engine) checkKey(ctx context.Context, c *call) {
	if c.offerUntil.IsZero() || c.hungByBot || !c.isEnded() {
		return
	}
	if c.endedAt.After(c.offerUntil.Add(2 * e.opt.Reconcile)) {
		return
	}
	log := slog.With("call_id", c.id)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
	defer cancel()
	for i := 0; i < 5; i++ {
		cur, err := e.api.GetCall(ctx, c.channel, c.id)
		if err == nil && cur.EndedAt != nil {
			if cur.HangupSource == "api" {
				log.Info("voz entrante: eligió seguir por WhatsApp")
				e.opt.Note(c.id, Note{KeyOne: true, WhatsApp: e.opt.WhatsApp(ctx, c.id, c.phone)})
			}
			return
		}
		time.Sleep(e.opt.Tick)
	}
	log.Error("voz entrante: no se supo si eligió WhatsApp; no se le escribe")
}

// pickUp contesta y encuentra la conferencia. false = no la atiende el bot (la lleva el flujo, ya terminó, ya
// está hablando con un asesor) o Bird falló y se reintentará.
func (e *Engine) pickUp(ctx context.Context, c *call, log *slog.Logger) bool {
	if !c.resumed {
		cur, err := e.api.GetCall(ctx, c.channel, c.id)
		if err == nil && (cur.EndedAt != nil || cur.HasCallFlow()) {
			log.Info("voz entrante: ya la atiende otro; no se toca")
			return false
		}
		c.setPhone(e.opt.Mobile, cur.From)
		if err := e.api.Answer(ctx, c.channel, c.id); err != nil {
			if !c.isEnded() && ctx.Err() == nil {
				log.Error("voz entrante: no se pudo contestar una llamada de un paciente; se reintenta", "error", err)
				e.retryLater(c, log)
			}
			return false
		}
	}
	attempts, failed := 8, false
	if c.resumed {
		if cur, err := e.api.GetCall(ctx, c.channel, c.id); err == nil {
			c.setPhone(e.opt.Mobile, cur.From)
		}
		attempts = 2 // su conferencia ya existe; insistir solo frenaría a los de atrás
	}
	for i := 0; i < attempts; i++ {
		confs, err := e.api.ListConferences(ctx)
		if err != nil {
			failed = true
			if ctx.Err() == nil {
				log.Warn("voz entrante: conferencias", "error", err)
			}
		}
		for _, conf := range confs {
			if conf.ChannelID != c.channel || !hasParticipant(conf, c.id) {
				continue
			}
			if conf.ByFlow() {
				log.Warn("voz entrante: el flujo de Bird también atiende este canal; el bot la deja")
				return false
			}
			if conf.Status == "ended" || conf.Connected {
				return false
			}
			c.conf = conf.ID
			return true
		}
		if !e.sleep(ctx, c, e.opt.Tick) {
			return false
		}
	}
	if failed || c.resumed { // podría estar hablando con un asesor: no se cuelga a ciegas
		e.retryLater(c, log)
		return false
	}
	log.Error("voz entrante: llamada contestada sin conferencia; se cuelga")
	c.hungByBot = true
	_ = e.api.Hangup(ctx, c.channel, c.id)
	return false
}

func (c *call) setPhone(mobile func(string) string, from string) {
	if mobile != nil && from != "" {
		c.phone = mobile(from)
	}
}

func hasParticipant(conf Conference, id string) bool {
	for _, p := range conf.Participants {
		if p.ID == id {
			return true
		}
	}
	return false
}

// ring hace timbrar a la cola y espera respuesta. before es la conferencia antes de timbrar: sus patas son de
// intentos anteriores. true = un asesor contestó.
func (e *Engine) ring(ctx context.Context, c *call, log *slog.Logger, before Conference, musicAt *time.Time) bool {
	old := map[string]bool{}
	for _, p := range before.Participants {
		old[p.ID] = true
	}
	start := time.Now()
	c.rung = true
	err := e.api.RingQueue(ctx, c.channel, c.conf, e.opt.RingFor)
	if err == nil {
		c.failures = 0
	} else {
		e.failed(c)
		if c.isEnded() || ctx.Err() != nil {
			return false
		}
		if !c.ringFailed { // un solo aviso por llamada
			c.ringFailed = true
			log.Error("voz entrante: Bird no hizo timbrar a los asesores", "error", err)
		}
		var se *StatusError
		if errors.As(err, &se) && se.Code < 500 {
			return false
		}
		// Un corte o un 5xx no dice si timbró: se vigila igual.
	}
	sent := time.Now()
	for time.Since(sent) < e.opt.RingFor+10*e.opt.Tick {
		v, conf := gone, Conference{}
		if e.sleep(ctx, c, e.opt.Tick) {
			v, conf = e.look(ctx, c)
		}
		switch v {
		case connected:
			return true
		case gone:
			if c.isEnded() { // el paciente colgó: que deje de timbrarles a los asesores
				hctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				_ = e.api.HangupConference(hctx, c.conf)
			}
			return false
		case unknown:
			continue
		}
		// La música entra al terminar el saludo aunque ya esté timbrando.
		if !musicAt.IsZero() && time.Now().After(*musicAt) {
			*musicAt = e.music(ctx, c, log, conf)
		}
		rang, live := false, false
		for _, p := range conf.Participants {
			if p.Type == "agent" && !old[p.ID] {
				rang = true
				live = live || p.Status != "ended"
			}
		}
		if rang && !live {
			break
		}
	}
	e.agents.noteLegs(ctx, c.channel, start)
	log.Info("voz entrante: nadie contestó el timbre", "ahead", e.ahead(c))
	return false
}

func (e *Engine) say(ctx context.Context, c *call, log *slog.Logger, text string) {
	if err := e.api.Say(ctx, c.conf, text); err != nil && !c.isEnded() && ctx.Err() == nil {
		log.Warn("voz entrante: mensaje no dicho", "error", err)
	}
}

// music pone la música y dice cuándo insistir (cero = quedó puesta). Se pone una sola vez: vuelve sola tras cada
// mensaje, y Bird responde 500 a quien la pide de nuevo.
func (e *Engine) music(ctx context.Context, c *call, log *slog.Logger, conf Conference) time.Time {
	if conf.WaitingMusic != "" {
		return time.Time{}
	}
	err := e.api.Music(ctx, c.conf)
	if err == nil || c.isEnded() || ctx.Err() != nil {
		return time.Time{}
	}
	log.Warn("voz entrante: música no puesta; se insiste", "error", err)
	return time.Now().Add(15 * e.opt.Tick)
}

// farewell despide y cuelga. La llamada sale de la fila antes de hablar: no le quita el puesto a nadie. Si el
// bot se apaga a mitad no cuelga: la retoma al volver.
func (e *Engine) farewell(ctx context.Context, c *call, log *slog.Logger, reason string, t message) {
	e.leave(c)
	e.opt.Note(c.id, Note{Reason: reason})
	log.Info("voz entrante: despedida", "reason", reason, "waited_sec", int(time.Since(c.created).Seconds()))
	wait := e.opt.TalkTime(t.plain)
	if e.offer(ctx, c, log, t.offer) {
		wait = time.Until(c.offerUntil) // colgar antes cortaría la despedida de quien oprimió 1
	} else {
		e.say(ctx, c, log, t.plain)
	}
	if !e.sleep(ctx, c, wait) {
		return
	}
	// Un asesor pudo tomarla durante la despedida.
	v, _ := e.look(ctx, c)
	for i := 0; i < 3 && v == unknown && e.sleep(ctx, c, e.opt.Tick); i++ {
		v, _ = e.look(ctx, c)
	}
	if v == unknown {
		e.retryLater(c, log)
	}
	if v != waiting {
		return
	}
	hctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	c.hungByBot = true
	if err := e.api.Hangup(hctx, c.channel, c.id); err != nil && !c.isEnded() {
		log.Error("voz entrante: no se pudo colgar tras despedir; se reintenta", "error", err)
		e.retryLater(c, log)
	}
}

// sleep espera d; false si la llamada terminó o el bot se apaga.
func (e *Engine) sleep(ctx context.Context, c *call, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-c.ended:
		return false
	case <-t.C:
		return true
	}
}

// reconcile cubre los avisos perdidos: toma las llamadas abiertas que no conoce y cierra las que Bird ya
// terminó.
func (e *Engine) reconcile(ctx context.Context) {
	for ch := range e.channels {
		list, err := e.api.ListCalls(ctx, ch)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("voz entrante: repaso de llamadas", "error", err)
			}
			continue
		}
		for _, k := range list {
			if k.Type != "pstn" || k.Direction != "incoming" {
				continue
			}
			if k.EndedAt != nil {
				e.mu.Lock()
				c := e.calls[k.ID]
				delete(e.calls, k.ID)
				e.mu.Unlock()
				if c != nil {
					c.end()
				}
				continue
			}
			ev := Event{CallID: k.ID, ChannelID: ch, Type: k.Type, Direction: k.Direction, Status: k.Status, CreatedAt: k.CreatedAt}
			switch k.Status {
			case "starting", "ringing":
				e.admit(ctx, ev, false) // si su aviso viene en camino, admit descarta el repetido
			case "ongoing":
				e.admit(ctx, ev, true)
			}
		}
	}
	e.mu.Lock()
	for id, at := range e.seen {
		if time.Since(at) > 24*time.Hour {
			delete(e.seen, id)
			delete(e.calls, id)
			delete(e.tries, id)
		}
	}
	e.mu.Unlock()
}

func agentIDFromLeg(to string) string { return strings.TrimPrefix(to, "client:") }
