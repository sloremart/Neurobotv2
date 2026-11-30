package handlers

import (
	"regexp"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/statemachine/validators"
)

// V23 celular (prueba e2e 2026-11-30): Néctar solo hace cumplir `patron` en su consola, así que el
// campo del celular nuevo publica uno: celular colombiano de 10 dígitos que empieza por 3, con
// +57 y espacios o guiones opcionales. Lo que el patrón deja pasar, el paso también lo acepta.
func TestUpdatePhoneReturnInput_PublishesPhonePattern(t *testing.T) {
	in := updatePhoneReturnInput()
	if in.Pattern == "" {
		t.Fatal("el campo del celular debe publicar un patrón")
	}
	re := regexp.MustCompile(in.Pattern)
	for _, ok := range []string{"3001234567", "300 123 4567", "+57 3001234567", "+573001234567", "573001234567", " 300-123-4567 "} {
		if !re.MatchString(ok) {
			t.Errorf("el patrón debe aceptar %q", ok)
		}
		if !validators.ColombianPhone(ok) {
			t.Errorf("lo que el patrón acepta el paso también: %q", ok)
		}
	}
	for _, bad := range []string{"12", "12ab", "300123456", "30012345678", "6011234567", "", "abc3001234567"} {
		if re.MatchString(bad) {
			t.Errorf("el patrón debe rechazar %q", bad)
		}
	}
}
