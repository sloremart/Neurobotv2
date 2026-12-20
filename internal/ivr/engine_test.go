package ivr

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/notifications"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/telnyx"
)

// cmd es un comando que el motor mandó a Telnyx.
type cmd struct {
	kind, callID, payload, clientState string
}

// fakeAPI es Telnyx: registra cada comando y deja inyectar errores.
type fakeAPI struct {
	mu       sync.Mutex
	cmds     []cmd
	dials    int
	lastDial telnyx.DialRequest
	gathers  []telnyx.GatherRequest
	dialErrs []error // uno por intento de Dial, en orden; nil = éxito
	speakErr error
}

func (f *fakeAPI) Dial(_ context.Context, r telnyx.DialRequest) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dials++
	f.lastDial = r
	if len(f.dialErrs) > 0 {
		err := f.dialErrs[0]
		f.dialErrs = f.dialErrs[1:]
		if err != nil {
			return "", err
		}
	}
	id := fmt.Sprintf("v3:call-%d", f.dials)
	f.cmds = append(f.cmds, cmd{kind: "dial", callID: id, payload: r.To})
	return id, nil
}

func (f *fakeAPI) GatherUsingSpeak(_ context.Context, id string, g telnyx.GatherRequest) error {
	f.add(cmd{kind: "gather", callID: id, payload: g.Payload, clientState: g.ClientState})
	f.mu.Lock()
	f.gathers = append(f.gathers, g)
	f.mu.Unlock()
	return nil
}

func (f *fakeAPI) Speak(_ context.Context, id, payload, _, clientState, _ string) error {
	f.add(cmd{kind: "speak", callID: id, payload: payload, clientState: clientState})
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.speakErr
}

func (f *fakeAPI) GatherStop(_ context.Context, id, _ string) error {
	f.add(cmd{kind: "gather_stop", callID: id})
	return nil
}

func (f *fakeAPI) Hangup(_ context.Context, id, _ string) error {
	f.add(cmd{kind: "hangup", callID: id})
	return nil
}

func (f *fakeAPI) add(c cmd) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cmds = append(f.cmds, c)
}

func (f *fakeAPI) all() []cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]cmd(nil), f.cmds...)
}

func (f *fakeAPI) last(kind string) (cmd, bool) {
	all := f.all()
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].kind == kind {
			return all[i], true
		}
	}
	return cmd{}, false
}

func (f *fakeAPI) count(kind string) int {
	n := 0
	for _, c := range f.all() {
		if c.kind == kind {
			n++
		}
	}
	return n
}

// fakeApplier es NotificationManager: anota las teclas aplicadas y devuelve el resultado configurado.
type fakeApplier struct {
	mu        sync.Mutex
	applied   []string
	completed []string
	outcome   notifications.VoiceOutcome
	delay     time.Duration
}

func (a *fakeApplier) HandleVoiceGatherResult(_, keys string) notifications.VoiceOutcome {
	if a.delay > 0 {
		time.Sleep(a.delay)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.applied = append(a.applied, keys)
	if keys == "" {
		return notifications.VoiceNoKey
	}
	if a.outcome != "" {
		return a.outcome
	}
	if keys == "1" {
		return notifications.VoiceConfirmed
	}
	return notifications.VoiceCancelled
}

func (a *fakeApplier) HandleVoiceCallCompleted(callID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.completed = append(a.completed, callID)
}

func (a *fakeApplier) keys() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.applied...)
}

type fakeGuard struct{ err error }

func (g fakeGuard) GuardOutboundCall(string) error { return g.err }

var testParams = map[string]string{
	"patient_name": "Ana", "appointment_date": "jueves 3 de diciembre", "appointment_time": "8:00 AM",
	"clinic_name": "Neurodx", "clinic_address": "Calle 1",
}

