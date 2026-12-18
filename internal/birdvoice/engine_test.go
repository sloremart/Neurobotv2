package birdvoice

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeBird imita lo que se vio de Bird en las pruebas con el número 608.
type fakeBird struct {
	mu         sync.Mutex
	calls      map[string]*Call
	confs      map[string]*Conference
	agents     []Agent
	said       map[string][]string
	offered    map[string][]string
	hung       map[string]bool
	rings      []string
	answered   []string
	musicErr   int
	musicAsked int
	set        []string // cambios de estado de asesores
	confHung   []string
	onRing     func(f *fakeBird, conf string) // con el candado tomado
	noRing     bool                           // el timbre no llega al navegador
	agentErr   error
	legs       []Call
	rejected   string         // llamada cuyo timbre Bird rechaza siempre
	fail       map[string]int // operación → fallos que quedan
}

func (f *fakeBird) failing(op string) error {
	if f.fail[op] > 0 {
		f.fail[op]--
		return &StatusError{Op: op, Code: 503}
	}
	return nil
}

func newFake(agents ...Agent) *fakeBird {
	return &fakeBird{calls: map[string]*Call{}, confs: map[string]*Conference{}, said: map[string][]string{}, offered: map[string][]string{}, hung: map[string]bool{}, fail: map[string]int{}, agents: agents}
}

func agent(id, activity string, since time.Duration) Agent {
	a := Agent{ID: id, Name: "Asesor " + id}
	a.Availability.Activity, a.Availability.UpdatedAt = activity, time.Now().Add(-since)
	return a
}

func (f *fakeBird) lock() func() { f.mu.Lock(); return f.mu.Unlock }

func (f *fakeBird) incoming(id, status string, age time.Duration) Event {
	defer f.lock()()
	at := time.Now().Add(-age)
	f.calls[id] = &Call{ID: id, Type: "pstn", Direction: "incoming", Status: status, CreatedAt: at}
	f.confs["conf-"+id] = &Conference{ID: "conf-" + id, ChannelID: "ch", Status: "enqueued", Participants: []Participant{{ID: id, Type: "contact", Status: "enqueued"}}}
	return Event{CallID: id, ChannelID: "ch", Type: "pstn", Direction: "incoming", Status: status, CreatedAt: at}
}

func (f *fakeBird) Answer(_ context.Context, _, id string) error {
	defer f.lock()()
	if err := f.failing("answer"); err != nil {
		return err
	}
	f.answered = append(f.answered, id)
	f.calls[id].Status = "ongoing"
	return nil
}

func (f *fakeBird) Hangup(_ context.Context, _, id string) error {
	defer f.lock()()
	f.hung[id] = true
	return nil
}

func (f *fakeBird) Offer(_ context.Context, _, id, text, _ string, _ time.Duration) error {
	defer f.lock()()
	if err := f.failing("offer"); err != nil {
		return err
	}
	f.offered[id] = append(f.offered[id], text)
	return nil
}

func (f *fakeBird) GetCall(_ context.Context, _, id string) (Call, error) {
	defer f.lock()()
	if err := f.failing("call"); err != nil {
		return Call{}, err
	}
	return *f.calls[id], nil
}

func (f *fakeBird) ListCalls(context.Context, string) ([]Call, error) {
	defer f.lock()()
	out := append([]Call(nil), f.legs...)
	for _, c := range f.calls {
		out = append(out, *c)
	}
	return out, nil
}

func (f *fakeBird) ListConferences(context.Context) ([]Conference, error) {
	defer f.lock()()
	if err := f.failing("confs"); err != nil {
		return nil, err
	}
	var out []Conference
	for _, c := range f.confs {
		out = append(out, *c)
	}
	return out, nil
}

func (f *fakeBird) GetConference(_ context.Context, id string) (Conference, error) {
	defer f.lock()()
	if err := f.failing("conf"); err != nil {
		return Conference{}, err
	}
	c := *f.confs[id]
	c.Participants = append([]Participant(nil), c.Participants...)
	return c, nil
}

func (f *fakeBird) Say(_ context.Context, id, text string) error {
	defer f.lock()()
	f.said[strings.TrimPrefix(id, "conf-")] = append(f.said[strings.TrimPrefix(id, "conf-")], text)
	return nil
}

func (f *fakeBird) Music(_ context.Context, id string) error {
	defer f.lock()()
	if f.musicErr > 0 {
		f.musicErr--
		return &StatusError{Op: "music", Code: 500}
	}
	f.musicAsked++
	f.confs[id].WaitingMusic = "music:default"
	return nil
}

func (f *fakeBird) HangupConference(_ context.Context, id string) error {
	defer f.lock()()
	f.confHung = append(f.confHung, id)
	return nil
}

func (f *fakeBird) RingQueue(_ context.Context, _, id string, _ time.Duration) error {
	defer f.lock()()
	f.rings = append(f.rings, strings.TrimPrefix(id, "conf-"))
	if f.onRing != nil {
		f.onRing(f, id)
	}
	if id == "conf-"+f.rejected {
		return &StatusError{Op: "ring", Code: 422}
	}
	return f.failing("ring")
}

func (f *fakeBird) ListAgents(context.Context) ([]Agent, error) {
	defer f.lock()()
	return append([]Agent(nil), f.agents...), f.agentErr
}

func (f *fakeBird) GetAvailability(_ context.Context, id string) (Availability, error) {
	defer f.lock()()
	for _, a := range f.agents {
		if a.ID == id {
			return a.Availability, nil
		}
	}
	return Availability{}, &StatusError{Op: "get availability", Code: 404}
}

func (f *fakeBird) SetAvailability(_ context.Context, id, status, activity string) error {
	defer f.lock()()
	if err := f.failing("set"); err != nil {
		return err
	}
	f.set = append(f.set, id+" "+status+" "+activity)
	for i := range f.agents {
		if f.agents[i].ID == id {
			f.agents[i].Availability.Activity, f.agents[i].Availability.UpdatedAt = activity, time.Now()
		}
	}
	return nil
}

