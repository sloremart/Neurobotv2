package handlers

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/services"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Hueco del inventario (pruebas del flujo completo, 2026-11-30): si SIESA falla al confirmar desde el
// aviso, el paciente lo sabe, la cita NO se da por confirmada y el aviso sigue vivo para reintentar.
func TestNotifPending_ConfirmFailsKeepsThePendingAndSaysSo(t *testing.T) {
	repo := newNotifApptRepo()
	repo.ConfirmBatchFn = func(context.Context, []string, string, string) error { return errors.New("siesa caída") }
	m := sm.NewMachine()
	RegisterAppointmentHandlers(m, services.NewAppointmentService(repo, nil), nil, nil, nil, nil)
	sess := testSess(sm.StateNotifPending)
	sess.Context["notif_appointment_id"] = "APT-NOTIF"
	sess.Context["notif_type"] = "confirmation"

	res, err := m.Process(context.Background(), sess, postbackM("confirm"))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateNotifPending || !hasEvent(res, "notif_confirm_error") {
		t.Fatalf("estado %s eventos %+v; quería NOTIF_PENDING con notif_confirm_error", res.NextState, res.Events)
	}
	if len(patientReads(res.Messages)) == 0 || !strings.Contains(strings.Join(patientReads(res.Messages), " "), "No pudimos confirmar") {
		t.Errorf("el paciente debe leer que no se confirmó: %v", patientReads(res.Messages))
	}
}
