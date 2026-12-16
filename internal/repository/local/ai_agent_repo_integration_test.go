//go:build integration

// Repositorio del asistente con IA (migraciones 055 y 056) contra MySQL real. Correr con: make test-integration
// (requiere LOCAL_TEST_DSN).
package local

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/session"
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

	if err := repo.AddTurn(ctx, id, llm.Usage{InputTokens: 100, OutputTokens: 20, CacheWriteTokens: 1800}); err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	if err := repo.AddTurn(ctx, id, llm.Usage{InputTokens: 50, OutputTokens: 10, CacheReadTokens: 1800}); err != nil {
		t.Fatalf("turn 2: %v", err)
	}
	if err := repo.LogAction(ctx, id, "search_slots", "ok", 120); err != nil {
		t.Fatalf("action: %v", err)
	}
	if err := repo.Finish(ctx, id, "returned_to_bot"); err != nil {
		t.Fatalf("finish: %v", err)
	}

	var turns, in, out, cacheWrite, cacheRead int
	var outcome string
	if err := db.QueryRowContext(
		ctx,
		"SELECT turns, input_tokens, output_tokens, cache_write_tokens, cache_read_tokens, outcome FROM ai_agent_conversations WHERE id = ?", id,
	).Scan(&turns, &in, &out, &cacheWrite, &cacheRead, &outcome); err != nil {
		t.Fatalf("read: %v", err)
	}
	if turns != 2 || in != 150 || out != 30 || cacheWrite != 1800 || cacheRead != 1800 || outcome != "returned_to_bot" {
		t.Fatalf("row = turns %d in %d out %d cache %d/%d outcome %q", turns, in, out, cacheWrite, cacheRead, outcome)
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

// FindInactiveSessions trae el id de la bitácora del asistente (ai_agent_conv_id) para cerrarla como
// abandonada; sin la clave, vacío.
func TestFindInactiveSessions_ReadsAIAgentConvID(t *testing.T) {
	db := openLocalTestDB(t)
	ctx := context.Background()
	repo := NewSessionRepo(db)
	base := time.Now().UnixNano()
	withID, withoutID := fmt.Sprintf("itest-ai-%d", base), fmt.Sprintf("itest-ai-%d", base+1)
	t.Cleanup(func() {
		for _, id := range []string{withID, withoutID} {
			_, _ = db.ExecContext(ctx, "DELETE FROM session_context WHERE session_id = ?", id)
			_, _ = db.ExecContext(ctx, "DELETE FROM sessions WHERE id = ?", id)
		}
	})
	for i, id := range []string{withID, withoutID} {
		s := &session.Session{
			ID: id, PhoneNumber: fmt.Sprintf("nectar:%d", base%1000000+int64(i)), CurrentState: "AI_AGENT",
			Status: session.StatusActive, ExpiresAt: time.Now().Add(time.Hour),
		}
		if err := repo.Create(ctx, s); err != nil {
			t.Fatalf("create: %v", err)
		}
		if _, err := db.ExecContext(ctx,
			"UPDATE sessions SET last_activity_at = DATE_SUB(NOW(), INTERVAL 30 MINUTE) WHERE id = ?", id); err != nil {
			t.Fatalf("age: %v", err)
		}
	}
	if err := repo.SetContext(ctx, withID, "ai_agent_conv_id", "91"); err != nil {
		t.Fatalf("set ctx: %v", err)
	}
	list, err := repo.FindInactiveSessions(ctx, 10)
	if err != nil {
		t.Fatalf("find inactive: %v", err)
	}
	got := map[string]string{}
	for _, s := range list {
		got[s.ID] = s.AIAgentConvID
	}
	if v, ok := got[withID]; !ok || v != "91" {
		t.Fatalf("con la clave: %q (%v)", v, ok)
	}
	if v, ok := got[withoutID]; !ok || v != "" {
		t.Fatalf("sin la clave: %q (%v)", v, ok)
	}
}