func (f *fakeBird) ringsOf() []string { defer f.lock()(); return append([]string(nil), f.rings...) }
func (f *fakeBird) saidTo(id string) string {
	defer f.lock()()
	return strings.Join(f.said[id], "|")
}
func (f *fakeBird) isHung(id string) bool { defer f.lock()(); return f.hung[id] }

func connect(f *fakeBird, conf string) { f.confs[conf].Connected = true }

// unanswered: el timbre termina sin respuesta.
func unanswered(f *fakeBird, conf string) {
	end := time.Now()
	leg := Call{ID: "leg-" + time.Now().String(), Type: "webrtc", Direction: "outgoing", Status: "no-answer", To: "client:a1", CreatedAt: end, EndedAt: &end}
	if !f.noRing {
		leg.RingingAt = &end
	}
	f.legs = append(f.legs, leg)
	p := Participant{ID: leg.ID, Type: "agent", Status: "ended"}
	f.confs[conf].Participants = append(f.confs[conf].Participants, p)
}

func startEngine(t *testing.T, f *fakeBird, mod func(*Options)) *Engine {
	t.Helper()
	opt := Options{
		Channels: []string{"ch"}, MaxWait: time.Minute, Announce: time.Minute, RingFor: 40 * time.Millisecond,
		RingGap: 5 * time.Millisecond, NoAgents: 30 * time.Millisecond, Tick: 2 * time.Millisecond,
		Reconcile: 10 * time.Millisecond, TalkTime: func(string) time.Duration { return 3 * time.Millisecond },
	}
	if mod != nil {
		mod(&opt)
	}
	e := NewEngine(f, opt)
	ctx, cancel := context.WithCancel(context.Background())
	e.Start(ctx)
	t.Cleanup(func() { cancel(); e.Wait(5 * time.Second) })
	return e
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("no ocurrió: %s", what)
}

func TestEngine_AnswersGreetsAndConnects(t *testing.T) {
	f := newFake(agent("a1", "available", 0))
	f.onRing = connect
	e := startEngine(t, f, nil)
	ev := f.incoming("c1", "starting", 0)
	e.HandleEvent(ev)
	e.HandleEvent(ev) // aviso repetido
	ev.Status = "ringing"
	e.HandleEvent(ev)
	eventually(t, "timbre", func() bool { return len(f.ringsOf()) == 1 })
	eventually(t, "sale de la fila", func() bool { e.mu.Lock(); defer e.mu.Unlock(); return len(e.waiting) == 0 && e.ringing == nil })
	time.Sleep(40 * time.Millisecond)
	if f.saidTo("c1") != GreetingText || len(f.answered) != 1 || len(f.ringsOf()) != 1 || f.isHung("c1") {
		t.Fatalf("dicho=%q contestadas=%v timbres=%v", f.saidTo("c1"), f.answered, f.ringsOf())
	}
}

func TestEngine_StrictArrivalOrder(t *testing.T) {
	f := newFake(agent("a1", "in-call", 0))
	f.onRing = connect
	e := startEngine(t, f, nil)
	e.HandleEvent(f.incoming("segunda", "ringing", 2*time.Second))
	e.HandleEvent(f.incoming("primera", "ringing", 5*time.Second)) // su aviso llegó después
	e.HandleEvent(f.incoming("tercera", "ringing", 0))
	eventually(t, "las tres saludadas", func() bool {
		return f.saidTo("primera") != "" && f.saidTo("segunda") != "" && f.saidTo("tercera") != ""
	})
	if !strings.Contains(f.saidTo("tercera"), "Hay 2 personas antes que tú") {
		t.Errorf("tercera oyó %q", f.saidTo("tercera"))
	}
	if len(f.ringsOf()) != 0 {
		t.Fatal("timbró con todos ocupados")
	}
	f.mu.Lock()
	f.agents[0].Availability.Activity = "available"
	f.mu.Unlock()
	e.agents.invalidate()
	eventually(t, "timbran las tres", func() bool { return len(f.ringsOf()) == 3 })
	if got := strings.Join(f.ringsOf(), ","); got != "primera,segunda,tercera" {
		t.Errorf("orden %s", got)
	}
}

func TestEngine_RingsAgainWhenNobodyAnswers(t *testing.T) {
	f := newFake(agent("a1", "available", 0))
	f.onRing = func(f *fakeBird, conf string) {
		if len(f.rings) < 3 {
			unanswered(f, conf)
		} else {
			connect(f, conf)
		}
	}
	e := startEngine(t, f, nil)
	e.HandleEvent(f.incoming("c1", "ringing", 0))
	eventually(t, "tercer timbre", func() bool { return len(f.ringsOf()) == 3 })
}

func TestEngine_Farewells(t *testing.T) {
	ok := agent("a1", "available", 0)
	cases := []struct {
		name  string
		agent Agent
		mod   func(*Options)
		want  string
	}{
		{"cerrado", ok, func(o *Options) { o.Open = func(time.Time) bool { return false } }, closedMessage("")},
		{"nadie conectado", agent("a1", "not-available", 0), nil, NoAgentsText},
		{"el único está trabado", agent("a1", "in-call", time.Hour), nil, NoAgentsText},
		{"espera máxima", agent("a1", "in-call", 0), func(o *Options) { o.MaxWait = 30 * time.Millisecond }, MaxWaitText},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(tc.agent)
			e := startEngine(t, f, tc.mod)
			e.HandleEvent(f.incoming("c1", "ringing", 0))
			eventually(t, "cuelga", func() bool { return f.isHung("c1") })
			if !strings.HasSuffix(f.saidTo("c1"), tc.want) || len(f.ringsOf()) != 0 {
				t.Errorf("dicho=%q timbres=%v", f.saidTo("c1"), f.ringsOf())
			}
		})
	}
}

func TestEngine_QueueLimit(t *testing.T) {
	f := newFake(agent("a1", "in-call", 0))
	e := startEngine(t, f, func(o *Options) { o.MaxQueue = 2 })
	for _, id := range []string{"c1", "c2", "c3"} {
		e.HandleEvent(f.incoming(id, "ringing", 0))
	}
	eventually(t, "despide a la tercera", func() bool { return f.isHung("c3") })
	if f.saidTo("c3") != FullText || f.isHung("c1") || f.isHung("c2") {
		t.Errorf("c3 oyó %q", f.saidTo("c3"))
	}
}