func newTestEngine(t *testing.T, api *fakeAPI, app *fakeApplier, cfg Config) *Engine {
	t.Helper()
	if cfg.MaxConcurrent == 0 {
		cfg.MaxConcurrent = 2
	}
	if cfg.AnswerPause == 0 {
		cfg.AnswerPause = -1 // sin pausa: las pruebas de la pausa la fijan
	}
	if cfg.VerdictWait == 0 {
		cfg.VerdictWait = -1 // habla sin esperar el veredicto: las pruebas de la espera la fijan
	}
	if cfg.SlotWait == 0 {
		cfg.SlotWait = time.Second
	}
	if cfg.SlotHold == 0 {
		cfg.SlotHold = time.Minute
	}
	if cfg.WaitTextAfter == 0 {
		cfg.WaitTextAfter = time.Minute
	}
	if cfg.RetryDelay == 0 {
		cfg.RetryDelay = time.Millisecond
	}
	if cfg.CompletedGrace == 0 {
		cfg.CompletedGrace = 20 * time.Millisecond
	}
	cfg.ConnectionID, cfg.From, cfg.Voice = "conn", "+576000000000", "AWS.Polly.Mia-Neural"
	e := NewEngine(api, fakeGuard{}, cfg)
	if app != nil {
		e.SetApplier(app)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = e.Shutdown(ctx)
	})
	return e
}

var evSeq int

func ev(typ, callID string, mods ...func(*telnyx.Event)) telnyx.Event {
	evSeq++
	e := telnyx.Event{ID: fmt.Sprintf("ev-%d", evSeq), Type: typ, CallControlID: callID}
	for _, m := range mods {
		m(&e)
	}
	return e
}

func digits(d string) func(*telnyx.Event) {
	return func(e *telnyx.Event) { e.Digits, e.Status = d, "valid" }
}

func timeout(e *telnyx.Event) { e.Status = "timeout" }

func finalState(e *telnyx.Event) {
	e.ClientState = base64.StdEncoding.EncodeToString([]byte(`{"s":"final"}`))
}

// waitFor espera a que cond se cumpla (los eventos se procesan en goroutines).
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no pasó: %s", what)
}

func place(t *testing.T, e *Engine) string {
	t.Helper()
	id, err := e.PlaceCall("+573000000000", testParams)
	if err != nil {
		t.Fatalf("PlaceCall: %v", err)
	}
	return id
}

func TestPlaceCall_GuardBlocks(t *testing.T) {
	api := &fakeAPI{}
	e := NewEngine(api, fakeGuard{err: errors.New("bloqueado")}, Config{MaxConcurrent: 1})
	if _, err := e.PlaceCall("+573000000000", testParams); err == nil || api.dials != 0 {
		t.Fatalf("la guarda debe impedir marcar: err=%v dials=%d", err, api.dials)
	}
}

