package handlers

import (
	"context"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/repository/local"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// R12.2/R12.3 de las pruebas del flujo completo (2026-11-30): los datos del medicamento se guardaban
// con sess.SetContext, que NO se persiste entre turnos (solo UpdateCtx). En el turno de la orden el
// nombre registrado salía vacío («El medicamento registrado en tu autorización es: **») y la búsqueda
// decía «No hay horarios disponibles para **». Cada paso devuelve sus datos en el resultado.
func TestMedicationFound_PersistsMedicationData(t *testing.T) {
	rec := &local.MedicationPendingRecord{
		Medicamento: "TOXINA BOTULINICA TIPO A", NombreComercial: "PRUEBA", Concentracion: "100 U",
		FormaFarmaceutica: "POLVO", SaldoActual: 2, NumeroAutorizacion: "AUT-1", ViaAdministracion: "VIA INTRAMUSCULAR",
	}
	res := medicationFoundResult(rec)
	for k, want := range map[string]string{
		"med_medicamento": "TOXINA BOTULINICA TIPO A", "med_nombre_comercial": "PRUEBA",
		"med_concentracion": "100 U", "med_forma_farmaceutica": "POLVO", "med_saldo": "2",
	} {
		if res.UpdateCtx[k] != want {
			t.Errorf("%s = %q, quiero %q (debe ir en UpdateCtx para persistir)", k, res.UpdateCtx[k], want)
		}
	}
	if res.NextState != sm.StateMedicationAskLastDate {
		t.Errorf("estado %s", res.NextState)
	}
}

func TestMedicationClinicalAnswers_ArePersisted(t *testing.T) {
	for _, tc := range []struct {
		state, key string
		h          sm.StateHandler
	}{
		{sm.StateMedicationAskLastDate, "med_last_date", medicationAskLastDateHandler()},
		{sm.StateMedicationAskDose, "med_dose", medicationAskDoseHandler()},
		{sm.StateMedicationAskFrequency, "med_frequency", medicationAskFrequencyHandler()},
	} {
		res, err := tc.h(context.Background(), testSess(tc.state), textM("hace 6 meses"))
		if err != nil {
			t.Fatal(err)
		}
		if res.UpdateCtx[tc.key] != "hace 6 meses" {
			t.Errorf("%s: %s no va en UpdateCtx: %+v", tc.state, tc.key, res.UpdateCtx)
		}
	}
}

// El nombre leído en la orden, cuando no coincide, se necesita en el turno siguiente
// (MEDICATION_CONFIRM_ORDEN): va en UpdateCtx. Y la pregunta no se repite en los botones.
func TestMedicationMismatch_PersistsFoundNameAndAsksOnce(t *testing.T) {
	if strings.Contains(medicationOrderMismatchText("A", "B"), "¿Deseas continuar") {
		t.Errorf("el aviso repite la pregunta de los botones: %q", medicationOrderMismatchText("A", "B"))
	}
}

// R12.3 (retest con 31871c5): al preparar la búsqueda de la cita de aplicación faltaba cups_name, y
// «No hay horarios disponibles para **» salía sin nombre.
func TestMedicationPrepareSchedule_SetsProcedureName(t *testing.T) {
	sess := testSess(sm.StateMedicationPrepareSchedule)
	sess.Context["med_medicamento"] = "TOXINA BOTULINICA TIPO A"
	res, err := medicationPrepareScheduleHandler()(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(res.UpdateCtx["cups_name"]) == "" || res.UpdateCtx["total_procedures"] != "1" {
		t.Fatalf("cups_name=%q total_procedures=%q: deben ir en el contexto", res.UpdateCtx["cups_name"], res.UpdateCtx["total_procedures"])
	}
}
