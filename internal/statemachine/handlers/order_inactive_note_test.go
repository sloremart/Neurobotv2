package handlers

import (
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// La nota distingue el código que existe pero aquí no se agenda (con su nombre del catálogo) del que no
// está en el catálogo: solo para el segundo sirve otra foto.
func TestValidateOCR_NoteTellsInactiveFromUnknownCodes(t *testing.T) {
	res, _ := runValidateOCRCaptured(t, map[string]bool{"700001": false},
		[]services.CUPSEntry{{Code: "700001", Name: "LO QUE LEYÓ EL OCR"}, {Code: "700001", Name: "REPETIDO"}, {Code: "799999", Name: "OTRO"}})
	if got := res.UpdateCtx[sm.CtxEscalationReason]; got != sm.EscalationReasonNoValidCups {
		t.Fatalf("motivo: %q", got)
	}
	const want = "La orden no trae ningún procedimiento que el bot pueda agendar. Códigos omitidos: " +
		"700001 (existe en el catálogo pero aquí no se agenda: Proc 700001), 799999 (no está en el catálogo)."
	if got := res.UpdateCtx["escalation_note"]; got != want {
		t.Errorf("nota:\n%q\nquería\n%q", got, want)
	}
}

// Un sufijo sobre un código base inactivo también da el nombre del catálogo.
func TestValidateOCR_NoteNamesInactiveBase(t *testing.T) {
	res, _ := runValidateOCRCaptured(t, map[string]bool{"700001": false}, []services.CUPSEntry{{Code: "700001-2", Name: "X"}})
	if got := res.UpdateCtx["escalation_note"]; !strings.Contains(got, "700001-2 (existe en el catálogo pero aquí no se agenda: Proc 700001)") {
		t.Errorf("nota: %q", got)
	}
}

// Con un nombre sin código, la orden sale por ocr_sin_codigo: la nota también los distingue.
func TestValidateOCR_NoCodeNoteTellsInactiveCodes(t *testing.T) {
	res, _ := runValidateOCRCaptured(t, map[string]bool{"700001": false},
		[]services.CUPSEntry{{Code: "700001", Name: "X"}, {Name: "PROCEDIMIENTO ILEGIBLE"}})
	if got := res.UpdateCtx[sm.CtxEscalationReason]; got != sm.EscalationReasonOCRNoCode {
		t.Fatalf("motivo: %q", got)
	}
	got := res.UpdateCtx["escalation_note"]
	if !strings.Contains(got, "Códigos omitidos: 700001 (existe en el catálogo pero aquí no se agenda: Proc 700001).") ||
		!strings.Contains(got, "PROCEDIMIENTO ILEGIBLE") {
		t.Errorf("nota: %q", got)
	}
}

// Un código activo cuyo nombre leído es de otra especialidad ni está inactivo ni falta en el catálogo.
func TestValidateOCR_NoteTellsOtherSpecialty(t *testing.T) {
	catalog := []domain.Procedure{{Code: "890364", Name: "CONSULTA DE CONTROL POR FISIATRIA", IsActive: true}}
	res, _, _ := runValidateWith(t, catalog, []services.CUPSEntry{{Code: "890364", Name: "CONSULTA DE CONTROL POR OTORRINOLARINGOLOGIA"}}, "", nil)
	if got := res.UpdateCtx["escalation_note"]; !strings.Contains(got, "890364 (el nombre leído es de otra especialidad)") {
		t.Errorf("nota: %q", got)
	}
}
