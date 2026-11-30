//go:build integration

package local

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// ConfirmationReminders: solo avisos de tipo confirmation con cita, desde la fecha dada, con su estado y
// si alcanzaron a salir (unsent).
func TestConfirmationReminders(t *testing.T) {
	db := openLocalTestDB(t)
	defer db.Close()
	ctx := context.Background()
	repo := NewNotificationRepo(db)
	n := time.Now().UnixNano()
	id := func(s string) string { return fmt.Sprintf("itrem%s-%d", s, n%1000000000) }
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM notification_history WHERE appointment_id LIKE ?", fmt.Sprintf("itrem%%-%d", n%1000000000))
	})
	ins := func(typ, appt, status string, unsent int, age time.Duration) {
		if _, err := db.ExecContext(ctx, `INSERT INTO notification_history (phone, type, appointment_id, status, created_at, unsent)
			VALUES ('+573000000000', ?, ?, ?, ?, ?)`, typ, appt, status, time.Now().Add(-age), unsent); err != nil {
			t.Fatal(err)
		}
	}
	ins("confirmation", id("A"), "confirmed", 0, time.Hour)
	ins("confirmation", id("B"), "escalated_to_ivr", 1, time.Hour)
	ins("waiting_list", id("C"), "confirmed", 0, time.Hour)
	ins("confirmation", id("D"), "confirmed", 0, 60*24*time.Hour)

	got, err := repo.ConfirmationReminders(ctx, time.Now().AddDate(0, 0, -45))
	if err != nil {
		t.Fatal(err)
	}
	mine := map[string]bool{}
	for _, r := range got {
		switch r.CitaID {
		case id("A"):
			mine["A"] = r.Status == "confirmed" && !r.Unsent
		case id("B"):
			mine["B"] = r.Status == "escalated_to_ivr" && r.Unsent
		case id("C"), id("D"):
			t.Errorf("no debía venir: %+v", r)
		}
	}
	if !mine["A"] || !mine["B"] {
		t.Errorf("esperaba A y B con su estado: %v (%d filas)", mine, len(got))
	}
}
