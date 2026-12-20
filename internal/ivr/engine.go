// Package ivr conduce la llamada IVR del recordatorio por Telnyx: marca con cupos, habla, recoge la
// tecla, la aplica (NotificationManager) y dice el resultado real. Diseño:
// docs/superpowers/specs/2026-12-02-ivr-telnyx-design.md.
package ivr

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/neuro-bot/neuro-bot/internal/notifications"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/telnyx"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// ErrNoCallSlot indica que no se liberó ningún cupo de llamada en el plazo (SlotWait).
var ErrNoCallSlot = errors.New("ivr: sin cupo de llamada")

// CallAPI es lo que el motor usa de Telnyx (*telnyx.Client la cumple).
type CallAPI interface {
	Dial(ctx context.Context, r telnyx.DialRequest) (string, error)
	GatherUsingSpeak(ctx context.Context, callControlID string, g telnyx.GatherRequest) error
	Speak(ctx context.Context, callControlID, payload, voice, clientState, commandID string) error
	GatherStop(ctx context.Context, callControlID, commandID string) error
	Hangup(ctx context.Context, callControlID, commandID string) error
}

// Guard aplica las guardas de toda llamada saliente (kill switch, lista de pruebas, límite de envíos).
type Guard interface {
	GuardOutboundCall(to string) error
}

// Applier aplica la respuesta del paciente al recordatorio (NotificationManager).
type Applier interface {
	HandleVoiceGatherResult(callID, keys string) notifications.VoiceOutcome
	HandleVoiceCallCompleted(callID string)
}

// DetailsTracker completa el registro de la llamada (local.CallRepo).
type DetailsTracker interface {
	UpdateCallDetails(ctx context.Context, callID string, d notifications.CallDetails) error
}

// RecordingSink recibe el aviso de grabación lista (RecordingService).
type RecordingSink interface {
	OnRecordingSaved(ctx context.Context, callID, appointmentID string, ev telnyx.Event)
}

// Config del motor. Los plazos en cero toman su valor por defecto.
type Config struct {
	ConnectionID, From, Voice string
	// MaxConcurrent: llamadas abiertas a la vez (límite de la cuenta de Telnyx).
	MaxConcurrent int
	// SlotWait: cuánto espera PlaceCall un cupo libre (3 min).
	SlotWait time.Duration
	// SlotHold: a los cuánto se da por liberado un cupo si el colgado no llega (100 s: 30 de timbre +
	// 57 de llamada + margen).
	SlotHold time.Duration
	// WaitTextAfter: si aplicar la respuesta tarda más, se dice «Un momento, por favor.» (3 s).
	WaitTextAfter time.Duration
	// RetryDelay: espera antes de reintentar una llamada rechazada por el límite de la cuenta (20 s).
	RetryDelay time.Duration
	// CompletedGrace: cuánto espera el cierre «no contestada» tras el colgado, por si la tecla llega
	// después (Telnyx no ordena los avisos) o la llamada aún no está registrada (8 s).
	CompletedGrace time.Duration
	// RepeatCutoff: pasado este tiempo desde que contestó, no se repite el menú ni la pregunta de
	// cancelación (no cabría repetir, esperar la tecla y decir el resultado antes del corte de 57 s);
	// se aplica «sin tecla» (31 s; con 36 la despedida se cortaba en el segundo 57, Telnyx 2026-12-20).
	RepeatCutoff time.Duration
	// DetectVoicemail detecta el buzón de voz (voicemail.go).
	DetectVoicemail bool
	// DetectWait: cuánto espera el veredicto antes de atender como a una persona (5 s). El recordatorio
	// nunca pisa el aviso: empieza al terminar este, aunque la espera ya se haya agotado.
	DetectWait time.Duration
	// AnswerPause: silencio al contestar antes del aviso, para que la persona alcance a decir «¿aló?»
	// (1,5 s). Negativo = sin pausa (pruebas).
	AnswerPause time.Duration
	// VerdictWait: con detección, cuánto silencio como máximo, desde que contesta, se espera el veredicto
	// antes de decir el aviso (3,5 s). Telnyx (2026-12-20): si hablamos mientras detecta, el detector oye
	// nuestra voz y el veredicto sale sucio. Llega antes (unos 3 s) → se habla en cuanto termina la pausa;
	// no llega → se habla igual. Negativo = no espera (pruebas).
	VerdictWait time.Duration
	// BeepWait: cuánto espera el tono del buzón antes de dejar el mensaje igual (25 s: el mensaje aún
	// cabe en el corte de 57 s).
	BeepWait time.Duration
}

const (
	dialTimeoutSecs = 30
	// dialTimeLimitSecs: corte duro desde que contesta (Telnyx cuenta desde el answer). Telnyx factura
	// por minuto iniciado (60/60): 57 s deja margen para que la llamada nunca pase a un segundo minuto.
	dialTimeLimitSecs = 57
	gatherTimeoutMs   = 8000
	maxDialAttempts   = 3
	commandTimeout    = 15 * time.Second
	seenTTL           = time.Hour
	providerTelnyx    = "telnyx"
)

type stage int