func TestPlaceCall_WaitsForSlot(t *testing.T) {
	api := &fakeAPI{}
	e := newTestEngine(t, api, &fakeApplier{}, Config{MaxConcurrent: 1, SlotWait: 2 * time.Second})
	first := place(t, e)

	done := make(chan string)
	go func() { id, _ := e.PlaceCall("+573000000001", testParams); done <- id }()
	select {
	case <-done:
		t.Fatal("la segunda llamada no debe marcar con el cupo ocupado")
	case <-time.After(100 * time.Millisecond):
	}
	e.HandleEvent(ev("call.hangup", first))
	select {
	case id := <-done:
		if id == "" {
			t.Fatal("la segunda llamada debía marcar al liberarse el cupo")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("el colgado de la primera debía liberar el cupo")
	}

	e2 := newTestEngine(t, &fakeAPI{}, &fakeApplier{}, Config{MaxConcurrent: 1, SlotWait: 50 * time.Millisecond})
	place(t, e2)
	if _, err := e2.PlaceCall("+573000000001", testParams); !errors.Is(err, ErrNoCallSlot) {
		t.Fatalf("sin cupo en el plazo: %v", err)
	}
}

// Review Focus 4: si el colgado nunca llega, el cupo se libera a los SlotHold.
func TestPlaceCall_SlotReleasedAfterHold(t *testing.T) {
	e := newTestEngine(t, &fakeAPI{}, &fakeApplier{}, Config{MaxConcurrent: 1, SlotWait: time.Second, SlotHold: 100 * time.Millisecond})
	place(t, e)
	if _, err := e.PlaceCall("+573000000001", testParams); err != nil {
		t.Fatalf("tras SlotHold la siguiente debe marcar: %v", err)
	}
}

func TestPlaceCall_RetriesCallLimit(t *testing.T) {
	api := &fakeAPI{dialErrs: []error{&telnyx.APIError{Status: 403, Code: "D1"}, nil}}
	e := newTestEngine(t, api, &fakeApplier{}, Config{})
	if id := place(t, e); id == "" || api.dials != 2 {
		t.Fatalf("un 403 D1 se reintenta: id=%q dials=%d", id, api.dials)
	}
	// Un 5xx ya lo reintentó el cliente con el mismo command_id: otro intento podría duplicar la llamada.
	api5 := &fakeAPI{dialErrs: []error{&telnyx.APIError{Status: 502}}}
	e5 := newTestEngine(t, api5, &fakeApplier{}, Config{MaxConcurrent: 1, SlotWait: 50 * time.Millisecond})
	if _, err := e5.PlaceCall("+573000000000", testParams); err == nil || api5.dials != 1 {
		t.Fatalf("un 5xx no se reintenta en el motor: err=%v dials=%d", err, api5.dials)
	}
	// El fallo liberó el cupo.
	if _, err := e5.PlaceCall("+573000000000", testParams); err != nil {
		t.Fatalf("el cupo debía quedar libre tras el fallo: %v", err)
	}
}

func TestConversation_Confirm(t *testing.T) {
	api, app := &fakeAPI{}, &fakeApplier{}
	e := newTestEngine(t, api, app, Config{})
	id := place(t, e)

	e.HandleEvent(ev("call.answered", id))
	waitFor(t, "gather inicial", func() bool { return api.count("gather") == 1 })
	g, _ := api.last("gather")
	if !strings.HasPrefix(g.payload, noticeText(testParams)) || !strings.Contains(g.payload, "Hola Ana") || !strings.HasSuffix(g.payload, MenuText) {
		t.Fatalf("texto inicial: %q", g.payload)
	}

	e.HandleEvent(ev("call.gather.ended", id, digits("1")))
	waitFor(t, "resultado dicho", func() bool { s, ok := api.last("speak"); return ok && s.payload == ConfirmedText })
	if k := app.keys(); len(k) != 1 || k[0] != "1" {
		t.Fatalf("teclas aplicadas: %v", k)
	}
	s, _ := api.last("speak")
	e.HandleEvent(ev("call.speak.ended", id, func(x *telnyx.Event) { x.ClientState = s.clientState }))
	waitFor(t, "colgar tras el resultado", func() bool { return api.count("hangup") == 1 })
}

// Review Focus 3: nunca se cancela sin el segundo 2.
func TestConversation_CancelNeedsSecondTwo(t *testing.T) {
	answer := func(t *testing.T) (*fakeAPI, *fakeApplier, *Engine, string) {
		api, app := &fakeAPI{}, &fakeApplier{}
		e := newTestEngine(t, api, app, Config{})
		id := place(t, e)
		e.HandleEvent(ev("call.answered", id))
		waitFor(t, "gather inicial", func() bool { return api.count("gather") == 1 })
		e.HandleEvent(ev("call.gather.ended", id, digits("2")))
		waitFor(t, "pregunta de confirmación", func() bool { g, _ := api.last("gather"); return g.payload == ConfirmCancelText })
		if len(app.keys()) != 0 {
			t.Fatal("con el primer 2 no se aplica nada")
		}
		return api, app, e, id
	}

	t.Run("segundo 2 cancela", func(t *testing.T) {
		api, app, e, id := answer(t)
		e.HandleEvent(ev("call.gather.ended", id, digits("2")))
		waitFor(t, "cancelada", func() bool { s, ok := api.last("speak"); return ok && s.payload == CancelledText })
		if k := app.keys(); len(k) != 1 || k[0] != "2" {
			t.Fatalf("teclas: %v", k)
		}
	})
	t.Run("1 en la confirmación confirma", func(t *testing.T) {
		api, app, e, id := answer(t)
		e.HandleEvent(ev("call.gather.ended", id, digits("1")))
		waitFor(t, "confirmada", func() bool { s, ok := api.last("speak"); return ok && s.payload == ConfirmedText })
		if k := app.keys(); len(k) != 1 || k[0] != "1" {
			t.Fatalf("teclas: %v", k)
		}
	})
	t.Run("silencio dos veces no cancela", func(t *testing.T) {
		api, app, e, id := answer(t)
		e.HandleEvent(ev("call.gather.ended", id, timeout))
		waitFor(t, "repite la confirmación", func() bool { return api.count("gather") == 3 })
		e.HandleEvent(ev("call.gather.ended", id, digits("7")))
		waitFor(t, "sin respuesta", func() bool { s, ok := api.last("speak"); return ok && s.payload == NoKeyText })
		for _, k := range app.keys() {
			if k == "2" {
				t.Fatal("jamás se cancela sin el segundo 2")
			}
		}
	})
	t.Run("colgar en la confirmación", func(t *testing.T) {
		_, app, e, id := answer(t)
		e.HandleEvent(ev("call.hangup", id))
		waitFor(t, "cierre", func() bool { app.mu.Lock(); defer app.mu.Unlock(); return len(app.completed) == 1 })
		if len(app.keys()) != 0 {
			t.Fatalf("colgar no aplica nada: %v", app.keys())
		}
	})
}

func TestConversation_RepeatThenNoKey(t *testing.T) {
	api, app := &fakeAPI{}, &fakeApplier{}
	e := newTestEngine(t, api, app, Config{})
	id := place(t, e)
	e.HandleEvent(ev("call.answered", id))
	waitFor(t, "gather", func() bool { return api.count("gather") == 1 })
	e.HandleEvent(ev("call.gather.ended", id, digits("9")))
	waitFor(t, "repite el menú", func() bool { g, _ := api.last("gather"); return api.count("gather") == 2 && g.payload == MenuText })
	e.HandleEvent(ev("call.gather.ended", id, timeout))
	waitFor(t, "sin tecla", func() bool { s, ok := api.last("speak"); return ok && s.payload == NoKeyText })
	if k := app.keys(); len(k) != 1 || k[0] != "" {
		t.Fatalf("se aplica «sin tecla»: %v", k)
	}
}

// Ahorro (dueño 2026-12-02): la llamada nunca pasa de un minuto facturado.
func TestConversation_CallFitsInOneMinute(t *testing.T) {
	api, app := &fakeAPI{}, &fakeApplier{}
	e := newTestEngine(t, api, app, Config{})
	id := place(t, e)
	api.mu.Lock()
	limit := api.lastDial.TimeLimitSecs
	api.mu.Unlock()
	if limit < 30 || limit > 57 {
		t.Fatalf("time_limit_secs debe dejar la llamada en un minuto (30..57): %d", limit)
	}
	e.HandleEvent(ev("call.answered", id))
	waitFor(t, "gather", func() bool { return api.count("gather") == 1 })
	api.mu.Lock()
	ms := api.gathers[0].TimeoutMillis
	api.mu.Unlock()
	if ms != 8000 {
		t.Fatalf("espera de la tecla: %d ms", ms)
	}
}

// Sin tiempo para repetir y responder dentro del minuto, no se repite: se aplica «sin tecla».
func TestConversation_NoRepeatNearTimeLimit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		second string // tecla que lleva a la pregunta de cancelación ("" = se queda en el menú)
	}{{"menu", ""}, {"confirmar cancelacion", "2"}} {
		t.Run(tc.name, func(t *testing.T) {
			api, app := &fakeAPI{}, &fakeApplier{}
			e := newTestEngine(t, api, app, Config{RepeatCutoff: time.Millisecond})
			id := place(t, e)
			e.HandleEvent(ev("call.answered", id))
			waitFor(t, "gather", func() bool { return api.count("gather") == 1 })
			want := 1
			if tc.second != "" {
				e.HandleEvent(ev("call.gather.ended", id, digits(tc.second)))
				want = 2
				waitFor(t, "pregunta", func() bool { return api.count("gather") == 2 })
			}
			time.Sleep(5 * time.Millisecond)
			e.HandleEvent(ev("call.gather.ended", id, timeout))
			waitFor(t, "sin tecla", func() bool { s, ok := api.last("speak"); return ok && s.payload == NoKeyText })
			if n := api.count("gather"); n != want {
				t.Fatalf("no debe repetir cerca del límite: %d gathers", n)
			}
			if k := app.keys(); len(k) != 1 || k[0] != "" {
				t.Fatalf("se aplica «sin tecla»: %v", k)
			}
		})
	}
}

