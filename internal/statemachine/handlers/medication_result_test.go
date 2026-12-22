package handlers

import (
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/repository/local"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Lo que contestó el flujo de medicamentos queda en la sesión: el asistente no manda allí dos veces a
// quien no puede seguir por esa opción.
func TestMedicationResult_RememberedInSession(t *testing.T) {
	sess := testSess(sm.StateMedicationCheckExcel)
	if got := backToMenuNoRecord(sess).UpdateCtx[sm.CtxMedicationResult]; got != sm.MedicationNotListed {
		t.Errorf("fuera del listado: %q", got)
	}
	if got := medicationWithoutAuthorization(sess, &local.MedicationPendingRecord{}).UpdateCtx[sm.CtxMedicationResult]; got != sm.MedicationNotAuthorized {
		t.Errorf("sin autorización: %q", got)
	}
}
