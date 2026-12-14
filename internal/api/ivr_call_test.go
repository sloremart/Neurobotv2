package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/scheduler"
	"github.com/neuro-bot/neuro-bot/internal/testutil"
)

type fakeApptCaller struct {
	got []domain.Appointment
	err error
}

func (f *fakeApptCaller) CallAppointment(_ context.Context, a domain.Appointment) (string, error) {
	f.got = append(f.got, a)
	return "v3:c1", f.err
}

type docPatientReader struct{ fakePatientReader }

func (docPatientReader) FindByDocument(_ context.Context, docType, doc string) (*domain.Patient, error) {
	if docType == "CC" && doc == "123456" {
		return &domain.Patient{ID: "P1"}, nil
	}
	return nil, nil
}

func apptIn(id string, d time.Duration) domain.Appointment {
	at := time.Now().Add(d)
	return domain.Appointment{ID: id, PatientID: "P1", Date: at, TimeSlot: at.Format("200601021504")}
}

func postIVRCall(t *testing.T, caller *fakeApptCaller, appts []domain.Appointment, body string) *httptest.ResponseRecorder {
	t.Helper()
	repo := &testutil.MockAppointmentRepo{
		FindByIDFn: func(_ context.Context, id string) (*domain.Appointment, error) {
			for i := range appts {
				if appts[i].ID == id {
					return &appts[i], nil
				}
			}
			return nil, nil
		},
		FindUpcomingByPatientFn: func(context.Context, string) ([]domain.Appointment, error) { return appts, nil },
	}
	h := &InternalHandler{appointmentRepo: repo}
	h.SetPatientReader(docPatientReader{})
	h.SetAppointmentCaller(caller)
	rec := httptest.NewRecorder()
	h.HandleIVRCallAppointment(rec, httptest.NewRequest(http.MethodPost, "/api/internal/ivr/call-appointment", strings.NewReader(body)))
	return rec
}

func TestIVRCallAppointment_ByID(t *testing.T) {
	c := &fakeApptCaller{}
	rec := postIVRCall(t, c, []domain.Appointment{apptIn("A1", 48*time.Hour)}, `{"appointment_id":"A1"}`)
	if rec.Code != http.StatusOK || len(c.got) != 1 {
		t.Fatalf("código %d %s", rec.Code, rec.Body)
	}
	if c.got[0].PatientName != "Ana Ficha" || c.got[0].PatientPhone != "+573001112233" {
		t.Fatalf("nombre o teléfono sin resolver: %+v", c.got[0])
	}
	if strings.Contains(rec.Body.String(), "3001112233") {
		t.Fatal("la respuesta trae el teléfono completo")
	}
}

// Por documento se llama a la próxima cita que la tarea real llamaría: futura, vigente y sin confirmar.
func TestIVRCallAppointment_ByDocumentPicksNextPending(t *testing.T) {
	confirmed, later := apptIn("A2", 24*time.Hour), apptIn("A4", 96*time.Hour)
	confirmed.Confirmed = true
	c := &fakeApptCaller{}
	rec := postIVRCall(t, c, []domain.Appointment{later, apptIn("A1", -2*time.Hour), confirmed, apptIn("A3", 48*time.Hour)},
		`{"document":"123456"}`)
	if rec.Code != http.StatusOK || len(c.got) != 1 || c.got[0].ID != "A3" {
		t.Fatalf("código %d, llamadas %+v", rec.Code, c.got)
	}
}

func TestIVRCallAppointment_Rejections(t *testing.T) {
	cancelled, confirmed := apptIn("X", 48*time.Hour), apptIn("C", 48*time.Hour)
	cancelled.Canceled, confirmed.Confirmed = true, true
	appts := []domain.Appointment{cancelled, confirmed, apptIn("P", -time.Hour)}
	for name, tc := range map[string]struct {
		body string
		code int
	}{
		"vacío":            {`{}`, 400},
		"los dos":          {`{"appointment_id":"X","document":"1"}`, 400},
		"no existe":        {`{"appointment_id":"Z"}`, 404},
		"paciente no está": {`{"document":"999"}`, 404},
		"sin cita vigente": {`{"document":"123456"}`, 404},
		"cancelada":        {`{"appointment_id":"X"}`, 409},
		"ya confirmada":    {`{"appointment_id":"C"}`, 409},
		"hora ya pasada":   {`{"appointment_id":"P"}`, 409},
	} {
		c := &fakeApptCaller{}
		if rec := postIVRCall(t, c, appts, tc.body); rec.Code != tc.code || len(c.got) != 0 {
			t.Errorf("%s: código %d (quiero %d), llamadas %d", name, rec.Code, tc.code, len(c.got))
		}
	}
}

func TestIVRCallAppointment_CallErrors(t *testing.T) {
	for err, code := range map[error]int{
		bird.ErrIVRNotificationsDisabled: 409,
		scheduler.ErrOtherPending:        409,
		scheduler.ErrNoValidPhone:        422,
		errors.New("detalle interno"):    502,
	} {
		rec := postIVRCall(t, &fakeApptCaller{err: err}, []domain.Appointment{apptIn("A1", 48*time.Hour)}, `{"appointment_id":"A1"}`)
		if rec.Code != code || strings.Contains(rec.Body.String(), "detalle interno") {
			t.Errorf("%v: código %d %s", err, rec.Code, rec.Body)
		}
	}
}
