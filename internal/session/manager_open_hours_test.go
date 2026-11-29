package session

import (
	"context"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/config"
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
