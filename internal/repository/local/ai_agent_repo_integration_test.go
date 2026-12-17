//go:build integration

// Repositorio del asistente con IA (migraciones 055 y 056) contra MySQL real. Correr con: make test-integration
// (requiere LOCAL_TEST_DSN).
package local

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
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

	id, err := repo.Start(ctx, sess, "conv-itest", "ocr_sin_codigo", "VALIDATE_OCR", "claude-sonnet-5-5")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM ai_agent_actions WHERE conversation_id = ?", id)
		_, _ = db.ExecContext(ctx, "DELETE FROM ai_agent_messages WHERE conversation_id = ?", id)
		_, _ = db.ExecContext(ctx, "DELETE FROM ai_agent_conversations WHERE id = ?", id)
	})
	from := time.Now().Add(-time.Minute)

	if err := repo.AddTurn(ctx, id, llm.Usage{InputTokens: 100, OutputTokens: 20, CacheWriteTokens: 1800}); err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	if err := repo.AddTurn(ctx, id, llm.Usage{InputTokens: 50, OutputTokens: 10, CacheReadTokens: 1800}); err != nil {
		t.Fatalf("turn 2: %v", err)
	}
	if err := repo.LogAction(ctx, id, "search_slots", "ok", "", 120); err != nil {
		t.Fatalf("action: %v", err)
	}
	if err := repo.Finish(ctx, id, "returned_to_bot", "", ""); err != nil {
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

// startForTest abre una conversación y deja su limpieza registrada.
func startForTest(t *testing.T, db *sql.DB, repo *AIAgentRepo, model string) int64 {
	t.Helper()
	ctx := context.Background()
	id, err := repo.Start(ctx, fmt.Sprintf("itest-%d", time.Now().UnixNano()), "conv-itest", "ocr_sin_codigo", "VALIDATE_OCR", model)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM ai_agent_actions WHERE conversation_id = ?", id)
		_, _ = db.ExecContext(ctx, "DELETE FROM ai_agent_messages WHERE conversation_id = ?", id)
		_, _ = db.ExecContext(ctx, "DELETE FROM ai_agent_conversations WHERE id = ?", id)
	})
	return id
}

func TestAIAgentRepo_MessagesMaskedAndOrdered(t *testing.T) {
	db := openLocalTestDB(t)
	ctx := context.Background()
	repo := NewAIAgentRepo(db)
	id := startForTest(t, db, repo, "claude-sonnet-5-5")

	for _, m := range [][2]string{
		{"bot", "hola"},
		{"patient", "cédula 1023456789 correo a@b.co, orden 890274"},
		{"patient", "   "},
	} {
		if err := repo.AddMessage(ctx, id, m[0], m[1]); err != nil {
			t.Fatalf("add message: %v", err)
		}
	}
	// Un mensaje largo se recorta a 1.000 runas.
	if err := repo.AddMessage(ctx, id, "bot", strings.Repeat("ñ", 1500)); err != nil {
		t.Fatalf("add long: %v", err)
	}

	rows, err := db.QueryContext(ctx, "SELECT seq, `text` FROM ai_agent_messages WHERE conversation_id = ? ORDER BY seq", id)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var seqs []int
	var texts []string
	for rows.Next() {
		var seq int
		var text string
		if err := rows.Scan(&seq, &text); err != nil {
			t.Fatalf("scan: %v", err)
		}
		seqs = append(seqs, seq)
		texts = append(texts, text)
	}
	if len(seqs) != 3 || seqs[0] != 1 || seqs[1] != 2 || seqs[2] != 3 {
		t.Fatalf("seqs = %v", seqs)
	}
	if strings.Contains(texts[1], "1023456789") || strings.Contains(texts[1], "a@b.co") || !strings.Contains(texts[1], "890274") {
		t.Fatalf("texto mal enmascarado: %q", texts[1])
	}
	if n := len([]rune(texts[2])); n != 1000 {
		t.Fatalf("largo del recorte = %d", n)
	}
	var model string
	if err := db.QueryRowContext(ctx, "SELECT model FROM ai_agent_conversations WHERE id = ?", id).Scan(&model); err != nil || model != "claude-sonnet-5-5" {
		t.Fatalf("model = %q, %v", model, err)
	}
}

