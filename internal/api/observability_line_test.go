package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	localrepo "github.com/neuro-bot/neuro-bot/internal/repository/local"
	"github.com/neuro-bot/neuro-bot/internal/session"
)

// Observabilidad de la salida a producción (2026-11-30): desde el día +7 hay dos líneas de Néctar
// (la principal y la que era de Bird) y el canal de Bird. /sessions y /events no decían por cuál
// entró el paciente; ahora dicen la línea («bird», «main» o «legacy») y /events la filtra.

func TestSessionToJSON_Line(t *testing.T) {
	cases := map[string]struct {
		phone, line, want string
	}{
		"bird":             {"+573001234567", "", "bird"},
		"néctar principal": {"nectar:10", "", "main"},
		"néctar explícita": {"nectar:11", "main", "main"},
		"línea vieja":      {"nectar:12", "legacy", "legacy"},
	}
	for name, c := range cases {
		got := sessionToJSON(&session.Session{PhoneNumber: c.phone, NectarLine: c.line})["line"]
		if got != c.want {
			t.Errorf("%s: line = %v, quiero %s", name, got, c.want)
		}
	}
}

func TestHandleEvents_LineAndFilter(t *testing.T) {
	now := time.Now()
	repo := &mockEventKPIReader{findByPhoneFn: func(context.Context, string, time.Time, time.Time, string, int) ([]localrepo.ChatEvent, error) {
		return []localrepo.ChatEvent{
			{ID: 1, SessionID: "a", PhoneNumber: "+573001234567", EventType: "x", CreatedAt: now},
			{ID: 2, SessionID: "b", PhoneNumber: "nectar:5", EventType: "x", CreatedAt: now},
			{ID: 3, SessionID: "c", PhoneNumber: "nectar:6", EventType: "x", NectarLine: "legacy", CreatedAt: now},
		}, nil
	}}
	h := &InternalHandler{eventRepo: repo}

	decode := func(url string) []map[string]interface{} {
		rec := httptest.NewRecorder()
		h.HandleEvents(rec, httptest.NewRequest(http.MethodGet, url, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d %s", url, rec.Code, rec.Body.String())
		}
		var body struct {
			Events []map[string]interface{} `json:"events"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.Events
	}

	all := decode("/api/internal/events?phone=%2B573001234567")
	if len(all) != 3 || all[0]["line"] != "bird" || all[1]["line"] != "main" || all[2]["line"] != "legacy" {
		t.Fatalf("cada evento dice su línea: %+v", all)
	}
	legacy := decode("/api/internal/events?phone=%2B573001234567&line=legacy")
	if len(legacy) != 1 || legacy[0]["id"] != float64(3) {
		t.Fatalf("filtro por línea: %+v", legacy)
	}
}
