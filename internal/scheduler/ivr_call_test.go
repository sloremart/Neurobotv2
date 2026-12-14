package scheduler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/notifications"
)

const callPhone = "+573001234567"

type failingCaller struct{ err error }

func (f failingCaller) PlaceCall(string, map[string]string) (string, error) { return "", f.err }

func callRig(t *testing.T, vc notifications.VoiceCaller) (*Tasks, domain.Appointment) {
	t.Helper()
	srv := newBirdTestServer()
	t.Cleanup(srv.Close)
	client := bird.NewClientForTest(srv.URL)
	cfg := testConfig()
	cfg.IVRNotificationsEnabled = true
	nm := notifications.NewNotificationManager(client, nil, cfg)
	t.Cleanup(func() {
		if p, ok := nm.LoadPendingForTest(callPhone); ok && p.Timer != nil {
			p.Timer.Stop()
		}
	})
	at := time.Now().AddDate(0, 0, 2)
	return &Tasks{BirdClient: client, VoiceCaller: vc, NotifyManager: nm, Cfg: cfg}, domain.Appointment{
		ID: "apt-1", PatientID: "P1", PatientName: "Ana", PatientPhone: "3001234567",
		Date: at, TimeSlot: at.Format("200601021504"),
	}
}

// Sin recordatorio previo, la llamada deja el suyo: el DTMF encuentra la cita como en la tarea de las 13:00.
func TestCallAppointment_LeavesPendingBoundToCall(t *testing.T) {
	caller := &recordingCaller{}
	tasks, appt := callRig(t, caller)

	callID, err := tasks.CallAppointment(context.Background(), appt)
	if err != nil || callID != "v3:call-1" {
		t.Fatalf("CallAppointment = %q, %v", callID, err)
	}
	if len(caller.to) != 1 || caller.to[0] != callPhone || caller.params[0]["appointment_id"] != "apt-1" ||
		caller.params[0]["patient_name"] != "Ana" {
		t.Fatalf("llamada: %v %v", caller.to, caller.params)
	}
	p, ok := tasks.NotifyManager.LoadPendingForTest(callPhone)
	if !ok || p.AppointmentID != "apt-1" || p.CallID != "v3:call-1" || p.RetryCount != 3 || !p.Unsent {
		t.Fatalf("pending = %+v (ok=%v)", p, ok)
	}
}

// Con el recordatorio de ESA cita ya enviado, se usa el suyo (su clave y su conversación).
func TestCallAppointment_UsesExistingReminder(t *testing.T) {
	tasks, appt := callRig(t, &recordingCaller{})
	const key = "nectar:77"
	tasks.NotifyManager.RegisterPending(notifications.PendingNotification{
		Type: "confirmation", Phone: key, ContactPhone: callPhone, AppointmentID: "apt-1", ConversationID: "77",
	})
	t.Cleanup(func() {
		if p, ok := tasks.NotifyManager.LoadPendingForTest(key); ok && p.Timer != nil {
			p.Timer.Stop()
		}
	})
	if _, err := tasks.CallAppointment(context.Background(), appt); err != nil {
		t.Fatal(err)
	}
	if p, ok := tasks.NotifyManager.LoadPendingForTest(key); !ok || p.CallID != "v3:call-1" || p.Unsent {
		t.Fatalf("pending = %+v (ok=%v)", p, ok)
	}
	if _, ok := tasks.NotifyManager.LoadPendingForTest(callPhone); ok {
		t.Fatal("quedó un segundo pending bajo el teléfono")
	}
}

// El recordatorio de OTRA cita no se pisa: no se llama.
func TestCallAppointment_OtherPendingIsKept(t *testing.T) {
	caller := &recordingCaller{}
	tasks, appt := callRig(t, caller)
	tasks.NotifyManager.RegisterPending(notifications.PendingNotification{
		Type: "confirmation", Phone: callPhone, AppointmentID: "apt-9",
	})
	if _, err := tasks.CallAppointment(context.Background(), appt); !errors.Is(err, ErrOtherPending) {
		t.Fatalf("err = %v", err)
	}
	if len(caller.to) != 0 {
		t.Fatal("llamó con el recordatorio de otra cita pendiente")
	}
	if p, _ := tasks.NotifyManager.LoadPendingForTest(callPhone); p == nil || p.AppointmentID != "apt-9" {
		t.Fatalf("pending pisado: %+v", p)
	}
}

// Una llamada que no salió no deja pending: si no, la tarea de las 13:00 podría llamar sola.
func TestCallAppointment_FailedCallLeavesNothing(t *testing.T) {
	boom := errors.New("boom")
	tasks, appt := callRig(t, failingCaller{boom})
	if _, err := tasks.CallAppointment(context.Background(), appt); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if _, ok := tasks.NotifyManager.LoadPendingForTest(callPhone); ok {
		t.Fatal("quedó un pending de una llamada que no salió")
	}
}

func TestCallAppointment_InvalidPhone(t *testing.T) {
	tasks, appt := callRig(t, &recordingCaller{})
	appt.PatientPhone = "123"
	if _, err := tasks.CallAppointment(context.Background(), appt); !errors.Is(err, ErrNoValidPhone) {
		t.Fatalf("err = %v", err)
	}
}
