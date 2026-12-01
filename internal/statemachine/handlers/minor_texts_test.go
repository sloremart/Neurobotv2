package handlers

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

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