func TestConversation_ErrorOutcomeSaysErrorText(t *testing.T) {
	api, app := &fakeAPI{}, &fakeApplier{outcome: notifications.VoiceError}
	e := newTestEngine(t, api, app, Config{})
	id := place(t, e)
	e.HandleEvent(ev("call.answered", id))
	waitFor(t, "gather", func() bool { return api.count("gather") == 1 })
	e.HandleEvent(ev("call.gather.ended", id, digits("1")))
	waitFor(t, "texto de error", func() bool { s, ok := api.last("speak"); return ok && s.payload == ErrorText })
	for _, c := range api.all() {
		if c.payload == ConfirmedText {
			t.Fatal("nunca «confirmada» si SIESA falló")
		}
	}
}

// Review Focus 1: repetidos y desordenados aplican una sola vez.
func TestConversation_DuplicateAndOutOfOrder(t *testing.T) {
	api, app := &fakeAPI{}, &fakeApplier{delay: 100 * time.Millisecond}
	e := newTestEngine(t, api, app, Config{})
	id := place(t, e)
	e.HandleEvent(ev("call.answered", id))
	waitFor(t, "gather", func() bool { return api.count("gather") == 1 })

	g := ev("call.gather.ended", id, digits("1"))
	e.HandleEvent(g)
	e.HandleEvent(g)                                        // mismo ID: repetido
	e.HandleEvent(ev("call.gather.ended", id, digits("1"))) // otro ID mientras aplica
	waitFor(t, "resultado", func() bool { _, ok := api.last("speak"); return ok })
	time.Sleep(200 * time.Millisecond)
	if k := app.keys(); len(k) != 1 {
		t.Fatalf("se aplicó %d veces: %v", len(k), k)
	}
	finals := 0
	for _, c := range api.all() {
		if c.kind == "speak" && c.payload == ConfirmedText {
			finals++
		}
	}
	if finals != 1 {
		t.Fatalf("un solo resultado dicho, hubo %d", finals)
	}
}

