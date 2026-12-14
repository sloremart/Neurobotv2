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

func TestClassifyReminder(t *testing.T) {
	cases := []struct {
		status string
		unsent bool
		want   string
	}{
		{"confirmed", false, reminderConfirmed},
		{"reschedule_requested", false, reminderOther},
		{"cancel_requested", false, reminderOther},
		{"cancelled", false, reminderOther},
		{"escalated_agent", false, reminderOther},
		{"acknowledged", false, reminderOther},
		{"responded", false, reminderOther},
		{"expired", false, reminderNoAnswer},
		{"timeout", false, reminderNoAnswer},
		{"no_response", false, reminderNoAnswer},
		{"escalated_to_ivr", false, reminderNoAnswer},
		{"escalated_to_ivr", true, reminderNotSent},
		{"confirmed", true, reminderNotSent},
		{"algo_nuevo", false, reminderOther},
	}
	for _, c := range cases {
		if got := classifyReminder(c.status, c.unsent); got != c.want {
			t.Errorf("%s unsent=%v: got %s want %s", c.status, c.unsent, got, c.want)
		}
	}
}

func cita(id, patient, date string, asunto int, bot bool, past bool, attended, unclosed, cancelled bool) domain.CitaOutcome {
	return domain.CitaOutcome{
		CitaID: id, Contract: "4", ContractName: "SANITAS", PatientID: patient, Date: date,
		Asunto: asunto, Bot: bot, Past: past, Attended: attended, Unclosed: unclosed, Cancelled: cancelled,
	}
}

func TestAggregateDetail(t *testing.T) {
	citas := []domain.CitaOutcome{
		cita("1", "P1", "2026-11-10", 8, true, true, true, false, false),   // P1, aviso confirmó (en esta)
		cita("2", "P1", "2026-11-10", 8, true, true, false, false, false),  // P1, misma fecha → confirmó, inasistencia
		cita("3", "P2", "2026-11-11", 8, false, true, false, true, false),  // P2, dos avisos → confirmó
		cita("4", "P3", "2026-11-12", 2, false, true, true, false, false),  // P3 sin aviso → no consta
		cita("5", "P4", "2026-10-01", 2, false, true, false, false, false), // antes del corte → sin dato
		cita("6", "P5", "2026-11-12", 8, true, true, false, false, true),   // cancelada
		cita("7", "P6", "2026-12-20", 8, true, false, false, false, false), // futura
	}
	reminders := map[domain.PatientDate]string{
		{PatientID: "P1", Date: "2026-11-10"}: reminderConfirmed,
		{PatientID: "P2", Date: "2026-11-11"}: reminderConfirmed,
	}
	asunto, contract, reminder := aggregateDetail(citas, reminders, "2026-10-16")

	got := map[string]DetailCounts{}
	for _, r := range reminder {
		got[r.Category] = r.DetailCounts
	}
	if c := got[reminderConfirmed]; c.Pasadas != 3 || c.Atendidas != 1 || c.SinCerrar != 1 || c.Inasist != 1 {
		t.Errorf("confirmó: %+v", c)
	}
	if c := got[reminderNotSent]; c.Pasadas != 1 || c.Atendidas != 1 {
		t.Errorf("no consta: %+v", c)
	}
	if c := got[reminderNoData]; c.Pasadas != 1 || c.Inasist != 1 {
		t.Errorf("sin dato: %+v", c)
	}
	var bot8 DetailAsuntoRow
	for _, r := range asunto {
		if r.Asunto == 8 && r.Bot {
			bot8 = r
		}
	}
	// Asunto 8 bot: citas 1, 2 y 7 no canceladas (3); la 6 cancelada; pasadas 1 y 2.
	if bot8.Citas != 3 || bot8.Canceladas != 1 || bot8.Pasadas != 2 || bot8.Atendidas != 1 || bot8.Inasist != 1 {
		t.Errorf("asunto 8 bot: %+v", bot8)
	}
	total := 0
	for _, r := range contract {
		total += r.Citas + r.Canceladas
	}
	if total != len(citas) {
		t.Errorf("por contrato deben estar todas las citas: %d de %d", total, len(citas))
	}
}

