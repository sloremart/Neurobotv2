package handlers

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/testutil"
)

// El aviso de tratamiento de datos tal como lo lee el paciente: lo comparten el saludo, el menú fuera de
// horario y el paso desde la llamada, y extraerlo a una función no debía cambiar ni una letra.
const wantWelcome = "Soy *NeuroBot*, tu asistente virtual de *Neuro Electrodiagnóstico*.\n\n" +
	"Antes de continuar, ten en cuenta que al seguir conversando aceptas el tratamiento de tus datos personales " +
	"conforme a nuestra Política de Protección de Datos (Ley 1581 de 2012), disponibles en www.neuroelectrodx.com. " +
	"También podemos usar inteligencia artificial para ayudarte a completar tus datos.\n\n" +
	"Podrás ejercer tus derechos de acceso, rectificación o supresión en cualquier momento."

const voiceTestKey = "nectar:77"

var (
	voiceOpenTime   = time.Date(2026, 3, 16, 10, 0, 0, 0, time.UTC) // lunes 10:00
	voiceClosedTime = time.Date(2026, 3, 16, 22, 0, 0, 0, time.UTC) // lunes 22:00
)

func voiceConfig() *config.Config {
	cfg := sampleConfig()
	cfg.VoiceAgentProvider = config.VoiceAgentTelnyx
	return cfg
}

// voiceMachine es la máquina con los interceptores en el orden de cmd/server; keys recibe cada `accepted`.
func voiceMachine(cfg *config.Config) (m *sm.Machine, keys *[]string) {
	m = sm.NewMachine()
	sm.RegisterInterceptors(m)
	keys = &[]string{}
	m.AddInterceptor(VoiceHandoffInterceptor(cfg, func(_ context.Context, key string) { *keys = append(*keys, key) }))
	m.AddInterceptor(PhotoIntentInterceptor())
	m.AddInterceptor(PhotoStartInterceptor(cfg))
	RegisterGreetingHandlers(m, cfg, nil)
	RegisterPostActionHandlers(m, nil, nil)
	return m, keys
}

func voiceSess(state string) *session.Session {
	s := testSess(state)
	s.PhoneNumber = voiceTestKey
	return s
}

