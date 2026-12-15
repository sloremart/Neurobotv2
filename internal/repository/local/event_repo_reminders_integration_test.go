//go:build integration

// Idempotencia del recordatorio de día antes contra MySQL real: RemindersSentSince devuelve solo las
// citas con notification_sent type confirmation desde since (ni otro tipo, ni otro evento, ni antes).
// Correr con: make test-integration (requiere LOCAL_TEST_DSN).
package local

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestRemindersSentSince_SQL(t *testing.T) {
	db := openLocalTestDB(t)
	defer db.Close()
	ctx := context.Background()
	events := NewEventRepo(db)

	n := time.Now().UnixNano()
	sessID := fmt.Sprintf("itest-rem-%d", n)
	id := func(s string) string { return fmt.Sprintf("itest-%d-%s", n, s) }
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM chat_events WHERE session_id = ?", sessID) })

	since := time.Now().Add(-time.Hour)
	for _, ev := range []ChatEvent{
		{EventType: "notification_sent", EventData: map[string]interface{}{"type": "confirmation", "appointment_id": id("hoy")}, CreatedAt: time.Now()},
		{EventType: "notification_sent", EventData: map[string]interface{}{"type": "confirmation", "appointment_id": id("antes")}, CreatedAt: since.Add(-time.Minute)},
		{EventType: "notification_sent", EventData: map[string]interface{}{"type": "confirmation_same_day", "appointment_id": id("mismo-dia")}, CreatedAt: time.Now()},
		{EventType: "notification_send_failed", EventData: map[string]interface{}{"type": "confirmation", "appointment_id": id("fallo")}, CreatedAt: time.Now()},
	} {
		ev.SessionID, ev.PhoneNumber = sessID, "+573000000000"
		if err := events.Insert(ctx, &ev); err != nil {
			t.Fatalf("insert: %v", err)
		}
	}
	got, err := events.RemindersSentSince(ctx, since)
	if err != nil {
		t.Fatal(err)
	}
	if !got[id("hoy")] || got[id("antes")] || got[id("mismo-dia")] || got[id("fallo")] {
		t.Fatalf("solo la de hoy con type confirmation: %v", got)
	}
}
