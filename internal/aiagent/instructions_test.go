package aiagent

import (
	"strings"
	"testing"
)

func TestInstructions_SafetyRules(t *testing.T) {
	got := instructions("max_reintentos", "ASK_DOCUMENT")
	for _, rule := range []string{
		"No des consejos médicos ni clínicos",
		"diagnósticos",
		"medicamentos",
		"preparaciones para exámenes",
		"nombres de médicos",
		"horarios disponibles, fechas, precios ni tarifas",
		"eres el asistente virtual de Neuro",
		"nunca digas que eres una persona",
	} {
		if !strings.Contains(got, rule) {
			t.Errorf("falta la regla %q", rule)
		}
	}
}

func TestInstructions_ListsGuardedWords(t *testing.T) {
	got := instructions("max_reintentos", "ASK_DOCUMENT")
	for _, w := range []string{"«confirmé»", "«cancelé»", "«reservada»", "«programada»", "«asignada»", "«pesos»", "«tarifa»", "«costo»", "«cuesta»", "«valor»"} {
		if !strings.Contains(got, w) {
			t.Errorf("las instrucciones no avisan de %s", w)
		}
	}
}