func processAt(t *testing.T, at time.Time, m *sm.Machine, sess *session.Session, msg bird.InboundMessage) *sm.StateResult {
	t.Helper()
	var res *sm.StateResult
	var err error
	withTime(at, func() { res, err = m.Process(context.Background(), sess, msg) })
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func clearsAll(res *sm.StateResult) bool {
	for _, k := range res.ClearCtx {
		if k == "__all__" {
			return true
		}
	}
	return false
}

func TestWelcomeText_UnchangedInGreetingAndOutOfHours(t *testing.T) {
	for _, at := range []time.Time{voiceOpenTime, voiceClosedTime} {
		m, _ := voiceMachine(sampleConfig())
		res := processAt(t, at, m, voiceSess(sm.StateCheckBusinessHours), textM("hola"))
		got := patientReads(res.Messages)
		if len(got) != 1 || !strings.HasPrefix(got[0], wantWelcome+"\n\n") {
			t.Errorf("%s: %q", at, got)
		}
	}
}

func TestIsVoiceHandoff(t *testing.T) {
	image := imageMsg("http://x/y.jpg")
	image.Text = VoiceHandoffButton
	cases := []struct {
		name string
		msg  bird.InboundMessage
		want bool
	}{
		{"payload", postbackM(VoiceHandoffPayload), true},
		{"título pulsado", postbackM(VoiceHandoffButton), true},
		{"título pulsado en mayúsculas", postbackM("SEGUIR CON MI CITA"), true},
		{"título escrito", textM("  seguír con mi cita. "), true},
		{"payload escrito", textM(VoiceHandoffPayload), false},
		{"frase más larga", textM("quiero seguir con mi cita"), false},
		{"pulsación de un menú", postbackM("agendar"), false},
		{"vacío", textM(""), false},
		{"pie de foto", image, false},
	}
	for _, c := range cases {
		if got := IsVoiceHandoff(c.msg); got != c.want {
			t.Errorf("%s: IsVoiceHandoff = %v, quiero %v", c.name, got, c.want)
		}
	}
}

// Sesión nueva o en un menú, en horario: primer paso de agendar, con el aviso de datos y sin contexto viejo.
func TestVoiceHandoff_NewOrMenu_StartsScheduling(t *testing.T) {
	for _, state := range []string{
		sm.StateCheckBusinessHours, sm.StateGreeting, sm.StateMainMenu, sm.StatePostActionMenu,
		sm.StateOutOfHoursMenu, sm.StateFallbackMenu,
	} {
		for _, msg := range []bird.InboundMessage{postbackM(VoiceHandoffButton), textM("seguir con mi cita")} {
			m, keys := voiceMachine(voiceConfig())
			sess := voiceSess(state)
			sess.RetryCount = 2
			sess.SetContext("medication_flow", "1")
			res := processAt(t, voiceOpenTime, m, sess, msg)

			if res.NextState != sm.StateAskClientType || res.UpdateCtx["menu_option"] != "agendar" {
				t.Fatalf("%s: siguiente %s, contexto %v", state, res.NextState, res.UpdateCtx)
			}
			if _, kept := res.UpdateCtx["medication_flow"]; kept || !clearsAll(res) {
				t.Errorf("%s: debe empezar sin contexto viejo: borra %v, pone %v", state, res.ClearCtx, res.UpdateCtx)
			}
			want := []string{wantWelcome + "\n\nSelecciona el tipo de entidad a la que perteneces"}
			if got := patientReads(res.Messages); !reflect.DeepEqual(got, want) {
				t.Errorf("%s: el paciente lee %q", state, got)
			}
			list, ok := res.Messages[len(res.Messages)-1].(*sm.ListMessage)
			if !ok || !reflect.DeepEqual(list.Sections[0].Rows, buildEntityTypeRows()) {
				t.Errorf("%s: falta la lista de entidades", state)
			}
			if sess.RetryCount != 0 {
				t.Errorf("%s: RetryCount = %d", state, sess.RetryCount)
			}
			if !reflect.DeepEqual(*keys, []string{voiceTestKey}) {
				t.Errorf("%s: accepted = %v", state, *keys)
			}
		}
	}
}

// La orden ya enviada se conserva (el bot dijo que no hacía falta reenviarla), salvo tras terminar un trámite. El
// resultado se guarda como lo hace el worker: borrar todo y luego escribir lo nuevo.
func TestVoiceHandoff_KeepsStashedOrder(t *testing.T) {
	const page = "http://x/orden.jpg"
	for _, c := range []struct {
		state, key, value string
		at                time.Time
		keeps             bool
	}{
		{sm.StateCheckBusinessHours, sm.StashedOrderURLsKey, `["` + page + `"]`, voiceOpenTime, true},
		{sm.StateMainMenu, sm.StashedOrderURLsKey, `["` + page + `"]`, voiceOpenTime, true},
		{sm.StateMainMenu, sm.StashedOrderURLsKey, `["` + page + `"]`, voiceClosedTime, true},
		{sm.StateMainMenu, "stashed_order_url", page, voiceOpenTime, true}, // clave legada
		{sm.StateOutOfHoursMenu, sm.StashedOrderURLsKey, `["` + page + `"]`, voiceOpenTime, true},
		{sm.StateFallbackMenu, sm.StashedOrderURLsKey, `["` + page + `"]`, voiceOpenTime, true},
		{sm.StatePostActionMenu, sm.StashedOrderURLsKey, `["` + page + `"]`, voiceOpenTime, false},
	} {
		m, _ := voiceMachine(voiceConfig())
		sess := voiceSess(c.state)
		sess.SetContext(c.key, c.value)
		sess.SetContext("medication_flow", "1")
		res := processAt(t, c.at, m, sess, postbackM(VoiceHandoffButton))

		if !clearsAll(res) {
			t.Fatalf("%s: debe borrar el contexto viejo", c.state)
		}
		mgr := session.NewSessionManager(&testutil.MockSessionRepo{}, 60)
		if err := mgr.ClearAllContext(context.Background(), sess); err != nil {
			t.Fatal(err)
		}
		if err := mgr.SaveState(context.Background(), sess, res.NextState, res.UpdateCtx, nil); err != nil {
			t.Fatal(err)
		}
		if got := len(sm.StashedOrderURLs(sess)) == 1; got != c.keeps {
			t.Errorf("%s: orden guardada = %v, quiero %v", c.state, got, c.keeps)
		}
		if sess.GetContext("medication_flow") != "" {
			t.Errorf("%s: quedó contexto viejo: %v", c.state, sess.Context)
		}
	}
}

// Fuera de horario no se agenda: el menú corto de siempre. El toque cuenta igual: el paciente respondió.
func TestVoiceHandoff_OutOfHours_ShowsUsualMenu(t *testing.T) {
	usual, _ := voiceMachine(voiceConfig())
	want := patientReads(processAt(t, voiceClosedTime, usual, voiceSess(sm.StateCheckBusinessHours), textM("hola")).Messages)

	for _, state := range []string{
		sm.StateCheckBusinessHours, sm.StateMainMenu, sm.StatePostActionMenu, sm.StateOutOfHoursMenu, sm.StateFallbackMenu,
	} {
		m, keys := voiceMachine(voiceConfig())
		res := processAt(t, voiceClosedTime, m, voiceSess(state), postbackM(VoiceHandoffButton))
		if res.NextState != sm.StateOutOfHoursMenu || res.UpdateCtx["menu_option"] != "" {
			t.Errorf("%s: siguiente %s, contexto %v", state, res.NextState, res.UpdateCtx)
		}
		if got := patientReads(res.Messages); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: lee %q, quiero %q", state, got, want)
		}
		if len(*keys) != 1 {
			t.Errorf("%s: accepted = %v", state, *keys)
		}
	}
}

