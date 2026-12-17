package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
)

func TestHandleSiesaEstudiosSueno_OK(t *testing.T) {
	var gotCedula, gotFrom, gotTo string
	analytics := &mockSiesaAnalyticsReader{
		sleepStudiesFn: func(_ context.Context, cedula, from, to string) ([]domain.SleepStudyCount, error) {
			gotCedula, gotFrom, gotTo = cedula, from, to
			return []domain.SleepStudyCount{
				{Cups: "891704", Weekday: 2, Hour: 19, TipoServicio: 16, PrimeraVezControl: 2, Cantidad: 1, ByBot: false, Citas: 4},
			}, nil
		},
	}
	h := &InternalHandler{siesaAnalytics: analytics, cfg: &config.Config{SIESAAssignUserCedula: "1029987853"}}
	rec := httptest.NewRecorder()
	h.HandleSiesaEstudiosSueno(rec, httptest.NewRequest("GET", "/x?from=2026-11-01&to=2026-12-01", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	if gotCedula != "1029987853" || gotFrom != "2026-11-01" || gotTo != "2026-12-01" {
		t.Errorf("args=%q %q %q", gotCedula, gotFrom, gotTo)
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	rows, _ := resp["estudios"].([]interface{})
	if resp["from"] != "2026-11-01" || resp["to"] != "2026-12-01" || len(rows) != 1 || resp["bot_user_configured"] != true {
		t.Errorf("respuesta inesperada: %v", resp)
	}
	// Sin datos de paciente: solo estas claves por fila.
	allowed := map[string]bool{
		"cups": true, "dia_semana": true, "hora": true, "tipo_servicio": true,
		"primera_vez_control": true, "cantidad": true, "bot": true, "citas": true,
	}
	for k := range rows[0].(map[string]interface{}) {
		if !allowed[k] {
			t.Errorf("campo inesperado %q", k)
		}
	}
}

func TestHandleSiesaEstudiosSueno_DefaultRange30Days(t *testing.T) {
	var gotFrom, gotTo string
	analytics := &mockSiesaAnalyticsReader{
		sleepStudiesFn: func(_ context.Context, _, from, to string) ([]domain.SleepStudyCount, error) {
			gotFrom, gotTo = from, to
			return nil, nil
		},
	}
	h := &InternalHandler{siesaAnalytics: analytics, cfg: &config.Config{}}
	rec := httptest.NewRecorder()
	h.HandleSiesaEstudiosSueno(rec, httptest.NewRequest("GET", "/x", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d", rec.Code)
	}
	f, _ := time.Parse("2006-01-02", gotFrom)
	to, _ := time.Parse("2006-01-02", gotTo)
	if to.Sub(f) != 31*24*time.Hour { // 30 días atrás hasta mañana (to exclusivo)
		t.Errorf("rango=%s..%s", gotFrom, gotTo)
	}
	if !strings.Contains(rec.Body.String(), `"estudios":[]`) {
		t.Errorf("sin filas debe ser lista vacía: %s", rec.Body.String())
	}
}

func TestHandleSiesaEstudiosSueno_BadRange(t *testing.T) {
	h := &InternalHandler{siesaAnalytics: &mockSiesaAnalyticsReader{}}
	rec := httptest.NewRecorder()
	h.HandleSiesaEstudiosSueno(rec, httptest.NewRequest("GET", "/x?from=2026-01-01&to=2026-12-01", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code=%d, want 400", rec.Code)
	}
}

func TestHandleSiesaEstudiosSueno_NoAnalytics(t *testing.T) {
	h := &InternalHandler{}
	rec := httptest.NewRecorder()
	h.HandleSiesaEstudiosSueno(rec, httptest.NewRequest("GET", "/x", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code=%d, want 503", rec.Code)
	}
}
