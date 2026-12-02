package local

import (
	"context"
	"database/sql"

	"github.com/neuro-bot/neuro-bot/internal/notifications"
)

// CallRepo persists IVR call records to communication_calls for KPI tracking.
type CallRepo struct {
	db *sql.DB
}

func NewCallRepo(db *sql.DB) *CallRepo {
	return &CallRepo{db: db}
}

// InsertCall inserts a new IVR call record with status "initiated".
func (r *CallRepo) InsertCall(ctx context.Context, callID, phone, appointmentID string) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO communication_calls (phone_number, appointment_id, call_type, status, bird_call_id)
		 VALUES (?, ?, 'ivr_reminder', 'initiated', ?)`,
		phone, appointmentID, callID)
	return err
}

// UpdateCallResult updates the status and result of an existing call by bird_call_id.
func (r *CallRepo) UpdateCallResult(ctx context.Context, callID, status, result string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE communication_calls SET status = ?, result = ? WHERE bird_call_id = ?`,
		status, result, callID)
	return err
}

// UpdateCallDetails completa la llamada con lo que traen sus eventos (Telnyx): proveedor, tecla, causa
// del colgado, hora de respuesta y duración. Los campos vacíos o nil no se tocan.
func (r *CallRepo) UpdateCallDetails(ctx context.Context, callID string, d notifications.CallDetails) error {
	var answered, duration interface{}
	if d.AnsweredAt != nil {
		answered = *d.AnsweredAt
	}
	if d.DurationSec != nil {
		duration = *d.DurationSec
	}
	_, err := r.db.ExecContext(ctx,
		`UPDATE communication_calls SET
			provider = COALESCE(NULLIF(?, ''), provider),
			dtmf_keys = COALESCE(NULLIF(?, ''), dtmf_keys),
			hangup_cause = COALESCE(NULLIF(?, ''), hangup_cause),
			answered_at = COALESCE(?, answered_at),
			duration_sec = COALESCE(?, duration_sec)
		 WHERE bird_call_id = ?`,
		d.Provider, d.Keys, d.HangupCause, answered, duration, callID)
	return err
}
