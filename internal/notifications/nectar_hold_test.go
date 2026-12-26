package notifications

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
)

// Néctar (dueño, 2026-12-14): el recordatorio del día antes que nadie respondió (ni WhatsApp ni
// IVR) NO se escala al asesor —no puede llamar y la ventana de 24 h está cerrada—; queda abierto
// hasta las 19:59 del mismo día (fin de la ventana de avisos) para que un botón tardío cuente, y
// luego se cierra en silencio. Hasta la hora de la cita bloqueaba los demás recordatorios.

// holdEndAt es el fin de la espera: 19:59 del día de now, o cero si ya pasó.
func TestHoldEnd(t *testing.T) {
	day := func(h, m int) time.Time { return time.Date(2026, 12, 14, h, m, 0, 0, time.Local) }
	if got := holdEnd(day(13, 30), "nectar:77"); got.Before(day(19, 56)) || got.After(day(19, 59)) {
		t.Fatalf("13:30 → %s, want entre 19:56 y 19:59", got)
	}
	if got := holdEnd(day(19, 59), "nectar:77"); !got.IsZero() {
		t.Fatalf("19:59 ya no espera: %s", got)
	}
	if got := holdEnd(day(21, 0), "nectar:77"); !got.IsZero() {
		t.Fatalf("21:00 ya no espera: %s", got)
	}
}

func withClock(t *testing.T, at time.Time) {
	t.Helper()
	prev := nowFn
	nowFn = func() time.Time { return at }
	t.Cleanup(func() { nowFn = prev })
}

func today(h, m int) time.Time {
	n := time.Now()
	return time.Date(n.Year(), n.Month(), n.Day(), h, m, 0, 0, time.Local)
}

func assertHeld(t *testing.T, r *closeRig) {
	t.Helper()
	val, ok := r.mgr.pending.Load("nectar:77")
	if !ok {
		t.Fatal("el recordatorio debe seguir abierto")
	}
	p := val.(*PendingNotification)
	if p.RetryCount != retryHoldUntilEvening {
		t.Fatalf("RetryCount = %d, want %d", p.RetryCount, retryHoldUntilEvening)
	}
	if want := holdEnd(today(12, 0), "nectar:77"); !p.ExpiresAt.Equal(want) {
		t.Fatalf("abierto hasta %s, want %s", p.ExpiresAt, want)
	}
	if got := r.bridge.Closes(); len(got) != 0 {
		t.Fatalf("no se cierra mientras espera: %v", got)
	}
	if got := r.bridge.Texts(); len(got) != 0 {
		t.Fatalf("no se le escribe al paciente: %v", got)
	}
}

func TestNoResponse_NectarFollowupOn_HoldsInsteadOfEscalating(t *testing.T) {
	withClock(t, today(15, 0))
	for _, retry := range []int{2, 3} {
		r := newCloseRig(t, &config.Config{ConfirmFollowupEnabled: true, ConfirmPostIVRMinutes: 30, BirdTeamFallback: "team-fb"}, true)
		p := nectarPending("confirmation")
		p.RetryCount = retry
		r.expire(p)
		assertHeld(t, r)
	}
}

func TestNoResponse_NectarFollowupOff_HoldsAfterIVRGrace(t *testing.T) {
	withClock(t, today(13, 40))
	r := newCloseRig(t, &config.Config{ConfirmFollowupEnabled: false, ConfirmPostIVRMinutes: 30}, true)
	p := nectarPending("confirmation")
	p.RetryCount = 3
	r.mgr.storePending(p.Phone, &p)
	r.mgr.expireIVRGrace(p.Phone)
	assertHeld(t, r)
}

func TestNoResponse_NectarFollowupOff_HoldsWithoutIVR(t *testing.T) {
	withClock(t, today(15, 0))
	r := newCloseRig(t, &config.Config{ConfirmFollowupEnabled: false}, true)
	r.expire(nectarPending("reschedule"))
	assertHeld(t, r)
}

// Pasadas las 19:59 no espera: se cierra en silencio de una vez.
func TestNoResponse_NectarAfterEvening_ClosesNow(t *testing.T) {
	withClock(t, today(20, 30))
	r := newCloseRig(t, &config.Config{ConfirmFollowupEnabled: true, BirdTeamFallback: "team-fb"}, true)
	p := nectarPending("confirmation")
	p.RetryCount = 3
	r.expire(p)
	assertClosed(t, r, []int64{77})
	if r.mgr.HasPending("nectar:77") {
		t.Fatal("el recordatorio terminó")
	}
}