func TestEngine_CallerHangsUpWhileRinging(t *testing.T) {
	f := newFake(agent("a1", "available", 0))
	e := startEngine(t, f, func(o *Options) { o.RingFor = time.Minute })
	first := f.incoming("c1", "ringing", time.Second)
	e.HandleEvent(first)
	eventually(t, "timbra c1", func() bool { return len(f.ringsOf()) == 1 })
	e.HandleEvent(f.incoming("c2", "ringing", 0))
	first.Status = "completed"
	e.HandleEvent(first)
	eventually(t, "timbra c2", func() bool { r := f.ringsOf(); return len(r) == 2 && r[1] == "c2" })
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.confHung) != 1 || f.confHung[0] != "conf-c1" {
		t.Errorf("conferencias colgadas %v", f.confHung)
	}
}

func TestEngine_LeavesForeignCallsAlone(t *testing.T) {
	f := newFake(agent("a1", "available", 0))
	byFlow := f.incoming("flujo", "ringing", 0)
	f.confs["conf-flujo"].FlowRun = []byte(`{"id":"x"}`)
	taken := f.incoming("tomada", "ringing", 0)
	f.calls["tomada"].CallFlow = []byte(`{"commands":[{"command":"answer"}]}`)
	other := f.incoming("otro-canal", "ringing", 0)
	other.ChannelID = "otro"
	out := f.incoming("saliente", "ringing", 0)
	out.Direction, f.calls["saliente"].Direction = "outgoing", "outgoing"
	delete(f.calls, "otro-canal") // el repaso solo lista las del canal del bot
	e := startEngine(t, f, func(o *Options) { o.Reconcile = time.Hour })
	for _, ev := range []Event{byFlow, taken, other, out} {
		e.HandleEvent(ev)
	}
	time.Sleep(60 * time.Millisecond)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.rings)+len(f.said)+len(f.hung) != 0 {
		t.Errorf("tocó llamadas ajenas: timbres=%v dicho=%v colgadas=%v", f.rings, f.said, f.hung)
	}
}

func TestEngine_ResumesAfterRestart(t *testing.T) {
	f := newFake(agent("a1", "available", 0))
	f.onRing = connect
	f.incoming("esperando", "ongoing", 20*time.Second)
	f.incoming("hablando", "ongoing", 30*time.Second)
	f.confs["conf-hablando"].Connected = true
	f.incoming("sin-aviso", "ringing", 10*time.Second)
	startEngine(t, f, nil)
	eventually(t, "timbran", func() bool { return len(f.ringsOf()) == 2 })
	f.mu.Lock()
	defer f.mu.Unlock()
	if got := strings.Join(f.rings, ","); got != "esperando,sin-aviso" {
		t.Errorf("timbres %s: no se le timbra a quien ya habla con un asesor", got)
	}
	if len(f.answered) != 1 || f.answered[0] != "sin-aviso" || strings.Join(f.said["esperando"], "|") != RecordedText || len(f.said["hablando"]) != 0 {
		t.Errorf("contestadas=%v dicho=%v", f.answered, f.said)
	}
}

func TestEngine_ReadFailureDoesNotDismissCallers(t *testing.T) {
	f := newFake()
	f.agentErr = errors.New("bird caído")
	f.onRing = connect
	e := startEngine(t, f, nil)
	e.HandleEvent(f.incoming("c1", "ringing", 0))
	eventually(t, "timbra igual", func() bool { return len(f.ringsOf()) == 1 })
}

func TestEngine_GhostAgentCountsAsNobody(t *testing.T) {
	f := newFake(agent("a1", "available", 0))
	f.noRing, f.onRing = true, unanswered
	e := startEngine(t, f, nil)
	e.HandleEvent(f.incoming("c1", "ringing", 0))
	eventually(t, "despide", func() bool { return f.isHung("c1") })
	if n := len(f.ringsOf()); n != ghostStrikes || !strings.HasSuffix(f.saidTo("c1"), NoAgentsText) {
		t.Errorf("timbres=%d dicho=%q", n, f.saidTo("c1"))
	}
}

func TestEngine_InCallWithOpenCallIsNotStuck(t *testing.T) {
	f := newFake(agent("a1", "in-call", time.Hour))
	p := Participant{Type: "agent", Status: "active"}
	p.Identifier.Agent.ID = "a1"
	f.confs["larga"] = &Conference{ID: "larga", ChannelID: "otro", Status: "active", Participants: []Participant{p}}
	b := newAgentBoard(f, time.Minute)
	if got := b.state(context.Background()); got != busy {
		t.Errorf("presencia %v", got)
	}
}

func TestEngine_AnnouncesWhileWaiting(t *testing.T) {
	f := newFake(agent("a1", "in-call", 0))
	f.musicErr = 1
	e := startEngine(t, f, func(o *Options) { o.Announce = 15 * time.Millisecond })
	e.HandleEvent(f.incoming("c1", "ringing", 0))
	eventually(t, "dos avisos", func() bool { return strings.Count(f.saidTo("c1"), BusyText) >= 2 })
}

// Un asesor puede contestar un timbre que el bot ya no vigila (p. ej. el de antes de un reinicio): nunca se le
// habla encima ni se le cuelga.
func TestEngine_AnsweredOutsideTheRingIsLeftAlone(t *testing.T) {
	f := newFake(agent("a1", "in-call", 0))
	f.incoming("c1", "ongoing", time.Second)
	e := startEngine(t, f, func(o *Options) { o.Announce, o.MaxWait = 60*time.Millisecond, time.Second+120*time.Millisecond })
	eventually(t, "retomada", func() bool { e.mu.Lock(); defer e.mu.Unlock(); return len(e.waiting) == 1 })
	time.Sleep(20 * time.Millisecond)
	f.mu.Lock()
	connect(f, "conf-c1")
	f.mu.Unlock()
	eventually(t, "sale de la fila", func() bool { e.mu.Lock(); defer e.mu.Unlock(); return len(e.waiting) == 0 })
	time.Sleep(200 * time.Millisecond)
	if f.saidTo("c1") != "" || f.isHung("c1") {
		t.Errorf("dicho=%q colgada=%v", f.saidTo("c1"), f.isHung("c1"))
	}
}

