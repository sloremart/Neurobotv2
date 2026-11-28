// Package api: tests de la agregacion de llamadas por agente (F3 voz).
package api

import (
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
)

func call(created, from, to, status string, dur int) bird.CallRecord {
	return bird.CallRecord{CreatedAt: created, From: from, To: to, Status: status, Duration: dur}
}

// La agregacion por agente: pierna del agente como unidad, sin doble-cuenta de la llamada puenteada,
// no-answer = el agente no contesto, ventana respetada.
func TestAggregateAgentCalls(t *testing.T) {
	from, _ := time.Parse(time.RFC3339, "2026-07-20T00:00:00Z")
	to, _ := time.Parse(time.RFC3339, "2026-07-22T23:59:59Z")
	calls := []bird.CallRecord{
		// Llamada puenteada saliente del agente A: pierna webrtc (cuenta) + pierna pstn (NO cuenta).
		call("2026-07-21T10:00:00Z", "client:A", "+573001", "completed", 120),
		call("2026-07-21T10:00:00Z", "+573009", "+573001", "completed", 120),
		// Entrante ofrecida al agente A: contesta.
		call("2026-07-21T11:00:00Z", "+573002", "client:A", "completed", 60),
		// Ofrecida al agente A: NO contesta.
		call("2026-07-21T12:00:00Z", "+573003", "client:A", "no-answer", 0),
		// Ofrecida al agente B: colgada antes de contestar.
		call("2026-07-21T13:00:00Z", "+573004", "client:B", "cancelled", 0),
		// En curso: se excluye.
		call("2026-07-21T14:00:00Z", "+573005", "client:A", "ongoing", 999),
		// Fuera de ventana: se excluye.
		call("2026-07-10T10:00:00Z", "+573006", "client:A", "no-answer", 0),
	}
	agg, anyIn := aggregateAgentCalls(calls, from, to)
	if !anyIn {
		t.Fatal("habia llamadas en ventana")
	}
	a := agg["A"]
	if a == nil || a.Made != 1 || a.Offered != 2 || a.Answered != 1 || a.NoAnswer != 1 || a.TotalSeconds != 180 {
		t.Errorf("agente A mal: %+v", a)
	}
	b := agg["B"]
	if b == nil || b.Offered != 1 || b.Cancelled != 1 || b.Answered != 0 {
		t.Errorf("agente B mal: %+v", b)
	}
	// Ventana vacia → anyIn false.
	_, none := aggregateAgentCalls(calls[:1], to.Add(24*time.Hour), to.Add(48*time.Hour))
	if none {
		t.Error("fuera de ventana debia dar anyIn=false")
	}
}

// Forma real de Bird (2026-11-28, canal de voz): la llamada ENTRANTE del paciente es de primer
// nivel (direction "incoming", from = telefono). La timbrada al asesor NO lleva parentId: es otra
// llamada de primer nivel ("outgoing", to "client:<uuid>"). Si el asesor contesta, su tramo y la
// llamada del paciente terminan al mismo segundo.
func patient(id, created, ended, status string, dur int) bird.CallRecord {
	return bird.CallRecord{ID: id, CreatedAt: created, EndedAt: ended, From: "+573001", To: "+576000", Direction: "incoming", Status: status, Duration: dur}
}

func agentLeg(id, created, ended, status string) bird.CallRecord {
	return bird.CallRecord{ID: id, CreatedAt: created, EndedAt: ended, From: "+576000", To: "client:A", Direction: "outgoing", Status: status}
}

func inboundWindow() (time.Time, time.Time) {
	from, _ := time.Parse(time.RFC3339, "2026-07-21T00:00:00Z")
	to, _ := time.Parse(time.RFC3339, "2026-07-21T23:59:59Z")
	return from, to
}

// checkInvariant verifica inbound = suma de las seis clases.
func checkInvariant(t *testing.T, got InboundCallTotals) {
	t.Helper()
	sum := got.AnsweredByAgent + got.RangNoAnswer + got.NoAgentShort + got.NoAgentMedium + got.NoAgentLong + got.NotAnsweredByFlow
	if got.Inbound != sum {
		t.Fatalf("invariante rota: inbound %d != suma %d (%+v)", got.Inbound, sum, got)
	}
}

