package voicelog

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/birdvoice"
)

// goldenRows es el resultado esperado de testdata/calls.json, escrito a mano: llamada, resultado, asesor, segundos
// hasta que contestó y costo. Las respuestas tienen la forma real de Bird con datos inventados.
var goldenRows = []string{
	"abandoned incoming abandoned - - 0.008",
	"agent-then-key-one incoming answered Ana 30 0.008", // contestó un asesor: gana sobre la tecla 1
	"answered-second-agent incoming answered Beto 60 0.012",
	"by-flow incoming unknown - - 0.004",
	"closed incoming closed - - 0.004",
	"closed-hangs-early incoming closed - - 0.004", // no es «colgó enseguida»: el bot ya la despedía
	"just-ended incoming <abierta> - - 0.004",
	"key-one incoming whatsapp - - 0.004", // gana sobre el motivo de la despedida
	"lost-reason incoming unknown - - 0.004",
	"no-conference incoming answered Ana 20 0.008", // unida porque terminan a la vez
	"not-taken incoming not_taken - - 0.004",
	"out-agent-hung-up outgoing agent_hung_up Ana - 0.014",
	"out-answered outgoing answered Ana - 0.014",
	"out-busy outgoing busy Ana - 0.014",
	"out-failed outgoing failed Ana - 0.014",
	"out-no-answer outgoing no_answer Ana - 0.014",
	"short incoming short - - 0.004",
	"short-by-api incoming unknown - - 0.004", // la colgó el bot y su motivo se perdió
	"still-talking incoming <abierta> - - 0.004",
}

func TestBuild_Golden(t *testing.T) {
	raw, err := os.ReadFile("testdata/calls.json")
	if err != nil {
		t.Fatal(err)
	}
	var in struct {
		Now         time.Time
		Legs        []birdvoice.Call
		Conferences []birdvoice.Conference
		Notes       map[string]Note
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	rows, rings := Build("ch", in.Legs, in.Conferences, map[string]string{"a1": "Ana", "b2": "Beto"})
	var got []string
	for _, r := range rows {
		r.Note = in.Notes[r.CallID]
		outcome, agent, wait := Resolve(r, in.Now), "-", "-"
		if outcome == "" {
			outcome = "<abierta>"
		}
		if r.AgentName != "" {
			agent = r.AgentName
		}
		if r.AgentAnsweredAt != nil {
			wait = fmt.Sprint(int(r.AgentAnsweredAt.Sub(r.CreatedAt).Seconds()))
		}
		got = append(got, fmt.Sprintf("%s %s %s %s %s %.3f", r.CallID, r.Direction, outcome, agent, wait, r.Price))
	}
	sort.Strings(got)
	if strings.Join(got, "\n") != strings.Join(goldenRows, "\n") {
		t.Errorf("llamadas:\n%s", strings.Join(got, "\n"))
	}
	var gotRings []string
	for _, g := range rings {
		gotRings = append(gotRings, g.LegID+" "+g.CallID+" "+g.AgentName+" "+g.Status)
	}
	sort.Strings(gotRings)
	want := "r1 answered-second-agent Ana no-answer\nr2 answered-second-agent Beto completed\nr3 agent-then-key-one Ana completed\n" +
		"r4 abandoned Ana cancelled\nr5 no-conference Ana completed"
	if strings.Join(gotRings, "\n") != want {
		t.Errorf("timbres:\n%s", strings.Join(gotRings, "\n"))
	}
}

// Dos llamadas que terminan a la vez: no se adivina a cuál contestó el asesor.
func TestBuild_AmbiguousRingStaysAlone(t *testing.T) {
	at := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	end := at.Add(time.Minute)
	legs := []birdvoice.Call{
		{ID: "c1", Type: "pstn", Direction: Incoming, CreatedAt: at, EndedAt: &end},
		{ID: "c2", Type: "pstn", Direction: Incoming, CreatedAt: at, EndedAt: &end},
		{ID: "r", Type: "webrtc", Direction: Outgoing, To: "client:a", Status: "completed", CreatedAt: at, AnsweredAt: &at, EndedAt: &end},
	}
	rows, rings := Build("ch", legs, nil, nil)
	if rings[0].CallID != "" || rows[0].AgentAnsweredAt != nil || rows[1].AgentAnsweredAt != nil {
		t.Errorf("%+v", rings)
	}
}

func TestResolve_StuckCallIsClosed(t *testing.T) {
	now := time.Now()
	r := &Row{Direction: Outgoing, Status: "ringing", CreatedAt: now.Add(-staleAfter - time.Minute)}
	if got := Resolve(r, now); got != Unknown {
		t.Errorf("%q: quedaría abierta para siempre", got)
	}
}

// Solo es saliente de un asesor la que cuelga de una pata client:<asesor>; la del IVR de recordatorios (sin padre o
// con otro padre) no se guarda.
func TestBuild_OnlyAgentOutgoingCalls(t *testing.T) {
	at := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	legs := []birdvoice.Call{
		{ID: "p-agent", Type: "webrtc", Direction: Incoming, From: "client:a1", CreatedAt: at},
		{ID: "by-agent", Type: "pstn", Direction: Outgoing, To: "3000000000", ParentID: "p-agent", CreatedAt: at},
		{ID: "ivr-no-parent", Type: "pstn", Direction: Outgoing, To: "3000000001", CreatedAt: at},
		{ID: "p-other", Type: "sip", Direction: Incoming, From: "+576000000000", CreatedAt: at},
		{ID: "ivr-other-parent", Type: "pstn", Direction: Outgoing, To: "3000000002", ParentID: "p-other", CreatedAt: at},
		{ID: "lost-parent", Type: "pstn", Direction: Outgoing, To: "3000000003", ParentID: "fuera-de-la-lectura", CreatedAt: at},
	}
	rows, _ := Build("ch", legs, nil, map[string]string{"a1": "Ana"})
	if len(rows) != 1 || rows[0].CallID != "by-agent" || rows[0].AgentName != "Ana" {
		for _, r := range rows {
			t.Errorf("guardada: %s", r.CallID)
		}
	}
}

// El motor vio contestar a un asesor aunque el timbre no se pudo unir a la llamada: gana «contestada».
func TestResolve_EngineAnsweredWins(t *testing.T) {
	at := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	end := at.Add(5 * time.Minute)
	r := &Row{
		Direction: Incoming, CreatedAt: at, AnsweredAt: &at, EndedAt: &end, HangupSource: "api",
		Note: Note{Answered: true, Reason: MaxWait},
	}
	if got := Resolve(r, end.Add(time.Hour)); got != Answered {
		t.Errorf("%q", got)
	}
}
