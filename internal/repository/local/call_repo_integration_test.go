//go:build integration

// Registro de llamadas IVR (migración 053) contra MySQL real. Correr con: make test-integration
// (requiere LOCAL_TEST_DSN).
package local

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/notifications"
)

func TestCallRepo_UpdateCallDetails(t *testing.T) {
	db := openLocalTestDB(t)
	ctx := context.Background()
	repo := NewCallRepo(db)
	// Un call_control_id de Telnyx puede pasar de 100 caracteres (el ancho viejo de bird_call_id).
	callID := fmt.Sprintf("v3:itest-%d-%s", time.Now().UnixNano(), strings.Repeat("x", 100))
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM communication_calls WHERE bird_call_id = ?", callID) })

	if err := repo.InsertCall(ctx, callID, "+573000000000", "APT-ITEST"); err != nil {
		t.Fatalf("insert: %v", err)
	}
	answered := time.Now().Truncate(time.Second)
	dur := 42
	if err := repo.UpdateCallDetails(ctx, callID, notifications.CallDetails{
		Provider: "telnyx", Keys: "1", HangupCause: "normal_clearing", AnsweredAt: &answered, DurationSec: &dur,
	}); err != nil {
		t.Fatalf("update: %v", err)
	}
	var provider, keys, cause string
	var gotDur int
	var gotAnswered time.Time
	err := db.QueryRowContext(ctx,
		`SELECT provider, dtmf_keys, hangup_cause, duration_sec, answered_at FROM communication_calls WHERE bird_call_id = ?`,
		callID).Scan(&provider, &keys, &cause, &gotDur, &gotAnswered)
	if err != nil {
		t.Fatalf("select: %v", err)
	}
	if provider != "telnyx" || keys != "1" || cause != "normal_clearing" || gotDur != 42 || !gotAnswered.Equal(answered) {
		t.Fatalf("columnas: %s %s %s %d %v", provider, keys, cause, gotDur, gotAnswered)
	}
	// Un campo vacío no borra lo que ya había.
	if err := repo.UpdateCallDetails(ctx, callID, notifications.CallDetails{HangupCause: "time_limit"}); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT dtmf_keys FROM communication_calls WHERE bird_call_id = ?`, callID).Scan(&keys); err != nil || keys != "1" {
		t.Fatalf("la tecla se conserva: %q %v", keys, err)
	}
}
