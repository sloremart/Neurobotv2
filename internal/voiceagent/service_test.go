package voiceagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/repository/local"
)

var (
	_ Agent = (*Service)(nil)
	_ Store = (*local.VoiceAgentRepo)(nil)
)

const (
	testCall   = "llamada-1"
	testPhone  = "+573000000000"
	testPhrase = "Sigo en eso, dame un momento."
)

type loggedAction struct{ callID, name, status string }

// fakeStore es voice_agent_calls en memoria: la clave repetida falla, como la PK.
type fakeStore struct {
	mu        sync.Mutex
	calls     map[string]local.VoiceCall
	actions   []loggedAction
	createErr error
	saveErr   error
	creating  chan struct{} // si no es nil, Create avisa aquí…
	proceed   chan struct{} // …y espera aquí
}

func newFakeStore() *fakeStore { return &fakeStore{calls: map[string]local.VoiceCall{}} }

func (f *fakeStore) Create(_ context.Context, c local.VoiceCall) error {
	if f.creating != nil {
		f.creating <- struct{}{}
		<-f.proceed
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return f.createErr
	}
	if _, dup := f.calls[c.CallID]; dup {
		return errors.New("duplicate entry")
	}
	f.calls[c.CallID] = c
	return nil
}

func (f *fakeStore) Save(ctx context.Context, c local.VoiceCall) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return f.saveErr
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	f.calls[c.CallID] = c
	return nil
}

func (f *fakeStore) Get(_ context.Context, id string) (*local.VoiceCall, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.calls[id]
	if !ok {
		return nil, nil
	}
	return &c, nil
}

func (f *fakeStore) LogAction(_ context.Context, callID, name, status string, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return f.saveErr
	}
	f.actions = append(f.actions, loggedAction{callID, name, status})
	return nil
}

func (f *fakeStore) call(t *testing.T, id string) local.VoiceCall {
	t.Helper()
	c, _ := f.Get(context.Background(), id)
	if c == nil {
		t.Fatalf("no hay fila de la llamada %s", id)
	}
	return *c
}

func (f *fakeStore) logged() []loggedAction {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.actions)
}

// fixture es un servicio con las dos etapas, abierto, y la llamada testCall iniciada. waits entrega el
// cancel del plazo de cada Do, en orden de entrada: así se vence sin dormir 18 s.
type fixture struct {
	*Service
	store *fakeStore
	open  atomic.Bool
	waits chan context.CancelFunc
	brief Briefing
}

func newFixture(t *testing.T, mutate ...func(*Options)) *fixture {
	t.Helper()
	f := &fixture{store: newFakeStore(), waits: make(chan context.CancelFunc, 100)}
	f.open.Store(true)
	o := Options{
		Booking: true, Open: f.open.Load, HoursText: func() string { return "Lunes a Viernes de 7:00 a.m. a 6:00 p.m." },
		MaxDuration: 10 * time.Minute, FallbackPhone: "600 000 0000", WhatsAppNumber: "300 000 0000",
		Forwarded: []string{"6010000000"},
	}
	for _, m := range mutate {
		m(&o)
	}
	f.Service = NewService(f.store, o)
	f.newWait = func(ctx context.Context) (context.Context, context.CancelFunc) {
		wait, cancel := context.WithCancel(ctx)
		f.waits <- cancel
		return wait, cancel
	}
	f.brief = f.start(t, testCall)
	return f
}

func (f *fixture) start(t *testing.T, id string) Briefing {
	t.Helper()
	b, err := f.Start(context.Background(), CallStart{Provider: "prueba", CallID: id, CallerPhone: testPhone, StartedAt: time.Now()})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	return b
}

func (f *fixture) do(t *testing.T, name, args string) Reply {
	t.Helper()
	r, err := f.Do(context.Background(), testCall, Action{Name: name, Args: json.RawMessage(args)})
	if err != nil {
		t.Fatalf("Do(%s): %v", name, err)
	}
	return r
}

// goDo lanza Do en otra goroutine y devuelve su respuesta y el cancel de su plazo.
func (f *fixture) goDo(t *testing.T, name, args string) (reply <-chan Reply, expire context.CancelFunc) {
	t.Helper()
	for len(f.waits) > 0 { // los de los Do anteriores
		<-f.waits
	}
	out := make(chan Reply, 1)
	go func() {
		r, _ := f.Do(context.Background(), testCall, Action{Name: name, Args: json.RawMessage(args)})
		out <- r
	}()
	return out, <-f.waits
}