// Review Focus 2: colgar mientras SIESA aplica no pierde la respuesta ni hace bucles.
func TestConversation_HangupWhileApplying(t *testing.T) {
	api, app := &fakeAPI{speakErr: &telnyx.APIError{Status: 422}}, &fakeApplier{delay: 150 * time.Millisecond}
	e := newTestEngine(t, api, app, Config{})
	id := place(t, e)
	e.HandleEvent(ev("call.answered", id))
	waitFor(t, "gather", func() bool { return api.count("gather") == 1 })
	e.HandleEvent(ev("call.gather.ended", id, digits("1")))
	time.Sleep(20 * time.Millisecond)
	e.HandleEvent(ev("call.hangup", id))
	waitFor(t, "aplicado igual", func() bool { return len(app.keys()) == 1 })
	time.Sleep(100 * time.Millisecond)
	if n := api.count("speak"); n > 1 {
		t.Fatalf("el speak fallido no se reintenta en bucle: %d", n)
	}
	e.mu.Lock()
	_, still := e.calls[id]
	e.mu.Unlock()
	if still {
		t.Fatal("la entrada de la llamada se borra al colgar")
	}
}

func TestConversation_WaitText(t *testing.T) {
	api, app := &fakeAPI{}, &fakeApplier{delay: 150 * time.Millisecond}
	e := newTestEngine(t, api, app, Config{WaitTextAfter: 30 * time.Millisecond})
	id := place(t, e)
	e.HandleEvent(ev("call.answered", id))
	waitFor(t, "gather", func() bool { return api.count("gather") == 1 })
	e.HandleEvent(ev("call.gather.ended", id, digits("1")))
	waitFor(t, "resultado", func() bool { s, ok := api.last("speak"); return ok && s.payload == ConfirmedText })
	var speaks []string
	for _, c := range api.all() {
		if c.kind == "speak" {
			speaks = append(speaks, c.payload)
		}
	}
	if len(speaks) != 2 || speaks[0] != WaitText {
		t.Fatalf("«Un momento» antes del resultado: %v", speaks)
	}
}

