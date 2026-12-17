package api

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/llm"
	localrepo "github.com/neuro-bot/neuro-bot/internal/repository/local"
)

type fakeAIAgentConversations struct {
	rows      []localrepo.AIAgentConversationRow
	truncated bool
	detail    localrepo.AIAgentConversationDetail
	found     bool
	from, to  time.Time
	filter    localrepo.AIAgentFilter
	calls     int
}

func (f *fakeAIAgentConversations) ListConversations(_ context.Context, from, to time.Time, flt localrepo.AIAgentFilter) ([]localrepo.AIAgentConversationRow, bool, error) {
	f.calls++
	f.from, f.to, f.filter = from, to, flt
	return f.rows, f.truncated, nil
}

func (f *fakeAIAgentConversations) GetConversation(_ context.Context, _ int64) (localrepo.AIAgentConversationDetail, bool, error) {
	return f.detail, f.found, nil
}

func newConvHandler(reader AIAgentConversationsReader) *AIAgentConversationsHandler {
	h := NewAIAgentConversationsHandler(reader)
	h.now = func() time.Time { return time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC) }
	return h
}

func listBody(t *testing.T, h *AIAgentConversationsHandler, q string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.List(rec, httptest.NewRequest(http.MethodGet, "/api/internal/ai-agent/conversations"+q, nil))
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec.Code, body
}

func TestAIAgentConversations_ListRangeAndFilters(t *testing.T) {
	f := &fakeAIAgentConversations{truncated: true}
	h := newConvHandler(f)

	code, _ := listBody(t, h, "?from=2026-01-01&to=2026-04-04")
	if code != http.StatusBadRequest || f.calls != 0 {
		t.Fatalf("93 días: status %d, calls %d", code, f.calls)
	}

	code, body := listBody(t, h, "?from=2026-12-01&to=2026-12-10&reason=max_reintentos&outcome=open&cause=x")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if f.filter != (localrepo.AIAgentFilter{Reason: "max_reintentos", Outcome: "open", Cause: "x"}) {
		t.Fatalf("filtro %+v", f.filter)
	}
	if body["truncated"] != true || body["from"] != "2026-12-01" || body["to"] != "2026-12-10" {
		t.Fatalf("cuerpo %v", body)
	}
	if c, ok := body["conversations"].([]any); !ok || len(c) != 0 {
		t.Fatalf("conversations debe ser [] : %v", body["conversations"])
	}

	code, body = listBody(t, h, "")
	if code != http.StatusOK || body["from"] != "2026-12-08" || body["to"] != "2026-12-16" {
		t.Fatalf("sin rango: %d %v", code, body)
	}
}

func oneRow(model, orderModel string, u llm.Usage, oi, oo int) localrepo.AIAgentConversationRow {
	return localrepo.AIAgentConversationRow{
		ID: 5, SessionID: "s1", Reason: "r", Step: "st", StartedAt: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC),
		Model: model, OrderModel: orderModel, Usage: u, OrderInputTokens: oi, OrderOutputTokens: oo,
	}
}

func firstConv(t *testing.T, row localrepo.AIAgentConversationRow) map[string]any {
	t.Helper()
	h := newConvHandler(&fakeAIAgentConversations{rows: []localrepo.AIAgentConversationRow{row}})
	_, body := listBody(t, h, "")
	return body["conversations"].([]any)[0].(map[string]any)
}

