package notifications

import (
	"context"
	"errors"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/config"
)

// Reenvío manual (incidente 2026-12-15): el pending Unsent de un recordatorio que no salió se
// reclama para volver a mandarlo por WhatsApp, solo si sigue intacto (sin llamada del IVR ni intento).
func TestClaimUnsentForResend(t *testing.T) {
	const phone = "+573005551234"
	cases := map[string]struct {
		p    PendingNotification
		appt string
		want bool
	}{
		"intacto":         {PendingNotification{Type: "confirmation", Phone: phone, AppointmentID: "A1", Unsent: true}, "A1", true},
		"otra cita":       {PendingNotification{Type: "confirmation", Phone: phone, AppointmentID: "A2", Unsent: true}, "A1", false},
		"ya enviado":      {PendingNotification{Type: "confirmation", Phone: phone, AppointmentID: "A1"}, "A1", false},
		"con llamada":     {PendingNotification{Type: "confirmation", Phone: phone, AppointmentID: "A1", Unsent: true, CallID: "c1"}, "A1", false},
		"con IVR marcado": {PendingNotification{Type: "confirmation", Phone: phone, AppointmentID: "A1", Unsent: true, RetryCount: 3}, "A1", false},
		"otro tipo":       {PendingNotification{Type: "reschedule", Phone: phone, AppointmentID: "A1", Unsent: true}, "A1", false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			mgr := NewNotificationManager(nil, nil, &config.Config{})
			pers := &mockPersister{}
			mgr.SetPersister(pers)
			if !mgr.RegisterPending(c.p) {
				t.Fatal("register")
			}
			if c.p.CallID != "" || c.p.RetryCount != 0 {
				// RegisterPending no guarda CallID ni respeta el intento: se fijan como los deja el IVR.
				p, _ := mgr.LoadPendingForTest(phone)
				p.CallID, p.RetryCount = c.p.CallID, c.p.RetryCount
			}
			t.Cleanup(func() {
				if p, ok := mgr.LoadPendingForTest(phone); ok && p.Timer != nil {
					p.Timer.Stop()
				}
			})
			got := mgr.ClaimUnsentForResend(phone, c.appt)
			if got != c.want {
				t.Fatalf("claim = %v, quiero %v", got, c.want)
			}
			if got && (mgr.HasPending(phone) || pers.resolvedPhone != phone || pers.resolvedStatus != "resend_whatsapp") {
				t.Fatalf("reclamado: sin pending y resuelto en BD; pending=%v resolved=%q/%q", mgr.HasPending(phone), pers.resolvedPhone, pers.resolvedStatus)
			}
			if !got && !mgr.HasPending(phone) {
				t.Fatal("sin reclamar, el pending se queda")
			}
		})
	}
}

type failingResolvePersister struct{ mockPersister }

func (f *failingResolvePersister) Resolve(_ context.Context, _, _ string) error {
	return errors.New("bd caída")
}

// Si la BD no cierra el pending, no se reclama: un reinicio lo restauraría y el IVR llamaría a quien
// ya recibió el WhatsApp.
func TestClaimUnsentForResend_DBFailKeepsPending(t *testing.T) {
	const phone = "+573005551234"
	mgr := NewNotificationManager(nil, nil, &config.Config{})
	mgr.SetPersister(&failingResolvePersister{})
	if !mgr.RegisterPending(PendingNotification{Type: "confirmation", Phone: phone, AppointmentID: "A1", Unsent: true}) {
		t.Fatal("register")
	}
	t.Cleanup(func() {
		if p, ok := mgr.LoadPendingForTest(phone); ok && p.Timer != nil {
			p.Timer.Stop()
		}
	})
	if mgr.ClaimUnsentForResend(phone, "A1") || !mgr.HasPending(phone) {
		t.Fatal("con la BD fallando no se reclama y el pending sigue para el IVR")
	}
}
