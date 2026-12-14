package api

import (
	"bytes"
	"context"
	"net/http/httptest"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/testutil/fakenectar"
)

// fakePatientReader devuelve la ficha del paciente: FindByAgendaAndDate trae las citas SIN nombre
// ni teléfono, y los avisos del módulo Agenda los resuelven aquí.
type fakePatientReader struct{}

func (fakePatientReader) FindByDocument(context.Context, string, string) (*domain.Patient, error) {
	return nil, nil
}

func (fakePatientReader) FindByID(context.Context, string) (*domain.Patient, error) {
	return &domain.Patient{ID: "P1", FullName: "Ana Ficha", Phone: "3001112233"}, nil
}

// apptAsReadByAgenda es la cita como la devuelve FindByAgendaAndDate: sin nombre ni teléfono.
func apptAsReadByAgenda(id string) domain.Appointment {
	a := adminAppt(id)
	a.PatientName, a.PatientPhone = "", ""
	return a
}

func agendaRepoWithoutContact() *mockApptRepoAPI {
	return &mockApptRepoAPI{
		findByAgendaAndDateFn: func(context.Context, int, string) ([]domain.Appointment, error) {
			return []domain.Appointment{apptAsReadByAgenda("A1")}, nil
		},
		cancelBatchFn: func(context.Context, []string, string, string, string) error { return nil },
	}
}

// T4 de las plantillas (2026-11-30): la reprogramación de la administración no avisaba a nadie
// («notified 0 total 1») porque la cita llega sin teléfono. Se resuelve con la ficha del paciente.
func TestRescheduleNotifications_ResolvesContactFromPatient(t *testing.T) {
	bridge := &fakenectar.Bridge{OpenID: 77, OpenMsg: "901"}
	rig := newAdminRig(t, bridge, &mockApptRepoAPI{})
	rig.h.SetPatientReader(fakePatientReader{})
	rig.h.sendRescheduleNotifications([]domain.Appointment{apptAsReadByAgenda("A1")}, RescheduleAgendaRequest{
		AgendaID: 704, OldDate: "2026-11-02", NewDate: "2026-11-09", NotifyPatients: true,
	})
	waitFor(t, "notification_sent", func() bool { _, ok := rig.events.find("notification_sent"); return ok })
	rig.assertNectarPending(t, "reschedule")
}

func TestCancelAgenda_ResolvesContactFromPatient(t *testing.T) {
	bridge := &fakenectar.Bridge{OpenID: 77, OpenMsg: "901"}
	rig := newAdminRig(t, bridge, agendaRepoWithoutContact())
	rig.h.SetPatientReader(fakePatientReader{})
	req := httptest.NewRequest("POST", "/api/internal/cancel-agenda",
		bytes.NewBufferString(`{"agenda_id":704,"date":"2026-11-02","reason":"médico incapacitado","notify_patients":true}`))
	rig.h.HandleCancelAgenda(httptest.NewRecorder(), req)
	waitFor(t, "notification_sent", func() bool { _, ok := rig.events.find("notification_sent"); return ok })
	rig.assertNectarPending(t, "cancellation")
}

func TestSendAgendaConfirmations_ResolvesContactFromPatient(t *testing.T) {
	bridge := &fakenectar.Bridge{OpenID: 77, OpenMsg: "901"}
	rig := newAdminRig(t, bridge, agendaRepoWithoutContact())
	rig.h.SetPatientReader(fakePatientReader{})
	req := httptest.NewRequest("POST", "/api/internal/agenda-confirmations",
		bytes.NewBufferString(`{"agenda_id":704,"date":"2026-11-02"}`))
	rig.h.HandleSendAgendaConfirmations(httptest.NewRecorder(), req)
	waitFor(t, "notification_sent", func() bool { _, ok := rig.events.find("notification_sent"); return ok })
	rig.assertNectarPending(t, "confirmation")
}
