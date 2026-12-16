package aiagent

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/llm/llmtest"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// narration es texto que el modelo escribe junto a una acción para sí mismo (en el banco salió en
// inglés y en tercera persona): nunca debe llegar al paciente.
const narration = "The patient is directly asking for an advisor, so I'll hand them to a person."

// actionWithText es una acción con texto libre del modelo en el mismo turno.
func actionWithText(name, text, args string) llm.Response {
	return llm.Response{
		Text:      text,
		ToolCalls: []llm.ToolCall{{ID: "c-" + name, Name: name, Args: json.RawMessage(args)}},
	}
}

// La frase para el paciente va en «mensaje» de pasar_a_persona: sale firmada y ANTES del aviso de la
// escalación; el texto libre que acompaña la acción no sale.
func TestHandOff_SendsMessageFieldBeforeNotice(t *testing.T) {
	const sentence = "Eso debes preguntárselo a tu médico; si es urgente, ve a urgencias."
	args := `{"resumen":"pregunta médica","mensaje":"` + sentence + `"}`
	a, _, _ := newTestAgent(&llmtest.Fake{Responses: []llm.Response{actionWithText(actionHandOff, narration, args)}})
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

// Sin «mensaje», el texto libre junto a pasar_a_persona no sale: solo el aviso de la escalación.
func TestHandOff_FreeTextIsNeverSent(t *testing.T) {
	a, _, _ := newTestAgent(&llmtest.Fake{Responses: []llm.Response{
		actionWithText(actionHandOff, narration, `{"resumen":"pide asesor"}`),
	}})
	r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("no entiendo qué hacer"))
	if err != nil {
		t.Fatal(err)
	}
	assertHandOff(t, r, "max_reintentos")
	if len(r.Messages) != 1 || len(assistantTexts(t, r)) != 0 {
		t.Fatalf("mensajes = %#v", r.Messages)
	}
}

// Un «mensaje» que el guard rechaza (o vacío) no se envía: el pase a persona sigue como siempre.
func TestHandOff_GuardRejectedMessageIsNotSent(t *testing.T) {
	for _, msg := range []string{"Escríbenos a citas@ejemplo.com", "Llama al 3001234567", ""} {
		args, _ := json.Marshal(map[string]string{"resumen": "x", "mensaje": msg})
		a, _, _ := newTestAgent(&llmtest.Fake{Responses: []llm.Response{actionWithText(actionHandOff, "", string(args))}})
		r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("ayuda"))
		if err != nil {
			t.Fatal(err)
		}
		assertHandOff(t, r, "max_reintentos")
		if len(r.Messages) != 1 || len(assistantTexts(t, r)) != 0 {
			t.Fatalf("%q: mensajes = %#v", msg, r.Messages)
		}
	}
}

// terminar: la despedida es su «mensaje» (firmado); el texto libre junto a la acción no sale.
func TestEnd_SendsOnlyMessageField(t *testing.T) {
	const bye = "Con gusto. Cuando quieras seguir, escríbeme."
	t.Run("con mensaje", func(t *testing.T) {
		a, _, _ := newTestAgent(&llmtest.Fake{Responses: []llm.Response{
			actionWithText(actionEnd, "I'm ending the conversation.", `{"mensaje":"`+bye+`"}`),
		}})
		r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("gracias"))
		if err != nil {
			t.Fatal(err)
		}
		if got := assistantTexts(t, r); len(r.Messages) != 1 || len(got) != 1 || got[0] != bye {
			t.Fatalf("mensajes = %#v", r.Messages)
		}
	})
	t.Run("sin mensaje", func(t *testing.T) {
		a, _, _ := newTestAgent(&llmtest.Fake{Responses: []llm.Response{
			actionWithText(actionEnd, "The patient is still off topic, so I'm ending the conversation.", `{}`),
		}})
		r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("y el partido?"))
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Messages) != 0 {
			t.Fatalf("mensajes = %#v", r.Messages)
		}
	})
}

// Las dos acciones declaran «mensaje» como campo opcional para el paciente.
func TestTools_HandOffAndEndDeclareMessage(t *testing.T) {
	for _, tool := range tools("max_reintentos") {
		if tool.Name != actionHandOff && tool.Name != actionEnd {
			continue
		}
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		}
		if err := json.Unmarshal(tool.Schema, &schema); err != nil {
			t.Fatal(err)
		}
		if _, ok := schema.Properties["mensaje"]; !ok {
			t.Errorf("%s no declara mensaje", tool.Name)
		}
		for _, req := range schema.Required {
			if req == "mensaje" {
				t.Errorf("%s: mensaje debe ser opcional", tool.Name)
			}
		}
	}
}
