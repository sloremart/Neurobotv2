package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

func TestAnalyticsRangeFromRequest(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	cases := []struct {
		name, query      string
		defaultDays      int
		wantFrom, wantTo string
		wantErr          bool
	}{
		{name: "rango explícito", query: "from=2026-11-01&to=2026-12-01", defaultDays: 30, wantFrom: "2026-11-01", wantTo: "2026-12-01"},
		{name: "dias", query: "dias=30", defaultDays: 4, wantFrom: "2026-10-30", wantTo: "2026-11-30"},
		{name: "por defecto", query: "", defaultDays: 4, wantFrom: "2026-11-25", wantTo: "2026-11-30"},
		{name: "más de 92 días", query: "from=2026-08-01&to=2026-11-29", defaultDays: 30, wantErr: true},
		{name: "92 días justos", query: "from=2026-08-29&to=2026-11-29", defaultDays: 30, wantFrom: "2026-08-29", wantTo: "2026-11-29"},
		{name: "to igual a from", query: "from=2026-11-10&to=2026-11-10", defaultDays: 30, wantErr: true},
		{name: "from inválido", query: "from=x&to=2026-11-10", defaultDays: 30, wantErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/x?"+c.query, nil)
			from, to, err := analyticsRangeFromRequest(r, c.defaultDays, now)
			if c.wantErr {
				if err == nil {
					t.Fatalf("esperaba error, got %s..%s", from, to)
				}
				return
			}
			if err != nil {
				t.Fatalf("error inesperado: %v", err)
			}
			if from != c.wantFrom || to != c.wantTo {
				t.Errorf("got %s..%s, want %s..%s", from, to, c.wantFrom, c.wantTo)
			}
		})
	}
}

func TestHandleSiesaSlotRecovery_PassesRange(t *testing.T) {
	var gotFrom, gotTo string
	calls := 0
	analytics := &mockSiesaAnalyticsReader{
		slotRecoveryFn: func(_ context.Context, from, to string) (domain.SlotRecoveryData, error) {
			calls++
			gotFrom, gotTo = from, to
			return domain.SlotRecoveryData{}, nil
		},
	}
	h := &InternalHandler{siesaAnalytics: analytics}

	rec := httptest.NewRecorder()
	h.HandleSiesaSlotRecovery(rec, httptest.NewRequest("GET", "/x?from=2026-11-01&to=2026-12-01", nil))
	if rec.Code != http.StatusOK || gotFrom != "2026-11-01" || gotTo != "2026-12-01" {
		t.Fatalf("code=%d rango=%s..%s", rec.Code, gotFrom, gotTo)
	}

	rec = httptest.NewRecorder()
	h.HandleSiesaSlotRecovery(rec, httptest.NewRequest("GET", "/x?from=2026-01-01&to=2026-12-01", nil))
	if rec.Code != http.StatusBadRequest || calls != 1 {
		t.Fatalf("rango largo: code=%d calls=%d, want 400 sin llamar al repo", rec.Code, calls)
	}
}

func TestHandleSiesaConciliacion_PassesRange(t *testing.T) {
	var gotFrom, gotTo string
	calls := 0
	analytics := &mockSiesaAnalyticsReader{
		botAppointmentsFn: func(_ context.Context, _, from, to string) ([]domain.BotAppointmentCup, error) {
			calls++
			gotFrom, gotTo = from, to
			return nil, nil
		},
	}
	h := &InternalHandler{siesaAnalytics: analytics, cupsMedico: &mockCupsMedicoReader{}}

	rec := httptest.NewRecorder()
	h.HandleSiesaConciliacion(rec, httptest.NewRequest("GET", "/x?from=2026-11-01&to=2026-12-01", nil))
	if rec.Code != http.StatusOK || gotFrom != "2026-11-01" || gotTo != "2026-12-01" {
		t.Fatalf("code=%d rango=%s..%s", rec.Code, gotFrom, gotTo)
	}

	rec = httptest.NewRecorder()
	h.HandleSiesaConciliacion(rec, httptest.NewRequest("GET", "/x?from=2026-01-01&to=2026-12-01", nil))
	if rec.Code != http.StatusBadRequest || calls != 1 {
		t.Fatalf("rango largo: code=%d calls=%d, want 400 sin llamar al repo", rec.Code, calls)
	}
}