// En mitad de otro trámite no se corta nada: mismo paso, la última pregunta otra vez y sin gastar reintento.
func TestVoiceHandoff_MidStep_RepeatsLastQuestion(t *testing.T) {
	const question = "¿Cuál es tu número de documento?"
	for _, state := range []string{sm.StateAskDocument, sm.StateConfirmBooking, sm.StateAskGestationalWeeks} {
		for _, last := range []struct{ saved, want string }{
			{question, question},
			{"", voiceHandoffContinueText},
			{strings.Repeat("ñ", sm.LastBotMsgMaxRunes), voiceHandoffContinueText}, // recortado: media pregunta
		} {
			m, keys := voiceMachine(voiceConfig())
			sess := voiceSess(state)
			sess.RetryCount = 1
			sess.SetContext(sm.CtxLastBotMsg, last.saved)
			res := processAt(t, voiceOpenTime, m, sess, postbackM(VoiceHandoffButton))

			if res.NextState != state || len(res.ClearCtx) != 0 || len(res.UpdateCtx) != 0 {
				t.Errorf("%s: siguiente %s, borra %v, pone %v", state, res.NextState, res.ClearCtx, res.UpdateCtx)
			}
			if got := patientReads(res.Messages); !reflect.DeepEqual(got, []string{last.want}) {
				t.Errorf("%s: lee %q, quiero %q", state, got, last.want)
			}
			if sess.RetryCount != 1 {
				t.Errorf("%s: gastó un reintento: %d", state, sess.RetryCount)
			}
			if len(*keys) != 1 {
				t.Errorf("%s: accepted = %v", state, *keys)
			}
		}
	}
}

func TestVoiceHandoff_NotIntercepted(t *testing.T) {
	capped := voiceSess(sm.StateFallbackMenu)
	capped.SetContext(sm.CtxEscalationCapped, "1")
	escalated := voiceSess(sm.StateAskDocument)
	escalated.Status = session.StatusEscalated

	cases := []struct {
		name string
		cfg  *config.Config
		sess *session.Session
		msg  bird.InboundMessage
	}{
		{"cortada por el tope", voiceConfig(), capped, postbackM(VoiceHandoffButton)},
		{"sesión escalada", voiceConfig(), escalated, postbackM(VoiceHandoffButton)},
		{"paso ESCALATED", voiceConfig(), voiceSess(sm.StateEscalated), postbackM(VoiceHandoffButton)},
		{"escalando", voiceConfig(), voiceSess(sm.StateEscalateToAgent), postbackM(VoiceHandoffButton)},
		{"terminada", voiceConfig(), voiceSess(sm.StateTerminated), postbackM(VoiceHandoffButton)},
		{"otro botón", voiceConfig(), voiceSess(sm.StateMainMenu), postbackM("agendar")},
		{"otro texto", voiceConfig(), voiceSess(sm.StateMainMenu), textM("hola")},
		{"agente de voz apagado", sampleConfig(), voiceSess(sm.StateMainMenu), postbackM(VoiceHandoffButton)},
	}
	for _, c := range cases {
		called := false
		_, ok := VoiceHandoffInterceptor(c.cfg, func(context.Context, string) { called = true })(context.Background(), c.sess, c.msg)
		if ok || called {
			t.Errorf("%s: interceptó=%v, accepted=%v", c.name, ok, called)
		}
	}
}

