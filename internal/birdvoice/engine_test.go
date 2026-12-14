package birdvoice

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBird imita lo que se vio de Bird en las pruebas con el número 608.
type fakeBird struct {
	mu       sync.Mutex
	calls    map[string]*Call
	confs    map[string]*Conference
	agents   []Agent
	said     map[string][]string
	hung     map[string]bool
	rings    []string
	answered []string
	musicErr int
	confHung []string
	onRing   func(f *fakeBird, conf string) // con el candado tomado
	noRing   bool                           // el timbre no llega al navegador
	agentErr error
	legs     []Call
	fail     map[string]int // operación → fallos que quedan
}

func (f *fakeBird) failing(op string) error {
	if f.fail[op] > 0 {
		f.fail[op]--
		return &StatusError{Op: op, Code: 503}
	}
	return nil
}

func newFake(agents ...Agent) *fakeBird {
	return &fakeBird{calls: map[string]*Call{}, confs: map[string]*Conference{}, said: map[string][]string{}, hung: map[string]bool{}, fail: map[string]int{}, agents: agents}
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

func (f *fakeBird) GetCall(_ context.Context, _, id string) (Call, error) {
	defer f.lock()()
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

func (f *fakeBird) Music(context.Context, string) error {
	defer f.lock()()
	if f.musicErr > 0 {
		f.musicErr--
		return &StatusError{Op: "music", Code: 500}
	}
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
	return f.failing("ring")
}

func (f *fakeBird) ListAgents(context.Context) ([]Agent, error) {
	defer f.lock()()
	return append([]Agent(nil), f.agents...), f.agentErr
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
		{"cerrado", ok, func(o *Options) { o.Open = func(time.Time) bool { return false } }, ClosedText},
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
	e := startEngine(t, f, func(o *Options) { o.Reconcile = time.Hour })
	byFlow := f.incoming("flujo", "ringing", 0)
	f.confs["conf-flujo"].FlowRun = []byte(`{"id":"x"}`)
	taken := f.incoming("tomada", "ringing", 0)
	f.calls["tomada"].CallFlow = []byte(`{"commands":[{"command":"answer"}]}`)
	other := f.incoming("otro-canal", "ringing", 0)
	other.ChannelID = "otro"
	out := f.incoming("saliente", "ringing", 0)
	out.Direction = "outgoing"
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
	if len(f.answered) != 1 || f.answered[0] != "sin-aviso" || len(f.said["esperando"])+len(f.said["hablando"]) != 0 {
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