const (
	stageRinging stage = iota
	stagePausing       // contestó: silencio antes del aviso
	stageDetecting
	stageMenu
	stageConfirmCancel
	stageApplying
	stageFinal
	stageVoicemail     // buzón: esperando el tono
	stageVoicemailDone // buzón: dejando el mensaje
)

// call es una llamada en curso.
type call struct {
	mu         sync.Mutex
	id         string
	apptID     string
	notice     string // aviso inicial (presenta a Neuro y la grabación)
	greet      string
	voicemail  string // mensaje corto para el buzón
	stage      stage
	tries      int
	answeredAt time.Time
	slotOnce   *sync.Once // libera el cupo una sola vez (colgado o SlotHold)
	holdTimer  *time.Timer

	// Detección de buzón (voicemail.go).
	human, machine, noticeDone bool
	detectTimedOut             bool        // se agotó DetectWait sin veredicto
	waitTimer                  *time.Timer // espera del veredicto o del tono
	pauseDone                  bool        // pasó AnswerPause
	verdictWaitOver            bool        // pasó VerdictWait sin veredicto
	verdictTimer               *time.Timer // espera del veredicto antes del aviso (VerdictWait)

	// Diagnóstico para ivr_hangup.
	verdict   string // último veredicto de Telnyx
	keysHeard int
}

// Engine marca las llamadas y conduce su conversación por los eventos de Telnyx.
type Engine struct {
	api   CallAPI
	guard Guard
	cfg   Config

	applier    Applier
	tracker    DetailsTracker
	recordings RecordingSink

	slots chan struct{}

	mu    sync.Mutex
	calls map[string]*call
	seen  map[string]time.Time
	// ended guarda la cita y el paso de las llamadas ya colgadas: el aviso de grabación y una tecla
	// tardía llegan después del colgado.
	ended map[string]endedCall
	// pendingDone son los cierres en espera de la gracia (CompletedGrace), por llamada.
	pendingDone map[string]*pendingCompletion

	wg sync.WaitGroup
}

// NewEngine arma el motor.
func NewEngine(api CallAPI, guard Guard, cfg Config) *Engine {
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 2
	}
	if cfg.SlotWait <= 0 {
		cfg.SlotWait = 3 * time.Minute
	}
	if cfg.SlotHold <= 0 {
		cfg.SlotHold = 100 * time.Second
	}
	if cfg.WaitTextAfter <= 0 {
		cfg.WaitTextAfter = 3 * time.Second
	}
	if cfg.RetryDelay <= 0 {
		cfg.RetryDelay = 20 * time.Second
	}
	if cfg.CompletedGrace <= 0 {
		cfg.CompletedGrace = 8 * time.Second
	}
	if cfg.RepeatCutoff <= 0 {
		cfg.RepeatCutoff = 31 * time.Second
	}
	if cfg.DetectWait <= 0 {
		cfg.DetectWait = 5 * time.Second
	}
	if cfg.AnswerPause == 0 {
		cfg.AnswerPause = 1500 * time.Millisecond
	}
	if cfg.VerdictWait == 0 {
		cfg.VerdictWait = 3500 * time.Millisecond
	}
	if cfg.BeepWait <= 0 {
		cfg.BeepWait = 25 * time.Second
	}
	return &Engine{
		api: api, guard: guard, cfg: cfg,
		slots: make(chan struct{}, cfg.MaxConcurrent),
		calls: map[string]*call{},
		seen:  map[string]time.Time{},
		ended: map[string]endedCall{},

		pendingDone: map[string]*pendingCompletion{},
	}
}

// SetApplier conecta el NotificationManager (se crea aparte en main).
func (e *Engine) SetApplier(a Applier) { e.applier = a }

// SetTracker conecta el registro de llamadas.
func (e *Engine) SetTracker(t DetailsTracker) { e.tracker = t }

// SetRecordings conecta el servicio de grabaciones.
func (e *Engine) SetRecordings(r RecordingSink) { e.recordings = r }

// PlaceCall marca al paciente con el recordatorio (cumple notifications.VoiceCaller). Espera un cupo
// libre hasta SlotWait. Devuelve el call_control_id, con el que llegan los eventos de la llamada.
func (e *Engine) PlaceCall(to string, params map[string]string) (string, error) {
	if err := e.guard.GuardOutboundCall(to); err != nil {
		return "", err
	}
	if !e.acquireSlot() {
		return "", ErrNoCallSlot
	}
	release := e.releaser()

	commandID := uuid.NewString()
	var id string
	var err error
	for attempt := 1; attempt <= maxDialAttempts; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
		id, err = e.api.Dial(ctx, telnyx.DialRequest{
			ConnectionID: e.cfg.ConnectionID, To: to, From: e.cfg.From, CommandID: commandID,
			TimeoutSecs: dialTimeoutSecs, TimeLimitSecs: dialTimeLimitSecs, Record: true,
			DetectMachine: e.cfg.DetectVoicemail,
		})
		cancel()
		// Solo el rechazo por el límite de la cuenta se reintenta (con otro command_id: el anterior no
		// creó nada). Un 5xx ya lo reintentó el cliente con el mismo command_id; otro intento podría
		// duplicar la llamada, y cada llamada se cobra.
		if err == nil || !errors.Is(err, telnyx.ErrCallLimit) || attempt == maxDialAttempts {
			break
		}
		slog.Warn("telnyx: límite de llamadas, reintento", "to", utils.MaskPhone(to), "attempt", attempt)
		time.Sleep(e.cfg.RetryDelay)
		commandID = uuid.NewString()
	}
	if err != nil {
		release.Do(func() { <-e.slots })
		return "", err
	}

	c := &call{
		id: id, apptID: params["appointment_id"], notice: noticeText(params), greet: greeting(params), voicemail: voicemailText(params),
		stage: stageRinging, slotOnce: release,
	}
	c.holdTimer = time.AfterFunc(e.cfg.SlotHold, func() { c.slotOnce.Do(func() { <-e.slots }) })
	e.mu.Lock()
	e.calls[id] = c
	e.mu.Unlock()
	slog.Info("telnyx: llamada IVR iniciada", "to", utils.MaskPhone(to), "call_id", id)
	return id, nil
}

