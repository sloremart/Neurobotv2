package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Estos tests NO corrigen nada: DOCUMENTAN el texto que hoy recibe el paciente cuando una ruta
// escala llevando EscalationNoticeText y el auto-chain la lleva a un handler que NO escala.
// El aviso viaja como mensaje del resultado previo y machine.go lo antepone
// (`autoResult.Messages = append(prevMessages, autoResult.Messages...)`), así que el coalescer
// lo funde con el texto del destino: el paciente lee una promesa y su desmentido en un solo globo.
//
// Se ejecutan sobre el mismo camino que producción: handler real → auto-chain real → CoalesceMessages.

// stuckState simula un estado interactivo que agota reintentos (el patrón de helpers.go:57/120/146).
const stuckState = "TEST_STUCK_STATE"

// patientReads devuelve lo que el paciente ve de verdad: los mensajes del turno ya coalescidos.
func patientReads(msgs []sm.OutboundMessage) []string {
	out := []string{}
	for _, m := range sm.CoalesceMessages(msgs) {
		switch v := m.(type) {
		case *sm.TextMessage:
			out = append(out, v.Text)
		case *sm.ButtonMessage:
			out = append(out, v.Text)
		case *sm.ListMessage:
			out = append(out, v.Body)
		}
	}
	return out
}

// noAgentsServer: Bird sin agentes activos → el gate de escalateHandler bloquea.
func noAgentsServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/workspaces/ws-test/agents" {
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"results":[]}`))
			return
		}
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"id":"ok"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// agentsAvailableServer: Bird con un asesor disponible → el gate deja escalar.
func agentsAvailableServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/workspaces/ws-test/agents":
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"results":[{"id":"agent-1","displayName":"A","teams":[{"id":"team-fallback","name":"CC"}],"availability":{"status":"active","activity":"available"},"rootItemAssignedCount":0}]}`))
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/search/feed-items"):
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"results":[{"id":"fi-conv-test","feedId":"channel:ch-test","closed":false}]}`))
		default:
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"id":"msg-ok"}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// El caso que el equipo de hdg-bot pidió provocar: reintentos agotados + gate sin asesores.
func TestNoticeContradiction_RetriesExhausted_GateBlocks(t *testing.T) {
	srv := noAgentsServer(t)

	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(srv.URL), testEscalationConfig(), nil)
	// Estado que agota reintentos exactamente como los helpers de producción.
	m.Register(stuckState, func(_ context.Context, s *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		return sm.ValidateWithRetry(s, msg.Text, func(string) bool { return false }, "Dato inválido, intenta de nuevo."), nil
	})

	sess := testSess(stuckState)
	sess.ConversationID = "conv-test"
	sess.RetryCount = 2 // el siguiente fallo es el tercero → escala

	result, err := m.Process(context.Background(), sess, textM("dato que no valida"))
	if err != nil {
		t.Fatal(err)
	}

	reads := patientReads(result.Messages)
	t.Logf("MENSAJES COBRADOS: %d", len(reads))
	for i, r := range reads {
		t.Logf("--- mensaje %d ---\n%s", i+1, r)
	}

	joined := strings.Join(reads, "\n@@@\n")
	promete := strings.Contains(joined, "Te voy a conectar con un agente")
	desmiente := strings.Contains(joined, "no hay asesores disponibles")
	// A1 (prueba e2e 2026-11-30): si el gate desvía no hay escalación, así que el aviso genérico de
	// conexión no sale; solo el desvío.
	if promete || !desmiente {
		t.Fatalf("con el desvío sin asesores el paciente no debe leer la promesa de agente: %s", joined)
	}
}

// ¿El aviso CUESTA un mensaje? El documento de hdg-bot supone que sí ("es un mensaje entero"),
// porque en los cuatro sitios es el único texto del resultado. Este test mide el coste REAL en el
// camino en que la escalación SÍ ocurre: si el coalescer lo funde con lo que produce el handler de
// escalación, quitarlo no ahorra ningún envío.
func TestNoticeCost_SuccessfulEscalation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/workspaces/ws-test/agents":
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"results":[{"id":"agent-1","displayName":"A","teams":[{"id":"team-fallback","name":"CC"}],"availability":{"status":"active","activity":"available"},"rootItemAssignedCount":0}]}`))
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/search/feed-items"):
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"results":[{"id":"fi-conv-test","feedId":"channel:ch-test","closed":false}]}`))
		default:
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"id":"msg-ok"}`))
		}
	}))
	defer srv.Close()

	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(srv.URL), testEscalationConfig(), nil)
	m.Register(stuckState, func(_ context.Context, s *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		return sm.ValidateWithRetry(s, msg.Text, func(string) bool { return false }, "Dato inválido."), nil
	})

	sess := testSess(stuckState)
	sess.ConversationID = "conv-test"
	sess.RetryCount = 2

	result, err := m.Process(context.Background(), sess, textM("dato que no valida"))
	if err != nil {
		t.Fatal(err)
	}

	conAviso := patientReads(result.Messages)
	// Mismo turno, pero SIN el aviso: es lo que se enviaría si se aplicara la propuesta del §1.
	sinAviso := []sm.OutboundMessage{}
	for _, msg := range result.Messages {
		if tm, ok := msg.(*sm.TextMessage); ok && tm.Text == sm.EscalationNoticeText {
			continue
		}
		sinAviso = append(sinAviso, msg)
	}
	sinAvisoReads := patientReads(sinAviso)

	t.Logf("con aviso: %d envío(s) cobrado(s)", len(conAviso))
	for i, r := range conAviso {
		t.Logf("  [%d] %s", i+1, r)
	}
	t.Logf("sin aviso: %d envío(s) cobrado(s)", len(sinAvisoReads))

	// Medido: en la escalación que SÍ ocurre el aviso es el único texto del turno → quitarlo ahorra
	// un envío entero. (En el camino del gate, en cambio, el coalescer ya lo funde: ahorro cero.)
	if len(conAviso) != 1 || len(sinAvisoReads) != 0 {
		t.Fatalf("coste del aviso cambiado: con=%d sin=%d (esperado 1 y 0)", len(conAviso), len(sinAvisoReads))
	}
}