func TestHandleSiesaDetalle_RangeTooLong(t *testing.T) {
	h := &InternalHandler{siesaAnalytics: &mockSiesaAnalyticsReader{}, cfg: &config.Config{}}
	rec := httptest.NewRecorder()
	h.HandleSiesaDetalle(rec, httptest.NewRequest("GET", "/x?from=2026-01-01&to=2026-06-01", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code=%d", rec.Code)
	}
}

func TestHandleSiesaDetalle_NoCedula(t *testing.T) {
	gotCedula := "sin llamar"
	analytics := &mockSiesaAnalyticsReader{outcomesFn: func(_ context.Context, cedula, _, _, _ string) ([]domain.CitaOutcome, error) {
		gotCedula = cedula
		return nil, nil
	}}
	h := &InternalHandler{siesaAnalytics: analytics, cfg: &config.Config{SIESAAssignUserCedula: "000000"}}
	rec := httptest.NewRecorder()
	h.HandleSiesaDetalle(rec, httptest.NewRequest("GET", "/x?from=2026-10-01&to=2026-11-01", nil))
	if rec.Code != http.StatusOK || gotCedula != "" {
		t.Fatalf("code=%d cedula=%q", rec.Code, gotCedula)
	}
	var resp map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["bot_user_configured"] != false {
		t.Errorf("bot_user_configured=%v", resp["bot_user_configured"])
	}
	for _, k := range []string{"by_asunto", "by_contrato", "by_recordatorio"} {
		if _, ok := resp[k].([]interface{}); !ok {
			t.Errorf("%s debe ser lista: %v", k, resp[k])
		}
	}
}

func TestHandleSiesaDetalle_NoAnalytics(t *testing.T) {
	h := &InternalHandler{cfg: &config.Config{}}
	rec := httptest.NewRecorder()
	h.HandleSiesaDetalle(rec, httptest.NewRequest("GET", "/x", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code=%d", rec.Code)
	}
}

// El aviso del día antes de una cita del día D se crea en D−1: el corte deja «sin dato» solo lo anterior a
// hoy−43 y la lectura arranca a las 00:00 de hoy−45, para no perder el aviso del día límite.
func TestReminderWindow(t *testing.T) {
	now := time.Date(2026, 11, 29, 15, 30, 0, 0, time.Local)
	since, cutoff := reminderWindow(now)
	if cutoff != "2026-10-17" || !since.Equal(time.Date(2026, 10, 15, 0, 0, 0, 0, time.Local)) {
		t.Fatalf("since=%v cutoff=%s", since, cutoff)
	}
}

type countingReminders struct {
	calls   int
	records []domain.ReminderRecord
}

func (c *countingReminders) ConfirmationReminders(context.Context, time.Time) ([]domain.ReminderRecord, error) {
	c.calls++
	return c.records, nil
}

// El cruce de avisos se guarda 5 min; los ids se deduplican y se normalizan; un rango anterior al corte
// no lee avisos.
func TestBuildDetail_Reminders(t *testing.T) {
	var lookups [][]string
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	analytics := &mockSiesaAnalyticsReader{
		outcomesFn: func(context.Context, string, string, string, string) ([]domain.CitaOutcome, error) {
			return []domain.CitaOutcome{cita("12", "P1", "2026-11-20", 8, true, true, true, false, false)}, nil
		},
		patientDatesFn: func(_ context.Context, ids []string) (map[string]domain.PatientDate, error) {
			lookups = append(lookups, ids)
			return map[string]domain.PatientDate{"12": {PatientID: "P1", Date: "2026-11-20"}}, nil
		},
	}
	rem := &countingReminders{records: []domain.ReminderRecord{
		{CitaID: " 0012", Status: "confirmed"},
		{CitaID: "12", Status: "expired"},
	}}
	h := &InternalHandler{siesaAnalytics: analytics, reminders: rem, cfg: &config.Config{}}
	for i := 0; i < 2; i++ {
		resp, err := h.buildDetail(context.Background(), "1", "2026-11-01", "2026-11-30", now)
		if err != nil || len(resp.ByReminder) != 1 || resp.ByReminder[0].Category != reminderConfirmed {
			t.Fatalf("vuelta %d: %+v %v", i, resp.ByReminder, err)
		}
	}
	if rem.calls != 1 || len(lookups) != 1 || len(lookups[0]) != 1 || lookups[0][0] != "12" {
		t.Errorf("una lectura con un id canónico: calls=%d lookups=%v", rem.calls, lookups)
	}
	h2 := &InternalHandler{siesaAnalytics: analytics, reminders: &countingReminders{}, cfg: &config.Config{}}
	if _, err := h2.buildDetail(context.Background(), "1", "2026-09-01", "2026-10-01", now); err != nil {
		t.Fatal(err)
	}
	if h2.reminders.(*countingReminders).calls != 0 {
		t.Error("rango anterior al corte no debe leer avisos")
	}
}
