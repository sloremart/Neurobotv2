package local

import (
	"context"
	"database/sql"
	"strings"
	"time"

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

// BackfillVoicemail copia a communication_calls.voicemail el buzón que solo constaba en flow_events (paso
// ivr_voicemail de notif:<cita>, a menos de 5 min del inicio de la llamada) y da cuántas marcó. Estaba en la
// migración 059: un UPDATE con COLLATE que no usaba índices y, si fallaba, dejaba la migración sucia. Corre en
// cada arranque y es barato: lee los buzones (45 días de flow_events) y las llamadas sin marcar desde el más viejo
// (por created_at, con índice), los cruza en Go (sin mezclar cotejamientos) y solo escribe, por id, si hay algo
// que llenar; lo nuevo ya se escribe al llamar.
func (r *CallRepo) BackfillVoicemail(ctx context.Context) (int64, error) {
	marks, err := r.voicemailMarks(ctx)
	if err != nil || len(marks) == 0 {
		return 0, err
	}
	byAppt := map[string][]time.Time{}
	oldest := marks[0].at
	for _, m := range marks {
		byAppt[m.appt] = append(byAppt[m.appt], m.at)
		if m.at.Before(oldest) {
			oldest = m.at
		}
	}
	ids, err := r.unmarkedVoicemails(ctx, oldest.Add(-voicemailWindow), byAppt)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	//nolint:gosec // G202: solo se repiten marcadores fijos; los ids van en args
	res, err := r.db.ExecContext(ctx, `UPDATE communication_calls SET voicemail = 1 WHERE id IN (`+
		strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`)`, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// voicemailWindow: el buzón se anota a menos de esto del inicio de la llamada.
const voicemailWindow = 5 * time.Minute

// unmarkedVoicemails da las llamadas sin marcar desde since cuya cita tiene un buzón a menos de voicemailWindow
// de su inicio.
func (r *CallRepo) unmarkedVoicemails(ctx context.Context, since time.Time, byAppt map[string][]time.Time) ([]int64, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, appointment_id, created_at FROM communication_calls
		WHERE created_at >= ? AND voicemail = 0 AND appointment_id IS NOT NULL`, since)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		var appt string
		var at time.Time
		if err := rows.Scan(&id, &appt, &at); err != nil {
			return nil, err
		}
		for _, m := range byAppt[appt] {
			if !m.Before(at) && !m.After(at.Add(voicemailWindow)) {
				ids = append(ids, id)
				break
			}
		}
	}
	return ids, rows.Err()
}

// voicemailMark es un buzón de flow_events: la cita y cuándo.
type voicemailMark struct {
	appt string
	at   time.Time
}

func (r *CallRepo) voicemailMarks(ctx context.Context) ([]voicemailMark, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT trace_id, created_at FROM flow_events
		WHERE flow = 'notif_recordatorio' AND step = 'ivr_voicemail'`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var marks []voicemailMark
	for rows.Next() {
		var trace string
		var at time.Time
		if err := rows.Scan(&trace, &at); err != nil {
			return nil, err
		}
		if appt, ok := strings.CutPrefix(trace, "notif:"); ok && appt != "" {
			marks = append(marks, voicemailMark{appt, at})
		}
	}
	return marks, rows.Err()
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
			duration_sec = COALESCE(?, duration_sec),
			voicemail = voicemail OR ?
		 WHERE bird_call_id = ?`,
		d.Provider, d.Keys, d.HangupCause, answered, duration, d.Voicemail, callID)
	return err
}

// CallRecord es una llamada IVR con su grabación, para la constancia en la API interna.
type CallRecord struct {
	CallID, Phone, AppointmentID, Provider, Status, Result, Keys, HangupCause string
	CreatedAt                                                                 time.Time
	AnsweredAt                                                                *time.Time
	DurationSec                                                               *int
	HasLocalRecording, HasTelnyxRecording                                     bool
}

// CallDaySummary resume las llamadas IVR de un día.
type CallDaySummary struct {
	Day                                                              string
	Calls, Answered, Confirmed, Cancelled, NoKey, Errors, Recordings int
}

// ListCalls devuelve las llamadas IVR de [from, to), las más recientes primero; phone y appointmentID
// filtran si no están vacíos.
func (r *CallRepo) ListCalls(ctx context.Context, from, to time.Time, phone, appointmentID string, limit int) ([]CallRecord, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT c.bird_call_id, c.phone_number, COALESCE(c.appointment_id, ''), COALESCE(c.provider, ''),
		       COALESCE(c.status, ''), COALESCE(c.result, ''), COALESCE(c.dtmf_keys, ''), COALESCE(c.hangup_cause, ''),
		       c.created_at, c.answered_at, c.duration_sec,
		       COALESCE(rec.downloaded_at IS NOT NULL AND rec.local_deleted_at IS NULL, 0),
		       COALESCE(rec.call_id IS NOT NULL AND rec.telnyx_deleted_at IS NULL, 0)
		FROM communication_calls c
		LEFT JOIN ivr_recordings rec ON rec.call_id = c.bird_call_id
		WHERE c.created_at >= ? AND c.created_at < ?
		  AND (? = '' OR c.phone_number = ?)
		  AND (? = '' OR c.appointment_id = ?)
		ORDER BY c.created_at DESC
		LIMIT ?`, from, to, phone, phone, appointmentID, appointmentID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []CallRecord
	for rows.Next() {
		var c CallRecord
		var callID sql.NullString
		var answered sql.NullTime
		var dur sql.NullInt64
		if err := rows.Scan(&callID, &c.Phone, &c.AppointmentID, &c.Provider, &c.Status, &c.Result, &c.Keys,
			&c.HangupCause, &c.CreatedAt, &answered, &dur, &c.HasLocalRecording, &c.HasTelnyxRecording); err != nil {
			return nil, err
		}
		c.CallID = callID.String
		c.AnsweredAt = nullTimePtr(answered)
		if dur.Valid {
			d := int(dur.Int64)
			c.DurationSec = &d
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DailySummary cuenta por día las llamadas IVR de [from, to).
func (r *CallRepo) DailySummary(ctx context.Context, from, to time.Time) ([]CallDaySummary, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT DATE_FORMAT(c.created_at, '%Y-%m-%d') AS d, COUNT(*),
		       COALESCE(SUM(c.answered_at IS NOT NULL OR c.result IN ('confirmed', 'cancelled', 'no_dtmf', 'error')), 0),
		       COALESCE(SUM(c.result = 'confirmed'), 0), COALESCE(SUM(c.result = 'cancelled'), 0),
		       COALESCE(SUM(c.result = 'no_dtmf'), 0), COALESCE(SUM(c.result = 'error'), 0),
		       COALESCE(SUM(rec.downloaded_at IS NOT NULL), 0)
		FROM communication_calls c
		LEFT JOIN ivr_recordings rec ON rec.call_id = c.bird_call_id
		WHERE c.created_at >= ? AND c.created_at < ?
		GROUP BY d ORDER BY d`, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []CallDaySummary
	for rows.Next() {
		var s CallDaySummary
		if err := rows.Scan(&s.Day, &s.Calls, &s.Answered, &s.Confirmed, &s.Cancelled, &s.NoKey, &s.Errors, &s.Recordings); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