func (e *Engine) acquireSlot() bool {
	t := time.NewTimer(e.cfg.SlotWait)
	defer t.Stop()
	select {
	case e.slots <- struct{}{}:
		return true
	case <-t.C:
		return false
	}
}

func (e *Engine) releaser() *sync.Once { return &sync.Once{} }

// HandleEvent recibe un evento de Telnyx. No bloquea: cada evento corre en su goroutine y los de una
// misma llamada se serializan con su candado. Un evento repetido (mismo ID) se ignora.
func (e *Engine) HandleEvent(ev telnyx.Event) {
	if e.alreadySeen(ev.ID) {
		return
	}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		e.process(ev)
	}()
}

// Shutdown espera los eventos y respuestas en curso (apagado ordenado).
func (e *Engine) Shutdown(ctx context.Context) error {
	done := make(chan struct{})
	go func() { e.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *Engine) alreadySeen(id string) bool {
	if id == "" {
		return false
	}
	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.seen[id]; ok {
		return true
	}
	for k, at := range e.seen {
		if now.Sub(at) > seenTTL {
			delete(e.seen, k)
		}
	}
	e.seen[id] = now
	return false
}

func (e *Engine) get(id string) *call {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls[id]
}

// adopt registra una llamada que el motor no conocía (reinicio a mitad de llamada).
func (e *Engine) adopt(id string, st stage) *call {
	e.mu.Lock()
	defer e.mu.Unlock()
	if c, ok := e.calls[id]; ok {
		return c
	}
	// No tomó cupo (lo marcó el proceso anterior): su liberación queda ya hecha.
	spent := &sync.Once{}
	spent.Do(func() {})
	c := &call{id: id, stage: st, slotOnce: spent}
	e.calls[id] = c
	return c
}

type endedCall struct {
	apptID string
	stage  stage
	at     time.Time
}

// pendingCompletion es un cierre de llamada esperando la gracia.
type pendingCompletion struct {
	timer   *time.Timer
	details notifications.CallDetails
}

func (e *Engine) remove(id string) *call {
	e.mu.Lock()
	defer e.mu.Unlock()
	c := e.calls[id]
	delete(e.calls, id)
	now := time.Now()
	for k, v := range e.ended {
		if now.Sub(v.at) > seenTTL {
			delete(e.ended, k)
		}
	}
	if c != nil {
		c.mu.Lock()
		st := c.stage
		c.mu.Unlock()
		e.ended[id] = endedCall{apptID: c.apptID, stage: st, at: now}
	}
	return c
}

func (e *Engine) endedInfo(id string) (endedCall, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	ec, ok := e.ended[id]
	return ec, ok
}

// appointmentOf devuelve la cita de una llamada en curso o recién colgada ("" si no se sabe).
func (e *Engine) appointmentOf(id string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if c, ok := e.calls[id]; ok {
		return c.apptID
	}
	return e.ended[id].apptID
}

// traceSteps son todos los pasos que el IVR por Telnyx deja con trace (TestTraceSteps_AreCataloged).
var traceSteps = []string{"ivr_answered", "ivr_no_key", "ivr_voicemail", "ivr_hangup", "ivr_recording_saved", "ivr_recording_failed"}

// trace deja un paso en la traza de la cita (notif:<appointment_id>), si se conoce la cita.
func trace(apptID, step, callID string) {
	traceAttrs(apptID, step, callID, nil)
}

func traceAttrs(apptID, step, callID string, attrs map[string]interface{}) {
	if apptID == "" {
		return
	}
	observability.Emit(observability.TraceNotif(apptID), "notif_recordatorio", step,
		observability.EmitOpts{RefType: "call", RefID: callID, Attrs: attrs})
}

func (e *Engine) track(callID string, d notifications.CallDetails) {
	if e.tracker == nil {
		return
	}
	d.Provider = providerTelnyx
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	if err := e.tracker.UpdateCallDetails(ctx, callID, d); err != nil {
		slog.Warn("telnyx: registro de la llamada", "call_id", callID, "error", err)
	}
}