func TestConversation_UnknownCall(t *testing.T) {
	api, app := &fakeAPI{}, &fakeApplier{}
	e := newTestEngine(t, api, app, Config{})
	e.HandleEvent(ev("call.gather.ended", "v3:huerfana", digits("1")))
	waitFor(t, "aplica y dice", func() bool { s, ok := api.last("speak"); return ok && s.payload == ConfirmedText })
	e.HandleEvent(ev("call.gather.ended", "v3:huerfana-2", digits("2")))
	waitFor(t, "pide confirmar", func() bool { g, ok := api.last("gather"); return ok && g.payload == ConfirmCancelText })
	e.HandleEvent(ev("call.answered", "v3:huerfana-3"))
	waitFor(t, "cuelga", func() bool { h, ok := api.last("hangup"); return ok && h.callID == "v3:huerfana-3" })
	if k := app.keys(); len(k) != 1 || k[0] != "1" {
		t.Fatalf("teclas: %v", k)
	}
	_ = finalState
}

// Traza (Task 7): contestó y «sin tecla» quedan en la traza de la cita (notif:<appointment_id>).
func TestConversation_TraceSteps(t *testing.T) {
	sink := &observability.CaptureSink{}
	stop := observability.StartCapture(sink)
	api, app := &fakeAPI{}, &fakeApplier{}
	e := newTestEngine(t, api, app, Config{})
	params := map[string]string{"appointment_id": "apt-9"}
	for k, v := range testParams {
		params[k] = v
	}
	id, err := e.PlaceCall("+573000000000", params)
	if err != nil {
		t.Fatal(err)
	}
	e.HandleEvent(ev("call.answered", id))
	waitFor(t, "gather", func() bool { return api.count("gather") == 1 })
	e.HandleEvent(ev("call.gather.ended", id, timeout))
	waitFor(t, "repite", func() bool { return api.count("gather") == 2 })
	e.HandleEvent(ev("call.gather.ended", id, timeout))
	waitFor(t, "sin tecla", func() bool { s, ok := api.last("speak"); return ok && s.payload == NoKeyText })
	time.Sleep(100 * time.Millisecond) // el paso ivr_no_key sale justo después del speak
	stop()                             // drena el buffer de la traza

	if ev := sink.FindStep("notif_recordatorio", "ivr_answered"); ev == nil || ev.TraceID != observability.TraceNotif("apt-9") {
		t.Fatalf("ivr_answered: %+v", ev)
	}
	if sink.FindStep("notif_recordatorio", "ivr_no_key") == nil {
		t.Fatal("falta ivr_no_key")
	}
}

