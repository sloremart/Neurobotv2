package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// EscalationRecord es una escalación de la sesión, para la línea de tiempo de /api/internal/sessions/timeline.
type EscalationRecord struct {
	EscalatedAt     time.Time
	FromState       string
	Reason          string
	TeamID          string
	AgentName       string
	FirstAgentMsgAt *time.Time
	ResumedAt       *time.Time
	Outcome         string
	NectarLine      string
}

// SessionTimelineRepo lee lo que una sesión dejó en la BD local (eventos del chat y escalaciones) para
// reconstruirla en un solo lugar (observabilidad de la salida a producción, 2026-11-30).
type SessionTimelineRepo struct {
	db *sql.DB
}

// NewSessionTimelineRepo crea el repositorio.
func NewSessionTimelineRepo(db *sql.DB) *SessionTimelineRepo { return &SessionTimelineRepo{db: db} }

// FindEventsBySession devuelve los eventos del chat de la sesión en orden de tiempo (máx. limit, tope 2000).
func (r *SessionTimelineRepo) FindEventsBySession(ctx context.Context, sessionID string, limit int) ([]ChatEvent, error) {
	if limit <= 0 || limit > 2000 {
		limit = 1000
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, session_id, phone_number, event_type, event_data,
		        COALESCE(state_from,''), COALESCE(state_to,''), COALESCE(nectar_line,''), created_at
		 FROM chat_events WHERE session_id = ? ORDER BY created_at ASC, id ASC LIMIT ?`, sessionID, limit)
	if err != nil {
		return nil, fmt.Errorf("find events by session: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []ChatEvent
	for rows.Next() {
		var e ChatEvent
		var data sql.NullString
		if err := rows.Scan(&e.ID, &e.SessionID, &e.PhoneNumber, &e.EventType, &data,
			&e.StateFrom, &e.StateTo, &e.NectarLine, &e.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan event row: %w", err)
		}
		if data.String != "" {
			_ = json.Unmarshal([]byte(data.String), &e.EventData)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// FindEscalationsBySession devuelve las escalaciones de la sesión en orden de tiempo.
func (r *SessionTimelineRepo) FindEscalationsBySession(ctx context.Context, sessionID string) ([]EscalationRecord, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT escalated_at, COALESCE(from_state,''), COALESCE(escalation_reason,''), COALESCE(team_id,''),
		        COALESCE(agent_name,''), first_agent_msg_at, resumed_at, COALESCE(outcome,''), COALESCE(nectar_line,'')
		 FROM escalations WHERE session_id = ? ORDER BY escalated_at ASC, id ASC`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("find escalations by session: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []EscalationRecord
	for rows.Next() {
		var e EscalationRecord
		var first, resumed sql.NullTime
		if err := rows.Scan(&e.EscalatedAt, &e.FromState, &e.Reason, &e.TeamID, &e.AgentName,
			&first, &resumed, &e.Outcome, &e.NectarLine); err != nil {
			return nil, fmt.Errorf("scan escalation row: %w", err)
		}
		if first.Valid {
			t := first.Time
			e.FirstAgentMsgAt = &t
		}
		if resumed.Valid {
			t := resumed.Time
			e.ResumedAt = &t
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
