package local

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/birdvoice"
	"github.com/neuro-bot/neuro-bot/internal/voicelog"
)

// VoiceCallRepo persiste voice_calls, voice_call_notes, voice_rings y voice_recordings (migración 059).
type VoiceCallRepo struct {
	db *sql.DB
}

// NewVoiceCallRepo arma el repositorio.
func NewVoiceCallRepo(db *sql.DB) *VoiceCallRepo { return &VoiceCallRepo{db: db} }

// voiceCallsBatch son las filas por INSERT.
const voiceCallsBatch = 200

// Progress da la llamada más nueva y la más vieja sin cerrar desde openSince (nil = ninguna).
func (r *VoiceCallRepo) Progress(ctx context.Context, openSince time.Time) (newest, oldestOpen *time.Time, err error) {
	var a, b sql.NullTime
	err = r.db.QueryRowContext(ctx, `SELECT (SELECT MAX(created_at) FROM voice_calls),
		(SELECT MIN(created_at) FROM voice_calls WHERE outcome IS NULL AND created_at >= ?)`, openSince).Scan(&a, &b)
	return nullTimePtr(a), nullTimePtr(b), err
}

// Notes da lo que anotó el motor desde since. Un WhatsApp enviado prueba la tecla 1 aunque su nota se perdiera.
func (r *VoiceCallRepo) Notes(ctx context.Context, since time.Time) (map[string]voicelog.Note, error) {
	out := map[string]voicelog.Note{}
	rows, err := r.db.QueryContext(ctx, `SELECT call_id, COALESCE(reason, ''), key_one, answered, COALESCE(whatsapp_status, ''),
		COALESCE(greeting_ms, 0) FROM voice_call_notes WHERE updated_at >= ?`, since)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var n voicelog.Note
		if err := rows.Scan(&id, &n.Reason, &n.KeyOne, &n.Answered, &n.WhatsAppStatus, &n.GreetingMs); err != nil {
			return nil, err
		}
		out[id] = n
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sent, err := r.db.QueryContext(ctx, `SELECT call_id FROM voice_agent_handoffs WHERE sent_at >= ?`, since)
	if err != nil {
		return nil, err
	}
	defer func() { _ = sent.Close() }()
	for sent.Next() {
		var id string
		if err := sent.Scan(&id); err != nil {
			return nil, err
		}
		n := out[id]
		n.KeyOne = true
		if n.WhatsAppStatus == "" {
			n.WhatsAppStatus = "sent"
		}
		out[id] = n
	}
	return out, sent.Err()
}