// Al colgar queda quién colgó, si llegó audio del paciente y cuántas teclas oyó Telnyx: sin eso una llamada en
// silencio no se distingue de una falla. Lo que Telnyx no informa no se inventa como cero.
func TestConversation_HangupDiagnostics(t *testing.T) {
	sink := &observability.CaptureSink{}
	stop := observability.StartCapture(sink)
	api := &fakeAPI{}
	e := newTestEngine(t, api, &fakeApplier{}, Config{})
	params := map[string]string{"appointment_id": "apt-9"}
	for k, v := range testParams {
		params[k] = v
	}
	id, err := e.PlaceCall("+573000000000", params)
	if err != nil {
		t.Fatal(err)
	}
	e.HandleEvent(ev("call.answered", id))
	waitFor(t, "gather", func() bool { return api.count("gather") == 1 })
	e.HandleEvent(ev(evDetection, id, func(v *telnyx.Event) { v.Result = "silence" }))
	e.HandleEvent(ev("call.dtmf.received", id))
	time.Sleep(50 * time.Millisecond)
	e.HandleEvent(ev("call.hangup", id, func(v *telnyx.Event) {
		v.HangupSource, v.HangupCause, v.SIPCode, v.AudioPackets = "callee", "normal_clearing", "200", "591"
	}))
	time.Sleep(100 * time.Millisecond)
	stop()

	got := sink.FindStep("notif_recordatorio", "ivr_hangup")
	if got == nil || got.TraceID != observability.TraceNotif("apt-9") {
		t.Fatalf("ivr_hangup: %+v", got)
	}
	want := map[string]interface{}{
		"hangup_source": "callee", "hangup_cause": "normal_clearing", "sip_code": "200",
		"audio_packets": "591", "detection": "silence", "keys_heard": 1,
	}
	if fmt.Sprint(got.Attrs) != fmt.Sprint(want) {
		t.Fatalf("attrs = %v; se esperaba %v", got.Attrs, want)
	}
}

// Cada paso que deja el IVR está en el catálogo de la traza (el Emit usa el paso en variable).
func TestTraceSteps_AreCataloged(t *testing.T) {
	for _, step := range traceSteps {
		if !observability.KnownStep("notif_recordatorio", step) {
			t.Errorf("notif_recordatorio/%s no está en el catálogo", step)
		}
	}
}

// consumingApplier imita a NotificationManager: la respuesta y el cierre consumen la MISMA entrada
// (callIDMap.LoadAndDelete), así que el primero que llega gana.
type consumingApplier struct {
	mu        sync.Mutex
	known     map[string]bool
	applied   []string
	noAnswers []string
}

func (a *consumingApplier) HandleVoiceGatherResult(callID, keys string) notifications.VoiceOutcome {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.known[callID] {
		return notifications.VoiceUnknownCall
	}
	delete(a.known, callID)
	a.applied = append(a.applied, keys)
	switch keys {
	case "1":
		return notifications.VoiceConfirmed
	case "2":
		return notifications.VoiceCancelled
	}
	return notifications.VoiceNoKey
}

func (a *consumingApplier) HandleVoiceCallCompleted(callID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.known[callID] {
		delete(a.known, callID)
		a.noAnswers = append(a.noAnswers, callID)
	}
}

func (a *consumingApplier) snapshot() ([]string, []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.applied...), append([]string(nil), a.noAnswers...)
}

func answeredCall(t *testing.T, cfg Config) (*fakeAPI, *consumingApplier, *Engine, string) {
	t.Helper()
	api := &fakeAPI{}
	app := &consumingApplier{known: map[string]bool{}}
	e := newTestEngine(t, api, nil, cfg)
	e.SetApplier(app)
	id := place(t, e)
	app.mu.Lock()
	app.known[id] = true // RegisterCallID
	app.mu.Unlock()
	e.HandleEvent(ev("call.answered", id))
	waitFor(t, "gather", func() bool { return api.count("gather") == 1 })
	return api, app, e, id
}

// Revisión final I1: el colgado llega ANTES que la tecla (Telnyx no ordena): la confirmación se
// aplica igual y no sale la nota de «no contestada».
func TestConversation_HangupBeforeKeyStillApplies(t *testing.T) {
	_, app, e, id := answeredCall(t, Config{CompletedGrace: 200 * time.Millisecond})
	e.HandleEvent(ev("call.hangup", id))
	time.Sleep(20 * time.Millisecond)
	e.HandleEvent(ev("call.gather.ended", id, digits("1")))
	waitFor(t, "aplicada", func() bool { a, _ := app.snapshot(); return len(a) == 1 })
	time.Sleep(300 * time.Millisecond)
	applied, noAnswers := app.snapshot()
	if applied[0] != "1" || len(noAnswers) != 0 {
		t.Fatalf("aplicado=%v no-contestada=%v", applied, noAnswers)
	}
}

