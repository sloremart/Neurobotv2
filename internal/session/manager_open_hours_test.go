package session

import (
	"context"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/observability"
)

// El «sin atender» de Bird y los recordatorios al agente cuentan minutos con el horario
// abierto (75/150/225 y no-show a los 300), con el tope de 20 h de reloj desde el último
// mensaje del paciente (ventana de 24 h de WhatsApp).

var bogotaForTest = time.FixedZone("America/Bogota", -5*3600)

// 2026-11-30 es lunes; 2026-12-05 sábado.
func bogotaAt(month time.Month, day, h, m int) time.Time {
	return time.Date(2026, month, day, h, m, 0, 0, bogotaForTest)
}

func openHoursDeps(bird *mockInactivityBird, resumer EscalationResumer) InactivityDeps {
	return InactivityDeps{
		BirdClient:         bird,
		EscalationCloseMin: 0, // aislar: el cierre por silencio no actúa
		AgentReminderMin:   75,
		AgentReminderMax:   3,
		Resumer:            resumer,
		Hours:              config.DefaultBusinessHours,
	}
}

func birdEscalated(at time.Time, remindersSent int) EscalatedSession {
	return EscalatedSession{
		ID: "s1", PhoneNumber: "+57300", ConversationID: "conv1",
		LastPatientMsg: at, EscalatedAt: at, RemindersSent: remindersSent,
	}
}

func TestCheckEscalated_BirdNoShowCountsOpenHours(t *testing.T) {
	for _, tc := range []struct {
		name      string
		escalated time.Time
		now       time.Time
		fires     bool
	}{
		{"lunes 09:00, a las 13:59 aún no", bogotaAt(11, 30, 9, 0), bogotaAt(11, 30, 13, 59), false},
		{"lunes 09:00, dispara a las 14:00", bogotaAt(11, 30, 9, 0), bogotaAt(11, 30, 14, 0), true},
		{"lunes 17:00, no a las 22:00", bogotaAt(11, 30, 17, 0), bogotaAt(11, 30, 22, 0), false},
		{"lunes 17:00, no el martes 10:59", bogotaAt(11, 30, 17, 0), bogotaAt(12, 1, 10, 59), false},
		{"lunes 17:00, dispara el martes 11:00", bogotaAt(11, 30, 17, 0), bogotaAt(12, 1, 11, 0), true},
		{"sábado 11:00, no el domingo 06:59", bogotaAt(12, 5, 11, 0), bogotaAt(12, 6, 6, 59), false},
		{"sábado 11:00, tope de 20 h el domingo 07:00", bogotaAt(12, 5, 11, 0), bogotaAt(12, 6, 7, 0), true},
	} {
		resumer := &mockResumer{}
		mgr := NewSessionManager(&mockRepo{}, 120)
		mgr.SetEscalationRecorder(&mockEscalationRecorder{})
		mgr.checkEscalatedSession(context.Background(), openHoursDeps(&mockInactivityBird{}, resumer),
			birdEscalated(tc.escalated, 3), tc.now)
		if got := len(resumer.phones) == 1; got != tc.fires {
			t.Errorf("%s: no-show disparado = %v, want %v", tc.name, got, tc.fires)
		}
	}
}

// El tope de 20 h no rompe el ancla doble: una re-escalación reciente con el último mensaje
// del paciente de hace más de 20 h espera su ventana (incidente 11/12-ago-2026).
func TestCheckEscalated_BirdCapKeepsEscalationAnchor(t *testing.T) {
	resumer := &mockResumer{}
	mgr := NewSessionManager(&mockRepo{}, 120)
	s := birdEscalated(bogotaAt(12, 5, 11, 0), 3)
	s.EscalatedAt = bogotaAt(12, 6, 9, 0)
	mgr.checkEscalatedSession(context.Background(), openHoursDeps(&mockInactivityBird{}, resumer),
		s, bogotaAt(12, 6, 9, 1))
	if len(resumer.phones) != 0 {
		t.Fatalf("re-escalación de hace 1 min no debe disparar el no-show, got %v", resumer.phones)
	}
}

