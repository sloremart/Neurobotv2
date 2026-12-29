package aiagent

import (
	"context"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/llm/llmtest"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

const resonanceQuestion = "Busco una resonancia, ¿ustedes la toman y qué costo tiene?"

func applyResult(sess *session.Session, r *sm.StateResult) {
	for _, k := range r.ClearCtx {
		delete(sess.Context, k)
	}
	for k, v := range r.UpdateCtx {
		sess.SetContext(k, v)
	}
	sess.CurrentState = r.NextState
}

// Quien vuelve al asistente en la misma sesión ya leyó la presentación (caso 5795: la leyó tres veces en un
// minuto). Si entretanto lo atendió una persona, sale otra vez: debe saber que ya no habla con ella.
func TestEnter_PresentsOncePerSession(t *testing.T) {
	a, _, _ := newTestAgent(&llmtest.Fake{Responses: []llm.Response{{Text: "¿Qué necesitas?"}, {Text: "Te escucho."}, {Text: "Hola de nuevo."}}})
	sess := &session.Session{ID: "s", PhoneNumber: "nectar:42"}
	enter := func() []string {
		r, err := a.Enter(context.Background(), sess, sm.AIAgentEntry{Reason: "max_reintentos", Step: testStep}, textMsg("hola"))
		if err != nil {
			t.Fatal(err)
		}
		applyResult(sess, r)
		for _, m := range r.Messages { // el worker lo anota al enviarla
			if tm, ok := m.(*sm.TextMessage); ok && tm.Presents {
				sess.SetContext(sm.CtxAIAgentPresented, "1")
			}
		}
		for _, k := range sm.AIAgentFlowKeys() { // sale del asistente
			delete(sess.Context, k)
		}
		return assistantTexts(t, r)
	}
	if got := enter(); len(got) != 2 || got[0] != PresentationText {
		t.Fatalf("primera entrada: %q", got)
	}
	if got := enter(); len(got) != 1 || got[0] == PresentationText {
		t.Fatalf("segunda entrada: %q", got)
	}
	for _, k := range session.AIAgentMemoryKeys {
		delete(sess.Context, k)
	}
	if got := enter(); len(got) != 2 {
		t.Fatalf("tras una persona se presenta otra vez: %q", got)
	}
}

// Lo que el paciente escribió en el menú y el menú no entendió llega al asistente, antes del botón, y se usa una vez.
func TestEnter_SeesWhatTheMenuDidNotUnderstand(t *testing.T) {
	for step, seen := range map[string]bool{sm.StateMainMenu: true, sm.StateOutOfHoursMenu: true, testStep: false} {
		fake := &llmtest.Fake{Responses: []llm.Response{{Text: "Paso tu caso."}}}
		a, _, store := newTestAgent(fake)
		sess := &session.Session{ID: "s", PhoneNumber: "nectar:42"}
		sess.SetContext(sm.CtxLastBotMsg, "Por favor selecciona una opción del menú.")
		sess.SetContext(sm.CtxMenuUnread, resonanceQuestion)
		r, err := a.Enter(context.Background(), sess, sm.AIAgentEntry{Reason: "max_reintentos", Step: step},
			bird.InboundMessage{ID: "m", Phone: "nectar:42", IsPostback: true, PostbackPayload: "siau"})
		if err != nil {
			t.Fatal(err)
		}
		got := requestText(fake.Requests[0])
		question, button := strings.Index(got, resonanceQuestion), strings.Index(got, "pulsó un botón")
		if (question >= 0) != seen || seen && question > button {
			t.Errorf("%s: pregunta en %d, botón en %d\n%s", step, question, button, got)
		}
		if strings.Contains(strings.Join(store.messages, "\n"), resonanceQuestion) != seen {
			t.Errorf("%s: la bitácora debe decir lo mismo que ve el modelo: %q", step, store.messages)
		}
		if !clears(r, sm.CtxMenuUnread) {
			t.Errorf("%s: se usa una sola vez", step)
		}
	}
}
