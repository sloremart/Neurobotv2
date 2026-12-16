package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	localrepo "github.com/neuro-bot/neuro-bot/internal/repository/local"
)

type fakeAIAgentSummary struct {
	sum      localrepo.AIAgentSummary
	err      error
	from, to time.Time
	calls    int
}

func (f *fakeAIAgentSummary) Summary(_ context.Context, from, to time.Time) (localrepo.AIAgentSummary, error) {
	f.calls++
	f.from, f.to = from, to
	return f.sum, f.err
}

// GET /api/internal/ai-agent/summary?from&to: las mismas reglas de rango que /ivr/calls (to
// exclusivo, máximo 92 días, más = 400) y solo agregados, sin datos de pacientes.
func TestAIAgentSummary_RangeRules(t *testing.T) {
	reader := &fakeAIAgentSummary{sum: localrepo.AIAgentSummary{
		ByReason:   map[string]int{"max_reintentos": 3},
		ByOutcome:  map[string]int{"returned_to_bot": 2, "open": 1},
		TotalTurns: 9,
	}}
	h := NewAIAgentSummaryHandler(reader)
	h.now = func() time.Time { return time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC) }

	for _, q := range []string{
		"from=2026-01-01&to=2026-04-04", // 93 días
		"from=2026-12-02&to=2026-12-01", // al revés
		"from=2026-12-01&to=2026-12-01", // vacío
		"from=2026-12-01",               // sin to
		"from=ayer&to=hoy",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/internal/ai-agent/summary?"+q, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status %d", q, rec.Code)
		}
	}
	if reader.calls != 0 {
		t.Fatal("un rango inválido no consulta")
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/internal/ai-agent/summary?from=2026-09-14&to=2026-12-15", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("92 días: status %d %s", rec.Code, rec.Body.String())
	}
	if !reader.from.Equal(time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC)) || !reader.to.Equal(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("rango consultado [%v, %v)", reader.from, reader.to)
	}
	var body struct {
		From       string         `json:"from"`
		To         string         `json:"to"`
		ByReason   map[string]int `json:"by_reason"`
		ByOutcome  map[string]int `json:"by_outcome"`
		TotalTurns int            `json:"total_turns"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.From != "2026-09-14" || body.To != "2026-12-15" || body.ByReason["max_reintentos"] != 3 ||
		body.ByOutcome["open"] != 1 || body.TotalTurns != 9 {
		t.Fatalf("cuerpo: %s", rec.Body.String())
	}

	// Sin rango: los últimos 7 días, como /ivr/calls.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/internal/ai-agent/summary", nil))
	if rec.Code != http.StatusOK || !reader.from.Equal(time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)) ||
		!reader.to.Equal(time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("por defecto: %d [%v, %v)", rec.Code, reader.from, reader.to)
	}

	reader.err = errors.New("bd caída")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/internal/ai-agent/summary?from=2026-12-01&to=2026-12-02", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("error de la BD: %d", rec.Code)
	}
}

// Los mapas vacíos salen como objetos, no null.
func TestAIAgentSummary_EmptyMapsAreObjects(t *testing.T) {
	h := NewAIAgentSummaryHandler(&fakeAIAgentSummary{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/internal/ai-agent/summary?from=2026-12-01&to=2026-12-02", nil))
	var body map[string]json.RawMessage
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if string(body["by_reason"]) != "{}" || string(body["by_outcome"]) != "{}" {
		t.Fatalf("cuerpo: %s", rec.Body.String())
	}
}