func TestCheckEscalated_BirdRemindersCountOpenHours(t *testing.T) {
	for _, tc := range []struct {
		name     string
		lastMsg  time.Time
		sent     int
		now      time.Time
		reminded bool
	}{
		{"lunes 17:00, 60 min abiertos a las 18:30: no", bogotaAt(11, 30, 17, 0), 0, bogotaAt(11, 30, 18, 30), false},
		{"lunes 17:00, 75 min abiertos el martes 07:15", bogotaAt(11, 30, 17, 0), 0, bogotaAt(12, 1, 7, 15), true},
		{"lunes 09:00, el 2.º a los 150 min abiertos", bogotaAt(11, 30, 9, 0), 1, bogotaAt(11, 30, 11, 30), true},
		{"lunes 09:00, el 3.º no antes de 225", bogotaAt(11, 30, 9, 0), 2, bogotaAt(11, 30, 12, 44), false},
		{"sábado 11:00, el 1.º con el tope de 20 h", bogotaAt(12, 5, 11, 0), 1, bogotaAt(12, 6, 7, 0), true},
		{"sábado 11:00, antes del tope no", bogotaAt(12, 5, 11, 0), 1, bogotaAt(12, 6, 6, 0), false},
	} {
		bird := &mockInactivityBird{}
		mgr := NewSessionManager(&mockRepo{}, 120)
		// Sin resumer: el no-show no actúa y queda solo el recordatorio.
		mgr.checkEscalatedSession(context.Background(), openHoursDeps(bird, nil),
			birdEscalated(tc.lastMsg, tc.sent), tc.now)
		if got := len(bird.internalTexts) == 1; got != tc.reminded {
			t.Errorf("%s: recordatorio = %v, want %v", tc.name, got, tc.reminded)
		}
	}
}

// Néctar sigue exenta del no-show y de los recordatorios aunque el horario esté cableado.
func TestCheckEscalated_NectarIgnoresOpenHours(t *testing.T) {
	bird := &mockInactivityBird{}
	resumer := &mockResumer{}
	mgr := NewSessionManager(&mockRepo{}, 120)
	deps := openHoursDeps(bird, resumer)
	deps.NectarEscalationCloseMin = 100000
	s := birdEscalated(bogotaAt(11, 30, 9, 0), 0)
	s.PhoneNumber, s.ConversationID = "nectar:7", "7"
	mgr.checkEscalatedSession(context.Background(), deps, s, bogotaAt(12, 1, 9, 0))
	if len(resumer.phones) != 0 || len(bird.internalTexts) != 0 {
		t.Fatalf("Néctar no usa este reloj: no-show=%v recordatorios=%d", resumer.phones, len(bird.internalTexts))
	}
}

// El tope de 20 h que cae fuera de la ventana de avisos (07–20 h) se adelanta a las 19:59 del
// día anterior: el «No pudimos conectarte…» no sale de madrugada. Nunca antes de 300 min de reloj
// desde escalated_at. El camino de minutos abiertos no cambia.
func TestCheckEscalated_BirdWallCapOutsideNoticeWindow(t *testing.T) {
	for _, tc := range []struct {
		name      string
		escalated time.Time
		now       time.Time
		fires     bool
	}{
		// Sábado 08:00: tope el domingo 04:00 → sábado 19:59.
		{"sábado 08:00, no el sábado 19:58", bogotaAt(12, 5, 8, 0), bogotaAt(12, 5, 19, 58), false},
		{"sábado 08:00, dispara el sábado 19:59", bogotaAt(12, 5, 8, 0), bogotaAt(12, 5, 19, 59), true},
		// Sábado 10:59: tope el domingo 06:59 → sábado 19:59.
		{"sábado 10:59, no el sábado 19:58", bogotaAt(12, 5, 10, 59), bogotaAt(12, 5, 19, 58), false},
		{"sábado 10:59, dispara el sábado 19:59", bogotaAt(12, 5, 10, 59), bogotaAt(12, 5, 19, 59), true},
		// Sábado 11:00 y 11:59: el tope (domingo 07:00 / 07:59) ya está en la ventana: sin cambio.
		{"sábado 11:00, no el sábado 19:59", bogotaAt(12, 5, 11, 0), bogotaAt(12, 5, 19, 59), false},
		{"sábado 11:00, domingo 07:00", bogotaAt(12, 5, 11, 0), bogotaAt(12, 6, 7, 0), true},
		{"sábado 11:59, no el sábado 19:59", bogotaAt(12, 5, 11, 59), bogotaAt(12, 5, 19, 59), false},
		{"sábado 11:59, no el domingo 07:58", bogotaAt(12, 5, 11, 59), bogotaAt(12, 6, 7, 58), false},
		{"sábado 11:59, domingo 07:59", bogotaAt(12, 5, 11, 59), bogotaAt(12, 6, 7, 59), true},
		// Viernes 17:30: los minutos abiertos llegan antes (sábado 11:30); el tope no interviene.
		{"viernes 17:30, no el sábado 11:29", bogotaAt(12, 4, 17, 30), bogotaAt(12, 5, 11, 29), false},
		{"viernes 17:30, sábado 11:30", bogotaAt(12, 4, 17, 30), bogotaAt(12, 5, 11, 30), true},
	} {
		resumer := &mockResumer{}
		mgr := NewSessionManager(&mockRepo{}, 120)
		mgr.SetEscalationRecorder(&mockEscalationRecorder{})
		mgr.checkEscalatedSession(context.Background(), openHoursDeps(&mockInactivityBird{}, resumer),
			birdEscalated(tc.escalated, 3), tc.now)
		if got := len(resumer.phones) == 1; got != tc.fires {
			t.Errorf("%s: no-show disparado = %v, want %v", tc.name, got, tc.fires)
		}
	}
}