func (f *fixture) drain(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := f.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

func answer(step, option string) string {
	b, _ := json.Marshal(map[string]string{"paso": step, "opcion": option})
	return string(b)
}

func sameReply(a, b Reply) bool {
	return a.Status == b.Status && a.Say == b.Say && a.StepID == b.StepID && slices.Equal(a.Options, b.Options)
}

// counting es un manejador que cuenta sus ejecuciones y responde siempre lo mismo.
func counting(n *atomic.Int32, r Reply) HandlerFunc {
	return func(context.Context, *Call, json.RawMessage) (Reply, error) {
		n.Add(1)
		return r, nil
	}
}

// blocking es un manejador que avisa al entrar y espera a release.
type blocking struct {
	entered, release chan struct{}
	runs             atomic.Int32
}

func newBlocking() *blocking {
	return &blocking{entered: make(chan struct{}, 10), release: make(chan struct{})}
}

func (b *blocking) handler(r Reply) HandlerFunc {
	return func(ctx context.Context, _ *Call, _ json.RawMessage) (Reply, error) {
		b.runs.Add(1)
		b.entered <- struct{}{}
		<-b.release
		return r, ctx.Err()
	}
}

var yesNo = []Option{{ID: "si", Label: "Sí"}, {ID: "no", Label: "No"}}

// ── Inicio y fin ────────────────────────────────────────────────────────────────────────────

func TestStart_BriefingTokenAndRow(t *testing.T) {
	f := newFixture(t)
	other := f.start(t, "llamada-2")
	hex64 := regexp.MustCompile(`^[0-9a-f]{64}$`)
	if !hex64.MatchString(f.brief.Token) || !hex64.MatchString(other.Token) || f.brief.Token == other.Token {
		t.Errorf("tokens inválidos o repetidos: %d y %d caracteres", len(f.brief.Token), len(other.Token))
	}
	if f.brief.Greeting != Greeting || f.brief.MaxDuration != 10*time.Minute || len(f.brief.Actions) != 6 {
		t.Errorf("briefing incompleto: %q, %s, %d acciones", f.brief.Greeting, f.brief.MaxDuration, len(f.brief.Actions))
	}
	if id, ok := f.CallIDByToken(f.brief.Token); !ok || id != testCall {
		t.Errorf("CallIDByToken = %q, %v", id, ok)
	}
	if _, ok := f.CallIDByToken(""); ok {
		t.Error("el token vacío no es de nadie")
	}
	row := f.store.call(t, testCall)
	if row.Provider != "prueba" || row.Phone != testPhone || row.StartedAt.IsZero() || row.EndedAt != nil {
		t.Errorf("fila inicial = %+v", row)
	}
	if !regexp.MustCompile(`^voz-[0-9a-f]{32}$`).MatchString(row.SessionID) {
		t.Errorf("SessionID = %q", row.SessionID)
	}
}

func TestStart_RepeatedCallIDKeepsTheSameCall(t *testing.T) {
	f := newFixture(t)
	if again := f.start(t, testCall); again.Token != f.brief.Token {
		t.Error("el segundo Start de la misma llamada dio otro token")
	}
}

func TestStart_SimultaneousSameCallCreatesOnce(t *testing.T) {
	f := newFixture(t)
	f.store.creating, f.store.proceed = make(chan struct{}, 2), make(chan struct{})
	out := make(chan Briefing, 2)
	for range 2 {
		go func() {
			b, _ := f.Start(context.Background(), CallStart{CallID: "doble"})
			out <- b
		}()
	}
	<-f.store.creating
	close(f.store.proceed)
	if a, b := <-out, <-out; a.Token == "" || a.Token != b.Token {
		t.Error("dos Start simultáneos de la misma llamada dieron llamadas distintas")
	}
	if len(f.store.creating) != 0 {
		t.Error("la fila se creó dos veces")
	}
}

func TestStart_StoreFailureReturnsTheErrorAndFreesTheID(t *testing.T) {
	f := newFixture(t)
	down := errors.New("bd caída")
	f.store.createErr = down
	if _, err := f.Start(context.Background(), CallStart{CallID: "x"}); !errors.Is(err, down) {
		t.Fatalf("err = %v", err)
	}
	f.store.createErr = nil
	if f.start(t, "x").Token == "" {
		t.Error("tras el fallo, la llamada debía poder iniciarse")
	}
}

func TestStart_CallerPhone(t *testing.T) {
	cases := map[string]string{
		testPhone: testPhone, "": "",
		"+576010000000": "", "6010000000": "", "+57 601 000 0000": "", // el número desviado, en otros formatos
		"+576011234567": "", "anonymous": "", "300 000 0000": testPhone, // fijo, oculto y celular sin prefijo
	}
	for raw, want := range cases {
		f := newFixture(t)
		var seen string
		f.Handle(ActionAppointments, func(_ context.Context, c *Call, _ json.RawMessage) (Reply, error) {
			seen = c.Start.CallerPhone + "|" + c.Session.PhoneNumber + "|" + c.Record.Phone
			return Reply{Status: StatusOK}, nil
		})
		brief, err := f.Start(context.Background(), CallStart{CallID: "c", CallerPhone: raw})
		if err != nil {
			t.Fatal(err)
		}
		if told := strings.Contains(brief.Instructions, "termina en 00 00"); told != (want != "") {
			t.Errorf("CallerPhone %q: instrucciones con el final del celular = %v", raw, told)
		}
		if _, err := f.Do(context.Background(), "c", Action{Name: ActionAppointments}); err != nil {
			t.Fatal(err)
		}
		if seen != want+"|"+want+"|"+want {
			t.Errorf("CallerPhone %q: quedó %q, esperaba %q", raw, seen, want)
		}
	}
}

func TestEnd_KillsTokenKeepsOutcomeAndIsIdempotent(t *testing.T) {
	f := newFixture(t)
	var runs atomic.Int32
	f.Handle(ActionAppointments, func(_ context.Context, c *Call, _ json.RawMessage) (Reply, error) {
		runs.Add(1)
		c.Record.Outcome, c.Record.Reason = "citas_leidas", "consulta"
		return Reply{Status: StatusOK}, nil
	})
	f.do(t, ActionAppointments, `{}`)
	first := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	for i := range 2 {
		end := CallEnd{EndedAt: first.Add(time.Duration(i) * time.Minute), Cause: "colgó"}
		if err := f.End(context.Background(), testCall, end); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := f.CallIDByToken(f.brief.Token); ok {
		t.Error("el token sigue vivo tras End")
	}
	row := f.store.call(t, testCall)
	if row.EndedAt == nil || !row.EndedAt.Equal(first) || row.Outcome != "citas_leidas" || row.Reason != "consulta" {
		t.Errorf("fila final: fin=%v desenlace=%q motivo=%q", row.EndedAt, row.Outcome, row.Reason)
	}
	if r := f.do(t, ActionAppointments, `{}`); r.Status != StatusError || runs.Load() != 1 {
		t.Errorf("acción tras colgar: %q, %d ejecuciones", r.Status, runs.Load())
	}
	if err := f.End(context.Background(), "desconocida", CallEnd{}); err != nil {
		t.Errorf("End de una llamada desconocida: %v", err)
	}
}

func TestEnd_CauseIsTheReasonWhenNobodySetOne(t *testing.T) {
	f := newFixture(t)
	if err := f.End(context.Background(), testCall, CallEnd{Cause: strings.Repeat("ñ", 150)}); err != nil {
		t.Fatal(err)
	}
	row := f.store.call(t, testCall)
	if row.Reason != strings.Repeat("ñ", 100) { // ancho de voice_agent_calls.reason
		t.Errorf("motivo de %d runas", len([]rune(row.Reason)))
	}
	if row.EndedAt == nil || row.EndedAt.IsZero() {
		t.Error("sin hora de fin del proveedor vale la actual")
	}
}

func TestEnd_WithActionInFlightPersistsItsResult(t *testing.T) {
	f := newFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	f.Handle(ActionAppointments, func(ctx context.Context, c *Call, _ json.RawMessage) (Reply, error) {
		close(entered)
		<-release
		c.Record.Created = append(c.Record.Created, "cita-1")
		c.Record.Outcome = "agendada"
		return Reply{Status: StatusFinished}, ctx.Err()
	})
	out, _ := f.goDo(t, ActionAppointments, `{}`)
	<-entered
	if err := f.End(context.Background(), testCall, CallEnd{Cause: "colgó"}); err != nil {
		t.Fatal(err)
	}
	if row := f.store.call(t, testCall); row.EndedAt == nil {
		t.Error("el fin debe quedar guardado sin esperar la acción")
	}
	if _, ok := f.CallIDByToken(f.brief.Token); ok {
		t.Error("el token debe morir de inmediato")
	}
	close(release)
	if r := <-out; r.Status != StatusFinished {
		t.Errorf("respuesta = %q", r.Status)
	}
	f.drain(t)
	row := f.store.call(t, testCall)
	if row.EndedAt == nil || row.Outcome != "agendada" || row.Reason != "colgó" || !slices.Equal(row.Created, []string{"cita-1"}) {
		t.Errorf("fila final = fin %v, %q, %q, %v", row.EndedAt, row.Outcome, row.Reason, row.Created)
	}
	if got := f.store.logged(); !slices.Equal(got, []loggedAction{{testCall, ActionAppointments, StatusFinished}}) {
		t.Errorf("auditoría = %v", got)
	}
}

// ── Conversación del proveedor ──────────────────────────────────────────────────────────────

func (f *fixture) link(t *testing.T, conversationID string) {
	t.Helper()
	if err := f.LinkConversation(context.Background(), testCall, conversationID); err != nil {
		t.Fatalf("LinkConversation: %v", err)
	}
}

func (f *fixture) wantConversation(t *testing.T, when, want string) {
	t.Helper()
	if got := f.store.call(t, testCall).ConversationID; got != want {
		t.Errorf("%s: conversation_id = %q, quería %q", when, got, want)
	}
}

func TestLinkConversation_SurvivesActionsRepetitionAndEnd(t *testing.T) {
	f := newFixture(t)
	f.Handle(ActionAppointments, func(context.Context, *Call, json.RawMessage) (Reply, error) {
		return Reply{Status: StatusOK}, nil
	})
	f.link(t, "conv-1")
	f.wantConversation(t, "al vincular", "conv-1")
	f.link(t, "conv-1")
	f.do(t, ActionAppointments, `{}`)
	f.wantConversation(t, "tras una acción", "conv-1")
	if err := f.End(context.Background(), testCall, CallEnd{Cause: "colgó"}); err != nil {
		t.Fatal(err)
	}
	f.wantConversation(t, "tras el fin", "conv-1")
}

// Con una acción lenta en vuelo se guarda de inmediato, y el guardado de la acción no lo borra.
func TestLinkConversation_DoesNotWaitForTheActionInFlight(t *testing.T) {
	f := newFixture(t)
	b := newBlocking()
	f.Handle(ActionAppointments, b.handler(Reply{Status: StatusOK}))
	out, _ := f.goDo(t, ActionAppointments, `{}`)
	<-b.entered
	f.link(t, "conv-1")
	f.wantConversation(t, "con la acción en vuelo", "conv-1")
	close(b.release)
	<-out
	f.wantConversation(t, "al terminar la acción", "conv-1")
}

// La llamada colgó antes de saberse el id, con una acción todavía en vuelo: no se pierde.
func TestLinkConversation_JustEndedCall(t *testing.T) {
	f := newFixture(t)
	b := newBlocking()
	f.Handle(ActionAppointments, b.handler(Reply{Status: StatusOK}))
	out, _ := f.goDo(t, ActionAppointments, `{}`)
	<-b.entered
	if err := f.End(context.Background(), testCall, CallEnd{Cause: "colgó"}); err != nil {
		t.Fatal(err)
	}
	f.link(t, "conv-1")
	close(b.release)
	<-out
	f.drain(t)
	f.wantConversation(t, "tras el fin", "conv-1")
	if row := f.store.call(t, testCall); row.EndedAt == nil || row.Reason != "colgó" {
		t.Errorf("el fin se perdió: %+v", row)
	}
}

func TestLinkConversation_SimultaneousWithEndAndAction(t *testing.T) {
	for range 50 {
		f := newFixture(t)
		var runs atomic.Int32
		f.Handle(ActionAppointments, counting(&runs, Reply{Status: StatusOK}))
		var wg sync.WaitGroup
		for _, work := range []func() error{
			func() error { return f.LinkConversation(context.Background(), testCall, "conv-1") },
			func() error { return f.End(context.Background(), testCall, CallEnd{}) },
			func() error {
				_, err := f.Do(context.Background(), testCall, Action{Name: ActionAppointments})
				return err
			},
		} {
			wg.Go(func() {
				if err := work(); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		f.drain(t)
		f.wantConversation(t, "a la vez que el fin", "conv-1")
		if f.store.call(t, testCall).EndedAt == nil {
			t.Error("el fin se perdió")
		}
	}
}

func TestLinkConversation_Rejected(t *testing.T) {
	f := newFixture(t)
	f.link(t, "conv-1")
	for name, args := range map[string][2]string{
		"llamada desconocida": {"otra", "conv-2"},
		"id vacío":            {testCall, ""},
		"id que no cabe":      {testCall, strings.Repeat("x", 101)},
	} {
		if err := f.LinkConversation(context.Background(), args[0], args[1]); err == nil {
			t.Errorf("%s: debía fallar", name)
		}
	}
	f.wantConversation(t, "tras los rechazos", "conv-1")

	// Un guardado fallido se devuelve y la repetición lo completa.
	f.store.saveErr = errors.New("bd caída")
	if err := f.LinkConversation(context.Background(), testCall, "conv-3"); !errors.Is(err, f.store.saveErr) {
		t.Errorf("err = %v", err)
	}
	f.store.saveErr = nil
	f.link(t, "conv-3")
	f.wantConversation(t, "tras repetir", "conv-3")
}

// Pasado endedGrace la llamada terminada se suelta: ya no es conocida.
func TestLinkConversation_EndedCallIsReleased(t *testing.T) {
	f := newFixture(t)
	f.endedGrace = time.Millisecond
	if err := f.End(context.Background(), testCall, CallEnd{}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if f.LinkConversation(context.Background(), testCall, "conv-1") != nil {
			return
		}
	}
	t.Error("la llamada terminada sigue en memoria")
}

// Un proceso nuevo no conoce la llamada que dejó viva el anterior: rechaza y no ejecuta nada.
func TestDo_UnknownCallAfterRestart(t *testing.T) {
	f := newFixture(t)
	var runs atomic.Int32
	restarted := NewService(f.store, f.o)
	restarted.Handle(ActionAppointments, counting(&runs, Reply{Status: StatusOK}))
	r, err := restarted.Do(context.Background(), testCall, Action{Name: ActionAppointments})
	if err != nil || r.Status != StatusError || r.Say == "" || runs.Load() != 0 {
		t.Errorf("respuesta = %+v, err = %v, %d ejecuciones", r, err, runs.Load())
	}
	if _, err := restarted.Start(context.Background(), CallStart{CallID: testCall}); err == nil {
		t.Error("una llamada de antes del reinicio no se retoma")
	}
}

// ── Catálogo vigente ────────────────────────────────────────────────────────────────────────

func TestDo_ActionOutsideTheCatalogDoesNotRun(t *testing.T) {
	var runs atomic.Int32
	f := newFixture(t, func(o *Options) { o.Booking = false })
	for _, name := range append(slices.Clone(allActions), "inventada") {
		f.Handle(name, counting(&runs, Reply{Status: StatusOK}))
	}
	for _, name := range []string{ActionIdentify, ActionStartBooking, ActionOrder, ActionAppointments, ActionAnswer, "inventada"} {
		if r := f.do(t, name, `{}`); r.Status != StatusError || r.Say == "" {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if runs.Load() != 0 {
		t.Errorf("%d ejecuciones fuera del catálogo", runs.Load())
	}
}

func TestDo_ClosingMidCall(t *testing.T) {
	var runs atomic.Int32
	f := newFixture(t)
	for _, name := range allActions {
		f.Handle(name, counting(&runs, Reply{Status: StatusOK}))
	}
	f.open.Store(false)
	r := f.do(t, ActionHandoff, `{"telefono":"","motivo":"agendar"}`)
	if r.Status != StatusOK || !strings.Contains(r.Say, "Lunes a Viernes de 7:00 a.m. a 6:00 p.m.") || !strings.Contains(r.Say, "600 000 0000") {
		t.Errorf("paso a WhatsApp con el horario cerrado = %+v", r)
	}
	for _, name := range []string{ActionStartBooking, ActionOrder} {
		if r := f.do(t, name, `{}`); r.Status != StatusError || !strings.Contains(r.Say, "Lunes a Viernes") {
			t.Errorf("%s con el horario cerrado = %+v", name, r)
		}
	}
	if runs.Load() != 0 {
		t.Errorf("%d ejecuciones fuera de horario", runs.Load())
	}
	if r := f.do(t, ActionAppointments, `{}`); r.Status != StatusOK || runs.Load() != 1 {
		t.Errorf("ver citas vale a cualquier hora: %+v", r)
	}
}

// Lo que empezó antes del cierre entrega su resultado aunque el horario ya haya cerrado.
func TestDo_ResultSurvivesClosingTime(t *testing.T) {
	var runs atomic.Int32
	f := newFixture(t)
	f.Handle(ActionHandoff, counting(&runs, Reply{Status: StatusGoWhatsApp, Say: "Ya te escribí."}))
	first := f.do(t, ActionHandoff, `{"motivo":"otro"}`)
	f.open.Store(false)
	if again := f.do(t, ActionHandoff, `{"motivo":"otro"}`); !sameReply(first, again) || runs.Load() != 1 {
		t.Errorf("repetición tras el cierre = %+v", again)
	}
}

// Igual si cierra mientras corre: la repetición espera la misma ejecución, no recibe el rechazo por horario.
func TestDo_ClosingWhileInFlight(t *testing.T) {
	f := newFixture(t)
	b := newBlocking()
	f.Handle(ActionHandoff, b.handler(Reply{Status: StatusGoWhatsApp, Say: "Ya te escribí."}))
	first, expire := f.goDo(t, ActionHandoff, `{"motivo":"otro"}`)
	<-b.entered
	expire()
	<-first
	f.open.Store(false)
	again, expire := f.goDo(t, ActionHandoff, `{"motivo":"otro"}`)
	expire() // aún corre: si la respuesta fuera por horario, no sería StatusRetry
	if r := <-again; r.Status != StatusRetry {
		t.Errorf("repetición en vuelo tras el cierre = %+v", r)
	}
	close(b.release)
	if r := f.do(t, ActionHandoff, `{"motivo":"otro"}`); r.Say != "Ya te escribí." || b.runs.Load() != 1 {
		t.Errorf("resultado = %+v, %d ejecuciones", r, b.runs.Load())
	}
}

func TestDo_ActionWithoutHandler(t *testing.T) {
	f := newFixture(t)
	if r := f.do(t, ActionAppointments, `{}`); r.Status != StatusError || r.Say == "" {
		t.Errorf("sin manejador = %+v", r)
	}
}

func TestDo_MalformedArgsDoNotReachTheHandler(t *testing.T) {
	var runs atomic.Int32
	f := newFixture(t)
	f.Handle(ActionAppointments, counting(&runs, Reply{Status: StatusOK}))
	for _, args := range []string{`{`, `[]`, `"x"`, `{} {}`} {
		if r := f.do(t, ActionAppointments, args); r.Status != StatusError {
			t.Errorf("args %s: %+v", args, r)
		}
	}
	if runs.Load() != 0 {
		t.Errorf("%d ejecuciones con argumentos ilegibles", runs.Load())
	}
	f.do(t, ActionAppointments, `{}`)
	if r := f.do(t, ActionAppointments, `{`); r.Status != StatusError {
		t.Errorf("unos argumentos ilegibles no son la repetición de {}: %+v", r)
	}
}

// ── Repetición, candado y plazo ─────────────────────────────────────────────────────────────

func TestDo_RepeatedActionRunsOnce(t *testing.T) {
	var lists, ids atomic.Int32
	f := newFixture(t)
	f.Handle(ActionAppointments, counting(&lists, Reply{Status: StatusOK, Say: "Tienes una cita."}))
	f.Handle(ActionIdentify, counting(&ids, Reply{Status: StatusRetry, Say: "Los datos no coinciden."}))

	a := f.do(t, ActionIdentify, `{"tipo":"CC","numero":"1000000001"}`)
	b := f.do(t, ActionIdentify, ` { "numero" : "1000000001", "tipo":"CC" } `) // los mismos argumentos en otro orden
	if ids.Load() != 1 || !sameReply(a, b) {
		t.Errorf("iguales: %d ejecuciones, %+v y %+v", ids.Load(), a, b)
	}
	f.do(t, ActionIdentify, `{"tipo":"CC","numero":"1000000002"}`)
	if ids.Load() != 2 {
		t.Errorf("otros argumentos son otra acción: %d ejecuciones", ids.Load())
	}
	f.do(t, ActionAppointments, ``)
	f.do(t, ActionAppointments, `{}`)
	f.do(t, ActionAppointments, `null`)
	if lists.Load() != 1 {
		t.Errorf("sin argumentos: %d ejecuciones", lists.Load())
	}
	f.do(t, ActionIdentify, `{"tipo":"CC","numero":"1000000002"}`) // con otra de por medio se repite
	if ids.Load() != 3 {
		t.Errorf("tras otra acción: %d ejecuciones", ids.Load())
	}
}

// Un documento enviado como número no pierde cifras al compararse.
func TestDo_LargeNumbersAreDifferentArguments(t *testing.T) {
	var runs atomic.Int32
	f := newFixture(t)
	f.Handle(ActionIdentify, counting(&runs, Reply{Status: StatusOK}))
	f.do(t, ActionIdentify, `{"numero":9007199254740992}`)
	f.do(t, ActionIdentify, `{"numero":9007199254740993}`)
	if runs.Load() != 2 {
		t.Errorf("%d ejecuciones, esperaba 2", runs.Load())
	}
}

func TestDo_SimultaneousEqualActionsRunOnce(t *testing.T) {
	f := newFixture(t)
	b := newBlocking()
	f.Handle(ActionAppointments, b.handler(Reply{Status: StatusOK, Say: "Tienes una cita."}))
	var outs []<-chan Reply
	for range 5 {
		out, _ := f.goDo(t, ActionAppointments, `{}`)
		outs = append(outs, out)
	}
	<-b.entered
	close(b.release)
	for _, out := range outs {
		if r := <-out; r.Say != "Tienes una cita." {
			t.Errorf("respuesta = %+v", r)
		}
	}
	if b.runs.Load() != 1 {
		t.Errorf("%d ejecuciones", b.runs.Load())
	}
}

func TestDo_ActionsOfACallAreSerialized(t *testing.T) {
	f := newFixture(t)
	var running, overlaps atomic.Int32
	h := func(_ context.Context, c *Call, _ json.RawMessage) (Reply, error) {
		if running.Add(1) > 1 {
			overlaps.Add(1)
		}
		c.Session.SetContext("k", "v") // el detector de carreras lo vería
		running.Add(-1)
		return Reply{Status: StatusOK}, nil
	}
	f.Handle(ActionAppointments, h)
	f.Handle(ActionIdentify, h)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			name := []string{ActionAppointments, ActionIdentify}[i%2]
			_, _ = f.Do(context.Background(), testCall, Action{Name: name})
		})
	}
	wg.Wait()
	if overlaps.Load() != 0 {
		t.Errorf("%d manejadores corrieron a la vez que otro", overlaps.Load())
	}
}

func TestDo_SlowHandlerAnswersRetryThenTheRealResult(t *testing.T) {
	f := newFixture(t)
	b := newBlocking()
	f.Handle(ActionAppointments, b.handler(Reply{Status: StatusOK, Say: "Tienes una cita."}))
	out, expire := f.goDo(t, ActionAppointments, `{}`)
	<-b.entered
	expire()
	if r := <-out; r.Status != StatusRetry || r.Say != testPhrase {
		t.Fatalf("plazo vencido = %+v", r)
	}
	again, _ := f.goDo(t, ActionAppointments, `{}`) // sigue en vuelo: espera la misma ejecución
	close(b.release)
	if r := <-again; r.Status != StatusOK || r.Say != "Tienes una cita." {
		t.Errorf("repetición = %+v", r)
	}
	if b.runs.Load() != 1 {
		t.Errorf("%d ejecuciones", b.runs.Load())
	}
}

// Con el candado ocupado hasta el plazo, la acción no se ejecuta: ni entonces ni después.
func TestDo_LockNotObtainedNeverRuns(t *testing.T) {
	f := newFixture(t)
	b := newBlocking()
	var identified atomic.Int32
	f.Handle(ActionAppointments, b.handler(Reply{Status: StatusOK}))
	f.Handle(ActionIdentify, counting(&identified, Reply{Status: StatusOK}))
	first, _ := f.goDo(t, ActionAppointments, `{}`)
	<-b.entered
	second, expire := f.goDo(t, ActionIdentify, `{}`)
	expire()
	if r := <-second; r.Status != StatusRetry || r.Say != testPhrase {
		t.Errorf("sin candado = %+v", r)
	}
	close(b.release)
	<-first
	f.drain(t)
	if identified.Load() != 0 {
		t.Error("la acción que no logró el candado se ejecutó después")
	}
}

// La acción en cola cuando la llamada termina tampoco se ejecuta.
func TestDo_QueuedActionDiesWithTheCall(t *testing.T) {
	f := newFixture(t)
	b := newBlocking()
	var identified atomic.Int32
	f.Handle(ActionAppointments, b.handler(Reply{Status: StatusOK}))
	f.Handle(ActionIdentify, counting(&identified, Reply{Status: StatusOK}))
	f.goDo(t, ActionAppointments, `{}`)
	<-b.entered
	queued, _ := f.goDo(t, ActionIdentify, `{}`)
	if err := f.End(context.Background(), testCall, CallEnd{}); err != nil {
		t.Fatal(err)
	}
	close(b.release)
	if r := <-queued; r.Status != StatusError || identified.Load() != 0 {
		t.Errorf("en cola al colgar = %+v, %d ejecuciones", r, identified.Load())
	}
}

func TestDo_DefaultDeadlines(t *testing.T) {
	s := NewService(newFakeStore(), Options{})
	before := time.Now()
	ctx, cancel := s.newWait(context.Background())
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok || deadline.Before(before.Add(18*time.Second)) || deadline.After(time.Now().Add(18*time.Second)) {
		t.Errorf("Do espera hasta %v, esperaba 18 s", deadline)
	}
	if s.workLimit != 60*time.Second {
		t.Errorf("tope del trabajo = %s", s.workLimit)
	}
}

func TestDo_CallerCancelDoesNotCancelTheWork(t *testing.T) {
	f := newFixture(t)
	b := newBlocking()
	f.Handle(ActionAppointments, b.handler(Reply{Status: StatusOK, Say: "listo"})) // devuelve ctx.Err()
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan Reply, 1)
	go func() {
		r, _ := f.Do(ctx, testCall, Action{Name: ActionAppointments})
		out <- r
	}()
	<-b.entered
	cancel()
	if r := <-out; r.Status != StatusRetry {
		t.Errorf("petición cortada = %+v", r)
	}
	close(b.release)
	if r := f.do(t, ActionAppointments, `{}`); r.Say != "listo" || b.runs.Load() != 1 {
		t.Errorf("repetición = %+v, %d ejecuciones", r, b.runs.Load())
	}
}

func TestDo_CancelledBeforeStartingDoesNotRun(t *testing.T) {
	var runs atomic.Int32
	f := newFixture(t)
	f.Handle(ActionAppointments, counting(&runs, Reply{Status: StatusOK}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r, _ := f.Do(ctx, testCall, Action{Name: ActionAppointments})
	f.drain(t)
	if r.Status != StatusRetry || runs.Load() != 0 {
		t.Errorf("respuesta = %+v, %d ejecuciones", r, runs.Load())
	}
}

func TestDo_WorkHasAHardLimit(t *testing.T) {
	f := newFixture(t)
	f.workLimit = time.Millisecond
	f.Handle(ActionAppointments, func(ctx context.Context, _ *Call, _ json.RawMessage) (Reply, error) {
		<-ctx.Done()
		return Reply{}, ctx.Err()
	})
	if r := f.do(t, ActionAppointments, `{}`); r.Status != StatusError {
		t.Errorf("pasado el tope = %+v", r)
	}
}

// ── Errores y pánicos ───────────────────────────────────────────────────────────────────────

func TestDo_ErrorsAreNotRemembered(t *testing.T) {
	var runs atomic.Int32
	f := newFixture(t)
	f.Handle(ActionAppointments, func(context.Context, *Call, json.RawMessage) (Reply, error) {
		switch runs.Add(1) {
		case 1:
			return Reply{}, errors.New("siesa caída")
		case 2:
			return Reply{Status: StatusError, Say: "Aún no."}, nil
		case 3:
			panic("inesperado")
		}
		return Reply{Status: StatusOK, Say: "Ahora sí."}, nil
	})
	for i, want := range []string{StatusError, StatusError, StatusError, StatusOK} {
		r := f.do(t, ActionAppointments, `{}`)
		if r.Status != want || r.Say == "" {
			t.Errorf("intento %d = %+v, esperaba %s", i+1, r, want)
		}
	}
}

func TestDo_LogsCarryNoPatientData(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	f := newFixture(t)
	f.Handle(ActionIdentify, func(_ context.Context, _ *Call, args json.RawMessage) (Reply, error) {
		return Reply{}, errors.New("no existe " + string(args))
	})
	f.Handle(ActionOrder, func(_ context.Context, _ *Call, args json.RawMessage) (Reply, error) { panic(string(args)) })
	f.store.saveErr = errors.New("bd caída")
	f.do(t, ActionIdentify, `{"numero":"1000000001"}`)
	f.do(t, ActionOrder, `{"nombre":"1000000001"}`)
	f.do(t, "inventada-1000000001", `{}`)
	if logs.Len() == 0 {
		t.Fatal("los fallos deben quedar en el log")
	}
	if strings.Contains(logs.String(), "1000000001") || strings.Contains(logs.String(), f.brief.Token) {
		t.Errorf("el log lleva datos del paciente o el token:\n%s", logs.String())
	}
}

func TestDo_StoreFailureDoesNotBreakTheCall(t *testing.T) {
	var runs atomic.Int32
	f := newFixture(t)
	f.store.saveErr = errors.New("bd caída")
	f.Handle(ActionAppointments, counting(&runs, Reply{Status: StatusOK, Say: "Tienes una cita."}))
	if r := f.do(t, ActionAppointments, `{}`); r.Status != StatusOK {
		t.Errorf("con la BD caída = %+v", r)
	}
}

// ── Pasos ───────────────────────────────────────────────────────────────────────────────────

// withStep registra ver_citas, que abre un paso sí/no, y responder_paso con el manejador dado.
func withStep(t *testing.T, h HandlerFunc) (f *fixture, opened Reply) {
	t.Helper()
	f = newFixture(t)
	f.Handle(ActionAppointments, func(context.Context, *Call, json.RawMessage) (Reply, error) {
		return Reply{Status: StatusOK, Say: "¿La agendo?", StepID: "del-manejador", Options: yesNo}, nil
	})
	f.Handle(ActionAnswer, h)
	opened = f.do(t, ActionAppointments, `{}`)
	if opened.StepID == "" || opened.StepID == "del-manejador" {
		t.Fatalf("el StepID lo pone el servicio: %q", opened.StepID)
	}
	return f, opened
}

func TestStep_OpenedSavedAndSpent(t *testing.T) {
	var stepInHandler *Step
	var got string
	f, opened := withStep(t, func(_ context.Context, c *Call, args json.RawMessage) (Reply, error) {
		stepInHandler, got = c.Step, string(args)
		c.Session.SetContext("respuesta", "si")
		return Reply{Status: StatusOK, Say: "¿Algo más?", Options: yesNo}, nil
	})
	var saved Step
	if err := json.Unmarshal([]byte(f.store.call(t, testCall).StepJSON), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.ID != opened.StepID || !slices.Equal(saved.Options, yesNo) {
		t.Errorf("paso guardado = %+v", saved)
	}
	next := f.do(t, ActionAnswer, answer(opened.StepID, "si"))
	if stepInHandler != nil {
		t.Error("el paso se gasta antes de correr el manejador")
	}
	if want := answer(opened.StepID, "si"); got != want {
		t.Errorf("argumentos del manejador = %s, esperaba %s", got, want)
	}
	if next.StepID == "" || next.StepID == opened.StepID {
		t.Errorf("paso nuevo = %q", next.StepID)
	}
	row := f.store.call(t, testCall)
	if !strings.Contains(row.StepJSON, next.StepID) || row.ContextJSON != `{"respuesta":"si"}` {
		t.Errorf("guardado: paso %s, contexto %s", row.StepJSON, row.ContextJSON)
	}
}

func TestStep_ClosedStepLeavesNoStepJSON(t *testing.T) {
	f, opened := withStep(t, func(context.Context, *Call, json.RawMessage) (Reply, error) {
		return Reply{Status: StatusFinished, Say: "Quedó agendada.", StepID: "x"}, nil
	})
	if r := f.do(t, ActionAnswer, answer(opened.StepID, "si")); r.StepID != "" {
		t.Errorf("respuesta sin opciones con paso %q", r.StepID)
	}
	if got := f.store.call(t, testCall).StepJSON; got != "" {
		t.Errorf("StepJSON = %s", got)
	}
}

func TestStep_WrongStepOrOptionShowsTheOpenStep(t *testing.T) {
	var runs atomic.Int32
	f, opened := withStep(t, counting(&runs, Reply{Status: StatusOK}))
	for _, args := range []string{
		answer("otro", "si"), answer(opened.StepID, "tal vez"), answer(opened.StepID, ""), `{}`, `{`, `{"paso":1}`,
	} {
		if r := f.do(t, ActionAnswer, args); !sameReply(r, opened) {
			t.Errorf("args %s: %+v, esperaba el paso vigente", args, r)
		}
	}
	if runs.Load() != 0 {
		t.Errorf("%d ejecuciones", runs.Load())
	}
}

func TestStep_NoOpenStep(t *testing.T) {
	var runs atomic.Int32
	f := newFixture(t)
	f.Handle(ActionAnswer, counting(&runs, Reply{Status: StatusOK}))
	if r := f.do(t, ActionAnswer, answer("p1", "si")); r.Status != StatusError || r.Say == "" || runs.Load() != 0 {
		t.Errorf("sin paso abierto = %+v", r)
	}
}

// Lo contestado se recuerda toda la llamada, también con otras acciones y pasos de por medio.
func TestStep_AnswerIsRememberedForTheWholeCall(t *testing.T) {
	var runs atomic.Int32
	f, opened := withStep(t, func(context.Context, *Call, json.RawMessage) (Reply, error) {
		if runs.Add(1) == 1 {
			return Reply{Status: StatusOK, Say: "Agendada. ¿Otra?", Options: yesNo}, nil
		}
		return Reply{Status: StatusFinished, Say: "Listo."}, nil
	})
	first := f.do(t, ActionAnswer, answer(opened.StepID, "si"))
	if r := f.do(t, ActionAnswer, answer(opened.StepID, "no")); !sameReply(r, first) {
		t.Errorf("otra opción en un paso usado = %+v, esperaba el paso vigente", r)
	}
	second := f.do(t, ActionAnswer, answer(first.StepID, "no"))
	reopened := f.do(t, ActionAppointments, `{}`)
	if reopened.StepID == opened.StepID || reopened.StepID == first.StepID {
		t.Error("un StepID se repitió")
	}
	if r := f.do(t, ActionAnswer, answer(opened.StepID, "si")); !sameReply(r, first) {
		t.Errorf("primer paso repetido = %+v", r)
	}
	if r := f.do(t, ActionAnswer, answer(first.StepID, "no")); !sameReply(r, second) {
		t.Errorf("segundo paso repetido = %+v", r)
	}
	if runs.Load() != 2 {
		t.Errorf("%d ejecuciones, esperaba 2", runs.Load())
	}
}

// Un fallo al contestar también se guarda: repetirlo podría escribir dos veces en SIESA.
func TestStep_FailedAnswerNeverRunsTwice(t *testing.T) {
	results := map[string]func() (Reply, error){
		"error":       func() (Reply, error) { return Reply{}, errors.New("siesa caída") },
		"StatusError": func() (Reply, error) { return Reply{Status: StatusError, Say: "No se pudo."}, nil },
		"pánico":      func() (Reply, error) { panic("inesperado") },
	}
	for name, result := range results {
		t.Run(name, func(t *testing.T) {
			var runs atomic.Int32
			f, opened := withStep(t, func(context.Context, *Call, json.RawMessage) (Reply, error) {
				runs.Add(1)
				return result()
			})
			first := f.do(t, ActionAnswer, answer(opened.StepID, "si"))
			again := f.do(t, ActionAnswer, answer(opened.StepID, "si"))
			if first.Status != StatusError || first.Say == "" || !sameReply(first, again) || runs.Load() != 1 {
				t.Errorf("%+v y %+v, %d ejecuciones", first, again, runs.Load())
			}
			if r := f.do(t, ActionAppointments, `{}`); r.StepID == "" {
				t.Errorf("la llamada debía seguir viva: %+v", r)
			}
		})
	}
}

// «sí» y «no» a la vez al mismo paso: corre una sola, y la otra recibe el paso que quedó vigente.
func TestStep_SimultaneousDifferentAnswersRunOnce(t *testing.T) {
	b := newBlocking()
	f, opened := withStep(t, b.handler(Reply{Status: StatusOK, Say: "¿Algo más?", Options: yesNo}))
	yes, _ := f.goDo(t, ActionAnswer, answer(opened.StepID, "si"))
	<-b.entered
	no, _ := f.goDo(t, ActionAnswer, answer(opened.StepID, "no"))
	close(b.release)
	ran, shown := <-yes, <-no
	if ran.StepID == "" || ran.StepID == opened.StepID || !sameReply(ran, shown) {
		t.Errorf("%+v y %+v", ran, shown)
	}
	if b.runs.Load() != 1 {
		t.Errorf("%d ejecuciones", b.runs.Load())
	}
}

// Contestar un paso cuenta como otra acción: la que lo abrió se puede repetir y abre uno nuevo.
func TestStep_AnswerLetsTheOpeningActionRunAgain(t *testing.T) {
	var runs atomic.Int32
	f, opened := withStep(t, counting(&runs, Reply{Status: StatusOK}))
	if r := f.do(t, ActionAppointments, `{}`); !sameReply(r, opened) {
		t.Errorf("sin contestar, la repetición da el mismo paso: %+v", r)
	}
	f.do(t, ActionAnswer, answer(opened.StepID, "si"))
	if r := f.do(t, ActionAppointments, `{}`); r.StepID == "" || r.StepID == opened.StepID {
		t.Errorf("tras contestar debía abrir otro paso: %+v", r)
	}
}

// ── Apagado y eventos ───────────────────────────────────────────────────────────────────────

func TestShutdown_WaitsForInFlightAndRefusesNewWork(t *testing.T) {
	f := newFixture(t)
	b := newBlocking()
	var identified atomic.Int32
	f.Handle(ActionAppointments, b.handler(Reply{Status: StatusOK}))
	f.Handle(ActionIdentify, counting(&identified, Reply{Status: StatusOK}))
	f.start(t, "llamada-2")
	out, _ := f.goDo(t, ActionAppointments, `{}`)
	<-b.entered
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.Shutdown(expired); !errors.Is(err, context.Canceled) {
		t.Errorf("con una acción en vuelo y sin plazo: %v", err)
	}
	if _, err := f.Start(context.Background(), CallStart{CallID: "tarde"}); err == nil {
		t.Error("apagando no se aceptan llamadas")
	}
	r, _ := f.Do(context.Background(), "llamada-2", Action{Name: ActionIdentify})
	if r.Status != StatusError || identified.Load() != 0 {
		t.Errorf("apagando no empieza ninguna acción: %+v", r)
	}
	close(b.release)
	f.drain(t)
	if len(f.store.logged()) != 1 {
		t.Error("Shutdown volvió antes de registrar la acción")
	}
	if r := <-out; r.Status != StatusOK {
		t.Errorf("la acción en vuelo = %+v", r)
	}
}

type eventSink struct{ events []domain.FlowEvent }

func (s *eventSink) InsertBatch(_ context.Context, events []domain.FlowEvent) error {
	s.events = append(s.events, events...)
	return nil
}

func TestEvents_StartAndEndUnderTheCallSession(t *testing.T) {
	sink := &eventSink{}
	tracer := observability.New(sink, observability.LvMilestone)
	observability.Init(tracer)
	t.Cleanup(func() { observability.Init(nil) })

	f := newFixture(t)
	f.start(t, "llamada-2")
	b := newBlocking()
	f.Handle(ActionAppointments, b.handler(Reply{Status: StatusOK}))
	f.goDo(t, ActionAppointments, `{}`)
	<-b.entered
	for range 2 {
		_ = f.End(context.Background(), testCall, CallEnd{}) // con acción en vuelo: el evento sale al terminar
		_ = f.End(context.Background(), "llamada-2", CallEnd{})
	}
	close(b.release)
	f.drain(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tracer.Start(ctx) // con ctx cancelado vacía el buffer y vuelve
	byTrace := map[string][]string{}
	for _, e := range sink.events {
		byTrace[e.TraceID] = append(byTrace[e.TraceID], e.Flow+"/"+e.Step)
	}
	for _, id := range []string{testCall, "llamada-2"} {
		steps := byTrace["sess:"+f.store.call(t, id).SessionID]
		if !slices.Equal(steps, []string{"voz/call_started", "voz/call_ended"}) {
			t.Errorf("%s: eventos = %v", id, steps)
		}
	}
}
