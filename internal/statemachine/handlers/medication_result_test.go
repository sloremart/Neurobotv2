package handlers

import (
	"context"
	"errors"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/repository/local"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Lo que contestó el flujo de medicamentos queda en la sesión: el asistente no manda allí dos veces a
// quien no puede seguir por esa opción. Un fallo al consultar no es una respuesta.
func TestMedicationResult_RememberedInSession(t *testing.T) {
	sess := testSess(sm.StateMedicationCheckExcel)
	check := func(find func() (*local.MedicationPendingRecord, error)) *sm.StateResult {
		r, err := medicationCheckExcelHandler(medicationFinderFunc(find))(context.Background(), sess, textM(""))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for name, c := range map[string]struct {
		rec  *local.MedicationPendingRecord
		err  error
		want string
	}{
		"fuera del listado": {nil, nil, sm.MedicationNotListed},
		"sin autorización":  {&local.MedicationPendingRecord{}, nil, sm.MedicationNotAuthorized},
		"base caída":        {nil, errors.New("base caída"), ""},
	} {
		r := check(func() (*local.MedicationPendingRecord, error) { return c.rec, c.err })
		if got := r.UpdateCtx[sm.CtxMedicationResult]; got != c.want || r.NextState != sm.StateMainMenu {
			t.Errorf("%s: %q en %s", name, got, r.NextState)
		}
	}
	sess.SetContext("patient_contract", "8")
	r, err := medicationCheckSanitasHandler(nil)(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if got := r.UpdateCtx[sm.CtxMedicationResult]; got != sm.MedicationNotCovered {
		t.Errorf("entidad sin ese servicio: %q", got)
	}
}

type medicationFinderFunc func() (*local.MedicationPendingRecord, error)

func (f medicationFinderFunc) FindByDocument(context.Context, string) (*local.MedicationPendingRecord, error) {
	return f()
}
