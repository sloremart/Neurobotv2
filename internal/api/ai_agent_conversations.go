package api

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/aiagent/pricing"
	"github.com/neuro-bot/neuro-bot/internal/llm"
	localrepo "github.com/neuro-bot/neuro-bot/internal/repository/local"
)

// AIAgentConversationsReader lee las conversaciones del asistente virtual con IA (local.AIAgentRepo).
type AIAgentConversationsReader interface {
	ListConversations(ctx context.Context, from, to time.Time, f localrepo.AIAgentFilter) ([]localrepo.AIAgentConversationRow, bool, error)
	GetConversation(ctx context.Context, id int64) (localrepo.AIAgentConversationDetail, bool, error)
}

// AIAgentConversationsHandler atiende GET /api/internal/ai-agent/conversations y .../{id} (con
// INTERNAL_API_KEY): la revisión de las conversaciones del asistente. El texto ya está enmascarado en la
// base; nunca se devuelve el teléfono ni el id de conversación de Néctar.
type AIAgentConversationsHandler struct {
	reader AIAgentConversationsReader
	now    func() time.Time
}

// NewAIAgentConversationsHandler arma el handler.
func NewAIAgentConversationsHandler(reader AIAgentConversationsReader) *AIAgentConversationsHandler {
	return &AIAgentConversationsHandler{reader: reader, now: time.Now}
}

// nullStr devuelve nil (null en JSON) para el texto vacío.
func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// conversationCost suma el costo de la conversación y el de la lectura de la orden. Una parte cuenta
// solo si tiene tokens; con tokens y sin precio el costo es nil (nunca 0). Los tokens de la orden van a
// precio de entrada sin caché (la columna no distingue).
func conversationCost(r localrepo.AIAgentConversationRow) any {
	total := 0.0
	if u := r.Usage; u.InputTokens > 0 || u.OutputTokens > 0 || u.CacheWriteTokens > 0 || u.CacheReadTokens > 0 {
		c, ok := pricing.Cost(r.Model, u)
		if !ok {
			return nil
		}
		total += c
	}
	if r.OrderInputTokens > 0 || r.OrderOutputTokens > 0 {
		c, ok := pricing.Cost(r.OrderModel, llm.Usage{InputTokens: r.OrderInputTokens, OutputTokens: r.OrderOutputTokens})
		if !ok {
			return nil
		}
		total += c
	}
	return total
}

func conversationJSON(r localrepo.AIAgentConversationRow) map[string]any {
	var ended any
	if r.EndedAt != nil {
		ended = r.EndedAt.Format(time.RFC3339)
	}
	outcome := r.Outcome
	if outcome == "" {
		outcome = "open"
	}
	return map[string]any{
		"id": r.ID, "session_id": r.SessionID, "reason": r.Reason, "step": r.Step,
		"started_at": r.StartedAt.Format(time.RFC3339), "ended_at": ended,
		"outcome": outcome, "cause": nullStr(r.Cause), "model": nullStr(r.Model), "order_model": nullStr(r.OrderModel),
		"turns": r.Turns, "input_tokens": r.Usage.InputTokens, "output_tokens": r.Usage.OutputTokens,
		"cache_write_tokens": r.Usage.CacheWriteTokens, "cache_read_tokens": r.Usage.CacheReadTokens,
		"order_input_tokens": r.OrderInputTokens, "order_output_tokens": r.OrderOutputTokens,
		"cost_usd": conversationCost(r), "max_turn_ms": r.MaxTurnMs, "blocked": r.Blocked,
	}
}

// List atiende la lista: mismas reglas de rango que summary (YYYY-MM-DD, to exclusivo, máx. 92 días;
// sin rango, 7 días) y filtros opcionales reason, outcome ("open" = sin cerrar) y cause.
func (h *AIAgentConversationsHandler) List(w http.ResponseWriter, r *http.Request) {
	from, to, err := analyticsRangeFromRequest(r, 7, h.now())
	if err != nil {
		http.Error(w, "invalid range", http.StatusBadRequest)
		return
	}
	loc := h.now().Location()
	f, _ := time.ParseInLocation("2006-01-02", from, loc)
	t, _ := time.ParseInLocation("2006-01-02", to, loc)
	q := r.URL.Query()
	rows, truncated, err := h.reader.ListConversations(r.Context(), f, t,
		localrepo.AIAgentFilter{Reason: q.Get("reason"), Outcome: q.Get("outcome"), Cause: q.Get("cause")})
	if err != nil {
		slog.Error("ai agent conversations", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, conversationJSON(row))
	}
	writeJSON(w, map[string]any{"from": from, "to": to, "truncated": truncated, "conversations": out})
}

// Detail atiende una conversación con su traspaso, mensajes y acciones; registra la lectura sin contenido.
func (h *AIAgentConversationsHandler) Detail(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}
	d, found, err := h.reader.GetConversation(r.Context(), id)
	if err != nil {
		slog.Error("ai agent conversation", "id", id, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	slog.Info("ai agent conversation read", "id", id)
	msgs := make([]map[string]any, 0, len(d.Messages))
	for _, m := range d.Messages {
		msgs = append(msgs, map[string]any{"seq": m.Seq, "role": m.Role, "text": m.Text, "at": m.CreatedAt.Format(time.RFC3339)})
	}
	acts := make([]map[string]any, 0, len(d.Actions))
	for _, a := range d.Actions {
		acts = append(acts, map[string]any{"name": a.Name, "result": a.Result, "detail": nullStr(a.Detail), "ms": a.Ms, "at": a.CreatedAt.Format(time.RFC3339)})
	}
	body := conversationJSON(d.AIAgentConversationRow)
	body["handoff_summary"] = nullStr(d.HandoffSummary)
	body["messages"] = msgs
	body["actions"] = acts
	writeJSON(w, body)
}
