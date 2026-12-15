package aiagent

import (
	"strings"
	"testing"
)

func TestGuard_AcceptsPlainText(t *testing.T) {
	if r := guardReply("Claro, cuéntame qué dice la orden en la parte de arriba.", nil); r != "" {
		t.Fatalf("texto normal rechazado: %s", r)
	}
}

func TestGuard_RejectsLink(t *testing.T) {
	for _, s := range []string{"Entra a https://ejemplo.com", "mira www.neuro.co", "ve a neurodx.com"} {
		if guardReply(s, nil) == "" {
			t.Errorf("enlace aceptado: %q", s)
		}
	}
}

func TestGuard_RejectsEmail(t *testing.T) {
	if guardReply("escribe a citas@neuro.co", nil) == "" {
		t.Fatal("correo aceptado")
	}
}

func TestGuard_RejectsPhoneOrLongNumberNotInTranscript(t *testing.T) {
	for _, s := range []string{"llama al 300 123 4567", "el código es 1234567"} {
		if guardReply(s, nil) == "" {
			t.Errorf("número largo aceptado: %q", s)
		}
	}
}

func TestGuard_AcceptsLongNumberFromTranscript(t *testing.T) {
	tr := transcript(nil).add(rolePatient, "mi documento es 1.234.567")
	if r := guardReply("Gracias, anoto el documento 1234567.", tr); r != "" {
		t.Fatalf("un número que el paciente escribió debe pasar: %s", r)
	}
}

func TestGuard_AcceptsDates(t *testing.T) {
	if r := guardReply("La orden dice 15/03/2026, ¿cierto?", nil); r != "" {
		t.Fatalf("fecha rechazada: %s", r)
	}
}

func TestGuard_RejectsPromiseWords(t *testing.T) {
	for _, s := range []string{
		"Listo, ya quedó agendada tu cita",
		"Tu cita está confirmada",
		"Tu cita quedó CANCELADA",
		"Eso cuesta $50.000",
		"El precio depende de tu entidad",
		"Te AGENDO ahora",
	} {
		if guardReply(s, nil) == "" {
			t.Errorf("promesa o precio aceptado: %q", s)
		}
	}
}

func TestGuard_RejectsTooLong(t *testing.T) {
	if guardReply(strings.Repeat("a", maxReplyRunes+1), nil) == "" {
		t.Fatal("texto largo aceptado")
	}
	if r := guardReply(strings.Repeat("a", maxReplyRunes), nil); r != "" {
		t.Fatalf("texto en el tope rechazado: %s", r)
	}
}

func TestGuard_RejectsEmpty(t *testing.T) {
	if guardReply("   ", nil) == "" {
		t.Fatal("texto vacío aceptado")
	}
}