// Al vencer la espera se cierra en silencio: sin escalar ni escribir al paciente.
func TestHoldExpired_NectarClosesSilently(t *testing.T) {
	r := newCloseRig(t, &config.Config{ConfirmFollowupEnabled: true, BirdTeamFallback: "team-fb"}, true)
	p := nectarPending("confirmation")
	p.RetryCount = retryHoldUntilEvening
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
	withClock(t, today(13, 40))
	r := newCloseRig(t, &config.Config{ConfirmFollowupEnabled: false, ConfirmPostIVRMinutes: 30}, true)
	confirmed := 0
	r.mgr.apptSvc = newConfirmingApptService(&confirmed)
	p := nectarPending("confirmation")
	p.RetryCount = 3
	r.mgr.storePending(p.Phone, &p)
	r.mgr.expireIVRGrace(p.Phone)
	r.mgr.HandleResponse("nectar:77", "confirm", "77")
	if confirmed != 1 {
		t.Fatalf("el botón tardío debe confirmar la cita, confirmaciones = %d", confirmed)
	}
}

// Recordatorio que NO salió por WhatsApp (Unsent, solo IVR) sin respuesta: no se escala a nadie
// ni se le escribe; termina en silencio (dueño, 2026-12-14). Vale con o sin seguimiento.
func TestNoResponse_UnsentNeverEscalates(t *testing.T) {
	for _, retry := range []int{2, 3} {
		r := newCloseRig(t, &config.Config{ConfirmFollowupEnabled: true, ConfirmPostIVRMinutes: 30, BirdTeamFallback: "team-fb"}, true)
		r.expire(PendingNotification{Type: "confirmation", Phone: "+573005551234", AppointmentID: "APT001", ConversationID: "conv-1", Unsent: true, RetryCount: retry})
		if n := r.birdHits.Load(); n != 0 {
			t.Fatalf("retry %d: un recordatorio que no salió no se escala (peticiones a Bird: %d)", retry, n)
		}
		if r.mgr.HasPending("+573005551234") {
			t.Fatalf("retry %d: el recordatorio terminó", retry)
		}
	}
}

// Bird (recordatorio que sí salió) sigue escalando como siempre.
func TestNoResponse_BirdSentStillEscalates(t *testing.T) {
	r := newCloseRig(t, &config.Config{ConfirmFollowupEnabled: true, ConfirmPostIVRMinutes: 30, BirdTeamFallback: "team-fb"}, true)
	r.expire(PendingNotification{Type: "confirmation", Phone: "+573005551234", AppointmentID: "APT001", ConversationID: "conv-1", RetryCount: 3})
	if n := r.birdHits.Load(); n == 0 {
		t.Fatal("Bird escala igual que antes: debía llamar a Bird")
	}
}

func newConfirmingApptService(n *int) *services.AppointmentService {
	return services.NewAppointmentService(&mockApptRepoNotif{
		findByIDFn: func(_ context.Context, _ string) (*domain.Appointment, error) {
			a := sampleAppt()
			return &a, nil
		},
		confirmFn: func(context.Context, string, string, string) error { *n++; return nil },
	}, nil)
}

// Los recordatorios del día no vencen todos en el mismo segundo (29 cierres a la vez el 2026-12-21), y
// cada uno vence siempre a la misma hora: un reinicio no lo mueve.
func TestHoldEnd_SpreadsTheEvening(t *testing.T) {
	noon := time.Date(2026, 12, 14, 12, 0, 0, 0, time.Local)
	perSecond := map[int64]int{}
	for id := range 500 {
		key := fmt.Sprintf("nectar:%d", 48000+id)
		end := holdEnd(noon, key)
		if !end.Equal(holdEnd(noon.Add(3*time.Hour), key)) {
			t.Fatalf("%s cambia de hora", key)
		}
		perSecond[end.Unix()]++
	}
	for sec, n := range perSecond {
		if n > 15 {
			t.Fatalf("%d cierres en el segundo %s", n, time.Unix(sec, 0))
		}
	}
}
