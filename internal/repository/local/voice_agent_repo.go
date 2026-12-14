package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// VoiceCall es una fila de voice_agent_calls (migración 054): una llamada atendida por el agente de voz.
// StepJSON y ContextJSON guardan la sesión completa tras cada acción; se vacían a las 24 h de terminar.
type VoiceCall struct {
	CallID, Provider, SessionID, ConversationID, Phone, Stage string
	StartedAt                                                 time.Time
	EndedAt                                                   *time.Time
	Outcome, Reason, StepJSON, ContextJSON                    string
	Created, Confirmed, Cancelled                             []string
}

// VoiceHandoff es UN envío de WhatsApp; una llamada puede tener dos.
type VoiceHandoff struct {
	ID                   int64
	CallID, Key          string // Key: "nectar:<id>"
	SentAt               time.Time
	AcceptedAt, ClosedAt *time.Time
}

// Retención del agente de voz (diseño, «Datos»): el contexto a las 24 h de terminar, el teléfono a los 30 días.
const (
	voiceContextRetention = 24 * time.Hour
	voicePhoneRetention   = 30 * 24 * time.Hour
	voiceHandoffWindow    = 24 * time.Hour
)

// voiceMaskPhoneQuery enmascara el teléfono con la regla de utils.MaskPhoneAlways (piiMaskedPhoneSQL).
//
//nolint:gosec // G202: solo constantes del paquete
var voiceMaskPhoneQuery = `UPDATE voice_agent_calls SET phone = ` + fmt.Sprintf(piiMaskedPhoneSQL, "phone") + `
	WHERE phone IS NOT NULL AND phone NOT LIKE '***%' AND COALESCE(ended_at, started_at) < ?`

// VoiceAgentRepo persiste voice_agent_calls, voice_agent_actions y voice_agent_handoffs.
type VoiceAgentRepo struct {
	db *sql.DB
}

// NewVoiceAgentRepo arma el repositorio.
func NewVoiceAgentRepo(db *sql.DB) *VoiceAgentRepo {
	return &VoiceAgentRepo{db: db}
}

const voiceCallColumns = `call_id, provider, COALESCE(session_id,''), COALESCE(conversation_id,''), COALESCE(phone,''),
	started_at, ended_at, COALESCE(stage,''), COALESCE(outcome,''), COALESCE(reason,''), COALESCE(step_json,''),
	COALESCE(context_json,''), created_json, confirmed_json, cancelled_json`

// Create registra la llamada al empezar.
func (r *VoiceAgentRepo) Create(ctx context.Context, c VoiceCall) error {
	created, confirmed, cancelled, err := marshalVoiceLists(c)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx,
		`INSERT INTO voice_agent_calls (call_id, provider, session_id, conversation_id, phone, started_at, ended_at, stage,
			outcome, reason, step_json, context_json, created_json, confirmed_json, cancelled_json)
		 VALUES (?, ?, NULLIF(?,''), NULLIF(?,''), NULLIF(?,''), ?, ?, NULLIF(?,''), NULLIF(?,''), NULLIF(?,''),
			NULLIF(?,''), NULLIF(?,''), ?, ?, ?)`,
		c.CallID, c.Provider, c.SessionID, c.ConversationID, c.Phone, c.StartedAt, c.EndedAt, c.Stage,
		c.Outcome, c.Reason, c.StepJSON, c.ContextJSON, created, confirmed, cancelled)
	return err
}

// Save actualiza la fila de la llamada (la que Create dejó) con el estado actual; si no existe, no es error (nil).
func (r *VoiceAgentRepo) Save(ctx context.Context, c VoiceCall) error {
	created, confirmed, cancelled, err := marshalVoiceLists(c)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx,
		`UPDATE voice_agent_calls SET provider = ?, session_id = NULLIF(?,''), conversation_id = NULLIF(?,''),
			phone = NULLIF(?,''), started_at = ?, ended_at = ?, stage = NULLIF(?,''), outcome = NULLIF(?,''),
			reason = NULLIF(?,''), step_json = NULLIF(?,''), context_json = NULLIF(?,''), created_json = ?,
			confirmed_json = ?, cancelled_json = ?
		 WHERE call_id = ?`,
		c.Provider, c.SessionID, c.ConversationID, c.Phone, c.StartedAt, c.EndedAt, c.Stage, c.Outcome,
		c.Reason, c.StepJSON, c.ContextJSON, created, confirmed, cancelled, c.CallID)
	return err
}

// Get lee una llamada; (nil, nil) si no existe.
func (r *VoiceAgentRepo) Get(ctx context.Context, callID string) (*VoiceCall, error) {
	rows, err := r.queryCalls(ctx, `SELECT `+voiceCallColumns+` FROM voice_agent_calls WHERE call_id = ?`, callID)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// List devuelve las llamadas iniciadas en [from, to), de la más vieja a la más nueva.
func (r *VoiceAgentRepo) List(ctx context.Context, from, to time.Time) ([]VoiceCall, error) {
	return r.queryCalls(ctx, `SELECT `+voiceCallColumns+` FROM voice_agent_calls
		WHERE started_at >= ? AND started_at < ? ORDER BY started_at, call_id`, from, to)
}

// LogAction deja una fila por acción del agente: nombre, estado y duración; nunca sus argumentos.
func (r *VoiceAgentRepo) LogAction(ctx context.Context, callID, name, status string, took time.Duration) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO voice_agent_actions (call_id, name, status, duration_ms) VALUES (?, ?, ?, ?)`,
		callID, name, status, took.Milliseconds())
	return err
}

// AddHandoff registra un WhatsApp enviado.
func (r *VoiceAgentRepo) AddHandoff(ctx context.Context, h VoiceHandoff) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO voice_agent_handoffs (call_id, handoff_key, sent_at) VALUES (?, ?, ?)`, h.CallID, h.Key, h.SentAt)
	return err
}