// Sin tecla tardía, el cierre llega tras la gracia.
func TestConversation_HangupWithoutKeyCompletesAfterGrace(t *testing.T) {
	_, app, e, id := answeredCall(t, Config{CompletedGrace: 50 * time.Millisecond})
	e.HandleEvent(ev("call.hangup", id))
	waitFor(t, "cierre", func() bool { _, n := app.snapshot(); return len(n) == 1 })
}

// Un primer 2 tardío tras colgar NO cancela (faltó el segundo 2); el segundo 2 tardío sí.
func TestConversation_LateTwoAfterHangup(t *testing.T) {
	_, app, e, id := answeredCall(t, Config{CompletedGrace: 100 * time.Millisecond})
	e.HandleEvent(ev("call.hangup", id))
	time.Sleep(20 * time.Millisecond)
	e.HandleEvent(ev("call.gather.ended", id, digits("2")))
	waitFor(t, "cierre normal", func() bool { _, n := app.snapshot(); return len(n) == 1 })
	if a, _ := app.snapshot(); len(a) != 0 {
		t.Fatalf("un solo 2 no cancela: %v", a)
	}

	api2, app2, e2, id2 := answeredCall(t, Config{CompletedGrace: 200 * time.Millisecond})
	e2.HandleEvent(ev("call.gather.ended", id2, digits("2")))
	waitFor(t, "pregunta", func() bool { g, _ := api2.last("gather"); return g.payload == ConfirmCancelText })
	e2.HandleEvent(ev("call.hangup", id2))
	time.Sleep(20 * time.Millisecond)
	e2.HandleEvent(ev("call.gather.ended", id2, digits("2")))
	waitFor(t, "cancelada", func() bool { a, _ := app2.snapshot(); return len(a) == 1 && a[0] == "2" })
}

// Revisión final I2: una llamada adoptada (reinicio) no toma cupo; al colgar no se bloquea.
func TestConversation_AdoptedCallHangupDoesNotBlock(t *testing.T) {
	api, app := &fakeAPI{}, &fakeApplier{}
	e := newTestEngine(t, api, app, Config{CompletedGrace: 10 * time.Millisecond})
	e.HandleEvent(ev("call.gather.ended", "v3:huerfana", digits("1")))
	waitFor(t, "aplicada", func() bool { return len(app.keys()) == 1 })
	e.HandleEvent(ev("call.hangup", "v3:huerfana"))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := e.Shutdown(ctx); err != nil {
		t.Fatalf("el colgado de una llamada adoptada no debe bloquear: %v", err)
	}
}

// Revisión final M4: la llamada de prueba oye el texto de lo que marcó, no el de error.
func TestConversation_TestCallHearsKeyText(t *testing.T) {
	api, app := &fakeAPI{}, &fakeApplier{outcome: notifications.VoiceTestCall}
	e := newTestEngine(t, api, app, Config{})
	id := place(t, e)
	e.HandleEvent(ev("call.answered", id))
	waitFor(t, "gather", func() bool { return api.count("gather") == 1 })
	e.HandleEvent(ev("call.gather.ended", id, digits("1")))
	waitFor(t, "texto", func() bool { s, ok := api.last("speak"); return ok && s.payload == ConfirmedText })
}

// Telnyx (2026-12-20): con 36 s, 5 llamadas del 17 y 18-dic llegaron al corte de 57 s y se cortó la
// despedida a media frase (las demás sin tecla acabaron en 53-56 s). Repetir y esperar la tecla, más la
// despedida, cuesta unos 25 s: el tope por defecto deja 26 s.
func TestRepeatCutoffLeavesRoomForTheClosing(t *testing.T) {
	e := NewEngine(&fakeAPI{}, fakeGuard{}, Config{})
	if got := e.cfg.RepeatCutoff; got != 31*time.Second {
		t.Fatalf("RepeatCutoff por defecto = %v, quiero 31s", got)
	}
	if limit := time.Duration(dialTimeLimitSecs) * time.Second; limit-e.cfg.RepeatCutoff < 26*time.Second {
		t.Fatalf("quedan %v tras el tope, quiero ≥26s", limit-e.cfg.RepeatCutoff)
	}
}
