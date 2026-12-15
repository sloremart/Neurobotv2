package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	localrepo "github.com/neuro-bot/neuro-bot/internal/repository/local"
)

// GET /api/internal/sessions/sin-cita (spec 2026-12-15-revision-chats-sin-cita): conversaciones que
// intentaron agendar y quedaron sin cita, sin datos personales.

type fakeNoBooking struct {
	out       []localrepo.NoBookingSession
	truncated bool
	err       error
	calls     int
	from, to  time.Time
	limit     int
}

func (f *fakeNoBooking) FindNoBooking(_ context.Context, from, to time.Time, limit int) ([]localrepo.NoBookingSession, bool, error) {
	f.calls++
	f.from, f.to, f.limit = from, to, limit
	return f.out, f.truncated, f.err
}

func callNoBooking(t *testing.T, h *InternalHandler, query string) (*httptest.ResponseRecorder, map[string]interface{}) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.HandleNoBooking(rec, httptest.NewRequest(http.MethodGet, "/api/internal/sessions/sin-cita?"+query, nil))
	var body map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec, body
}

func onlySession(t *testing.T, body map[string]interface{}) map[string]interface{} {
	t.Helper()
	list, _ := body["sessions"].([]interface{})
	if len(list) != 1 {
		t.Fatalf("una sesión: %v", body)
	}
	return list[0].(map[string]interface{})
}

func TestParseNoBookingRange(t *testing.T) {
	now := time.Date(2026, 12, 15, 14, 30, 0, 0, time.Local)
	from, to, err := parseNoBookingRange(url.Values{}, now)
	if err != nil || !from.Equal(time.Date(2026, 12, 15, 0, 0, 0, 0, time.Local)) || !to.Equal(time.Date(2026, 12, 16, 0, 0, 0, 0, time.Local)) {
		t.Errorf("por defecto hoy: %v %v %v", from, to, err)
	}
	if _, _, err := parseNoBookingRange(url.Values{"from": {"2026-12-01"}, "to": {"2026-12-08"}}, now); err != nil {
		t.Errorf("7 días: %v", err)
	}
	if from, to, err := parseNoBookingRange(url.Values{"from": {"2026-12-10"}}, now); err != nil || to.Sub(from) != 24*time.Hour {
		t.Errorf("solo from = ese día: %v %v %v", from, to, err)
	}
	for _, bad := range []url.Values{
		{"from": {"2026-12-01"}, "to": {"2026-12-09"}},
		{"from": {"2026-12-08"}, "to": {"2026-12-01"}},
		{"from": {"2026-12-08"}, "to": {"2026-12-08"}},
		{"from": {"xx"}},
		{"to": {"2026-13-01"}},
	} {
		if _, _, err := parseNoBookingRange(bad, now); err == nil {
			t.Errorf("debía fallar: %v", bad)
		}
	}
}

func TestHandleNoBooking_BadRangeIs400(t *testing.T) {
	f := &fakeNoBooking{}
	rec, _ := callNoBooking(t, &InternalHandler{noBooking: f}, "from=2026-12-01&to=2026-12-20")
	if rec.Code != http.StatusBadRequest || f.calls != 0 {
		t.Errorf("400 sin consultar: %d, llamadas %d", rec.Code, f.calls)
	}
}

func TestHandleNoBooking_NoReaderIs503(t *testing.T) {
	if rec, _ := callNoBooking(t, &InternalHandler{}, ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("sin lector: %d", rec.Code)
	}
}

func TestHandleNoBooking_ReaderErrorIs500(t *testing.T) {
	rec, _ := callNoBooking(t, &InternalHandler{noBooking: &fakeNoBooking{err: errors.New("db")}}, "")
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("error del lector: %d", rec.Code)
	}
}

func TestHandleNoBooking_MasksBirdPhoneKeepsNectar(t *testing.T) {
	f := &fakeNoBooking{out: []localrepo.NoBookingSession{{SessionID: "s1", Phone: "+573103343616"}}}
	h := &InternalHandler{noBooking: f}
	rec, body := callNoBooking(t, h, "")
	s := onlySession(t, body)
	if strings.Contains(rec.Body.String(), "310334") || s["contact"] != "***3616" || s["channel"] != "bird" {
		t.Errorf("teléfono de Bird enmascarado: %v", s)
	}
	f.out = []localrepo.NoBookingSession{{SessionID: "s2", Phone: "nectar:1031"}}
	_, body = callNoBooking(t, h, "")
	if s := onlySession(t, body); s["contact"] != "nectar:1031" || s["channel"] != "nectar" {
		t.Errorf("Néctar tal cual: %v", s)
	}
}

func TestHandleNoBooking_OmitsLastBotMsgOnPIISteps(t *testing.T) {
	f := &fakeNoBooking{}
	h := &InternalHandler{noBooking: f}
	for _, state := range []string{"CONFIRM_IDENTITY", "REG_EMAIL", "CONFIRM_OCR_RESULT", "ASK_DOCUMENT", "CREATE_PATIENT", "CONFIRM_MUNICIPALITY", "CONFIRM_CONTACT_INFO"} {
		f.out = []localrepo.NoBookingSession{{SessionID: "s", FinalState: state, LastBotMsg: "Encontré este paciente: *ANA PÉREZ*"}}
		rec, body := callNoBooking(t, h, "")
		s := onlySession(t, body)
		if strings.Contains(rec.Body.String(), "ANA") || s["last_bot_msg_omitted"] != true {
			t.Errorf("%s: se omite: %v", state, s)
		}
	}
	f.out = []localrepo.NoBookingSession{{SessionID: "s", FinalState: "SHOW_SLOTS", LastBotMsg: "Tu cita 1234567 no se pudo"}}
	_, body := callNoBooking(t, h, "")
	s := onlySession(t, body)
	if msg, _ := s["last_bot_msg"].(string); strings.Contains(msg, "1234567") || !strings.Contains(msg, "no se pudo") || s["last_bot_msg_omitted"] == true {
		t.Errorf("con los dígitos tapados: %v", s)
	}
}