func TestEngine_AnsweredDuringFarewellIsNotHungUp(t *testing.T) {
	f := newFake(agent("a1", "in-call", 0))
	f.incoming("c1", "ongoing", time.Minute)
	startEngine(t, f, func(o *Options) { o.TalkTime = func(string) time.Duration { return 60 * time.Millisecond } })
	eventually(t, "despedida", func() bool { return f.saidTo("c1") != "" })
	f.mu.Lock()
	connect(f, "conf-c1")
	f.mu.Unlock()
	time.Sleep(150 * time.Millisecond)
	if f.isHung("c1") {
		t.Error("colgó a quien ya hablaba")
	}
}

// Bird tarda en crear las patas nuevas y conserva las del intento anterior.
func TestEngine_SecondRingIgnoresOldLegs(t *testing.T) {
	f := newFake(agent("a1", "available", 0))
	f.onRing = func(f *fakeBird, conf string) {
		if len(f.rings) == 1 {
			unanswered(f, conf)
			return
		}
		time.AfterFunc(40*time.Millisecond, func() { defer f.lock()(); connect(f, conf) })
	}
	e := startEngine(t, f, func(o *Options) { o.RingFor = time.Second })
	e.HandleEvent(f.incoming("c1", "ringing", 0))
	eventually(t, "conectada", func() bool { e.mu.Lock(); defer e.mu.Unlock(); return len(f.ringsOf()) >= 2 && len(e.waiting) == 0 })
	if n := len(f.ringsOf()); n != 2 {
		t.Errorf("abandonó el segundo timbre: %d", n)
	}
}

func TestEngine_TransientFailuresDoNotLoseTheCall(t *testing.T) {
	for _, op := range []string{"answer", "confs", "conf", "ring"} {
		t.Run(op, func(t *testing.T) {
			f := newFake(agent("a1", "available", 0))
			f.fail[op], f.onRing = 1, connect
			if op == "confs" {
				f.fail[op] = 9 // agota el primer intento entero
			}
			e := startEngine(t, f, func(o *Options) { o.TalkTime = func(string) time.Duration { return time.Millisecond } })
			e.HandleEvent(f.incoming("c1", "ringing", 4*time.Second))
			eventually(t, "timbra", func() bool { return len(f.ringsOf()) == 1 })
			if f.isHung("c1") || f.saidTo("c1") != GreetingText {
				t.Errorf("colgada=%v dicho=%q", f.isHung("c1"), f.saidTo("c1"))
			}
		})
	}
}

func TestEngine_LostEndDoesNotBlockTheQueue(t *testing.T) {
	f := newFake(agent("a1", "in-call", 0))
	e := startEngine(t, f, nil)
	e.HandleEvent(f.incoming("vieja", "ringing", 2*time.Second))
	e.HandleEvent(f.incoming("nueva", "ringing", 0))
	eventually(t, "saludadas", func() bool { return f.saidTo("vieja") != "" && f.saidTo("nueva") != "" })
	f.mu.Lock()
	f.onRing = connect
	f.confs["conf-vieja"].Status = "ended" // colgó y el aviso se perdió
	f.agents[0].Availability.Activity = "available"
	f.mu.Unlock()
	e.agents.invalidate()
	eventually(t, "timbra la nueva", func() bool { r := f.ringsOf(); return len(r) == 1 && r[0] == "nueva" })
}

func TestEngine_UnknownStatusDoesNotEndTheCall(t *testing.T) {
	f := newFake(agent("a1", "in-call", 0))
	e := startEngine(t, f, nil)
	ev := f.incoming("c1", "ringing", 0)
	e.HandleEvent(ev)
	ev.Status = "estado-nuevo"
	e.HandleEvent(ev)
	time.Sleep(20 * time.Millisecond)
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.waiting) != 1 {
		t.Error("un estado desconocido la sacó de la fila")
	}
}

func TestEngine_ShutdownDuringFarewellDoesNotHangUp(t *testing.T) {
	f := newFake(agent("a1", "not-available", 0))
	e := NewEngine(f, Options{Channels: []string{"ch"}, Tick: 2 * time.Millisecond, Reconcile: time.Hour, TalkTime: func(string) time.Duration { return time.Hour }})
	ctx, cancel := context.WithCancel(context.Background())
	e.Start(ctx)
	e.HandleEvent(f.incoming("c1", "ringing", 0))
	eventually(t, "despedida", func() bool { return f.saidTo("c1") != "" })
	cancel()
	e.Wait(5 * time.Second)
	if f.isHung("c1") {
		t.Error("cortó el mensaje")
	}
}

// handoffs apunta a quién se le escribió.
type handoffs struct {
	mu  sync.Mutex
	got []string
}

func (h *handoffs) list() string { h.mu.Lock(); defer h.mu.Unlock(); return strings.Join(h.got, ",") }

func (h *handoffs) on(o *Options) {
	o.KeyWait = 10 * time.Millisecond
	o.Mobile = func(s string) string {
		if strings.HasPrefix(s, "+573") {
			return s
		}
		return ""
	}
	o.WhatsApp = func(_ context.Context, id, phone string) string {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.got = append(h.got, id+" "+phone)
		return "sent"
	}
}

const testMobile = "+573000000000"

func (f *fakeBird) from(id, phone string) { defer f.lock()(); f.calls[id].From = phone }

// finish termina la llamada como lo hace Bird y avisa.
func (f *fakeBird) finish(e *Engine, ev Event, source string) {
	f.mu.Lock()
	now := time.Now()
	f.calls[ev.CallID].EndedAt, f.calls[ev.CallID].Status, f.calls[ev.CallID].HangupSource = &now, "completed", source
	f.mu.Unlock()
	ev.Status = "completed"
	e.HandleEvent(ev)
}

func (f *fakeBird) offeredTo(id string) string {
	defer f.lock()()
	return strings.Join(f.offered[id], "|")
}

