package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	localrepo "github.com/neuro-bot/neuro-bot/internal/repository/local"
	"github.com/neuro-bot/neuro-bot/internal/session"
)

// Observabilidad de la salida a producción (2026-11-30): reconstruir una conversación pedía juntar
// a mano eventos del chat, traza y escalaciones. GET /api/internal/sessions/timeline?id=… lo devuelve
// todo de una sesión, en orden de tiempo.

type fakeTimeline struct {
	events []localrepo.ChatEvent
	escs   []localrepo.EscalationRecord
}

func (f fakeTimeline) FindEventsBySession(context.Context, string, int) ([]localrepo.ChatEvent, error) {
	return f.events, nil
}

func (f fakeTimeline) FindEscalationsBySession(context.Context, string) ([]localrepo.EscalationRecord, error) {
	return f.escs, nil
}

type fakeFlowTrace struct{ evs []domain.FlowEvent }

func (f fakeFlowTrace) FindByTrace(_ context.Context, traceID string) ([]domain.FlowEvent, error) {
	if traceID != "sess:s1" {
		return nil, nil
	}
	return f.evs, nil
}

func (fakeFlowTrace) FindByFilter(context.Context, string, string, string, time.Time, time.Time, int) ([]domain.FlowEvent, error) {
	return nil, nil
}

func (fakeFlowTrace) Stats(context.Context, string, time.Time, time.Time) (*domain.FlowStats, error) {
	return nil, nil
}

func TestHandleSessionTimeline_MergesInTimeOrder(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	resumed := t0.Add(9 * time.Minute)
	h := &InternalHandler{
		sessionReader: stubSessionReader{sess: &session.Session{ID: "s1", PhoneNumber: "nectar:9", NectarLine: "legacy"}},
		timeline: fakeTimeline{
			events: []localrepo.ChatEvent{
				{ID: 1, EventType: "menu_selected", StateFrom: "MAIN_MENU", StateTo: "ESCALATE_TO_AGENT", CreatedAt: t0.Add(1 * time.Minute)},
				{ID: 2, EventType: "message_sent", CreatedAt: t0.Add(5 * time.Minute)},
			},
			escs: []localrepo.EscalationRecord{
				{EscalatedAt: t0.Add(2 * time.Minute), FromState: "MAIN_MENU", Reason: "siau", Outcome: "returned", ResumedAt: &resumed},
			},
		},
		flowReader: fakeFlowTrace{evs: []domain.FlowEvent{
			{Flow: "infra", Step: "send_undelivered", Outcome: "error", Reason: "permanent", CreatedAt: t0.Add(3 * time.Minute)},
		}},
	}

	rec := httptest.NewRecorder()
	h.HandleSessionTimeline(rec, httptest.NewRequest(http.MethodGet, "/api/internal/sessions/timeline?id=s1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Session map[string]interface{}   `json:"session"`
		Items   []map[string]interface{} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Session["line"] != "legacy" {
		t.Errorf("la sesión dice su línea: %+v", body.Session)
	}
	want := []string{"event:menu_selected", "escalation:escalated", "flow:infra/send_undelivered", "event:message_sent", "escalation:resumed"}
	if len(body.Items) != len(want) {
		t.Fatalf("items = %d, quiero %d: %+v", len(body.Items), len(want), body.Items)
	}
	for i, w := range want {
		if got := body.Items[i]["source"].(string) + ":" + body.Items[i]["what"].(string); got != w {
			t.Errorf("item %d = %s, quiero %s", i, got, w)
		}
	}
	if body.Items[1]["reason"] != "siau" {
		t.Errorf("la escalación lleva su motivo: %+v", body.Items[1])
	}
}

func TestHandleSessionTimeline_RequiresID(t *testing.T) {
	h := &InternalHandler{sessionReader: stubSessionReader{}, timeline: fakeTimeline{}, flowReader: fakeFlowTrace{}}
	rec := httptest.NewRecorder()
	h.HandleSessionTimeline(rec, httptest.NewRequest(http.MethodGet, "/api/internal/sessions/timeline", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("sin id: status %d", rec.Code)
	}
}

type stubSessionReader struct{ sess *session.Session }

func (s stubSessionReader) FindByID(context.Context, string) (*session.Session, error) {
	return s.sess, nil
}

func (s stubSessionReader) FindRecentByPhone(context.Context, string, int) ([]session.Session, error) {
	return nil, nil
}

func (s stubSessionReader) GetAllContext(context.Context, string) (map[string]string, error) {
	return nil, nil
}
