package scheduler

import (
	"context"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/notifications"
	"github.com/neuro-bot/neuro-bot/internal/testutil"
)

// Solo las llamadas tienen 2 h; las demás tareas siguen con el tope general.
func TestRegisterAll_OnlyVoiceRemindersHasOwnTimeout(t *testing.T) {
	s := NewScheduler(time.UTC)
	(&Tasks{}).RegisterAll(s)
	for _, task := range s.tasks {
		want := time.Duration(0)
		if task.Name == "voice_reminders" {
			want = 2 * time.Hour
		}
		if task.Timeout != want {
			t.Errorf("%s: Timeout = %v, quiero %v", task.Name, task.Timeout, want)
		}
	}
}

func TestRunTask_OwnTimeoutWins(t *testing.T) {
	for _, tc := range []struct{ own, want time.Duration }{{2 * time.Hour, 2 * time.Hour}, {0, time.Hour}} {
		s := NewScheduler(time.UTC)
		left := make(chan time.Duration, 1)
		s.runTask(context.Background(), ScheduledTask{Name: "x", Timeout: tc.own, Fn: func(ctx context.Context) error {
			d, _ := ctx.Deadline()
			left <- time.Until(d)
			return nil
		}}, time.Now(), "test", nil)
		if got := <-left; got > tc.want || got < tc.want-time.Minute {
			t.Errorf("plazo = %v, quiero %v", got, tc.want)
		}
		s.Wait(5 * time.Second)
	}
}

// answeringCaller simula que, durante la primera llamada, el otro paciente responde por WhatsApp.
type answeringCaller struct {
	recordingCaller
	onFirst func(to string)
}

func (a *answeringCaller) PlaceCall(to string, params map[string]string) (string, error) {
	if a.onFirst != nil {
		f := a.onFirst
		a.onFirst = nil
		f(to)
	}
	return a.recordingCaller.PlaceCall(to, params)
}

// La lista se arma a las 13:00 y las llamadas duran hasta 2 h: a quien ya respondió no se le llama.
func TestSendVoiceReminders_SkipsWhoAnsweredMeanwhile(t *testing.T) {
	srv := newBirdTestServer()
	defer srv.Close()
	client := bird.NewClientForTest(srv.URL)
	cfg := testConfig()
	nm := notifications.NewNotificationManager(client, nil, cfg)
	tomorrow := time.Now().AddDate(0, 0, 1)
	phones := []string{"+573001234567", "+573001234568"}
	appts := make([]domain.Appointment, 0, len(phones))
	for i, p := range phones {
		id := "apt-" + p[len(p)-1:]
		appts = append(appts, domain.Appointment{
			ID: id, PatientID: p, PatientName: "Ana", PatientPhone: p[3:],
			Date: tomorrow, TimeSlot: tomorrow.Add(time.Duration(i) * time.Hour).Format("200601021504"),
		})
		nm.RegisterPending(notifications.PendingNotification{Type: "confirmation", Phone: p, AppointmentID: id})
	}
	t.Cleanup(func() {
		for _, p := range phones {
			if pn, ok := nm.LoadPendingForTest(p); ok && pn.Timer != nil {
				pn.Timer.Stop()
			}
		}
	})
	caller := &answeringCaller{}
	caller.onFirst = func(to string) {
		for _, p := range phones {
			if p != to {
				// Respondió: su recordatorio de esta cita ya no está pendiente.
				nm.RegisterPending(notifications.PendingNotification{Type: "cancellation", Phone: p, AppointmentID: "apt-" + p[len(p)-1:]})
			}
		}
	}
	tasks := &Tasks{
		AppointmentRepo: &testutil.MockAppointmentRepo{
			FindPendingByDateFn: func(context.Context, string) ([]domain.Appointment, error) { return appts, nil },
		},
		BirdClient: client, VoiceCaller: caller, NotifyManager: nm, Cfg: cfg,
	}
	if err := tasks.sendVoiceReminders(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(caller.to) != 1 {
		t.Fatalf("llamadas = %d, quiero 1", len(caller.to))
	}
}