func TestEngine_KeyOneWritesOnWhatsApp(t *testing.T) {
	for source, want := range map[string]string{"api": "c1 " + testMobile, "caller": ""} {
		t.Run(source, func(t *testing.T) {
			f, h := newFake(agent("a1", "in-call", 0)), &handoffs{}
			e := startEngine(t, f, h.on)
			ev := f.incoming("c1", "ringing", 0)
			f.from("c1", testMobile)
			e.HandleEvent(ev)
			eventually(t, "oferta", func() bool { return f.offeredTo("c1") != "" })
			f.mu.Lock()
			f.fail["call"] = 2 // Bird tarda en decir quién colgó
			f.mu.Unlock()
			f.finish(e, ev, source)
			eventually(t, "sale de la fila", func() bool { e.mu.Lock(); defer e.mu.Unlock(); return len(e.waiting) == 0 })
			if want != "" {
				eventually(t, "WhatsApp", func() bool { return h.list() != "" })
			}
			time.Sleep(30 * time.Millisecond)
			if h.list() != want || f.saidTo("c1") != "" {
				t.Errorf("escritos %q; dicho %q", h.list(), f.saidTo("c1"))
			}
		})
	}
}

func TestEngine_NoKeyKeepsThePlaceAndRingsAfterTheOffer(t *testing.T) {
	f, h := newFake(agent("a1", "available", 0)), &handoffs{}
	var rangAt time.Time
	f.onRing = func(f *fakeBird, conf string) { rangAt = time.Now(); connect(f, conf) }
	e := startEngine(t, f, func(o *Options) { h.on(o); o.KeyWait = 60 * time.Millisecond })
	ev := f.incoming("c1", "ringing", 0)
	f.from("c1", testMobile)
	start := time.Now()
	e.HandleEvent(ev)
	eventually(t, "timbre", func() bool { return len(f.ringsOf()) == 1 })
	f.mu.Lock()
	waited := rangAt.Sub(start)
	f.mu.Unlock()
	if waited < 60*time.Millisecond {
		t.Errorf("timbró a los %s, encima de la oferta", waited)
	}
	eventually(t, "sale de la fila", func() bool { e.mu.Lock(); defer e.mu.Unlock(); return len(e.waiting) == 0 })
	time.Sleep(20 * time.Millisecond)
	f.finish(e, ev, "callee")
	time.Sleep(20 * time.Millisecond)
	if h.list() != "" || f.isHung("c1") {
		t.Errorf("escritos %q, colgada %v", h.list(), f.isHung("c1"))
	}
}

// El asesor contesta mientras Bird despide a quien oprimió 1 en el último segundo.
func TestEngine_KeyOneAtTheLastSecondWithAgentAnswering(t *testing.T) {
	f, h := newFake(agent("a1", "available", 0)), &handoffs{}
	f.onRing = connect
	e := startEngine(t, f, func(o *Options) {
		h.on(o)
		o.TalkTime = func(s string) time.Duration {
			if s == AcceptedText {
				return 300 * time.Millisecond
			}
			return 3 * time.Millisecond
		}
	})
	ev := f.incoming("c1", "ringing", 0)
	f.from("c1", testMobile)
	e.HandleEvent(ev)
	eventually(t, "sale de la fila", func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		return len(f.ringsOf()) == 1 && len(e.waiting) == 0
	})
	f.finish(e, ev, "api")
	eventually(t, "WhatsApp", func() bool { return h.list() != "" })
}

func TestEngine_OfferOnlyToMobilesAndWhenBirdAccepts(t *testing.T) {
	for name, tc := range map[string]struct {
		phone string
		fails int
	}{"fijo": {"+576010000000", 0}, "oculto": {"", 0}, "Bird falla": {testMobile, 1}} {
		t.Run(name, func(t *testing.T) {
			f, h := newFake(agent("a1", "in-call", 0)), &handoffs{}
			f.fail["offer"] = tc.fails
			e := startEngine(t, f, h.on)
			ev := f.incoming("c1", "ringing", 0)
			f.from("c1", tc.phone)
			e.HandleEvent(ev)
			eventually(t, "saludo simple", func() bool { return f.saidTo("c1") == GreetingText })
			f.finish(e, ev, "api")
			time.Sleep(20 * time.Millisecond)
			if h.list() != "" || f.offeredTo("c1") != "" {
				t.Errorf("escritos %q, ofrecido %q", h.list(), f.offeredTo("c1"))
			}
		})
	}
}

// Las despedidas también ofrecen la tecla; si nadie la oprime cuelga el motor, y eso no es haber elegido.
func TestEngine_FarewellOffersTheKey(t *testing.T) {
	f, h := newFake(agent("a1", "in-call", 0)), &handoffs{}
	e := startEngine(t, f, func(o *Options) { h.on(o); o.MaxQueue = 1 })
	e.HandleEvent(f.incoming("c0", "ringing", time.Second)) // llena la fila
	ev := f.incoming("c1", "ringing", 0)
	f.from("c1", testMobile)
	e.HandleEvent(ev)
	eventually(t, "cuelga", func() bool { return f.isHung("c1") })
	f.finish(e, ev, "api")
	time.Sleep(20 * time.Millisecond)
	if h.list() != "" || f.offeredTo("c1") != fullText.offer || f.saidTo("c1") != "" {
		t.Errorf("escritos %q, ofrecido %q, dicho %q", h.list(), f.offeredTo("c1"), f.saidTo("c1"))
	}
}

// Fuera de horario WhatsApp tampoco agenda: ni se ofrece la tecla ni se le escribe; se dicen las horas vigentes.
func TestEngine_ClosedSaysTheHoursWithoutWhatsApp(t *testing.T) {
	f, h := newFake(agent("a1", "available", 0)), &handoffs{}
	e := startEngine(t, f, func(o *Options) {
		h.on(o)
		o.Open = func(time.Time) bool { return false }
		o.Hours = func() string { return "los lunes, de 8 de la mañana a 12 del día" }
	})
	ev := f.incoming("c1", "ringing", 0)
	f.from("c1", testMobile)
	e.HandleEvent(ev)
	eventually(t, "cuelga", func() bool { return f.isHung("c1") })
	f.finish(e, ev, "api")
	time.Sleep(20 * time.Millisecond)
	want := closedMessage("los lunes, de 8 de la mañana a 12 del día")
	if h.list() != "" || f.offeredTo("c1") != "" || f.saidTo("c1") != want || len(f.ringsOf()) != 0 {
		t.Errorf("escritos %q, ofrecido %q, dicho %q", h.list(), f.offeredTo("c1"), f.saidTo("c1"))
	}
}

