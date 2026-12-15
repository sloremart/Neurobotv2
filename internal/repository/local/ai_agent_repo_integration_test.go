//go:build integration

// Repositorio del asistente con IA (migración 055) contra MySQL real. Correr con: make test-integration
// (requiere LOCAL_TEST_DSN).
package local

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestAIAgentRepo_Lifecycle(t *testing.T) {
	db := openLocalTestDB(t)
	ctx := context.Background()
	repo := NewAIAgentRepo(db)
	sess := fmt.Sprintf("itest-%d", time.Now().UnixNano())

	id, err := repo.Start(ctx, sess, "conv-itest", "ocr_sin_codigo", "VALIDATE_OCR")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM ai_agent_actions WHERE conversation_id = ?", id)
		_, _ = db.ExecContext(ctx, "DELETE FROM ai_agent_conversations WHERE id = ?", id)
	})
	from := time.Now().Add(-time.Minute)

	if err := repo.AddTurn(ctx, id, 100, 20); err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	if err := repo.AddTurn(ctx, id, 50, 10); err != nil {
		t.Fatalf("turn 2: %v", err)
	}
	if err := repo.LogAction(ctx, id, "search_slots", "ok", 120); err != nil {
		t.Fatalf("action: %v", err)
	}
	if err := repo.Finish(ctx, id, "returned_to_bot"); err != nil {
		t.Fatalf("finish: %v", err)
	}

	var turns, in, out int
	var outcome string
	if err := db.QueryRowContext(
		ctx,
		"SELECT turns, input_tokens, output_tokens, outcome FROM ai_agent_conversations WHERE id = ?", id,
	).Scan(&turns, &in, &out, &outcome); err != nil {
		t.Fatalf("read: %v", err)
	}
	if turns != 2 || in != 150 || out != 30 || outcome != "returned_to_bot" {
		t.Fatalf("row = turns %d in %d out %d outcome %q", turns, in, out, outcome)
	}

	sum, err := repo.Summary(ctx, from, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if sum.ByReason["ocr_sin_codigo"] < 1 || sum.ByOutcome["returned_to_bot"] < 1 || sum.TotalTurns < 2 {
		t.Fatalf("summary = %+v", sum)
	}
}

func TestAIAgentRepo_TryReserveMonth(t *testing.T) {
	db := openLocalTestDB(t)
	ctx := context.Background()
	repo := NewAIAgentRepo(db)
	month := time.Now().Format("2006-01")
	var prev *int
	var p int
	if err := db.QueryRowContext(ctx, "SELECT count FROM ai_agent_monthly WHERE month = ?", month).Scan(&p); err == nil {
		prev = &p
	}
	t.Cleanup(func() {
		if prev != nil {
			_, _ = db.ExecContext(ctx, "UPDATE ai_agent_monthly SET count = ? WHERE month = ?", *prev, month)
		} else {
			_, _ = db.ExecContext(ctx, "DELETE FROM ai_agent_monthly WHERE month = ?", month)
		}
	})
	_, _ = db.ExecContext(ctx, "DELETE FROM ai_agent_monthly WHERE month = ?", month)

	// Límite 0: siempre permite y no escribe.
	if ok, err := repo.TryReserveMonth(ctx, 0); err != nil || !ok {
		t.Fatalf("limit 0 = %v, %v", ok, err)
	}
	var n int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM ai_agent_monthly WHERE month = ?", month).Scan(&n); err != nil || n != 0 {
		t.Fatalf("limit 0 wrote a row: n=%d err=%v", n, err)
	}
	for i, want := range []bool{true, true, false} {
		ok, err := repo.TryReserveMonth(ctx, 2)
		if err != nil || ok != want {
			t.Fatalf("reserve %d = %v, %v; want %v", i+1, ok, err, want)
		}
	}
}
