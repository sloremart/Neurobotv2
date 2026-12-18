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

func postbackMsg(payload string) bird.InboundMessage {
	return bird.InboundMessage{
		ID: "m-1", Phone: "nectar:42", MessageType: "postback",
		IsPostback: true, PostbackPayload: payload, Text: payload,
	}
}

// TestPatientText_PostbackNeverShowsPayload: el id interno de un botón no es texto del paciente; el
// modelo lo leía como un mensaje confuso («tu mensaje no me quedó claro»).
func TestPatientText_PostbackNeverShowsPayload(t *testing.T) {
	cases := map[string]string{
		sm.AIAgentChoicePayloadAsk:    "[el paciente eligió hablar con el asistente virtual]",
		sm.AIAgentChoicePayloadRetake: "[el paciente eligió hablar con el asistente virtual]",
		"hablar_agente":               "[el paciente pulsó un botón]",
		"":                            "[el paciente pulsó un botón]",
	}
	for payload, want := range cases {
		if got := patientText(postbackMsg(payload)); got != want {
			t.Errorf("patientText(%q) = %q, quiero %q", payload, got, want)
		}
	}
	if got := patientText(textMsg("retake_ai_agent")); got != "retake_ai_agent" {
		t.Errorf("un texto escrito se conserva: %q", got)
	}
}

// TestEnter_ChoiceButtonReachesModelAsChoice: entrar por «Asistente virtual» le llega al modelo como
// la elección del paciente, nunca como el id del botón.
func TestEnter_ChoiceButtonReachesModelAsChoice(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{{Text: "Cuéntame, ¿en qué te ayudo?"}}}
	a, _, _ := newTestAgent(fake)
	sess := &session.Session{ID: "sess-1", PhoneNumber: "nectar:42", CurrentState: sm.StateEscalationRetake}

	if _, err := a.Enter(context.Background(), sess, sm.AIAgentEntry{Reason: "max_reintentos", Step: testStep},
		postbackMsg(sm.AIAgentChoicePayloadRetake)); err != nil {
		t.Fatal(err)
	}
	all := requestText(fake.Requests[0])
	if strings.Contains(all, sm.AIAgentChoicePayloadRetake) {
		t.Fatalf("el id del botón llegó al modelo: %s", all)
	}
	if !strings.Contains(all, "eligió hablar con el asistente virtual") {
		t.Fatalf("la elección no llegó al modelo: %s", all)
	}
}