// El asesor no puede contestar antes de que el paciente oiga que se graba, tampoco si llama de un fijo.
func TestEngine_DoesNotRingBeforeTheRecordingNotice(t *testing.T) {
	f := newFake(agent("a1", "available", 0))
	f.onRing = connect
	e := startEngine(t, f, func(o *Options) { o.TalkTime = func(string) time.Duration { return 80 * time.Millisecond } })
	e.HandleEvent(f.incoming("c1", "ringing", 0))
	eventually(t, "saludo", func() bool { return f.saidTo("c1") != "" })
	time.Sleep(40 * time.Millisecond)
	if n := len(f.ringsOf()); n != 0 {
		t.Fatalf("timbró %d veces con el saludo a medias", n)
	}
	eventually(t, "timbra al terminar", func() bool { return len(f.ringsOf()) == 1 })
}

// Tras un reinicio no se sabe si alcanzó a oír el aviso: se le dice antes de timbrar, una sola vez.
func TestEngine_ResumedCallHearsTheNoticeBeforeRinging(t *testing.T) {
	f := newFake(agent("a1", "available", 0))
	f.onRing = func(f *fakeBird, conf string) {
		if len(f.said["c1"]) == 0 {
			t.Error("timbró sin decir que se graba")
		}
		if len(f.rings) < 2 {
			unanswered(f, conf)
		} else {
			connect(f, conf)
		}
	}
	f.incoming("c1", "ongoing", 5*time.Second)
	startEngine(t, f, nil)
	eventually(t, "segundo timbre", func() bool { return len(f.ringsOf()) == 2 })
	if f.saidTo("c1") != RecordedText {
		t.Errorf("dicho %q", f.saidTo("c1"))
	}
}

func TestEngine_OffersAgainWhileWaiting(t *testing.T) {
	f, h := newFake(agent("a1", "in-call", 0)), &handoffs{}
	e := startEngine(t, f, func(o *Options) { h.on(o); o.Announce = 20 * time.Millisecond })
	ev := f.incoming("c1", "ringing", 0)
	f.from("c1", testMobile)
	e.HandleEvent(ev)
	eventually(t, "segunda oferta", func() bool { return strings.Contains(f.offeredTo("c1"), busyText.offer) })
}

func chosen(a Agent, activity string) Agent {
	a.Availability.LastActivitySet, a.Availability.LastStatusSet = activity, "active"
	return a
}

// Bird deja a veces al asesor «en llamada» tras un timbre sin respuesta: se le devuelve lo que él eligió.
func TestAgents_RepairsTheStuckOne(t *testing.T) {
	stuck := func(activity string) Agent { return chosen(agent("a1", "in-call", time.Hour), activity) }
	full := func(age time.Duration) func(*fakeBird) {
		return func(f *fakeBird) {
			for i := 0; i < conferencesPage; i++ {
				id := fmt.Sprintf("v%d", i)
				f.confs[id] = &Conference{ID: id, Status: "ended", CreatedAt: time.Now().Add(-age)}
			}
		}
	}
	talking := func(f *fakeBird) {
		p := Participant{ID: "p", Type: "agent", Status: "active"}
		p.Identifier.Agent.ID = "a1"
		f.confs["x"] = &Conference{ID: "x", Status: "active", CreatedAt: time.Now().Add(-time.Hour), Participants: []Participant{p}}
	}
	for name, tc := range map[string]struct {
		a    Agent
		prep func(*fakeBird)
		set  string
		want presence
	}{
		"trabado y disponible":                 {stuck("available"), nil, "a1 active available", free},
		"trabado pero había elegido Ausente":   {stuck("not-available"), nil, "a1 active not-available", nobody},
		"de verdad en llamada":                 {stuck("available"), talking, "", busy},
		"acaba de entrar en llamada":           {chosen(agent("a1", "in-call", time.Second), "available"), nil, "", busy},
		"la lista no llega hasta su llamada":   {stuck("available"), full(time.Minute), "", busy},
		"lista llena, pero llega hasta allá":   {stuck("available"), full(2 * time.Hour), "a1 active available", free},
		"Bird no guarda lo que eligió":         {stuck(""), nil, "", nobody},
		"Bird rechaza el cambio: no se cuenta": {stuck("available"), func(f *fakeBird) { f.fail["set"] = 1 }, "", nobody},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(tc.a)
			if tc.prep != nil {
				tc.prep(f)
			}
			b := newAgentBoard(f, 20*time.Second)
			got := b.state(context.Background())
			b.invalidate()
			again := b.state(context.Background()) // el intento no se repite
			if got != tc.want || again != tc.want || strings.Join(f.set, ",") != tc.set {
				t.Errorf("presencia %v y %v, cambios %q", got, again, f.set)
			}
		})
	}
}

func TestEngine_MusicIsNotAskedTwice(t *testing.T) {
	f := newFake(agent("a1", "in-call", 0))
	e := startEngine(t, f, func(o *Options) { o.Announce = 15 * time.Millisecond })
	e.HandleEvent(f.incoming("c1", "ringing", 0))
	eventually(t, "dos avisos", func() bool { return strings.Count(f.saidTo("c1"), BusyText) >= 2 })
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.musicAsked != 1 {
		t.Errorf("música pedida %d veces", f.musicAsked)
	}
}

