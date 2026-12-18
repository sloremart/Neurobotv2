package aiagent

import (
	"context"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/llm/llmtest"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// TestTurn_StaleMenuButtonGoesToMenu: «Menú principal» de una pregunta anterior (retoma) pulsado ya
// dentro del asistente lleva al menú sin llamar al modelo (en producción, el modelo no lo entendía y
// pasaba el caso a una persona).
func TestTurn_StaleMenuButtonGoesToMenu(t *testing.T) {
	fake := &llmtest.Fake{}
	a, _, store := newTestAgent(fake)
	r, err := a.Turn(context.Background(), agentSession("siau"), postbackMsg(sm.RetakeMenuPayload))
	if err != nil {
		t.Fatal(err)
	}
	if r.NextState != sm.StateCheckBusinessHours {
		t.Fatalf("NextState = %s, quiero el menú", r.NextState)
	}
	if len(fake.Requests) != 0 || len(store.finished) != 1 || store.finished[0] != outcomeEnded {
		t.Fatalf("peticiones %d, cierres %v", len(fake.Requests), store.finished)
	}
}

// TestTurn_StaleWaitForAgentButtonHandsOff: «Esperar a un asesor» pulsado ya dentro del asistente es
// pedir una persona, como escribir «asesor».
func TestTurn_StaleWaitForAgentButtonHandsOff(t *testing.T) {
	fake := &llmtest.Fake{}
	a, _, _ := newTestAgent(fake)
	r, err := a.Turn(context.Background(), agentSession(sm.EscalationReasonPatientAsked), postbackMsg(sm.AIAgentAskPersonPayload))
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.Requests) != 0 {
		t.Fatal("el modelo no debe recibir petición")
	}
	assertHandOff(t, r, sm.EscalationReasonPatientAsked)
}

// TestGuard_RejectsNarration: el asistente no le cuenta al paciente lo que piensa hacer (producción:
// «Con "siau" se entiende que quiere atención al usuario… Le hago una sola pregunta corta.»).
func TestGuard_RejectsNarration(t *testing.T) {
	for _, text := range []string{
		`Con "siau" se entiende que quiere atención al usuario. Le hago una sola pregunta corta. ¿Qué necesitas?`,
		"El paciente quiere una cita. ¿Me dices tu documento?",
		"Voy a preguntarle qué necesita. ¿Qué necesitas?",
	} {
		if why := guardReply(text, nil); why != "narración" {
			t.Errorf("guardReply(%q) = %q, quiero «narración»", text, why)
		}
	}
	for _, text := range []string{
		"Claro, ¿me cuentas qué necesitas: una queja, un reclamo o un trámite?",
		"Te pregunto algo: ¿es para ti o para otra persona?",
		"Entiendo que quieres una cita. ¿Me dices tu documento?",
		"Eso puedes preguntarle a tu médico; una persona del equipo te ayuda con lo demás.",
	} {
		if why := guardReply(text, nil); why != "" {
			t.Errorf("guardReply(%q) = %q, debía pasar", text, why)
		}
	}
}

// TestInstructions_NoMedicalAdviceForPaperwork: arreglar una fórmula u orden es un trámite: no lleva el
// «pregúntale a tu médico / urgencias» de la pregunta médica. Y siempre se tutea.
func TestInstructions_NoMedicalAdviceForPaperwork(t *testing.T) {
	text := instructions(sm.EscalationReasonPatientAsked, "MAIN_MENU")
	for _, want := range []string{"trámite", "fórmula", "Tutea siempre", "lo que estás pensando"} {
		if !strings.Contains(text, want) {
			t.Errorf("las instrucciones no dicen %q", want)
		}
	}
}

// TestInstructions_SIAUMenuWord: «siau» es el nombre de la opción del menú que el paciente eligió, no una
// frase suya: el modelo no debe explicarla (producción: «Con "siau" se entiende que…»).
func TestInstructions_SIAUMenuWord(t *testing.T) {
	text := instructions(sm.EscalationReasonSIAU, "MAIN_MENU")
	if !strings.Contains(text, "«siau»") || !strings.Contains(text, "opción del menú") {
		t.Fatalf("las instrucciones de SIAU no aclaran la palabra del menú:\n%s", text)
	}
}
