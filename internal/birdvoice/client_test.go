package birdvoice

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const hoursJSON = `{"id":"h","name":"Horario neurodx","timezone":"America/Bogota","weeklySchedule":{
"monday":{"from":{"hour":7,"minute":0},"to":{"hour":18,"minute":0}},
"saturday":{"from":{"hour":7,"minute":0},"to":{"hour":12,"minute":0}}},
"holidays":[{"name":"n","day":23,"month":3}]}`

func TestClient_Requests(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "AccessKey k" {
			t.Error("sin clave")
		}
		got = append(got, r.Method+" "+r.URL.RequestURI()+" "+string(b))
		_, _ = w.Write([]byte(hoursJSON))
	}))
	defer srv.Close()
	c, ctx := NewClient(srv.URL, "ws", "k", "q1", "h"), context.Background()
	_ = c.Answer(ctx, "ch", "c1")
	_ = c.Offer(ctx, "ch", "c1", "oprime uno", "listo", 5*time.Second)
	_ = c.Say(ctx, "f1", "hola")
	_ = c.Music(ctx, "f1")
	_ = c.SetAvailability(ctx, "a1", "active", "available")
	_ = c.RingQueue(ctx, "ch", "f1", 30*time.Second)
	if _, err := c.BusinessHours(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`POST /workspaces/ws/channels/ch/calls/c1/answer {}`,
		`PATCH /workspaces/ws/channels/ch/calls/c1 {"callFlow":[` +
			`{"command":"gather","options":{"input":"dtmf","maxNumKeys":1,"retries":1,"say":{"locale":"es-MX","text":"oprime uno","voice":"female"},"timeout":5}},` +
			`{"command":"say","conditions":[{"operator":"eq","value":"1","variable":"keys"}],"options":{"locale":"es-MX","text":"listo","voice":"female"}},` +
			`{"command":"hangup","conditions":[{"operator":"eq","value":"1","variable":"keys"}]}]}`,
		`POST /workspaces/ws/conferences/f1/audio-message {"say":{"locale":"es-MX","text":"hola","voice":"female"}}`,
		`POST /workspaces/ws/conferences/f1/waiting-music {"waitingMusic":"music:default"}`,
		`PATCH /workspaces/ws/agents/a1/availability {"activity":"available","status":"active"}`,
		`POST /workspaces/ws/feeds/channel:ch/items/f1/call-routes {"queue":{"queueId":"q1","ringFor":30,"ringPerAgent":30,"rule":"simultaneous"}}`,
		`GET /workspaces/ws/business-hours/h `,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("peticiones:\n%s", strings.Join(got, "\n"))
	}
}

func TestClient_ErrorHasNoBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "+573001234567", http.StatusUnprocessableEntity)
	}))
	defer srv.Close()
	err := NewClient(srv.URL, "ws", "k", "q", "h").Answer(context.Background(), "ch", "c")
	var se *StatusError
	if !errors.As(err, &se) || se.Code != 422 || strings.Contains(err.Error(), "57300") {
		t.Errorf("error %v", err)
	}
}

type hoursStub struct {
	h   Hours
	err error
}

func (s *hoursStub) BusinessHours(context.Context) (Hours, error) { return s.h, s.err }

func parseHours(t *testing.T, s string) Hours {
	t.Helper()
	var h Hours
	if err := json.Unmarshal([]byte(s), &h); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestSchedule_OpenWithBirdHours(t *testing.T) {
	s := NewSchedule(&hoursStub{h: parseHours(t, hoursJSON)}, 0, func(time.Time) bool { return true })
	if err := s.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]bool{
		"2026-12-14T06:59:00-05:00": false, "2026-12-14T07:00:00-05:00": true,
		"2026-12-14T17:59:00-05:00": true, "2026-12-14T18:00:00-05:00": false,
		"2026-12-14T23:30:00Z": false, "2026-12-14T22:30:00Z": true, // la zona es la de Bird
		"2026-12-13T10:00:00-05:00": false, // domingo: no está en el horario
		"2026-12-19T11:59:00-05:00": true, "2026-12-19T12:00:00-05:00": false,
		"2026-03-23T10:00:00-05:00": false, // festivo (lunes)
	} {
		at, _ := time.Parse(time.RFC3339, in)
		if s.Open(at) != want {
			t.Errorf("%s: abierto=%v", in, !want)
		}
	}
}

func TestSchedule_KeepsLastGoodAndFallsBack(t *testing.T) {
	monday, _ := time.Parse(time.RFC3339, "2026-12-14T10:00:00-05:00")
	src := &hoursStub{err: errors.New("caído")}
	s := NewSchedule(src, 0, func(time.Time) bool { return false })
	if s.Refresh(context.Background()) == nil || s.Open(monday) {
		t.Fatal("sin lectura rige el respaldo")
	}
	src.h, src.err = parseHours(t, hoursJSON), nil
	if s.Refresh(context.Background()) != nil || !s.Open(monday) {
		t.Fatal("no tomó el horario de Bird")
	}
	for _, bad := range []string{
		`{}`, `{"timezone":"America/Bogota"}`, `{"timezone":"Marte","weeklySchedule":{"monday":{"from":{"hour":7},"to":{"hour":8}}}}`,
		`{"timezone":"America/Bogota","weeklySchedule":{"monday":{"from":{"hour":9},"to":{"hour":8}}}}`,
	} {
		src.h = parseHours(t, bad)
		if s.Refresh(context.Background()) == nil || !s.Open(monday) {
			t.Errorf("aceptó %s", bad)
		}
	}
}

func TestListAgents_ReadsEmailsAndStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"results":[{"id":"a1","name":"Ana","userEmails":["Ana@X.com"],` +
			`"availability":{"status":"away","activity":"not-available","updatedAt":"2026-12-18T10:00:00Z"}}]}`))
	}))
	defer srv.Close()
	agents, err := NewClient(srv.URL, "ws", "k", "q1", "h").ListAgents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 1 {
		t.Fatalf("agentes = %d", len(agents))
	}
	a := agents[0]
	if len(a.Emails) != 1 || a.Emails[0] != "Ana@X.com" {
		t.Errorf("correos = %v", a.Emails)
	}
	if a.Availability.Status != "away" || a.Availability.Activity != "not-available" {
		t.Errorf("disponibilidad = %+v", a.Availability)
	}
}