func TestAIAgentRepo_FinishCauseSummaryAndOrderUsage(t *testing.T) {
	db := openLocalTestDB(t)
	ctx := context.Background()
	repo := NewAIAgentRepo(db)
	id := startForTest(t, db, repo, "claude-sonnet-5-5")

	for i := 0; i < 2; i++ {
		if err := repo.AddOrderUsage(ctx, id, "claude-opus-5-5", llm.Usage{InputTokens: 10, CacheReadTokens: 5, OutputTokens: 3}); err != nil {
			t.Fatalf("order usage: %v", err)
		}
	}
	if err := repo.LogAction(ctx, id, "devolver_al_bot", "ok", "doc_confirmar", 12); err != nil {
		t.Fatalf("action: %v", err)
	}
	if err := repo.Finish(ctx, id, "person", "assistant", "llamar al 3001234567"); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if err := repo.Finish(ctx, id, "error", "guard", "x"); err != nil {
		t.Fatalf("finish 2: %v", err)
	}

	var in, out int
	var model, outcome, cause, summary string
	if err := db.QueryRowContext(ctx,
		"SELECT order_input_tokens, order_output_tokens, order_model, outcome, cause, handoff_summary FROM ai_agent_conversations WHERE id = ?", id,
	).Scan(&in, &out, &model, &outcome, &cause, &summary); err != nil {
		t.Fatalf("read: %v", err)
	}
	if in != 30 || out != 6 || model != "claude-opus-5-5" || outcome != "person" || cause != "assistant" {
		t.Fatalf("row = in %d out %d model %q outcome %q cause %q", in, out, model, outcome, cause)
	}
	if strings.Contains(summary, "3001234567") || !strings.Contains(summary, "llamar al") {
		t.Fatalf("summary = %q", summary)
	}
	var detail string
	if err := db.QueryRowContext(ctx, "SELECT detail FROM ai_agent_actions WHERE conversation_id = ?", id).Scan(&detail); err != nil || detail != "doc_confirmar" {
		t.Fatalf("detail = %q, %v", detail, err)
	}
}

func TestAIAgentRepo_PurgeTranscripts(t *testing.T) {
	db := openLocalTestDB(t)
	ctx := context.Background()
	repo := NewAIAgentRepo(db)
	oldID := startForTest(t, db, repo, "m")
	newID := startForTest(t, db, repo, "m")

	for _, id := range []int64{oldID, newID} {
		for _, text := range []string{"uno", "dos"} {
			if err := repo.AddMessage(ctx, id, "bot", text); err != nil {
				t.Fatalf("add message: %v", err)
			}
		}
		if err := repo.LogAction(ctx, id, "devolver_al_bot", "bloqueado", "", 1); err != nil {
			t.Fatalf("action: %v", err)
		}
		if err := repo.AddTurn(ctx, id, llm.Usage{InputTokens: 7, OutputTokens: 2}); err != nil {
			t.Fatalf("turn: %v", err)
		}
		if err := repo.Finish(ctx, id, "person", "assistant", "resumen"); err != nil {
			t.Fatalf("finish: %v", err)
		}
	}
	// La conversación vieja tiene 31 días; uno de sus mensajes conserva un created_at reciente: manda la conversación.
	if _, err := db.ExecContext(ctx, "UPDATE ai_agent_conversations SET started_at = DATE_SUB(NOW(), INTERVAL 31 DAY) WHERE id = ?", oldID); err != nil {
		t.Fatalf("age conv: %v", err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE ai_agent_messages SET created_at = DATE_SUB(NOW(), INTERVAL 31 DAY) WHERE conversation_id = ? AND seq = 1", oldID); err != nil {
		t.Fatalf("age message: %v", err)
	}

	if _, err := repo.PurgeTranscripts(ctx, time.Now().AddDate(0, 0, -30)); err != nil {
		t.Fatalf("purge: %v", err)
	}
	count := func(q string, id int64) int {
		var n int
		if err := db.QueryRowContext(ctx, q, id).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}
	if n := count("SELECT COUNT(*) FROM ai_agent_messages WHERE conversation_id = ?", oldID); n != 0 {
		t.Fatalf("mensajes viejos = %d", n)
	}
	if n := count("SELECT COUNT(*) FROM ai_agent_messages WHERE conversation_id = ?", newID); n != 2 {
		t.Fatalf("mensajes nuevos = %d", n)
	}
	if n := count("SELECT COUNT(*) FROM ai_agent_conversations WHERE id = ? AND handoff_summary IS NULL AND input_tokens = 7", oldID); n != 1 {
		t.Fatal("la conversación vieja debe seguir, con su resumen en NULL y sus tokens")
	}
	if n := count("SELECT COUNT(*) FROM ai_agent_conversations WHERE id = ? AND handoff_summary = 'resumen'", newID); n != 1 {
		t.Fatal("la conversación nueva debe quedar intacta")
	}
	if n := count("SELECT COUNT(*) FROM ai_agent_actions WHERE conversation_id = ? AND result = 'bloqueado'", oldID); n != 1 {
		t.Fatalf("acciones viejas = %d", n)
	}
}