// fakeRecovery simula la capa de recuperación IA arrancando y devolviendo su mensaje aclaratorio,
// que es lo que hace en producción 68 veces / 7d (flow_events recuperacion/ai_recovery_started).
type fakeRecovery struct{ clarify string }

func (f *fakeRecovery) Active(*session.Session) bool { return false }
func (f *fakeRecovery) Handle(context.Context, *session.Session, bird.InboundMessage) (*sm.StateResult, bool) {
	return nil, false
}

func (f *fakeRecovery) TryStart(_ context.Context, _ *session.Session, _ bird.InboundMessage, blockedState string) (*sm.StateResult, bool) {
	return sm.NewResult(blockedState).WithText(f.clarify), true
}

// La contradicción NO se limita al gate: cuando la recuperación IA arranca, el paciente ya leyó la
// promesa de agente y a continuación el bot sigue preguntándole. Es el camino MÁS frecuente
// (ai_recovery_started 68/7d frente a los ai_failed 16/7d que sí acaban en agente).
func TestNoticeContradiction_AIRecoveryStarts(t *testing.T) {
	srv := noAgentsServer(t)

	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(srv.URL), testEscalationConfig(), nil)
	m.SetRecoveryCoordinator(&fakeRecovery{clarify: "Para continuar, ¿me confirmas tu número de documento?"})
	m.Register(stuckState, func(_ context.Context, s *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		return sm.ValidateWithRetry(s, msg.Text, func(string) bool { return false }, "Dato inválido."), nil
	})

	sess := testSess(stuckState)
	sess.ConversationID = "conv-test"
	sess.RetryCount = 2

	result, err := m.Process(context.Background(), sess, textM("dato que no valida"))
	if err != nil {
		t.Fatal(err)
	}

	reads := patientReads(result.Messages)
	for i, r := range reads {
		t.Logf("--- mensaje %d ---\n%s", i+1, r)
	}
	joined := strings.Join(reads, "\n")
	// N19 (prueba e2e 2026-11-30): si la IA toma el caso no hay escalación, así que el aviso de agente
	// no sale; solo la aclaración.
	if strings.Contains(joined, "Te voy a conectar con un agente") || !strings.Contains(joined, "confirmas tu número de documento") {
		t.Fatalf("con la IA al mando solo sale la aclaración, sin promesa de agente: %s", joined)
	}
}