func TestPublicEventData_DropsPII(t *testing.T) {
	got := publicEventData(map[string]interface{}{
		"skipped": []interface{}{"DOLOR LUMBAR"}, "text": "hola", "name": "x", "reason": "cups_none",
		"cups_codes": []interface{}{"883230"}, "next_procedure": true, "count": float64(3),
	})
	if len(got) != 4 || got["reason"] != "cups_none" || got["next_procedure"] != true || got["count"] != float64(3) {
		t.Errorf("solo claves permitidas: %v", got)
	}
	if got := publicEventData(map[string]interface{}{"cups_codes": []interface{}{"883230", "DX"}}); len(got) != 0 {
		t.Errorf("una lista con algo que no es código se quita: %v", got)
	}
	if got := publicEventData(map[string]interface{}{"reason": strings.Repeat("x", 65)}); len(got) != 0 {
		t.Errorf("texto largo se quita: %v", got)
	}
	if got := publicEventData(nil); got != nil {
		t.Errorf("nil: %v", got)
	}
}

func TestHandleNoBooking_TruncatedAndCount(t *testing.T) {
	answered := time.Now()
	f := &fakeNoBooking{truncated: true, out: []localrepo.NoBookingSession{{
		SessionID: "s1", Phone: "nectar:9", Entry: "menu", RetryCount: 2, PendingAfterBooking: true,
		BookedCups: []string{"890274"}, OrderCups: []string{"890274", "883230"},
		LastEvents:  []localrepo.ChatEvent{{EventType: "more_slots_none", EventData: map[string]interface{}{"cups_code": "883230", "text": "x"}}},
		Escalations: []localrepo.EscalationRecord{{Reason: "cups_duda", AgentName: "Pepa", FirstAgentMsgAt: &answered}},
	}}}
	rec, body := callNoBooking(t, &InternalHandler{noBooking: f}, "from=2026-12-14")
	if body["truncated"] != true || body["count"] != float64(1) || f.limit != 500 {
		t.Errorf("truncated/count/limit: %v %d", body, f.limit)
	}
	s := onlySession(t, body)
	ev := s["last_events"].([]interface{})[0].(map[string]interface{})
	esc := s["escalations"].([]interface{})[0].(map[string]interface{})
	if s["retry_count"] != float64(2) || s["pending_after_booking"] != true || ev["type"] != "more_slots_none" ||
		ev["data"].(map[string]interface{})["text"] != nil || esc["answered"] != true || esc["reason"] != "cups_duda" ||
		strings.Contains(rec.Body.String(), "Pepa") {
		t.Errorf("forma de la sesión: %v", s)
	}
}

// Revisión final C1: last_bot_msg solo se reescribe en turnos con texto; la escalación entregada no
// trae texto, así que una sesión ESCALATED/TERMINATED conserva el mensaje del paso de PII de origen.
func TestHandleNoBooking_OmitsLastBotMsgAfterEscalationFromPIIStep(t *testing.T) {
	f := &fakeNoBooking{out: []localrepo.NoBookingSession{{
		SessionID: "s", FinalState: "TERMINATED", LastBotMsg: "Encontré este paciente: *ANA PÉREZ*",
		Escalations: []localrepo.EscalationRecord{{FromState: "CONFIRM_IDENTITY"}},
	}}}
	rec, body := callNoBooking(t, &InternalHandler{noBooking: f}, "")
	if s := onlySession(t, body); strings.Contains(rec.Body.String(), "ANA") || s["last_bot_msg_omitted"] != true {
		t.Errorf("escalado desde un paso de PII: se omite: %v", s)
	}
}

// Segunda capa: si el mensaje trae una palabra del nombre del paciente, se omite en cualquier paso.
func TestHandleNoBooking_OmitsLastBotMsgWithPatientName(t *testing.T) {
	f := &fakeNoBooking{out: []localrepo.NoBookingSession{{
		SessionID: "s", FinalState: "SHOW_SLOTS", LastBotMsg: "Hola Ána, estos son los horarios",
		NameWords: []string{"ANA", "PEREZ"},
	}}}
	rec, body := callNoBooking(t, &InternalHandler{noBooking: f}, "")
	if s := onlySession(t, body); strings.Contains(strings.ToLower(rec.Body.String()), "ána") || s["last_bot_msg_omitted"] != true {
		t.Errorf("con el nombre: se omite: %v", s)
	}
	f.out[0].LastBotMsg = "Estos son los horarios de la semana"
	_, body = callNoBooking(t, &InternalHandler{noBooking: f}, "")
	if s := onlySession(t, body); s["last_bot_msg_omitted"] == true {
		t.Errorf("sin el nombre: se muestra («semana» no es «ana»): %v", s)
	}
}