func TestAggregateInboundCalls_AnsweredByAgentByEndTime(t *testing.T) {
	from, to := inboundWindow()
	got := aggregateInboundCalls([]bird.CallRecord{
		patient("P", "2026-07-21T10:00:00Z", "2026-07-21T10:05:00Z", "completed", 300),
		agentLeg("L", "2026-07-21T10:00:20Z", "2026-07-21T10:05:02Z", "completed"),
	}, from, to)
	checkInvariant(t, got)
	if got.Inbound != 1 || got.AnsweredByAgent != 1 || got.RingsOffered != 1 || got.RingsAnswered != 1 {
		t.Fatalf("got %+v", got)
	}
}

func TestAggregateInboundCalls_AmbiguousEndTimeNotAgent(t *testing.T) {
	from, to := inboundWindow()
	got := aggregateInboundCalls([]bird.CallRecord{
		patient("P1", "2026-07-21T10:00:00Z", "2026-07-21T10:05:00Z", "completed", 300),
		patient("P2", "2026-07-21T10:01:00Z", "2026-07-21T10:05:01Z", "completed", 241),
		agentLeg("L", "2026-07-21T10:02:00Z", "2026-07-21T10:05:00Z", "completed"),
	}, from, to)
	checkInvariant(t, got)
	if got.Inbound != 2 || got.AnsweredByAgent != 0 || got.RangNoAnswer != 2 {
		t.Fatalf("got %+v", got)
	}
}

func TestAggregateInboundCalls_RangNoAnswer(t *testing.T) {
	from, to := inboundWindow()
	got := aggregateInboundCalls([]bird.CallRecord{
		patient("P", "2026-07-21T10:00:00Z", "2026-07-21T10:01:00Z", "completed", 60),
		agentLeg("L", "2026-07-21T10:00:10Z", "2026-07-21T10:00:40Z", "no-answer"),
	}, from, to)
	checkInvariant(t, got)
	if got.RangNoAnswer != 1 || got.RingsUnanswered != 1 || got.RingsOffered != 1 {
		t.Fatalf("got %+v", got)
	}
}

func TestAggregateInboundCalls_NoAgentByDuration(t *testing.T) {
	from, to := inboundWindow()
	got := aggregateInboundCalls([]bird.CallRecord{
		patient("A", "2026-07-21T10:00:00Z", "2026-07-21T10:00:10Z", "completed", 10),
		patient("B", "2026-07-21T11:00:00Z", "2026-07-21T11:01:00Z", "completed", 60),
		patient("C", "2026-07-21T12:00:00Z", "2026-07-21T12:05:00Z", "completed", 300),
	}, from, to)
	checkInvariant(t, got)
	if got.NoAgentShort != 1 || got.NoAgentMedium != 1 || got.NoAgentLong != 1 {
		t.Fatalf("got %+v", got)
	}
}

func TestAggregateInboundCalls_NotAnsweredByFlow(t *testing.T) {
	from, to := inboundWindow()
	got := aggregateInboundCalls([]bird.CallRecord{patient("P", "2026-07-21T10:00:00Z", "", "no-answer", 0)}, from, to)
	checkInvariant(t, got)
	if got.Inbound != 1 || got.NotAnsweredByFlow != 1 {
		t.Fatalf("got %+v", got)
	}
}

func TestAggregateInboundCalls_AgentInitiatedIgnored(t *testing.T) {
	from, to := inboundWindow()
	p := patient("P", "2026-07-21T10:00:00Z", "2026-07-21T10:01:00Z", "completed", 60)
	p.From = "client:A"
	child := bird.CallRecord{ID: "C", ParentID: "P", CreatedAt: "2026-07-21T10:00:05Z", From: "+576000", To: "+573001", Direction: "outgoing", Status: "completed"}
	got := aggregateInboundCalls([]bird.CallRecord{p, child}, from, to)
	checkInvariant(t, got)
	if got != (InboundCallTotals{}) {
		t.Fatalf("got %+v", got)
	}
}

func TestAggregateInboundCalls_ParentOutsideWindow(t *testing.T) {
	from, to := inboundWindow()
	got := aggregateInboundCalls([]bird.CallRecord{
		patient("P", "2026-07-20T10:00:00Z", "2026-07-20T10:05:00Z", "completed", 300),
		agentLeg("L", "2026-07-20T10:00:20Z", "2026-07-20T10:05:02Z", "completed"),
	}, from, to)
	checkInvariant(t, got)
	if got != (InboundCallTotals{}) {
		t.Fatalf("got %+v", got)
	}
}

