package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	localrepo "github.com/neuro-bot/neuro-bot/internal/repository/local"
)

// AIAgentSummaryReader cuenta las conversaciones del asistente virtual con IA (local.AIAgentRepo).
type AIAgentSummaryReader interface {
	Summary(ctx context.Context, from, to time.Time) (localrepo.AIAgentSummary, error)
}

// AIAgentSummaryHandler atiende GET /api/internal/ai-agent/summary?from&to (con INTERNAL_API_KEY): las
// conversaciones del asistente iniciadas en [from, to), por motivo y por desenlace («open» = sin
// cerrar), y sus turnos. Solo agregados: ningún dato de pacientes.
type AIAgentSummaryHandler struct {
	reader AIAgentSummaryReader
	now    func() time.Time
}

// NewAIAgentSummaryHandler arma el handler.
func NewAIAgentSummaryHandler(reader AIAgentSummaryReader) *AIAgentSummaryHandler {
	return &AIAgentSummaryHandler{reader: reader, now: time.Now}
}

// ServeHTTP aplica las reglas de rango de /ivr/calls: YYYY-MM-DD, to exclusivo, máximo 92 días (más =
// 400); sin rango, los últimos 7 días.
func (h *AIAgentSummaryHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	from, to, err := analyticsRangeFromRequest(r, 7, h.now())
	if err != nil {
		http.Error(w, "invalid range", http.StatusBadRequest)
		return
	}
	loc := h.now().Location()
	f, _ := time.ParseInLocation("2006-01-02", from, loc)
	t, _ := time.ParseInLocation("2006-01-02", to, loc)
	sum, err := h.reader.Summary(r.Context(), f, t)
	if err != nil {
		slog.Error("ai agent summary", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if sum.ByReason == nil {
		sum.ByReason = map[string]int{}
	}
	if sum.ByOutcome == nil {
		sum.ByOutcome = map[string]int{}
	}
	writeJSON(w, map[string]interface{}{
		"from": from, "to": to,
		"by_reason": sum.ByReason, "by_outcome": sum.ByOutcome, "total_turns": sum.TotalTurns,
	})
}