// AcceptHandoff marca como aceptado el WhatsApp más reciente de esa clave, enviado en las últimas 24 h y
// aún sin aceptar ni cerrar. Un solo UPDATE: de dos respuestas simultáneas solo una lo consigue.
func (r *VoiceAgentRepo) AcceptHandoff(ctx context.Context, key string, now time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx,
		`UPDATE voice_agent_handoffs SET accepted_at = ?
		 WHERE handoff_key = ? AND accepted_at IS NULL AND closed_at IS NULL AND sent_at >= ?
		 ORDER BY sent_at DESC, id DESC LIMIT 1`,
		now, key, now.Add(-voiceHandoffWindow))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// UnansweredHandoffs devuelve los WhatsApp enviados antes de before que nadie aceptó ni cerró. Omite los de una
// clave con otro enviado desde before: es la misma conversación y cerrarla se llevaría el nuevo; salen todos
// juntos cuando ese también sea viejo.
func (r *VoiceAgentRepo) UnansweredHandoffs(ctx context.Context, before time.Time) ([]VoiceHandoff, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, call_id, handoff_key, sent_at, accepted_at, closed_at FROM voice_agent_handoffs h
		 WHERE accepted_at IS NULL AND closed_at IS NULL AND sent_at < ?
			AND NOT EXISTS (SELECT 1 FROM voice_agent_handoffs n WHERE n.handoff_key = h.handoff_key AND n.sent_at >= ?)
		 ORDER BY sent_at, id`, before, before)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []VoiceHandoff
	for rows.Next() {
		var h VoiceHandoff
		var accepted, closed sql.NullTime
		if err := rows.Scan(&h.ID, &h.CallID, &h.Key, &h.SentAt, &accepted, &closed); err != nil {
			return nil, err
		}
		h.AcceptedAt, h.ClosedAt = nullTimePtr(accepted), nullTimePtr(closed)
		out = append(out, h)
	}
	if err := rows.Err(); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return out, nil
}

// MarkHandoffClosed cierra un WhatsApp sin respuesta (ya no se vigila ni se puede aceptar).
func (r *VoiceAgentRepo) MarkHandoffClosed(ctx context.Context, id int64, now time.Time) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE voice_agent_handoffs SET closed_at = ? WHERE id = ? AND closed_at IS NULL`, now, id)
	return err
}

// ApplyRetention vacía el contexto de las llamadas terminadas hace más de 24 h (o, sin fin registrado, iniciadas hace más) y enmascara el teléfono de
// las de hace más de 30 días, sin borrar filas (el teléfono con la regla de utils.MaskPhoneAlways).
func (r *VoiceAgentRepo) ApplyRetention(ctx context.Context, now time.Time) error {
	if _, err := r.db.ExecContext(ctx,
		`UPDATE voice_agent_calls SET context_json = NULL, step_json = NULL
		 WHERE COALESCE(ended_at, started_at) < ? AND (context_json IS NOT NULL OR step_json IS NOT NULL)`,
		now.Add(-voiceContextRetention)); err != nil {
		return err
	}
	_, err := r.db.ExecContext(ctx, voiceMaskPhoneQuery, now.Add(-voicePhoneRetention))
	return err
}

func (r *VoiceAgentRepo) queryCalls(ctx context.Context, q string, args ...interface{}) ([]VoiceCall, error) {
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []VoiceCall
	for rows.Next() {
		var c VoiceCall
		var ended sql.NullTime
		var created, confirmed, cancelled sql.NullString
		if err := rows.Scan(&c.CallID, &c.Provider, &c.SessionID, &c.ConversationID, &c.Phone, &c.StartedAt, &ended,
			&c.Stage, &c.Outcome, &c.Reason, &c.StepJSON, &c.ContextJSON, &created, &confirmed, &cancelled); err != nil {
			return nil, err
		}
		c.EndedAt = nullTimePtr(ended)
		for _, f := range []struct {
			raw sql.NullString
			dst *[]string
		}{{created, &c.Created}, {confirmed, &c.Confirmed}, {cancelled, &c.Cancelled}} {
			if f.raw.Valid {
				if err := json.Unmarshal([]byte(f.raw.String), f.dst); err != nil {
					return nil, fmt.Errorf("voice_agent_calls %s: lista ilegible: %w", c.CallID, err)
				}
			}
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return out, nil
}

// marshalVoiceLists lleva las tres listas de citas a JSON; una lista nil queda NULL.
func marshalVoiceLists(c VoiceCall) (created, confirmed, cancelled sql.NullString, err error) {
	for _, f := range []struct {
		src []string
		dst *sql.NullString
	}{{c.Created, &created}, {c.Confirmed, &confirmed}, {c.Cancelled, &cancelled}} {
		if f.src == nil {
			continue
		}
		b, mErr := json.Marshal(f.src)
		if mErr != nil {
			return created, confirmed, cancelled, mErr
		}
		*f.dst = sql.NullString{String: string(b), Valid: true}
	}
	return created, confirmed, cancelled, nil
}
