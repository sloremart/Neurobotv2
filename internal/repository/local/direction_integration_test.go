//go:build integration

// Cruces del panel de dirección contra MySQL real: citas que nacieron de la lista de espera y citas
// que salvó un recordatorio. Correr con: make test-integration (requiere LOCAL_TEST_DSN).
package local

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestWLBookedAppointments(t *testing.T) {
	db := openLocalTestDB(t)
	defer db.Close()
	ctx := context.Background()
	repo := NewWaitingListRepo(db)

	n := time.Now().UnixNano()
	a1, a2, a3 := fmt.Sprintf("itA1-%d", n), fmt.Sprintf("itA2-%d", n), fmt.Sprintf("itA3-%d", n)
	wlID := fmt.Sprintf("itwl-%d", n)
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM waiting_list WHERE id = ?", wlID)
		_, _ = db.ExecContext(ctx, "DELETE FROM flow_events WHERE ref_id = ?", a2)
	})
	if err := repo.Create(ctx, sampleWLEntry(wlID, "+573000000001")); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE waiting_list SET appointment_id = ? WHERE id = ?", a1, wlID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO flow_events (trace_id, flow, step, level, outcome, ref_id)
		VALUES ('it', 'lista_espera', 'booked', 2, 'ok', ?)`, a2); err != nil {
		t.Fatal(err)
	}

	got, err := repo.WLBookedAppointments(ctx, []string{a1, a2, a3})
	if err != nil {
		t.Fatalf("WLBookedAppointments: %v", err)
	}
	if len(got) != 2 || !got[a1] || !got[a2] || got[a3] {
		t.Fatalf("esperaba {%s, %s}, got %v", a1, a2, got)
	}
	count, err := repo.CountWLBookings(ctx, []string{a1, a2, a3})
	if err != nil || count != 2 {
		t.Fatalf("CountWLBookings debe seguir dando 2: %d, %v", count, err)
	}
	empty, err := repo.WLBookedAppointments(ctx, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("lista vacía: %v, %v", empty, err)
	}
}

func TestReminderRescheduledAppointments(t *testing.T) {
	db := openLocalTestDB(t)
	defer db.Close()
	ctx := context.Background()
	events := NewEventRepo(db)

	n := time.Now().UnixNano()
	id := func(s string) string { return fmt.Sprintf("it%s-%d", s, n) }
	s1, s2, s3 := id("S1"), id("S2"), id("S3")
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM chat_events WHERE session_id IN (?, ?, ?)", s1, s2, s3)
	})
	for _, ev := range []ChatEvent{
		{
			SessionID: s1, PhoneNumber: "+573000000001", EventType: "notification_reschedule_self_service",
			EventData: map[string]interface{}{"appointment_id": id("OLD1")},
		},
		{
			SessionID: s1, PhoneNumber: "+573000000001", EventType: "appointment_created",
			EventData: map[string]interface{}{"appointment_id": id("N1"), "reschedule_from": id("OLD1")},
		},
		{SessionID: s2, PhoneNumber: "+573000000002", EventType: "notification_reschedule_confirmed"},
		{
			SessionID: s2, PhoneNumber: "+573000000002", EventType: "appointment_created",
			EventData: map[string]interface{}{"appointment_id": id("N2"), "reschedule_from": id("OLD2")},
		},
		{
			SessionID: s3, PhoneNumber: "+573000000003", EventType: "appointment_created",
			EventData: map[string]interface{}{"appointment_id": id("N3"), "reschedule_from": id("OLD3")},
		},
	} {
		ev.CreatedAt = time.Now()
		if err := events.Insert(ctx, &ev); err != nil {
			t.Fatalf("insert: %v", err)
		}
	}

	got, err := events.ReminderRescheduledAppointments(ctx, []string{id("N1"), id("N2"), id("N3")})
	if err != nil {
		t.Fatalf("ReminderRescheduledAppointments: %v", err)
	}
	if len(got) != 2 || !got[id("N1")] || !got[id("N2")] {
		t.Fatalf("esperaba N1 y N2, got %v", got)
	}
}
