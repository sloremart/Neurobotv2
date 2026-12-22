package aiagent

import (
	"context"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/llm/llmtest"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

const fieldStep = "PASO_CON_DATO_AI"

// fieldAgent es una estancia en un paso que exige un dato escrito.
func fieldAgent(t *testing.T, responses ...llm.Response) (*Agent, *fakePorts, *llmtest.Fake) {
	t.Helper()
	sm.RegisterReturnInput(fieldStep, sm.ReturnInput{Label: "Número de la entidad", Help: "El número de la lista", Required: true})
	t.Cleanup(func() { sm.UnregisterReturnStepForTest(fieldStep) })
	fake := &llmtest.Fake{Responses: responses}
	a, ports, _ := newTestAgent(fake)
	return a, ports, fake
}

// El menú que ve el asistente solo trae lo que puede hacer (casos 146 y 155): ni reiniciar ni cerrar, que son
// de una persona, y dice qué dato exige la opción y cómo mandarlo.
func TestReturnMenu_OnlyWhatTheAssistantCanDo(t *testing.T) {
	a, _, fake := fieldAgent(t, toolCall(actionReturnMenu, `{}`), llm.Response{Text: "¿Qué número es?"})
	sess := agentSession("max_reintentos")
	sess.SetContext(sm.CtxAIAgentStep, fieldStep)
	if _, err := a.Turn(context.Background(), sess, textMsg("no sé")); err != nil {
		t.Fatal(err)
	}
	menu := fake.Requests[1].Messages[2].ToolResults[0].Content
	for _, gone := range []string{sm.ReturnReset, sm.ReturnClose} {
		if strings.Contains(menu, gone) {
			t.Errorf("el asistente no puede usar %s: %s", gone, menu)
		}
	}
	for _, want := range []string{`"valor":"bot_reanudar"`, `"dato_obligatorio":true`, `"clave":"dato"`, "Número de la entidad"} {
		if !strings.Contains(menu, want) {
			t.Errorf("falta %s en %s", want, menu)
		}
	}
}

// Una opción que no puede usar, o sin el dato que exige, se le devuelve al modelo en el acto y no gasta las
// acciones inválidas: antes salía hacia el bot y volvía rechazada.
func TestReturnToBot_CorrectsUnusableOption(t *testing.T) {
	a, ports, fake := fieldAgent(t,
		toolCall(actionReturnToBot, `{"opcion":"bot_reiniciar"}`),
		toolCall(actionReturnToBot, `{"opcion":"bot_reanudar"}`),
		toolCall(actionReturnToBot, `{"opcion":"bot_reanudar","valores":{"dato":" "}}`),
		toolCall(actionReturnToBot, `{"opcion":"bot_reanudar","valores":{"dato":"3"}}`),
	)
	sess := agentSession("max_reintentos")
	sess.SetContext(sm.CtxAIAgentStep, fieldStep)
	r, err := a.Turn(context.Background(), sess, textMsg("la 3"))
	if err != nil {
		t.Fatal(err)
	}
	if r.NextState != sm.StateAIAgent || len(ports.returns) != 1 || string(ports.returns[0].values) != `{"dato":"3"}` {
		t.Fatalf("estado %s, devoluciones %+v", r.NextState, ports.returns)
	}
	results := fake.Requests[3].Messages
	if got := results[2].ToolResults[0].Content; !strings.Contains(got, "terminar") {
		t.Errorf("reiniciar: %q", got)
	}
	if got := results[4].ToolResults[0].Content; !strings.Contains(got, `"dato"`) {
		t.Errorf("sin dato: %q", got)
	}
}

// Lo que el paciente ya contestó (caso 222: con o sin contraste) viaja a la persona aunque el pase salga sin
// resumen del modelo: un corte, «asesor» o leer_orden.
func TestHandOff_AnswersTravelWithoutSummary(t *testing.T) {
	a, _, store := newTestAgent(&llmtest.Fake{})
	sess := agentSession("cups_posible_mala_lectura")
	sess.SetContext("escalation_note", noteText)
	sess.SetContext(sm.CtxAIAgentTranscript, `[{"r":"asistente","t":"¿Es con contraste o sin contraste?"},{"r":"paciente","t":"con contraste"}]`)
	r, err := a.Turn(context.Background(), sess, textMsg("asesor"))
	if err != nil {
		t.Fatal(err)
	}
	want := noteText + "\nLo que contestó al asistente: ¿Es con contraste o sin contraste? «con contraste»"
	if got := r.UpdateCtx["escalation_note"]; got != want {
		t.Fatalf("nota = %q\nquiero %q", got, want)
	}
	if len(store.summaries) != 0 {
		t.Fatal("el resumen de la bitácora es solo el del modelo")
	}
	if !strings.Contains(instructions("ocr_sin_codigo", "VALIDATE_OCR"), "lo que el paciente ya contestó (por ejemplo, con o sin contraste, primera vez o control)") {
		t.Error("el resumen debe llevar lo contestado")
	}
}
