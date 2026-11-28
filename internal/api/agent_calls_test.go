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

// Forma real de Bird observada (2026-11-28, canal de voz, una pagina, sin telefonos): la llamada
// ENTRANTE del paciente es una pierna padre (direction "incoming", sin parentId, from = telefono);
// cada oferta a un agente es una pierna hija (direction "outgoing", parentId = id del padre,
// to "client:<uuid>"). Una llamada que el AGENTE inicia es otra cosa: su pierna padre es "incoming"
// con from "client:<uuid>" y su hija sale al paciente; esa NO es una entrante del paciente.
func inbound(id, created, status string) bird.CallRecord {
	return bird.CallRecord{ID: id, CreatedAt: created, From: "+573001", To: "+576000", Direction: "incoming", Status: status}
}

func leg(id, parent, created, to, status string) bird.CallRecord {
	return bird.CallRecord{ID: id, ParentID: parent, CreatedAt: created, From: "+573001", To: to, Direction: "outgoing", Status: status}
}

func TestAggregateInboundCalls_TwoLegsOneAnswered(t *testing.T) {
	from, _ := time.Parse(time.RFC3339, "2026-07-21T00:00:00Z")
	to, _ := time.Parse(time.RFC3339, "2026-07-21T23:59:59Z")
	got := aggregateInboundCalls([]bird.CallRecord{
		inbound("P", "2026-07-21T10:00:00Z", "no-answer"),
		leg("c1", "P", "2026-07-21T10:00:01Z", "client:a", "no-answer"),
		leg("c2", "P", "2026-07-21T10:00:01Z", "client:b", "completed"),
	}, from, to)
	if got != (InboundCallTotals{Inbound: 1, Answered: 1, AnsweredByAgent: 1}) {
		t.Fatalf("got %+v", got)
	}
}

func TestAggregateInboundCalls_NoChild(t *testing.T) {
	from, _ := time.Parse(time.RFC3339, "2026-07-21T00:00:00Z")
	to, _ := time.Parse(time.RFC3339, "2026-07-21T23:59:59Z")
	got := aggregateInboundCalls([]bird.CallRecord{inbound("P", "2026-07-21T10:00:00Z", "no-answer")}, from, to)
	if got != (InboundCallTotals{Inbound: 1, Unanswered: 1}) {
		t.Fatalf("got %+v", got)
	}
}

func TestAggregateInboundCalls_ChildNextDay(t *testing.T) {
	from, _ := time.Parse(time.RFC3339, "2026-07-21T00:00:00Z")
	to, _ := time.Parse(time.RFC3339, "2026-07-21T23:59:59Z")
	got := aggregateInboundCalls([]bird.CallRecord{
		inbound("P", "2026-07-21T23:59:00Z", "no-answer"),
		leg("c1", "P", "2026-07-22T00:01:00Z", "client:a", "completed"),
	}, from, to)
	if got != (InboundCallTotals{Inbound: 1, Answered: 1, AnsweredByAgent: 1}) {
		t.Fatalf("got %+v", got)
	}
}

func TestAggregateInboundCalls_AgentOutboundIgnored(t *testing.T) {
	from, _ := time.Parse(time.RFC3339, "2026-07-21T00:00:00Z")
	to, _ := time.Parse(time.RFC3339, "2026-07-21T23:59:59Z")
	got := aggregateInboundCalls([]bird.CallRecord{
		{ID: "X", CreatedAt: "2026-07-21T10:00:00Z", From: "client:x", To: "+573001", Direction: "incoming", Status: "completed"},
		{ID: "Y", ParentID: "X", CreatedAt: "2026-07-21T10:00:00Z", From: "+576000", To: "+573001", Direction: "outgoing", Status: "completed"},
	}, from, to)
	if got != (InboundCallTotals{}) {
		t.Fatalf("got %+v", got)
	}
}

func TestAggregateInboundCalls_ParentOutsideWindow(t *testing.T) {
	from, _ := time.Parse(time.RFC3339, "2026-07-21T00:00:00Z")
	to, _ := time.Parse(time.RFC3339, "2026-07-21T23:59:59Z")
	got := aggregateInboundCalls([]bird.CallRecord{
		inbound("P", "2026-07-20T23:59:00Z", "completed"),
		leg("c1", "P", "2026-07-21T00:01:00Z", "client:a", "completed"),
	}, from, to)
	if got != (InboundCallTotals{}) {
		t.Fatalf("got %+v", got)
	}
}

func TestAggregateInboundCalls_CompletedNoChild(t *testing.T) {
	from, _ := time.Parse(time.RFC3339, "2026-07-21T00:00:00Z")
	to, _ := time.Parse(time.RFC3339, "2026-07-21T23:59:59Z")
	got := aggregateInboundCalls([]bird.CallRecord{inbound("P", "2026-07-21T10:00:00Z", "completed")}, from, to)
	if got != (InboundCallTotals{Inbound: 1, Answered: 1, AnsweredAutomated: 1}) {
		t.Fatalf("got %+v", got)
	}
}

func TestAggregateInboundCalls_ParentCancelledNoChild(t *testing.T) {
	from, _ := time.Parse(time.RFC3339, "2026-07-21T00:00:00Z")
	to, _ := time.Parse(time.RFC3339, "2026-07-21T23:59:59Z")
	got := aggregateInboundCalls([]bird.CallRecord{inbound("P", "2026-07-21T10:00:00Z", "cancelled")}, from, to)
	if got != (InboundCallTotals{Inbound: 1, Unanswered: 1}) {
		t.Fatalf("got %+v", got)
	}
}

func TestAggregateInboundCalls_ChildCompletedNonClient(t *testing.T) {
	from, _ := time.Parse(time.RFC3339, "2026-07-21T00:00:00Z")
	to, _ := time.Parse(time.RFC3339, "2026-07-21T23:59:59Z")
	got := aggregateInboundCalls([]bird.CallRecord{
		inbound("P", "2026-07-21T10:00:00Z", "no-answer"),
		leg("c1", "P", "2026-07-21T10:00:01Z", "+573009", "completed"),
	}, from, to)
	if got != (InboundCallTotals{Inbound: 1, Answered: 1, AnsweredAutomated: 1}) {
		t.Fatalf("got %+v", got)
	}
}
