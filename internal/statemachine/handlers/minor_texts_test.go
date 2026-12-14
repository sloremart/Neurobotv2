package handlers

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/testutil"

	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Menores de las pruebas del flujo completo (2026-11-30), corregidos por decisión del dueño.

// El error del nombre/apellido decía «sin espacios», pero la validación acepta nombres compuestos
// («DE LA CRUZ»): el texto no debe pedir algo que el bot no exige.
func TestRegistrationNameErrorDoesNotForbidSpaces(t *testing.T) {
	b, err := os.ReadFile("registration.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "ni espacios") {
		t.Error("el texto de error todavía dice «ni espacios»")
	}
	if !validateName("DE LA CRUZ") {
		t.Error("los apellidos compuestos deben seguir siendo válidos")
	}
}

// La TFG no apta decía «Consulta con tu médico tratante» dos veces (cálculo + cierre).
func TestGfrNotEligible_DoesNotRepeatDoctorAdvice(t *testing.T) {
	res, err := gfrNotEligibleHandler()(context.Background(), testSess(sm.StateGfrNotEligible), textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(patientReads(res.Messages), "\n"), "médico tratante") {
		t.Errorf("el cierre no repite el consejo (ya lo da el cálculo): %v", patientReads(res.Messages))
	}
}

// La consolidación EMG mostraba la fecha en ISO crudo («2026-12-01»).
func TestEmgConsolidationDate_IsFriendly(t *testing.T) {
	got := emgConsolidationDate(time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local))
	if strings.Contains(got, "2026-12-01") || !strings.Contains(strings.ToLower(got), "diciembre") {
		t.Errorf("fecha = %q, quiero el formato amigable", got)
	}
}

// El reintento de RECONFIRM_BOOKING (texto que no es botón) cambiaba la pregunta por «¿Estás seguro
// de confirmar esta cita?» y perdía el aviso de que la cita actual se cancela. Debe repetirlo.
func TestReconfirmBookingRetry_KeepsRescheduleWarning(t *testing.T) {
	sess := testSess(sm.StateReconfirmBooking)
	sess.Context["reschedule_appt_id"] = "61626"
	res, err := reconfirmBookingHandler(nil)(context.Background(), sess, textM("hola"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(patientReads(res.Messages), "\n"), "será *cancelada*") {
		t.Errorf("el reintento debe repetir el aviso de cancelación: %v", patientReads(res.Messages))
	}
}

// Medicamentos solo para SANITAS, CAPITAL SALUD y FOMAG: con otra entidad el aviso salía después de
// pedir documento y datos. Ahora sale al elegir la entidad (MEDICATION_CHECK_SANITAS lo da).
func TestMedicationFlow_NotAllowedEntityStopsAtEntityChoice(t *testing.T) {
	entityRepo := &testutil.MockEntityRepo{
		FindByCodeFn: func(_ context.Context, code string) (*domain.Entity, error) {
			return &domain.Entity{Code: code, Name: "NUEVA EPS", IsActive: true}, nil
		},
	}
	for code, want := range map[string]string{"EPS002": sm.StateMedicationCheckSanitas, "EPS005": sm.StateAskDocumentType} {
		sess := testSess(sm.StateAskEntityNumber)
		sess.Context["entity_list_count"] = "1"
		sess.Context["entity_list_codes"] = code
		sess.Context["entity_category"] = "EPS"
		sess.Context["medication_flow"] = "1"
		res, err := askEntityNumberHandler(entityRepo)(context.Background(), sess, textM("1"))
		if err != nil {
			t.Fatal(err)
		}
		if res.NextState != want {
			t.Errorf("%s: estado %s, quiero %s", code, res.NextState, want)
		}
	}
}

// «Elegir otro horario» (R7.12) volvía a buscar desde la página 1 aunque el paciente viniera de
// «Ver más». Vuelve a la lista que tenía abierta, sin buscar de nuevo.
func TestBookingChange_ReturnsToTheOpenSlotPage(t *testing.T) {
	sess := testSess(sm.StateConfirmBooking)
	sess.Context["cups_name"] = "RX TORAX"
	sess.Context["available_slots_json"] = `[{"date":"2026-12-15","time_display":"8:00 a.m."}]`
	sess.Context["slots_after_date"] = "2026-12-10"
	sess.Context["selected_slot_id"] = "x"
	m := sm.NewMachine()
	registerConfirmBookingConfig(m)
	res, err := m.Process(context.Background(), sess, postbackM("booking_change"))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateShowSlots {
		t.Fatalf("estado %s, quiero SHOW_SLOTS", res.NextState)
	}
	for _, k := range res.ClearCtx {
		if k == "available_slots_json" || k == "slots_after_date" {
			t.Errorf("no debe borrar %s", k)
		}
	}
	if !strings.Contains(strings.Join(patientReads(res.Messages), "\n"), "Horarios disponibles") {
		t.Errorf("debe volver a mostrar la lista: %v", patientReads(res.Messages))
	}
}
