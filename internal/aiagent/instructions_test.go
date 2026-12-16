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

func TestInstructions_ReadOrderOnlyForOrderReasons(t *testing.T) {
	if !strings.Contains(instructions("cups_posible_mala_lectura", "VALIDATE_OCR"), "leer_orden") {
		t.Error("en las dudas de la orden se explica leer_orden")
	}
	if strings.Contains(instructions("max_reintentos", "ASK_DOCUMENT"), "leer_orden") {
		t.Error("fuera de la orden no se menciona leer_orden")
	}
}

// En SIAU el asistente no se queda recogiendo el caso: como mucho una pregunta corta si no se
// entiende qué pide, y luego a una persona con un resumen; nunca resuelve quejas. «Escucha y recoge
// el caso con calma» hacía que los modelos siguieran preguntando (banco de la fase 0).
func TestInstructions_SIAUAsksAtMostOneQuestionThenHandsOff(t *testing.T) {
	got := instructions("siau", "MAIN_MENU")
	for _, want := range []string{
		"Si no se entiende qué pide, haz como mucho una pregunta corta",
		"pásalo a una persona con un resumen",
		"No resuelvas quejas",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("falta %q", want)
		}
	}
	if strings.Contains(got, "recoge el caso con calma") {
		t.Error("la instrucción vieja hacía que el modelo siguiera preguntando")
	}
	if got != instructions("siau", "MAIN_MENU") {
		t.Error("el prompt de sistema debe ser estable byte a byte por motivo y paso")
	}
}