func TestAgents_UnreachedAgentYieldsToTheOneTalking(t *testing.T) {
	end := time.Now()
	miss := func(f *fakeBird, n int) {
		f.legs = append(f.legs, Call{ID: fmt.Sprintf("l%d", n), Type: "webrtc", Direction: "outgoing", Status: "no-answer", To: "client:a1", CreatedAt: end, EndedAt: &end})
	}
	for name, tc := range map[string]struct {
		others []Agent
		misses int
		want   presence
	}{
		"un fallo y otro hablando": {[]Agent{agent("a2", "in-call", 0)}, 1, busy},
		"un fallo y otro libre":    {[]Agent{agent("a2", "available", 0)}, 1, free},
		"un fallo y nadie más":     {nil, 1, free},
		"dos fallos y nadie más":   {nil, 2, nobody},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(append([]Agent{agent("a1", "available", 0)}, tc.others...)...)
			b := newAgentBoard(f, time.Minute)
			for i := 0; i < tc.misses; i++ {
				miss(f, i)
				b.noteLegs(context.Background(), "ch", end)
			}
			if got := b.state(context.Background()); got != tc.want {
				t.Errorf("presencia %v, esperada %v", got, tc.want)
			}
		})
	}
}

// Con un asesor recién libre y el mensaje ya vencido, primero timbra.
func TestEngine_RingsBeforeAnnouncing(t *testing.T) {
	f := newFake(agent("a1", "available", 0))
	f.onRing = func(f *fakeBird, conf string) {
		if len(f.rings) == 1 {
			unanswered(f, conf)
			return
		}
		connect(f, conf)
	}
	e := startEngine(t, f, func(o *Options) {
		o.Announce, o.RingGap, o.RingFor = time.Millisecond, 30*time.Millisecond, time.Second
	})
	e.HandleEvent(f.incoming("c1", "ringing", 0))
	eventually(t, "segundo timbre", func() bool { return len(f.ringsOf()) == 2 })
	if f.saidTo("c1") != GreetingText {
		t.Errorf("habló con un asesor libre: %q", f.saidTo("c1"))
	}
}

func TestEngine_AnnouncesEvenIfRingingNeverWorks(t *testing.T) {
	f := newFake(agent("a1", "available", 0))
	f.onRing = unanswered
	e := startEngine(t, f, func(o *Options) { o.Announce = 5 * time.Millisecond })
	e.HandleEvent(f.incoming("c1", "ringing", 0))
	eventually(t, "mensaje", func() bool { return strings.Contains(f.saidTo("c1"), BusyText) })
}

// --- hallazgos de la revisión del 2026-12-14 ---

// El paciente esperó 10 minutos antes de que contestaran: su conferencia es más vieja que el estado del asesor.
func TestAgents_TalkingAgentOffTheListIsNotTouched(t *testing.T) {
	f := newFake(chosen(agent("a1", "in-call", 25*time.Minute), "available"))
	for i := 0; i < conferencesPage; i++ {
		id := fmt.Sprintf("v%d", i)
		f.confs[id] = &Conference{ID: id, Status: "ended", CreatedAt: time.Now().Add(-30 * time.Minute)}
	}
	if got := newAgentBoard(f, 20*time.Second).state(context.Background()); got != busy || len(f.set) != 0 {
		t.Errorf("presencia %v, cambios %v", got, f.set)
	}
}

// Con el reloj del servidor atrasado, el estado de Bird parece del futuro.
func TestAgents_RepairsWithTheServerClockBehind(t *testing.T) {
	f := newFake(chosen(agent("a1", "in-call", -time.Minute), "available"))
	b := newAgentBoard(f, 20*time.Millisecond)
	if b.state(context.Background()) != busy {
		t.Fatal("recién visto no está trabado")
	}
	time.Sleep(25 * time.Millisecond)
	b.invalidate()
	if b.state(context.Background()) != free {
		t.Error("no se liberó")
	}
}

func TestEngine_LongOutageDoesNotAbandonTheCall(t *testing.T) {
	for _, op := range []string{"answer", "confs"} {
		f := newFake(agent("a1", "available", 0))
		f.onRing = connect
		f.fail[op] = 60
		e := startEngine(t, f, nil)
		e.HandleEvent(f.incoming("c1", "ringing", 0))
		eventually(t, op+": timbra al volver Bird", func() bool { return len(f.ringsOf()) == 1 })
	}
}

func TestEngine_RejectedCallDoesNotBlockTheRest(t *testing.T) {
	f := newFake(agent("a1", "available", 0))
	f.rejected = "mala"
	f.onRing = func(f *fakeBird, conf string) {
		if conf != "conf-mala" {
			connect(f, conf)
		}
	}
	e := startEngine(t, f, func(o *Options) { o.RingFor = 300 * time.Millisecond })
	e.HandleEvent(f.incoming("mala", "ringing", 5*time.Second))
	e.HandleEvent(f.incoming("buena", "ringing", 0))
	eventually(t, "timbra la segunda", func() bool { return strings.Contains(strings.Join(f.ringsOf(), ","), "buena") })
	before := len(f.ringsOf())
	eventually(t, "la primera vuelve a intentarlo", func() bool { return len(f.ringsOf()) > before })
}

func TestEngine_NextCallWaitsWhenTheOnlyAgentAnswers(t *testing.T) {
	f := newFake(agent("a1", "available", 0))
	f.onRing = func(f *fakeBird, conf string) {
		connect(f, conf)
		f.agents[0].Availability.Activity, f.agents[0].Availability.UpdatedAt = "in-call", time.Now()
	}
	e := startEngine(t, f, nil)
	e.HandleEvent(f.incoming("c1", "ringing", time.Second))
	e.HandleEvent(f.incoming("c2", "ringing", 0))
	eventually(t, "saludada la segunda", func() bool { return f.saidTo("c2") != "" })
	time.Sleep(80 * time.Millisecond)
	if got := strings.Join(f.ringsOf(), ","); got != "c1" {
		t.Errorf("timbres %s", got)
	}
}