// N19 en Néctar: el aviso no se adelanta antes de que la IA decida. Si la IA toma el caso, el gancho
// de pre-envío no se llama; si la IA no actúa y se escala, el aviso sale ANTES del escalate.
func TestNoticeDeferred_UntilRecoveryDecides(t *testing.T) {
	for _, tc := range []struct {
		name      string
		recovery  sm.RecoveryCoordinator
		wantFlush bool
	}{
		{"la IA toma el caso", &fakeRecovery{clarify: "¿Me confirmas tu número de documento?"}, false},
		{"la IA no actúa y no hay asesores", decliningRecovery{}, false},
		{"la IA no actúa y hay asesores", decliningRecovery{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := noAgentsServer(t)
			if tc.name == "la IA no actúa y hay asesores" {
				srv = agentsAvailableServer(t)
			}
			m := sm.NewMachine()
			RegisterEscalationHandlers(m, bird.NewClientForTest(srv.URL), testEscalationConfig(), nil)
			m.SetRecoveryCoordinator(tc.recovery)
			flushed := 0
			m.SetPreEscalationFlush(func(context.Context, *session.Session, []sm.OutboundMessage) bool {
				flushed++
				return true
			})
			m.Register(stuckState, func(_ context.Context, s *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
				return sm.ValidateWithRetry(s, msg.Text, func(string) bool { return false }, "Dato inválido."), nil
			})
			sess := testSess(stuckState)
			sess.ConversationID = "conv-test"
			sess.RetryCount = 2
			if _, err := m.Process(context.Background(), sess, textM("dato que no valida")); err != nil {
				t.Fatal(err)
			}
			if got := flushed == 1; got != tc.wantFlush {
				t.Fatalf("pre-envío del aviso: llamado %d veces, esperado=%v", flushed, tc.wantFlush)
			}
		})
	}
}

// decliningRecovery es la capa de IA que no toma el caso (estado sin opt-in, error del modelo…).
type decliningRecovery struct{}

func (decliningRecovery) Active(*session.Session) bool { return false }
func (decliningRecovery) Handle(context.Context, *session.Session, bird.InboundMessage) (*sm.StateResult, bool) {
	return nil, false
}

func (decliningRecovery) TryStart(context.Context, *session.Session, bird.InboundMessage, string) (*sm.StateResult, bool) {
	return nil, false
}

// N21: una escalación DESVIADA («no hay asesores») suelta también el estado de la recuperación IA. Si
// no, al volver al menú el siguiente mensaje del paciente contaba como otro intento de la IA y
// escalaba al primero con «El bot no logró entender sus respuestas».
func TestDivertedEscalation_ClearsRecoveryState(t *testing.T) {
	srv := noAgentsServer(t)
	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(srv.URL), testEscalationConfig(), nil)
	m.SetRecoveryCoordinator(decliningRecovery{})
	sess := testSess(sm.StateEscalateToAgent)
	sess.ConversationID = "conv-test"
	sess.Context["ai_recovery_active"] = stuckState
	sess.Context["ai_recovery_attempts"] = "2"
	res, err := m.Process(context.Background(), sess, textM("xyz"))
	if err != nil {
		t.Fatal(err)
	}
	cleared := map[string]bool{}
	for _, k := range res.ClearCtx {
		cleared[k] = true
	}
	if !cleared["ai_recovery_active"] || !cleared["ai_recovery_attempts"] {
		t.Fatalf("el desvío debe soltar la recuperación IA: ClearCtx=%v next=%s", res.ClearCtx, res.NextState)
	}
}

// A1 (cruce de la 2.ª vuelta): un desvío devuelve al paciente al menú, así que las marcas «ya le
// pregunté» de los pasos de botones (_prompted_*) se sueltan. Si no, al volver al paso la primera
// entrada contaba como un intento gastado. En la salida ENTREGADA y en la de la IA se conservan: el
// dato que devuelve el asesor o la IA se inyecta en ese paso y la marca le dice que ya preguntó.
func TestDivertedEscalation_ClearsPromptedFlags(t *testing.T) {
	r := escalationDiverted(sm.StateAskGestationalWeeks, "", sm.NewResult(sm.StateMainMenu))
	for _, k := range promptedFlags {
		if !hasClear(r, k) {
			t.Errorf("el desvío debe soltar %q", k)
		}
	}
	if hasClear(escalationExit(sm.NewResult(sm.StateEscalated)), "_prompted_weeks") {
		t.Error("la salida entregada conserva las marcas")
	}
	for _, want := range []string{"_prompted_weeks", "_prompted_contrast", "_prompted_pregnancy", "_prompted_sedation", "_prompted_has_order"} {
		if !slices.Contains(promptedFlags, want) {
			t.Errorf("falta %q en promptedFlags", want)
		}
	}
}

// R4.7 (pruebas del flujo completo, 2026-11-30): un paso con texto propio de escalación (póliza,
// SOAT, estudio de sueño, orden sin procedimientos…) que el gate desvía por falta de asesores ya no
// promete un agente: queda la explicación del paso y el aviso de «no hay asesores».
func TestNoticeContradiction_StepOwnEscalationTextOnDivert(t *testing.T) {
	srv := noAgentsServer(t)
	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(srv.URL), testEscalationConfig(), nil)
	m.Register(stuckState, func(context.Context, *session.Session, bird.InboundMessage) (*sm.StateResult, error) {
		return sm.NewResult(sm.StateEscalateToAgent).
			WithEscalationText("Las citas con *póliza de seguro o SOAT* requieren coordinación especial con nuestra área de seguros.",
				"Te voy a comunicar con uno de nuestros agentes para ayudarte. 🙏").
			WithContext(sm.CtxEscalationReason, sm.EscalationReasonPolicy), nil
	})
	sess := testSess(stuckState)
	sess.ConversationID = "conv-test"
	res, err := m.Process(context.Background(), sess, textM("POLIZA"))
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(patientReads(res.Messages), "\n")
	if strings.Contains(joined, "Te voy a comunicar") || !strings.Contains(joined, "área de seguros") || !strings.Contains(joined, "no hay asesores disponibles") {
		t.Fatalf("debe quedar la explicación y el desvío, sin la promesa: %s", joined)
	}
}