// Con el agente de voz apagado la máquina responde lo mismo con y sin el interceptor registrado.
func TestVoiceHandoff_ProviderOff_SameAsToday(t *testing.T) {
	cfg := sampleConfig()
	for _, state := range []string{sm.StateCheckBusinessHours, sm.StateMainMenu, sm.StateFallbackMenu} {
		for _, msg := range []bird.InboundMessage{postbackM(VoiceHandoffButton), textM(VoiceHandoffButton)} {
			today := sm.NewMachine()
			sm.RegisterInterceptors(today)
			RegisterGreetingHandlers(today, cfg, nil)
			RegisterPostActionHandlers(today, nil, nil)
			with, keys := voiceMachine(cfg)

			want := processAt(t, voiceOpenTime, today, voiceSess(state), msg)
			got := processAt(t, voiceOpenTime, with, voiceSess(state), msg)
			if !reflect.DeepEqual(got, want) || len(*keys) != 0 {
				t.Errorf("%s: cambió con el agente apagado: %+v, quiero %+v", state, got, want)
			}
		}
	}
}

// activeRecovery es una recuperación IA en curso que se queda con todo texto libre.
type activeRecovery struct{ fakeRecovery }

func (*activeRecovery) Active(*session.Session) bool { return true }
func (*activeRecovery) Handle(_ context.Context, sess *session.Session, _ bird.InboundMessage) (*sm.StateResult, bool) {
	return sm.NewResult(sess.CurrentState).WithText("ia"), true
}

// Con la recuperación IA activa la pulsación llega igual; el título ESCRITO se lo queda la recuperación, que va
// antes en la cadena (como con cualquier texto libre).
func TestVoiceHandoff_DuringAIRecovery(t *testing.T) {
	for _, c := range []struct {
		msg  bird.InboundMessage
		want string
		keys int
	}{
		{postbackM(VoiceHandoffButton), "¿Cuál es tu documento?", 1},
		{textM(VoiceHandoffButton), "ia", 0},
	} {
		m, keys := voiceMachine(voiceConfig())
		m.SetRecoveryCoordinator(&activeRecovery{})
		sess := voiceSess(sm.StateAskDocument)
		sess.SetContext(sm.CtxLastBotMsg, "¿Cuál es tu documento?")
		res := processAt(t, voiceOpenTime, m, sess, c.msg)
		if got := patientReads(res.Messages); !reflect.DeepEqual(got, []string{c.want}) || len(*keys) != c.keys {
			t.Errorf("postback=%v: lee %q, accepted %v", c.msg.IsPostback, got, *keys)
		}
	}
}

type fakeHandoffAcceptor struct {
	ok   bool
	err  error
	keys []string
}

func (f *fakeHandoffAcceptor) AcceptHandoff(_ context.Context, key string, _ time.Time) (bool, error) {
	f.keys = append(f.keys, key)
	return f.ok, f.err
}

func TestVoiceHandoffAccepted_EmitsOnlyWhenMarked(t *testing.T) {
	cases := []struct {
		name  string
		repo  fakeHandoffAcceptor
		key   string
		calls int
		event bool
	}{
		{"marcado", fakeHandoffAcceptor{ok: true}, voiceTestKey, 1, true},
		{"ya aceptado o sin envío", fakeHandoffAcceptor{}, voiceTestKey, 1, false},
		{"BD caída", fakeHandoffAcceptor{err: errors.New("bd caída")}, voiceTestKey, 1, false},
		{"sesión de Bird", fakeHandoffAcceptor{ok: true}, "+573000000000", 0, false}, // su clave es el teléfono
	}
	for _, c := range cases {
		sink := captureFlowEvents(t, func() { VoiceHandoffAccepted(&c.repo)(context.Background(), c.key) })
		got := 0
		for _, e := range sink {
			if e.Flow == "voz" && e.Step == "handoff_accepted" {
				got++
			}
		}
		if len(c.repo.keys) != c.calls || (got == 1) != c.event {
			t.Errorf("%s: llamadas %v, eventos %d", c.name, c.repo.keys, got)
		}
	}
}

type voiceFlowSink struct{ events []domain.FlowEvent }

func (s *voiceFlowSink) InsertBatch(_ context.Context, evs []domain.FlowEvent) error {
	s.events = append(s.events, evs...)
	return nil
}

// captureFlowEvents corre fn con un tracer en memoria y devuelve lo emitido (Start vacía el búfer al cancelar).
func captureFlowEvents(t *testing.T, fn func()) []domain.FlowEvent {
	t.Helper()
	sink := &voiceFlowSink{}
	tr := observability.New(sink, observability.LvFull)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { tr.Start(ctx); close(done) }()
	observability.Init(tr)
	defer observability.Init(nil)
	fn()
	cancel()
	<-done
	return sink.events
}