func TestNoShowWallCapAt(t *testing.T) {
	window := 300 * time.Minute
	for _, tc := range []struct {
		name            string
		lastMsg, anchor time.Time
		want            time.Time
	}{
		{"tope en la ventana: igual", bogotaAt(12, 1, 14, 0), bogotaAt(12, 1, 14, 0), bogotaAt(12, 2, 10, 0)},
		{"tope de madrugada: 19:59 del día anterior", bogotaAt(12, 5, 8, 0), bogotaAt(12, 5, 8, 0), bogotaAt(12, 5, 19, 59)},
		{"tope después de las 20:00: 19:59 del mismo día", bogotaAt(12, 1, 1, 30), bogotaAt(12, 1, 1, 30), bogotaAt(12, 1, 19, 59)},
		{"nunca antes de 300 min desde escalated_at", bogotaAt(12, 4, 8, 0), bogotaAt(12, 5, 17, 0), bogotaAt(12, 5, 22, 0)},
	} {
		got := noShowWallCapAt(tc.lastMsg, tc.anchor, window, bogotaForTest)
		if !got.Equal(tc.want) {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// Néctar: el cierre por silencio del paciente cuenta minutos con el horario abierto, no reloj. Un
// caso escalado el lunes a las 16:00 con 480 min no se cierra a medianoche: el asesor de la mañana
// lo encuentra. 16:00-18:00 (2 h) + martes 07:00-13:00 (6 h) = 8 h abiertas.
func TestCheckEscalated_NectarSilenceCountsOpenHours(t *testing.T) {
	for _, tc := range []struct {
		name   string
		now    time.Time
		closes bool
	}{
		{"lunes 16:00, no a medianoche", bogotaAt(11, 30, 23, 59), false},
		{"lunes 16:00, no el martes 12:59", bogotaAt(12, 1, 12, 59), false},
		{"lunes 16:00, sí el martes 13:00", bogotaAt(12, 1, 13, 0), true},
	} {
		abandoned := ""
		repo := &mockRepo{markAbandonedFn: func(_ context.Context, id string) error { abandoned = id; return nil }}
		mgr := NewSessionManager(repo, 120)
		mgr.SetEscalationRecorder(&mockEscalationRecorder{})
		deps := openHoursDeps(&mockInactivityBird{}, nil)
		deps.NectarEscalationCloseMin = 480
		s := birdEscalated(bogotaAt(11, 30, 16, 0), 0)
		s.PhoneNumber, s.ConversationID = "nectar:7", "7"
		mgr.checkEscalatedSession(context.Background(), deps, s, tc.now)
		if got := abandoned == "s1"; got != tc.closes {
			t.Errorf("%s: cerrada = %v, want %v", tc.name, got, tc.closes)
		}
	}
}

// Tope de reloj del cierre de Néctar: si el horario casi no abre (festivos seguidos, horario de
// Néctar vacío), la escalación se cierra igual a las 96 h de silencio, nunca queda sin fin.
func TestCheckEscalated_NectarSilenceWallCap(t *testing.T) {
	holidays := map[string]bool{}
	for d := 1; d <= 8; d++ {
		holidays[bogotaAt(12, d, 0, 0).Format("2006-01-02")] = true
	}
	hours := func() config.BusinessHours { return config.DefaultBusinessHours().WithHolidays(holidays) }
	escalated := bogotaAt(11, 30, 17, 0) // lunes 17:00: 1 h abierta y luego festivos
	for _, tc := range []struct {
		name   string
		now    time.Time
		closes bool
	}{
		{"95 h de reloj: no", escalated.Add(95 * time.Hour), false},
		{"96 h de reloj: sí", escalated.Add(96 * time.Hour), true},
	} {
		abandoned := ""
		repo := &mockRepo{markAbandonedFn: func(_ context.Context, id string) error { abandoned = id; return nil }}
		mgr := NewSessionManager(repo, 120)
		mgr.SetEscalationRecorder(&mockEscalationRecorder{})
		deps := openHoursDeps(&mockInactivityBird{}, nil)
		deps.Hours = hours
		deps.NectarEscalationCloseMin = 480
		s := birdEscalated(escalated, 0)
		s.PhoneNumber, s.ConversationID = "nectar:7", "7"
		mgr.checkEscalatedSession(context.Background(), deps, s, tc.now)
		if got := abandoned == "s1"; got != tc.closes {
			t.Errorf("%s: cerrada = %v, want %v", tc.name, got, tc.closes)
		}
	}
}

// El chequeo de zombis de Néctar espera exactamente el tope del cierre por silencio.
func TestNectarSilenceWallCap_MatchesZombieGrace(t *testing.T) {
	if NectarSilenceWallCap != observability.NectarZombieExtraGrace {
		t.Fatalf("tope %s ≠ gracia de zombi %s", NectarSilenceWallCap, observability.NectarZombieExtraGrace)
	}
}