func TestAggregateInboundCalls_RingMedian(t *testing.T) {
	from, to := inboundWindow()
	mk := func(id, h string, secs int) bird.CallRecord {
		ring, _ := time.Parse(time.RFC3339, "2026-07-21T"+h+"Z")
		l := agentLeg(id, ring.Format(time.RFC3339), "", "completed")
		l.RingingAt = ring.Format(time.RFC3339)
		l.AnsweredAt = ring.Add(time.Duration(secs) * time.Second).Format(time.RFC3339)
		return l
	}
	got := aggregateInboundCalls([]bird.CallRecord{mk("a", "10:00:00", 5), mk("b", "11:00:00", 9), mk("c", "12:00:00", 20)}, from, to)
	checkInvariant(t, got)
	if got.RingAnswerMedianSec != 9 || got.RingsAnswered != 3 {
		t.Fatalf("got %+v", got)
	}
}

func TestAggregateInboundCalls_OngoingSkipped(t *testing.T) {
	from, to := inboundWindow()
	got := aggregateInboundCalls([]bird.CallRecord{
		patient("P1", "2026-07-21T10:00:00Z", "", "ongoing", 0),
		patient("P2", "2026-07-21T11:00:00Z", "", "ringing", 0),
		patient("P3", "2026-07-21T12:00:00Z", "", "no-answer", 0),
	}, from, to)
	checkInvariant(t, got)
	if got.Inbound != 1 || got.NotAnsweredByFlow != 1 {
		t.Fatalf("got %+v", got)
	}
}

// Sin endedAt en la llamada del paciente, la ventana de la timbrada se mide con created + duration.
func TestAggregateInboundCalls_NoEndedAtUsesDuration(t *testing.T) {
	from, to := inboundWindow()
	got := aggregateInboundCalls([]bird.CallRecord{
		patient("P", "2026-07-21T10:00:00Z", "", "completed", 300),
		agentLeg("L", "2026-07-21T10:04:00Z", "", "no-answer"),
	}, from, to)
	checkInvariant(t, got)
	if got.RangNoAnswer != 1 || got.AnsweredByAgent != 0 {
		t.Fatalf("got %+v", got)
	}
}

// El tramo del asesor se une a la llamada del paciente si terminan a +-3 s; a 4 s ya no.
func TestAggregateInboundCalls_EndTimeBoundary(t *testing.T) {
	from, to := inboundWindow()
	at3 := aggregateInboundCalls([]bird.CallRecord{
		patient("P", "2026-07-21T10:00:00Z", "2026-07-21T10:05:00Z", "completed", 300),
		agentLeg("L", "2026-07-21T10:00:20Z", "2026-07-21T10:05:03Z", "completed"),
	}, from, to)
	checkInvariant(t, at3)
	if at3.AnsweredByAgent != 1 {
		t.Fatalf("a +3 s: got %+v", at3)
	}
	at4 := aggregateInboundCalls([]bird.CallRecord{
		patient("P", "2026-07-21T10:00:00Z", "2026-07-21T10:05:00Z", "completed", 300),
		agentLeg("L", "2026-07-21T10:00:20Z", "2026-07-21T10:05:04Z", "completed"),
	}, from, to)
	checkInvariant(t, at4)
	if at4.AnsweredByAgent != 0 || at4.RangNoAnswer != 1 {
		t.Fatalf("a +4 s: got %+v", at4)
	}
}

func TestAggregateInboundCalls_RingMedianEven(t *testing.T) {
	from, to := inboundWindow()
	mk := func(id, h string, secs int) bird.CallRecord {
		ring, _ := time.Parse(time.RFC3339, "2026-07-21T"+h+"Z")
		l := agentLeg(id, ring.Format(time.RFC3339), "", "completed")
		l.RingingAt = ring.Format(time.RFC3339)
		l.AnsweredAt = ring.Add(time.Duration(secs) * time.Second).Format(time.RFC3339)
		return l
	}
	got := aggregateInboundCalls([]bird.CallRecord{mk("a", "10:00:00", 4), mk("b", "11:00:00", 6)}, from, to)
	checkInvariant(t, got)
	if got.RingAnswerMedianSec != 5 {
		t.Fatalf("got %+v", got)
	}
}