// SaveNote guarda un hecho del motor sin borrar los anteriores de la misma llamada.
func (r *VoiceCallRepo) SaveNote(ctx context.Context, callID string, n birdvoice.Note) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO voice_call_notes (call_id, reason, key_one, answered, whatsapp_status, greeting_ms)
		VALUES (?, NULLIF(?, ''), ?, ?, NULLIF(?, ''), NULLIF(?, 0))
		ON DUPLICATE KEY UPDATE reason = COALESCE(VALUES(reason), reason), key_one = key_one OR VALUES(key_one),
			answered = answered OR VALUES(answered),
			whatsapp_status = COALESCE(VALUES(whatsapp_status), whatsapp_status),
			greeting_ms = COALESCE(VALUES(greeting_ms), greeting_ms)`,
		callID, n.Reason, n.KeyOne, n.Answered, n.WhatsApp, n.Greeting.Milliseconds())
	return err
}

// SaveCalls guarda llamadas y timbres. Repetirla no duplica; el teléfono solo se escribe la primera vez, para no
// devolver uno ya enmascarado, y lo que Bird ya no trae no borra lo conocido.
func (r *VoiceCallRepo) SaveCalls(ctx context.Context, rows []*voicelog.Row, rings []voicelog.Ring) error {
	err := inBatches(rows, func(part []*voicelog.Row) error {
		args := make([]any, 0, len(part)*19)
		for _, c := range part {
			args = append(args, c.CallID, c.ChannelID, c.Direction, c.Phone, c.PhoneHash, c.Status, c.HangupSource,
				c.CreatedAt, c.AnsweredAt, c.EndedAt, c.AgentID, c.AgentName, c.AgentAnsweredAt, c.Note.GreetingMs,
				c.Note.WhatsAppStatus, c.Price, c.Currency, c.ByFlow, c.Outcome)
		}
		//nolint:gosec // G202: solo se repiten marcadores fijos; los valores van en args
		_, err := r.db.ExecContext(ctx, `INSERT INTO voice_calls (call_id, channel_id, direction, phone, phone_hash, status,
			hangup_source, created_at, answered_at, ended_at, agent_id, agent_name, agent_answered_at, greeting_ms,
			whatsapp_status, price, currency, by_flow, outcome) VALUES `+rowPlaceholders(len(part),
			`(?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?, NULLIF(?, ''), ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?, NULLIF(?, 0),
			NULLIF(?, ''), ?, NULLIF(?, ''), ?, NULLIF(?, ''))`)+`
			ON DUPLICATE KEY UPDATE status = VALUES(status), hangup_source = VALUES(hangup_source),
				phone_hash = COALESCE(phone_hash, VALUES(phone_hash)),
				answered_at = VALUES(answered_at), ended_at = VALUES(ended_at),
				agent_id = COALESCE(VALUES(agent_id), agent_id), agent_name = COALESCE(VALUES(agent_name), agent_name),
				agent_answered_at = COALESCE(VALUES(agent_answered_at), agent_answered_at),
				greeting_ms = COALESCE(VALUES(greeting_ms), greeting_ms),
				whatsapp_status = COALESCE(VALUES(whatsapp_status), whatsapp_status),
				price = VALUES(price), currency = VALUES(currency), by_flow = by_flow OR VALUES(by_flow),
				outcome = COALESCE(VALUES(outcome), outcome)`, args...)
		return err
	})
	if err != nil {
		return fmt.Errorf("voice_calls: %w", err)
	}
	err = inBatches(rings, func(part []voicelog.Ring) error {
		args := make([]any, 0, len(part)*9)
		for _, g := range part {
			args = append(args, g.LegID, g.CallID, g.AgentID, g.AgentName, g.Status, g.CreatedAt, g.RingingAt, g.AnsweredAt, g.EndedAt)
		}
		//nolint:gosec // G202: solo se repiten marcadores fijos; los valores van en args
		_, err := r.db.ExecContext(ctx, `INSERT INTO voice_rings (leg_id, call_id, agent_id, agent_name, status, created_at,
			ringing_at, answered_at, ended_at) VALUES `+rowPlaceholders(len(part), `(?, NULLIF(?, ''), ?, NULLIF(?, ''), ?, ?, ?, ?, ?)`)+`
			ON DUPLICATE KEY UPDATE call_id = COALESCE(VALUES(call_id), call_id), agent_name = COALESCE(VALUES(agent_name), agent_name),
				status = VALUES(status), ringing_at = VALUES(ringing_at), answered_at = VALUES(answered_at), ended_at = VALUES(ended_at)`, args...)
		return err
	})
	if err != nil {
		return fmt.Errorf("voice_rings: %w", err)
	}
	return nil
}

// SaveAudios registra las grabaciones nuevas; las conocidas no se tocan.
func (r *VoiceCallRepo) SaveAudios(ctx context.Context, audios []voicelog.Audio) error {
	return inBatches(audios, func(part []voicelog.Audio) error {
		args := make([]any, 0, len(part)*4)
		for _, a := range part {
			args = append(args, a.ID, a.CallID, a.RecordedAt, a.DurationSec)
		}
		//nolint:gosec // G202: solo se repiten marcadores fijos; los valores van en args
		_, err := r.db.ExecContext(ctx, `INSERT IGNORE INTO voice_recordings (recording_id, call_id, recorded_at, duration_sec) VALUES `+
			rowPlaceholders(len(part), `(?, ?, ?, ?)`), args...)
		return err
	})
}

const voiceAudioColumns = `SELECT recording_id, call_id, COALESCE(local_path, ''), recorded_at, duration_sec, attempts FROM voice_recordings `

// PendingAudios da los audios sin bajar grabados desde from, los más viejos primero, salvo los que esperan su próximo
// intento (voicelog.RetryDelay: intentos × RetryStep, hasta RetryCap, desde el último fallo).
func (r *VoiceCallRepo) PendingAudios(ctx context.Context, from time.Time, maxAttempts, limit int) ([]voicelog.Audio, error) {
	return r.audios(ctx, `WHERE downloaded_at IS NULL AND recorded_at >= ? AND attempts < ?
		AND (last_attempt_at IS NULL OR last_attempt_at <= NOW() - INTERVAL LEAST(attempts * ?, ?) MINUTE)
		ORDER BY recorded_at LIMIT ?`,
		from, maxAttempts, int(voicelog.RetryStep/time.Minute), int(voicelog.RetryCap/time.Minute), limit)
}

// DueAudios da los audios en disco grabados antes de before.
func (r *VoiceCallRepo) DueAudios(ctx context.Context, before time.Time) ([]voicelog.Audio, error) {
	return r.audios(ctx, `WHERE downloaded_at IS NOT NULL AND local_deleted_at IS NULL AND recorded_at < ? ORDER BY recorded_at LIMIT 1000`, before)
}

// Audio lee un audio que sigue en el disco; nil si no hay.
func (r *VoiceCallRepo) Audio(ctx context.Context, id string) (*voicelog.Audio, error) {
	list, err := r.audios(ctx, `WHERE recording_id = ? AND downloaded_at IS NOT NULL AND local_deleted_at IS NULL`, id)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

func (r *VoiceCallRepo) audios(ctx context.Context, where string, args ...any) ([]voicelog.Audio, error) {
	rows, err := r.db.QueryContext(ctx, voiceAudioColumns+where, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []voicelog.Audio
	for rows.Next() {
		var a voicelog.Audio
		if err := rows.Scan(&a.ID, &a.CallID, &a.LocalPath, &a.RecordedAt, &a.DurationSec, &a.Attempts); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AudioSaved deja constancia de la copia en el servidor.
func (r *VoiceCallRepo) AudioSaved(ctx context.Context, id, path string, bytes int64) error {
	return r.mark(ctx, `UPDATE voice_recordings SET local_path = ?, bytes = ?, downloaded_at = NOW(), last_error = NULL WHERE recording_id = ?`, path, bytes, id)
}

// AudioFailed suma un intento fallido.
func (r *VoiceCallRepo) AudioFailed(ctx context.Context, id, errText string) error {
	if len(errText) > 255 {
		errText = strings.ToValidUTF8(errText[:255], "")
	}
	return r.mark(ctx, `UPDATE voice_recordings SET attempts = attempts + 1, last_error = ?, last_attempt_at = NOW() WHERE recording_id = ?`, errText, id)
}

// AudioDeleted deja constancia del borrado en el disco.
func (r *VoiceCallRepo) AudioDeleted(ctx context.Context, id string) error {
	return r.mark(ctx, `UPDATE voice_recordings SET local_deleted_at = NOW() WHERE recording_id = ?`, id)
}

// voiceCallsMaskQuery enmascara el teléfono con la regla de utils.MaskPhoneAlways (piiMaskedPhoneSQL).
//
//nolint:gosec // G202: solo constantes del paquete
var voiceCallsMaskQuery = `UPDATE voice_calls SET phone = ` + fmt.Sprintf(piiMaskedPhoneSQL, "phone") + `
	WHERE phone IS NOT NULL AND phone NOT LIKE '***%' AND created_at < ?`

// MaskPhones enmascara los teléfonos de las llamadas anteriores a before.
func (r *VoiceCallRepo) MaskPhones(ctx context.Context, before time.Time) error {
	return r.mark(ctx, voiceCallsMaskQuery, before)
}

func (r *VoiceCallRepo) mark(ctx context.Context, q string, args ...any) error {
	_, err := r.db.ExecContext(ctx, q, args...)
	return err
}

func rowPlaceholders(n int, row string) string {
	return strings.TrimSuffix(strings.Repeat(row+",", n), ",")
}

func inBatches[T any](all []T, save func([]T) error) error {
	var errs []error
	for len(all) > 0 {
		n := min(len(all), voiceCallsBatch)
		errs = append(errs, save(all[:n]))
		all = all[n:]
	}
	return errors.Join(errs...)
}
