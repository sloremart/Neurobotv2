//go:build integration

// Línea de tiempo por sesión y línea de cada evento (observabilidad de la salida a producción,
// 2026-11-30) contra MySQL real. Correr con: make test-integration (requiere LOCAL_TEST_DSN).
package local

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/session"
)

func TestSessionTimelineRepo_EventsEscalationsAndLine(t *testing.T) {
	db := openLocalTestDB(t)
	defer db.Close()
	ctx := context.Background()
	sessions, events, escalations := NewSessionRepo(db), NewEventRepo(db), NewEscalationRepo(db)
	timeline := NewSessionTimelineRepo(db)

	n := time.Now().UnixNano()
	id := fmt.Sprintf("itest-timeline-%d", n)
	convID := n % 1000000000
	key := fmt.Sprintf("nectar:%d", convID)
	// La línea de la sesión sale del registro de la línea vieja (no del struct): se registra primero.
	if _, err := db.ExecContext(ctx, `INSERT IGNORE INTO nectar_conversation_line (conversation_id, line) VALUES (?, 'legacy')`, convID); err != nil {
		t.Fatalf("registro de línea: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM nectar_conversation_line WHERE conversation_id = ?", convID)
		_, _ = db.ExecContext(ctx, "DELETE FROM chat_events WHERE session_id = ?", id)
		_, _ = db.ExecContext(ctx, "DELETE FROM escalations WHERE session_id = ?", id)
		_, _ = db.ExecContext(ctx, "DELETE FROM sessions WHERE id = ?", id)
	})
	if err := sessions.Create(ctx, &session.Session{
		ID: id, PhoneNumber: key, CurrentState: "MAIN_MENU",
		Status: session.StatusActive, ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := events.Insert(ctx, &ChatEvent{SessionID: id, PhoneNumber: key, EventType: "menu_selected", CreatedAt: time.Now()}); err != nil {
		t.Fatalf("event: %v", err)
	}
	if err := escalations.Create(ctx, id, key, "MAIN_MENU", "siau", "", "", ""); err != nil {
		t.Fatalf("escalation: %v", err)
	}

	evs, err := timeline.FindEventsBySession(ctx, id, 100)
	if err != nil || len(evs) != 1 || evs[0].EventType != "menu_selected" {
		t.Fatalf("eventos de la sesión: %+v %v", evs, err)
	}
	if evs[0].NectarLine != "legacy" {
		t.Fatalf("el evento trae la línea de su sesión: %q", evs[0].NectarLine)
	}
	escs, err := timeline.FindEscalationsBySession(ctx, id)
	if err != nil || len(escs) != 1 || escs[0].FromState != "MAIN_MENU" || escs[0].Reason != "siau" {
		t.Fatalf("escalaciones de la sesión: %+v %v", escs, err)
	}

	byPhone, err := events.FindByPhone(ctx, key, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "", 10)
	if err != nil || len(byPhone) == 0 || byPhone[0].NectarLine != "legacy" {
		t.Fatalf("/events lee nectar_line: %+v %v", byPhone, err)
	}
}
