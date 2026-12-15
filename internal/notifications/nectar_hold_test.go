package notifications

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
)

// Néctar (2026-12-14): el recordatorio que nadie respondió (ni WhatsApp ni IVR) NO se escala al
// asesor —no puede llamar y la ventana de 24 h está cerrada—; queda abierto hasta la hora de la cita
// para que un botón tardío cuente, y entonces se cierra en silencio como «sin respuesta».

// holdRig es un closeRig cuya cita empieza en apptStart (cero = la lectura de la cita falla).
func holdRig(t *testing.T, cfg *config.Config, apptStart time.Time) (*closeRig, *atomic.Int32) {
	t.Helper()
	r := newCloseRig(t, cfg, true)
	var confirms atomic.Int32
	r.mgr.apptSvc = newApptServiceForHold(apptStart, &confirms)
	return r, &confirms
}

func newApptServiceForHold(apptStart time.Time, confirms *atomic.Int32) *services.AppointmentService {
	return services.NewAppointmentService(&mockApptRepoNotif{
		findByIDFn: func(_ context.Context, _ string) (*domain.Appointment, error) {
			if apptStart.IsZero() {
				return nil, errors.New("SIESA caída")
			}
			appt := sampleAppt()
			appt.Date = apptStart
			appt.TimeSlot = apptStart.Format("200601021504")
			return &appt, nil
		},
		confirmFn: func(context.Context, string, string, string) error { confirms.Add(1); return nil },
	}, nil)
}

func assertHeldUntil(t *testing.T, r *closeRig, want time.Time) {
	t.Helper()
	val, ok := r.mgr.pending.Load("nectar:77")
	if !ok {
		t.Fatal("el recordatorio debe seguir abierto")
	}
	p := val.(*PendingNotification)
	if p.RetryCount != retryHoldUntilAppointment {
		t.Fatalf("RetryCount = %d, want %d", p.RetryCount, retryHoldUntilAppointment)
	}
	if d := p.ExpiresAt.Sub(want); d < -time.Minute || d > time.Minute {
		t.Fatalf("abierto hasta %s, want %s", p.ExpiresAt, want)
	}
	if got := r.bridge.Closes(); len(got) != 0 {
		t.Fatalf("no se cierra mientras espera: %v", got)
	}
	if got := r.bridge.Texts(); len(got) != 0 {
		t.Fatalf("no se le promete una llamada al paciente: %v", got)
	}
}

func TestNoResponse_NectarFollowupOn_HoldsInsteadOfEscalating(t *testing.T) {
	start := time.Now().Add(20 * time.Hour).Truncate(time.Minute)
	r, _ := holdRig(t, &config.Config{ConfirmFollowupEnabled: true, ConfirmPostIVRMinutes: 30, BirdTeamFallback: "team-fb"}, start)
	for _, retry := range []int{2, 3} {
		p := nectarPending("confirmation")
		p.RetryCount = retry
		r.expire(p)
		assertHeldUntil(t, r, start)
	}
}

func TestNoResponse_NectarFollowupOff_HoldsAfterIVRGrace(t *testing.T) {
	start := time.Now().Add(18 * time.Hour).Truncate(time.Minute)
	r, _ := holdRig(t, &config.Config{ConfirmFollowupEnabled: false, ConfirmPostIVRMinutes: 30}, start)
	p := nectarPending("confirmation")
	p.RetryCount = 3
	r.mgr.storePending(p.Phone, &p)
	r.mgr.expireIVRGrace(p.Phone)
	assertHeldUntil(t, r, start)
}

func TestNoResponse_NectarFollowupOff_HoldsWithoutIVR(t *testing.T) {
	start := time.Now().Add(18 * time.Hour).Truncate(time.Minute)
	r, _ := holdRig(t, &config.Config{ConfirmFollowupEnabled: false}, start)
	r.expire(nectarPending("reschedule"))
	assertHeldUntil(t, r, start)
}

// Sin la hora de la cita (SIESA caída) espera 24 h: mejor que perder la respuesta tardía.
func TestNoResponse_NectarUnknownTime_Holds24h(t *testing.T) {
	r, _ := holdRig(t, &config.Config{ConfirmFollowupEnabled: false}, time.Time{})
	r.expire(nectarPending("confirmation"))
	assertHeldUntil(t, r, time.Now().Add(24*time.Hour))
}

// Al llegar la hora de la cita se cierra en silencio: sin escalar ni escribir al paciente.
func TestHoldExpired_NectarClosesSilently(t *testing.T) {
	r, _ := holdRig(t, &config.Config{ConfirmFollowupEnabled: true, BirdTeamFallback: "team-fb"}, time.Now().Add(-time.Minute))
	p := nectarPending("confirmation")
	p.RetryCount = retryHoldUntilAppointment
	r.expire(p)
	assertClosed(t, r, []int64{77})
	if r.mgr.HasPending("nectar:77") {
		t.Fatal("el recordatorio terminó")
	}
	if got := r.bridge.Texts(); len(got) != 0 {
		t.Fatalf("no se escribe al paciente: %v", got)
	}
}

// Mientras espera, el botón «Confirmar» todavía confirma la cita.
func TestHold_NectarLateButtonStillConfirms(t *testing.T) {
	start := time.Now().Add(20 * time.Hour).Truncate(time.Minute)
	r, confirms := holdRig(t, &config.Config{ConfirmFollowupEnabled: false, ConfirmPostIVRMinutes: 30}, start)
	p := nectarPending("confirmation")
	p.RetryCount = 3
	r.mgr.storePending(p.Phone, &p)
	r.mgr.expireIVRGrace(p.Phone)
	r.mgr.HandleResponse("nectar:77", "confirm", "77")
	if confirms.Load() != 1 {
		t.Fatalf("el botón tardío debe confirmar la cita, confirmaciones = %d", confirms.Load())
	}
}
