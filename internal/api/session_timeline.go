package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"sort"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/observability"
)

// timelineItem es una entrada de la línea de tiempo de una sesión. Sin PII: los eventos del chat ya
// se guardan enmascarados y la traza no lleva datos del paciente.
type timelineItem struct {
	At        time.Time              `json:"at"`
	Source    string                 `json:"source"` // event | flow | escalation
	What      string                 `json:"what"`
	StateFrom string                 `json:"state_from,omitempty"`
	StateTo   string                 `json:"state_to,omitempty"`
	Outcome   string                 `json:"outcome,omitempty"`
	Reason    string                 `json:"reason,omitempty"`
	Data      map[string]interface{} `json:"data,omitempty"`
}

// HandleSessionTimeline devuelve en orden de tiempo todo lo que dejó una sesión: eventos del chat,
// traza (flow_events, trace sess:<id>) y escalaciones (escaló, primera respuesta del asesor, devuelta).
// GET /api/internal/sessions/timeline?id=<session-uuid>
func (h *InternalHandler) HandleSessionTimeline(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if h.sessionReader == nil || h.timeline == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"timeline not configured"}`))
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"'id' query parameter required"}`))
		return
	}
	ctx := r.Context()
	sess, err := h.sessionReader.FindByID(ctx, id)
	if err != nil {
		slog.Error("timeline: session query failed", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"query failed"}`))
		return
	}
	if sess == nil {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"session not found"}`))
		return
	}

	var items []timelineItem
	events, err := h.timeline.FindEventsBySession(ctx, id, 0)
	if err != nil {
		slog.Error("timeline: events query failed", "error", err)
	}
	for _, e := range events {
		items = append(items, timelineItem{
			At: e.CreatedAt, Source: "event", What: e.EventType,
			StateFrom: e.StateFrom, StateTo: e.StateTo, Data: e.EventData,
		})
	}
	if h.flowReader != nil {
		flows, err := h.flowReader.FindByTrace(ctx, observability.TraceSession(id))
		if err != nil {
			slog.Error("timeline: flow query failed", "error", err)
		}
		for _, f := range flows {
			items = append(items, timelineItem{
				At: f.CreatedAt, Source: "flow", What: f.Flow + "/" + f.Step,
				Outcome: f.Outcome, Reason: f.Reason, Data: f.Attrs,
			})
		}
	}
	escs, err := h.timeline.FindEscalationsBySession(ctx, id)
	if err != nil {
		slog.Error("timeline: escalations query failed", "error", err)
	}
	for _, e := range escs {
		items = append(items, timelineItem{
			At: e.EscalatedAt, Source: "escalation", What: "escalated",
			StateFrom: e.FromState, Outcome: e.Outcome, Reason: e.Reason,
			Data: map[string]interface{}{"team_id": e.TeamID, "agent": e.AgentName, "line": e.NectarLine},
		})
		if e.FirstAgentMsgAt != nil {
			items = append(items, timelineItem{At: *e.FirstAgentMsgAt, Source: "escalation", What: "agent_first_reply"})
		}
		if e.ResumedAt != nil {
			items = append(items, timelineItem{At: *e.ResumedAt, Source: "escalation", What: "resumed", Outcome: e.Outcome})
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].At.Before(items[j].At) })

	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"session": sessionToJSON(sess),
		"count":   len(items),
		"items":   items,
	})
}
