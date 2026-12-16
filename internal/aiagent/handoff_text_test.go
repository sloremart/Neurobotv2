package aiagent

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/llm/llmtest"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// handOffWithText es pasar_a_persona con una frase del modelo en el mismo turno.
func handOffWithText(text string) llm.Response {
	return llm.Response{
		Text:      text,
		ToolCalls: []llm.ToolCall{{ID: "c-h", Name: actionHandOff, Args: json.RawMessage(`{"resumen":"pregunta médica"}`)}},
	}
}

// La frase del modelo antes de pasar a persona (p. ej. la de la pregunta médica) llega al paciente,
// firmada y ANTES del aviso de la escalación.
func TestHandOff_SendsModelSentenceBeforeNotice(t *testing.T) {
	const sentence = "Eso debes preguntárselo a tu médico; si es urgente, ve a urgencias."
	a, _, _ := newTestAgent(&llmtest.Fake{Responses: []llm.Response{handOffWithText(sentence)}})
	r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("¿puedo tomar ibuprofeno?"))
	if err != nil {
		t.Fatal(err)
	}
	assertHandOff(t, r, "max_reintentos")
	if len(r.Messages) != 2 {
		t.Fatalf("mensajes = %#v", r.Messages)
	}
	first, ok := r.Messages[0].(*sm.TextMessage)
	if !ok || first.Text != sentence || first.Author != sm.AuthorAssistant {
		t.Fatalf("primero = %#v", r.Messages[0])
	}
	second, ok := r.Messages[1].(*sm.TextMessage)
	if !ok || second.Author != "" || second.AgentPromise != sm.EscalationNoticeText {
		t.Fatalf("segundo debe ser el aviso de la escalación: %#v", r.Messages[1])
	}
}

// Una frase que el guard rechaza (o vacía) no se envía: el pase a persona sigue como siempre.
func TestHandOff_GuardRejectedSentenceIsNotSent(t *testing.T) {
	for _, text := range []string{"Escríbenos a citas@ejemplo.com", "Llama al 3001234567", ""} {
		a, _, _ := newTestAgent(&llmtest.Fake{Responses: []llm.Response{handOffWithText(text)}})
		r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("ayuda"))
		if err != nil {
			t.Fatal(err)
		}
		assertHandOff(t, r, "max_reintentos")
		if len(r.Messages) != 1 || len(assistantTexts(t, r)) != 0 {
			t.Fatalf("%q: mensajes = %#v", text, r.Messages)
		}
	}
}
