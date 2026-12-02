package scheduler

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/notifications"
	"github.com/neuro-bot/neuro-bot/internal/testutil"
)

type recordingCaller struct {
	mu     sync.Mutex
	to     []string
	params []map[string]string
}

func (r *recordingCaller) PlaceCall(to string, params map[string]string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.to = append(r.to, to)
	r.params = append(r.params, params)
	return "v3:call-1", nil
}

// IVR por Telnyx: la tarea de las 13:00 llama por el VoiceCaller inyectado (Bird o Telnyx) con el
// mismo teléfono y los mismos datos de siempre.
func TestSendVoiceReminders_UsesVoiceCaller(t *testing.T) {
	srv := newBirdTestServer()
	defer srv.Close()
	birdClient := bird.NewClientForTest(srv.URL)
	cfg := testConfig()
	nm := notifications.NewNotificationManager(birdClient, nil, cfg)

	tomorrow := time.Now().AddDate(0, 0, 1)
	appts := []domain.Appointment{{
		ID: "apt-1", PatientID: "P001", PatientName: "Juan", PatientPhone: "3001234567",
		Date: tomorrow, TimeSlot: tomorrow.Format("200601021504"),
	}}
	nm.RegisterPending(notifications.PendingNotification{
		Type: "confirmation", Phone: "+573001234567", AppointmentID: "apt-1", BirdMessageID: "msg-1",
	})
	t.Cleanup(func() {
		if p, ok := nm.LoadPendingForTest("+573001234567"); ok && p.Timer != nil {
			p.Timer.Stop()
		}
	})

	caller := &recordingCaller{}
	tasks := &Tasks{
		AppointmentRepo: &testutil.MockAppointmentRepo{
			FindPendingByDateFn: func(context.Context, string) ([]domain.Appointment, error) { return appts, nil },
		},
		BirdClient:    birdClient,
		VoiceCaller:   caller,
		NotifyManager: nm,
		Cfg:           cfg,
	}
	if err := tasks.sendVoiceReminders(context.Background()); err != nil {
		t.Fatal(err)
	}
	caller.mu.Lock()
	defer caller.mu.Unlock()
	if len(caller.to) != 1 || caller.to[0] != "+573001234567" || caller.params[0]["patient_name"] != "Juan" {
		t.Fatalf("llamadas: %v %v", caller.to, caller.params)
	}
}