// Tras un reinicio, quien ya tiene un asesor en la línea no se despide aunque haya pasado el tope.
func TestEngine_ResumedWithAnAgentIsLeftAlone(t *testing.T) {
	f := newFake(agent("a1", "available", 0))
	f.incoming("c1", "ongoing", time.Hour)
	f.confs["conf-c1"].Participants = append(f.confs["conf-c1"].Participants, Participant{ID: "p", Type: "agent", Status: "active"})
	startEngine(t, f, nil)
	time.Sleep(120 * time.Millisecond)
	if f.saidTo("c1") != "" || f.isHung("c1") || len(f.ringsOf()) != 0 {
		t.Errorf("dicho %q, colgada %v, timbres %v", f.saidTo("c1"), f.isHung("c1"), f.ringsOf())
	}
}

func TestEngine_EndedByAPILongAfterTheOfferIsNotKeyOne(t *testing.T) {
	var sent atomic.Int32
	e := NewEngine(newFake(), Options{WhatsApp: func(context.Context, string, string) string { sent.Add(1); return "sent" }})
	c := &call{id: "c1", phone: "+573000000000", offerUntil: time.Now().Add(-time.Hour), ended: make(chan struct{})}
	c.end()
	e.checkKey(context.Background(), c)
	if sent.Load() != 0 {
		t.Error("escribió a quien no lo pidió")
	}
}

// Lo que el motor anota es lo único que distingue después una despedida de otra.
func TestEngine_NotesWhatBirdDoesNotSay(t *testing.T) {
	notes := func(t *testing.T, f *fakeBird, source string, mod func(*Options)) string {
		var mu sync.Mutex
		var got []string
		h := &handoffs{}
		e := startEngine(t, f, func(o *Options) {
			h.on(o)
			o.Note = func(id string, n Note) {
				mu.Lock()
				defer mu.Unlock()
				if n.Greeting > 0 {
					n.Greeting = 1
				}
				got = append(got, fmt.Sprintf("%s%+v", id, n))
			}
			if mod != nil {
				mod(o)
			}
		})
		ev := f.incoming("c1", "ringing", 0)
		f.from("c1", testMobile)
		e.HandleEvent(ev)
		if source != "" {
			eventually(t, "oferta", func() bool { return f.offeredTo("c1") != "" })
			f.finish(e, ev, source)
		}
		list := func() string { mu.Lock(); defer mu.Unlock(); return strings.Join(got, "\n") }
		last := ""
		eventually(t, "notas quietas", func() bool {
			prev := last
			last = list()
			time.Sleep(60 * time.Millisecond)
			return last != "" && last == prev
		})
		return last
	}
	has := func(t *testing.T, got string, want ...Note) {
		for _, n := range want {
			if !strings.Contains(got, fmt.Sprintf("c1%+v", n)) {
				t.Errorf("falta %+v en:\n%s", n, got)
			}
		}
	}
	t.Run("fuera de horario", func(t *testing.T) {
		got := notes(t, newFake(agent("a1", "available", 0)), "", func(o *Options) { o.Open = func(time.Time) bool { return false } })
		has(t, got, Note{Taken: true}, Note{Reason: "closed"})
	})
	t.Run("sin asesores", func(t *testing.T) {
		has(t, notes(t, newFake(), "", nil), Note{Taken: true}, Note{Reason: "no_agents"})
	})
	t.Run("contestada", func(t *testing.T) {
		f := newFake(agent("a1", "available", 0))
		f.onRing = connect
		got := notes(t, f, "", nil)
		has(t, got, Note{Taken: true}, Note{Greeting: 1}, Note{Answered: true})
		if strings.Contains(got, "KeyOne:true") {
			t.Error(got)
		}
	})
	t.Run("tecla 1", func(t *testing.T) {
		has(t, notes(t, newFake(agent("a1", "in-call", 0)), "api", nil), Note{KeyOne: true, WhatsApp: "sent"})
	})
}

// Al fijo o al número oculto (saludo simple, sin oferta de WhatsApp) se le timbra apenas termina el aviso de
// grabación, que va tras la bienvenida (primero quién llama), no al final del saludo; a quien se le ofrece WhatsApp,
// el silencio sigue durante la oferta y la tecla.
func TestEngine_RingsRightAfterRecordingNotice(t *testing.T) {
	// welcome es la bienvenida con el aviso: lo que se dice antes de poder timbrar. El aviso solo dura poco a
	// propósito: el silencio no puede medirse con él, que ya no va primero.
	const welcome, notice, rest = "Bienvenido a Neuro de equis. Esta llamada será grabada.", 300 * time.Millisecond, 3 * time.Second
	talk := func(s string) time.Duration {
		switch s {
		case welcome:
			return notice
		case RecordedText:
			return time.Millisecond
		}
		return rest
	}
	t.Run("saludo simple", func(t *testing.T) {
		f := newFake(agent("a1", "available", 0))
		f.onRing = connect
		var mu sync.Mutex
		var greeting time.Duration
		e := startEngine(t, f, func(o *Options) {
			o.TalkTime = talk
			o.Note = func(_ string, n Note) {
				mu.Lock()
				defer mu.Unlock()
				if n.Greeting > 0 {
					greeting = n.Greeting
				}
			}
		})
		start := time.Now()
		e.HandleEvent(f.incoming("c1", "ringing", 0))
		eventually(t, "timbre", func() bool { return len(f.ringsOf()) == 1 })
		if took := time.Since(start); took < notice || took > rest/2 {
			t.Errorf("timbró a los %v; la bienvenida con el aviso dura %v y el saludo %v", took, notice, rest)
		}
		mu.Lock()
		defer mu.Unlock()
		if greeting < notice/2 || greeting > notice {
			t.Errorf("Note{Greeting} = %v, want ~%v (hasta el fin del aviso)", greeting, notice)
		}
	})
	t.Run("con oferta de WhatsApp", func(t *testing.T) {
		f := newFake(agent("a1", "available", 0))
		f.onRing = connect
		h := &handoffs{}
		e := startEngine(t, f, func(o *Options) { h.on(o); o.TalkTime = talk })
		ev := f.incoming("c1", "ringing", 0)
		f.from("c1", testMobile)
		e.HandleEvent(ev)
		eventually(t, "oferta", func() bool { return f.offeredTo("c1") != "" })
		time.Sleep(300 * time.Millisecond)
		if len(f.ringsOf()) != 0 {
			t.Error("timbró durante la oferta de WhatsApp")
		}
	})
}