// Ningún texto propio de escalación de los pasos lleva la promesa de agente PEGADA a su explicación
// (en un WithText, una constante o un ayudante): si lo hiciera, un desvío sin asesores la dejaría
// contradiciendo el aviso. La promesa va sola, como segundo argumento de WithEscalationText (o en una
// constante que empieza por ella), así que todo texto que la contenga debe EMPEZAR por ella.
func TestNoUnmarkedAgentPromiseInHandlers(t *testing.T) {
	phrases := `(Te voy a comunicar|Te comunicaremos|Te voy a conectar|Te conecto|Te comunico con|Te comunicamos con|En un momento un asesor|En un momento uno de nuestros asesores|Un asesor la revisará)`
	literal := regexp.MustCompile(`"([^"\n]*` + phrases + `[^"\n]*)"`)
	startsWithPromise := regexp.MustCompile(`^` + phrases)
	pureWithText := regexp.MustCompile(`WithText\("` + phrases)
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if pureWithText.MatchString(line) {
				t.Errorf("%s:%d promesa de agente en WithText: usar WithEscalationText", f, i+1)
			}
			for _, m := range literal.FindAllStringSubmatch(line, -1) {
				if !startsWithPromise.MatchString(m[1]) {
					t.Errorf("%s:%d promesa pegada a la explicación: separarla con WithEscalationText", f, i+1)
				}
			}
		}
	}
}

// Menor de las pruebas del flujo completo (2026-11-30): dentro del horario, sin asesores conectados,
// el desvío decía «Te atendemos en horario de L-V…», que suena a fuera de horario. Dentro del horario
// pide volver a escribir en unos minutos; el texto con el horario queda para fuera de horario.
func TestNoAgentsWithinHours_DoesNotSoundOutOfHours(t *testing.T) {
	srv := noAgentsServer(t)
	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(srv.URL), testEscalationConfig(), nil)
	m.Register(stuckState, func(_ context.Context, s *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		return sm.ValidateWithRetry(s, msg.Text, func(string) bool { return false }, "Dato inválido."), nil
	})
	sess := testSess(stuckState)
	sess.ConversationID = "conv-test"
	sess.RetryCount = 2
	res, err := m.Process(context.Background(), sess, textM("x"))
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(patientReads(res.Messages), "\n")
	if !strings.Contains(joined, "no hay asesores disponibles") || strings.Contains(joined, "Te atendemos en horario") {
		t.Fatalf("dentro del horario no debe sonar a fuera de horario: %s", joined)
	}
}

// M2 de la revisión final: con AI_RECOVERY_ENABLED=false (sin capa de IA) el aviso de escalación
// salía por el pre-envío ANTES de mirar si hay asesores; sin asesores el paciente leía la promesa y
// luego «no hay asesores». Espera al gate como con la IA.
func TestPreEscalationFlush_WithoutRecoveryWaitsForTheGate(t *testing.T) {
	for _, tc := range []struct {
		name      string
		agents    bool
		wantFlush bool
	}{
		{"sin asesores", false, false},
		{"con asesores", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := noAgentsServer(t)
			if tc.agents {
				srv = agentsAvailableServer(t)
			}
			m := sm.NewMachine()
			RegisterEscalationHandlers(m, bird.NewClientForTest(srv.URL), testEscalationConfig(), nil)
			flushed := 0
			m.SetPreEscalationFlush(func(context.Context, *session.Session, []sm.OutboundMessage) bool {
				flushed++
				return true
			})
			m.Register(stuckState, func(_ context.Context, s *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
				return sm.ValidateWithRetry(s, msg.Text, func(string) bool { return false }, "Dato inválido."), nil
			})
			sess := testSess(stuckState)
			sess.ConversationID = "conv-test"
			sess.RetryCount = 2
			if _, err := m.Process(context.Background(), sess, textM("dato que no valida")); err != nil {
				t.Fatal(err)
			}
			if got := flushed == 1; got != tc.wantFlush {
				t.Fatalf("pre-envío del aviso: llamado %d veces, esperado=%v", flushed, tc.wantFlush)
			}
		})
	}
}
