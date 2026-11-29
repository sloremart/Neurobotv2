package session

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestInactivityCupsCodes(t *testing.T) {
	many := make([]string, 0, 25)
	for i := 0; i < 25; i++ {
		many = append(many, fmt.Sprintf(`{"cups_code":"8%05d"}`, i))
	}
	cases := []struct {
		name, cups, ocr string
		want            []string
	}{
		{"solo en curso", "890274", "", []string{"890274"}},
		{"de la orden, sin duplicados", "", `[{"cups_code":"883101"},{"cups_code":"891901-72"},{"cups_code":"883101"}]`, []string{"883101", "891901-72"}},
		{"en curso primero", "883101", `[{"cups_code":"890274"}]`, []string{"883101", "890274"}},
		{"json roto", "", "no-json", nil},
		{"códigos inválidos fuera", "", `[{"cups_code":"88 31"},{"cups_code":""},{"cups_code":"<x>"},{"cups_code":"870001"}]`, []string{"870001"}},
		{"vacío", "", "", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := inactivityCupsCodes(c.cups, c.ocr); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}
	got := inactivityCupsCodes("", "["+strings.Join(many, ",")+"]")
	if len(got) != 20 || got[0] != "800000" || got[19] != "800019" {
		t.Fatalf("tope de 20: got %d %v", len(got), got)
	}
}

// eventTracker guarda el último evento de cada tipo.
type eventTracker struct {
	events map[string]map[string]interface{}
}

func (e *eventTracker) LogEvent(_ context.Context, _, _, eventType string, data map[string]interface{}) {
	e.events[eventType] = data
}

func TestCheckInactiveSessions_CloseEventCarriesStateAndCups(t *testing.T) {
	run := func(s InactiveSession) map[string]interface{} {
		tr := &eventTracker{events: map[string]map[string]interface{}{}}
		repo := &mockRepo{
			findInactiveFn: func(context.Context, int) ([]InactiveSession, error) { return []InactiveSession{s}, nil },
			updateStatusFn: func(context.Context, string, string) error { return nil },
		}
		NewSessionManager(repo, 120).checkInactiveSessions(context.Background(), InactivityDeps{
			BirdClient: &mockInactivityBird{}, ReminderMin: 15, CloseMin: 120, Tracker: tr,
		})
		ev, ok := tr.events["session_closed_inactivity"]
		if !ok {
			t.Fatal("no se registró session_closed_inactivity")
		}
		return ev
	}

	ev := run(InactiveSession{
		ID: "s1", CurrentState: "SHOW_SLOTS", CupsCode: "883101",
		LastActivity: time.Now().Add(-130 * time.Minute), Reminders: 1,
	})
	if ev["state"] != "SHOW_SLOTS" || ev["cups_code"] != "883101" || !reflect.DeepEqual(ev["cups_codes"], []string{"883101"}) {
		t.Fatalf("evento con CUPS: %v", ev)
	}

	ev = run(InactiveSession{
		ID: "s2", CurrentState: "ASK_MEDICAL_ORDER",
		LastActivity: time.Now().Add(-130 * time.Minute), Reminders: 1,
	})
	if ev["state"] != "ASK_MEDICAL_ORDER" {
		t.Fatalf("falta state: %v", ev)
	}
	if _, ok := ev["cups_code"]; ok {
		t.Fatalf("sin CUPS no debe traer cups_code: %v", ev)
	}
	if _, ok := ev["cups_codes"]; ok {
		t.Fatalf("sin CUPS no debe traer cups_codes: %v", ev)
	}
}
