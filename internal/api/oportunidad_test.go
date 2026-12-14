package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
)

func TestHandleSiesaOportunidad_OK(t *testing.T) {
	var gotCedula, gotFrom, gotTo string
	analytics := &mockSiesaAnalyticsReader{
		opportunityFn: func(_ context.Context, cedula, from, to string) (domain.OpportunityData, error) {
			gotCedula, gotFrom, gotTo = cedula, from, to
			return domain.OpportunityData{
				ByAsunto: []domain.OpportunityAsuntoRow{
					{Asunto: 8, Bot: true, Days: 12, Count: 3},
					{Asunto: 4, Bot: false, Days: 5, Count: 2},
				},
				ByContract: []domain.OpportunityContractRow{
					{Contract: "4", Name: "SANITAS EVENTO CONTRIBUTIVO", Consult: true, Bot: true, Days: 12, Count: 3},
				},
			}, nil
		},
	}
	h := &InternalHandler{siesaAnalytics: analytics, cfg: &config.Config{SIESAAssignUserCedula: "1029987853"}}
	rec := httptest.NewRecorder()
	h.HandleSiesaOportunidad(rec, httptest.NewRequest("GET", "/x?from=2026-11-01&to=2026-12-01", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	if gotCedula != "1029987853" || gotFrom != "2026-11-01" || gotTo != "2026-12-01" {
		t.Errorf("args=%q %q %q", gotCedula, gotFrom, gotTo)
	}
	var resp struct {
		From, To          string
		BotUserConfigured bool                            `json:"bot_user_configured"`
		ByAsunto          []domain.OpportunityAsuntoRow   `json:"by_asunto"`
		ByContract        []domain.OpportunityContractRow `json:"by_contrato"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.From != "2026-11-01" || resp.To != "2026-12-01" || !resp.BotUserConfigured || len(resp.ByAsunto) != 2 || len(resp.ByContract) != 1 {
		t.Errorf("respuesta inesperada: %+v", resp)
	}
}

func TestHandleSiesaOportunidad_BotNotConfigured(t *testing.T) {
	gotCedula := "sin llamar"
	analytics := &mockSiesaAnalyticsReader{
		opportunityFn: func(_ context.Context, cedula, _, _ string) (domain.OpportunityData, error) {
			gotCedula = cedula
			return domain.OpportunityData{}, nil
		},
	}
	h := &InternalHandler{siesaAnalytics: analytics, cfg: &config.Config{}}
	rec := httptest.NewRecorder()
	h.HandleSiesaOportunidad(rec, httptest.NewRequest("GET", "/x", nil))
	if rec.Code != http.StatusOK || gotCedula != "" {
		t.Fatalf("code=%d cedula=%q", rec.Code, gotCedula)
	}
	var resp map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["bot_user_configured"] != false {
		t.Errorf("bot_user_configured=%v, want false", resp["bot_user_configured"])
	}
}

func TestHandleSiesaOportunidad_BadRange(t *testing.T) {
	h := &InternalHandler{siesaAnalytics: &mockSiesaAnalyticsReader{}}
	rec := httptest.NewRecorder()
	h.HandleSiesaOportunidad(rec, httptest.NewRequest("GET", "/x?from=2026-01-01&to=2026-12-01", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code=%d, want 400", rec.Code)
	}
}

func TestHandleSiesaOportunidad_NoAnalytics(t *testing.T) {
	h := &InternalHandler{}
	rec := httptest.NewRecorder()
	h.HandleSiesaOportunidad(rec, httptest.NewRequest("GET", "/x", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code=%d, want 503", rec.Code)
	}
}