func TestAIAgentConversations_CostNullWhenModelUnpriced(t *testing.T) {
	c := firstConv(t, oneRow("modelo-x", "", llm.Usage{InputTokens: 10}, 0, 0))
	if v, ok := c["cost_usd"]; !ok || v != nil {
		t.Fatalf("cost_usd = %v (presente %v)", v, ok)
	}
	if c["outcome"] != "open" || c["ended_at"] != nil || c["cause"] != nil || c["order_model"] != nil {
		t.Fatalf("fila abierta: %v", c)
	}
	// La orden con tokens y sin precio también deja el costo en null.
	c = firstConv(t, oneRow("claude-opus-5-5", "modelo-x", llm.Usage{InputTokens: 10}, 5, 5))
	if c["cost_usd"] != nil {
		t.Fatalf("orden sin precio: %v", c["cost_usd"])
	}
	// Un modelo vacío sale como null, igual que order_model.
	c = firstConv(t, oneRow("", "", llm.Usage{}, 0, 0))
	if v, ok := c["model"]; !ok || v != nil {
		t.Fatalf("model vacío = %v (presente %v)", v, ok)
	}
	// Sin tokens en ninguna parte, el costo es 0.
	c = firstConv(t, oneRow("modelo-x", "", llm.Usage{}, 0, 0))
	if c["cost_usd"] != float64(0) {
		t.Fatalf("sin tokens: %v", c["cost_usd"])
	}
}

func TestAIAgentConversations_CostSumsOrder(t *testing.T) {
	c := firstConv(t, oneRow("claude-opus-5-5", "claude-opus-5-5",
		llm.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000, CacheWriteTokens: 1_000_000, CacheReadTokens: 1_000_000},
		1_000_000, 1_000_000))
	want := (4.0 + 20 + 5 + 0.20) + (4.0 + 20)
	if got, _ := c["cost_usd"].(float64); math.Abs(got-want) > 1e-9 {
		t.Fatalf("cost_usd = %v, quiero %v", c["cost_usd"], want)
	}
}

func TestAIAgentConversations_DetailNotFoundAndBadID(t *testing.T) {
	h := newConvHandler(&fakeAIAgentConversations{})
	for id, want := range map[string]int{"abc": http.StatusBadRequest, "99": http.StatusNotFound} {
		req := httptest.NewRequest(http.MethodGet, "/api/internal/ai-agent/conversations/"+id, nil)
		req.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		h.Detail(rec, req)
		if rec.Code != want {
			t.Fatalf("id %s: status %d, quiero %d", id, rec.Code, want)
		}
	}
}

func TestAIAgentConversations_NoPhoneInJSON(t *testing.T) {
	end := time.Date(2026, 12, 14, 9, 5, 0, 0, time.UTC)
	row := oneRow("claude-opus-5-5", "", llm.Usage{InputTokens: 1}, 0, 0)
	row.EndedAt, row.Outcome = &end, "returned_to_bot"
	f := &fakeAIAgentConversations{found: true, detail: localrepo.AIAgentConversationDetail{
		AIAgentConversationRow: row,
		HandoffSummary:         "resumen",
		Messages:               []localrepo.AIAgentMessageRow{{Seq: 1, Role: "user", Text: "hola", CreatedAt: end}},
		Actions:                []localrepo.AIAgentActionRow{{Name: "turno", Result: "ok", Ms: 7, CreatedAt: end}},
	}, rows: []localrepo.AIAgentConversationRow{row}}
	h := newConvHandler(f)

	req := httptest.NewRequest(http.MethodGet, "/api/internal/ai-agent/conversations/5", nil)
	req.SetPathValue("id", "5")
	rec := httptest.NewRecorder()
	h.Detail(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	listRec := httptest.NewRecorder()
	h.List(listRec, httptest.NewRequest(http.MethodGet, "/x", nil))
	for _, raw := range []string{rec.Body.String(), listRec.Body.String()} {
		var m map[string]any
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(raw, `"phone"`) || strings.Contains(raw, "conversation_id") {
			t.Fatalf("el JSON no debe llevar teléfono ni conversation_id: %s", raw)
		}
	}
	var d map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &d)
	acts := d["actions"].([]any)[0].(map[string]any)
	if d["handoff_summary"] != "resumen" || acts["detail"] != nil || d["outcome"] != "returned_to_bot" || d["ended_at"] == nil {
		t.Fatalf("detalle: %s", rec.Body.String())
	}
}
