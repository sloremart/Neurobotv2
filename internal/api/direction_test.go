package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
)

func at(hour int) time.Time { return time.Date(2026, 10, 6, hour, 0, 0, 0, time.Local) }

func late7to19(t time.Time) bool { return t.Hour() < 7 || t.Hour() >= 19 }

func TestAggregateDirection(t *testing.T) {
	values := []domain.CitaValue{
		{CitaID: "C1", Asunto: 8, Bot: true, Attended: true, Value: 100, Priced: true, RequestedAt: at(22)},
		{CitaID: "C2", Asunto: 8, Bot: true, Attended: true, Value: 50, Priced: true, RequestedAt: at(10)},
		{CitaID: "C3", Asunto: 8, Bot: true, Attended: true, Value: 30, Priced: true, RequestedAt: at(10)},
		{CitaID: "C4", Asunto: 8, Bot: true, Attended: true, Value: 20, Priced: true, RequestedAt: at(23)},
		{CitaID: "C5", Asunto: 8, Bot: false, Attended: true, Value: 70, Priced: true, RequestedAt: at(22)},
		{CitaID: "C6", Asunto: 8, Bot: true, Attended: false, Value: 40, Priced: true, RequestedAt: at(10)},
		{CitaID: "C7", Asunto: 8, Bot: true, Attended: true, RequestedAt: at(10)},
	}
	refill := map[string]bool{"C2": true}
	wl := map[string]bool{"C2": true}
	reminder := map[string]bool{"C4": true}

	rows, pending := aggregateDirection(values, refill, wl, reminder, late7to19)
	if len(rows) != 2 {
		t.Fatalf("filas=%d, want 2: %+v", len(rows), rows)
	}
	var bot, agent DirectionValueRow
	for _, r := range rows {
		if r.Bot {
			bot = r
		} else {
			agent = r
		}
	}
	want := DirectionValueRow{
		Asunto: 8, Bot: true, Citas: 5, Value: 200, Unpriced: 1,
		WithoutBot:  DirectionCriterion{Citas: 3, Value: 170},
		OutOfHours:  DirectionCriterion{Citas: 2, Value: 120},
		WaitingList: DirectionCriterion{Citas: 1, Value: 50},
		Reminder:    DirectionCriterion{Citas: 1, Value: 20},
	}
	if bot != want {
		t.Errorf("fila bot:\n got %+v\nwant %+v", bot, want)
	}
	if agent != (DirectionValueRow{Asunto: 8, Citas: 1, Value: 70}) {
		t.Errorf("fila asesor: %+v", agent)
	}
	if pending != (DirectionCriterion{Citas: 1, Value: 40}) {
		t.Errorf("pendientes: %+v", pending)
	}
}

// Un relleno de cupo que no vino de la lista de espera no cuenta como «cupo recuperado».
func TestAggregateDirection_RefillWithoutWaitingList(t *testing.T) {
	values := []domain.CitaValue{
		{CitaID: "C2", Asunto: 8, Bot: true, Attended: true, Value: 50, Priced: true, RequestedAt: at(10)},
	}
	rows, _ := aggregateDirection(values, map[string]bool{"C2": true}, map[string]bool{}, map[string]bool{}, late7to19)
	if len(rows) != 1 || rows[0].WaitingList != (DirectionCriterion{}) || rows[0].WithoutBot != (DirectionCriterion{}) {
		t.Errorf("relleno sin lista de espera no debía contar: %+v", rows)
	}
}

func TestHandleSiesaDireccion_RangeTooLong(t *testing.T) {
	h := &InternalHandler{siesaAnalytics: &mockSiesaAnalyticsReader{}, cfg: &config.Config{}}
	rec := httptest.NewRecorder()
	h.HandleSiesaDireccion(rec, httptest.NewRequest("GET", "/x?from=2026-01-01&to=2026-06-01", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code=%d, want 400", rec.Code)
	}
}

func TestHandleSiesaDireccion_NoCedula(t *testing.T) {
	gotCedula := "sin llamar"
	analytics := &mockSiesaAnalyticsReader{
		citaValuesFn: func(_ context.Context, cedula, _, _, _ string) ([]domain.CitaValue, error) {
			gotCedula = cedula
			return nil, nil
		},
	}
	h := &InternalHandler{siesaAnalytics: analytics, cfg: &config.Config{SIESAAssignUserCedula: "000000"}}
	rec := httptest.NewRecorder()
	h.HandleSiesaDireccion(rec, httptest.NewRequest("GET", "/x?from=2026-10-01&to=2026-11-01", nil))
	if rec.Code != http.StatusOK || gotCedula != "" {
		t.Fatalf("code=%d cedula=%q body=%s", rec.Code, gotCedula, rec.Body.String())
	}
	var resp map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["bot_user_configured"] != false {
		t.Errorf("bot_user_configured=%v", resp["bot_user_configured"])
	}
	for _, k := range []string{"value_by_asunto", "occupied_by_asunto", "free_by_agenda"} {
		if _, ok := resp[k].([]interface{}); !ok {
			t.Errorf("%s debe ser una lista, got %v", k, resp[k])
		}
	}
}

func TestHandleSiesaDireccion_NoAnalytics(t *testing.T) {
	h := &InternalHandler{cfg: &config.Config{}}
	rec := httptest.NewRecorder()
	h.HandleSiesaDireccion(rec, httptest.NewRequest("GET", "/x", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code=%d, want 503", rec.Code)
	}
}

// El handler cruza solo las citas del bot atendidas con la lista de espera y los recordatorios.
func TestHandleSiesaDireccion_CrossesBotAttendedIDs(t *testing.T) {
	var wlIDs []string
	analytics := &mockSiesaAnalyticsReader{
		citaValuesFn: func(context.Context, string, string, string, string) ([]domain.CitaValue, error) {
			return []domain.CitaValue{
				{CitaID: "B1", Asunto: 8, Bot: true, Attended: true, Value: 10, Priced: true, RequestedAt: at(10)},
				{CitaID: "A1", Asunto: 8, Bot: false, Attended: true, Value: 10, Priced: true, RequestedAt: at(10)},
				{CitaID: "P1", Asunto: 8, Bot: true, Attended: false, Value: 10, Priced: true, RequestedAt: at(10)},
			}, nil
		},
		slotRecoveryFn: func(context.Context, string, string) (domain.SlotRecoveryData, error) {
			return domain.SlotRecoveryData{RefillCitaIDs: []string{"B1"}}, nil
		},
	}
	wlr := &mockWaitingListReader{wlBookedFn: func(_ context.Context, ids []string, _ time.Time) (map[string]bool, error) {
		wlIDs = ids
		return map[string]bool{"B1": true}, nil
	}}
	h := &InternalHandler{
		siesaAnalytics: analytics, waitingListRepo: wlr, eventRepo: &mockEventKPIReader{},
		cfg: &config.Config{SIESAAssignUserCedula: "1029987853"},
	}
	rec := httptest.NewRecorder()
	h.HandleSiesaDireccion(rec, httptest.NewRequest("GET", "/x?from=2026-10-01&to=2026-11-01", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(wlIDs) != 1 || wlIDs[0] != "B1" {
		t.Errorf("solo B1 debía cruzarse: %v", wlIDs)
	}
	var resp DirectionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	for _, r := range resp.ValueByAsunto {
		if r.Bot && r.WaitingList.Citas != 1 {
			t.Errorf("B1 es cupo recuperado por lista de espera: %+v", r)
		}
	}
	if resp.PendingBot.Citas != 1 {
		t.Errorf("pendientes: %+v", resp.PendingBot)
	}
}
