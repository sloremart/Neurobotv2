package aiagent

import (
	"context"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/llm/llmtest"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// ModelFor: una duda de la orden va al modelo de las dudas de la orden; los demás motivos, y todos
// si ese modelo está vacío, al de la conversación.
func TestConfig_ModelFor(t *testing.T) {
	cfg := Config{Model: "modelo-base", OrderChatModel: "modelo-orden"}
	for _, reason := range orderReasons {
		if got := cfg.ModelFor(reason); got != "modelo-orden" {
			t.Errorf("%s: %q", reason, got)
		}
	}
	for _, reason := range []string{"max_reintentos", sm.EscalationReasonPatientAsked, "siau", ""} {
		if got := cfg.ModelFor(reason); got != "modelo-base" {
			t.Errorf("%s: %q", reason, got)
		}
	}
	cfg.OrderChatModel = ""
	if got := cfg.ModelFor("cups_posible_mala_lectura"); got != "modelo-base" {
		t.Errorf("vacío = el de la conversación: %q", got)
	}
}

func routingAgent(model llm.Client) *Agent {
	cfg := testConfig()
	cfg.OrderChatModel = "modelo-orden"
	return New(cfg, model, &fakePorts{}, &fakeStore{})
}

func modelsOf(reqs []llm.Request) []string {
	out := make([]string, 0, len(reqs))
	for _, r := range reqs {
		out = append(out, r.Model)
	}
	return out
}

// Una conversación por una duda de la orden usa el modelo de las dudas de la orden en la entrada, en
// cada vuelta de acciones del mismo turno (el pensamiento devuelto no cambia de modelo) y en los
// turnos siguientes; una por otro motivo, el de siempre.
func TestModelRouting_ByReasonAndKeptAcrossTurns(t *testing.T) {
	for _, tc := range []struct {
		reason, want string
	}{
		{"cups_posible_mala_lectura", "modelo-orden"},
		{"max_reintentos", "modelo-prueba"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			fake := &llmtest.Fake{Responses: []llm.Response{
				// Entrada: una vuelta de acciones (ver_menu_de_retorno) y luego texto.
				toolCall(actionReturnMenu, `{}`),
				{Text: "¿Me confirmas el dato?"},
				// Turno siguiente.
				{Text: "Gracias, sigo con eso."},
			}}
			a := routingAgent(fake)
			sess := &session.Session{ID: "sess-1", PhoneNumber: "nectar:42", CurrentState: sm.StateEscalateToAgent}
			r, err := a.Enter(context.Background(), sess, sm.AIAgentEntry{Reason: tc.reason, Step: testStep}, textMsg("hola"))
			if err != nil || r.NextState != sm.StateAIAgent {
				t.Fatalf("entrada: %v %+v", err, r)
			}
			// El turno siguiente lee la estancia guardada (como el worker tras persistir).
			next := agentSession(tc.reason)
			for k, v := range r.UpdateCtx {
				next.SetContext(k, v)
			}
			if _, err := a.Turn(context.Background(), next, textMsg("sí")); err != nil {
				t.Fatal(err)
			}
			got := modelsOf(fake.Requests)
			if len(got) != 3 {
				t.Fatalf("llamadas = %v", got)
			}
			for i, m := range got {
				if m != tc.want {
					t.Fatalf("llamada %d con %q, quiero %q (todas: %v)", i, m, tc.want, got)
				}
			}
		})
	}
}
