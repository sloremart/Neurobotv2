package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/presence"
)

// PresenceRepo guarda la presencia de los asesores (migración 060). Implementa presence.Store.
type PresenceRepo struct {
	db *sql.DB
}

var _ presence.Store = (*PresenceRepo)(nil)

// NewPresenceRepo arma el repositorio sobre la BD local del bot.
func NewPresenceRepo(db *sql.DB) *PresenceRepo {
	return &PresenceRepo{db: db}
}

// emailOrNil normaliza el correo; vacío se guarda NULL.
func emailOrNil(email string) interface{} {
	if e := presence.NormalizeEmail(email); e != "" {
		return e
	}
	return nil
}

// LastStatuses devuelve el estado de la fila más reciente de cada asesor de la plataforma.
func (r *PresenceRepo) LastStatuses(ctx context.Context, p presence.Platform) (map[string]presence.Status, error) {
	// Por asesor, la fila más reciente por seen_at y, si empatan, por id; la subconsulta usa
	// idx_presence_agent (platform, agent_id, seen_at) en vez de recorrer toda la tabla.
	rows, err := r.db.QueryContext(ctx,
		`SELECT c.agent_id, c.status
		   FROM (SELECT DISTINCT agent_id FROM agent_presence_changes WHERE platform = ?) a
		   JOIN agent_presence_changes c ON c.id = (
		        SELECT c2.id FROM agent_presence_changes c2
		         WHERE c2.platform = ? AND c2.agent_id = a.agent_id
		         ORDER BY c2.seen_at DESC, c2.id DESC LIMIT 1)`, string(p), string(p))
	if err != nil {
		return nil, fmt.Errorf("last presence statuses: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]presence.Status{}
	for rows.Next() {
		var id, st string
		if err := rows.Scan(&id, &st); err != nil {
			return nil, fmt.Errorf("scan presence status: %w", err)
		}
		out[id] = presence.Status(st)
	}
	return out, rows.Err()
}

// SaveChanges inserta una fila por lectura, vistas en at, en una sola transacción.
func (r *PresenceRepo) SaveChanges(ctx context.Context, p presence.Platform, at time.Time, rs []presence.Reading) error {
	if len(rs) == 0 {
		return nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin presence changes: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, x := range rs {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO agent_presence_changes (platform, agent_id, status, raw_status, seen_at, platform_changed_at)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			string(p), x.AgentID, string(x.Status), x.Raw, at, x.PlatformChangedAt); err != nil {
			return fmt.Errorf("insert presence change: %w", err)
		}
	}
	return tx.Commit()
}

// Heartbeat devuelve la última lectura buena de la plataforma, o nil si nunca hubo.
func (r *PresenceRepo) Heartbeat(ctx context.Context, p presence.Platform) (*time.Time, error) {
	var t sql.NullTime
	err := r.db.QueryRowContext(ctx,
		`SELECT last_ok_at FROM agent_presence_heartbeat WHERE platform = ?`, string(p)).Scan(&t)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get presence heartbeat: %w", err)
	}
	if !t.Valid {
		return nil, nil
	}
	return &t.Time, nil
}

// SetHeartbeat guarda la hora de la última lectura buena de la plataforma.
func (r *PresenceRepo) SetHeartbeat(ctx context.Context, p presence.Platform, at time.Time) error {
	if _, err := r.db.ExecContext(ctx,
		`INSERT INTO agent_presence_heartbeat (platform, last_ok_at) VALUES (?, ?)
		 ON DUPLICATE KEY UPDATE last_ok_at = VALUES(last_ok_at)`, string(p), at); err != nil {
		return fmt.Errorf("set presence heartbeat: %w", err)
	}
	return nil
}

// SaveGap registra un tramo sin lectura. Es un upsert por (plataforma, desde): repetirlo con un
// hasta mayor alarga el mismo hueco en vez de duplicarlo.
func (r *PresenceRepo) SaveGap(ctx context.Context, p presence.Platform, from, to time.Time) error {
	if _, err := r.db.ExecContext(ctx,
		`INSERT INTO agent_presence_gaps (platform, gap_from, gap_to) VALUES (?, ?, ?)
		 ON DUPLICATE KEY UPDATE gap_to = GREATEST(gap_to, VALUES(gap_to))`,
		string(p), from, to); err != nil {
		return fmt.Errorf("save presence gap: %w", err)
	}
	return nil
}

// SaveBirdAgents hace upsert del directorio de Bird; quien falta queda inactivo conservando su
// inactive_since, y quien vuelve queda activo.
func (r *PresenceRepo) SaveBirdAgents(ctx context.Context, at time.Time, rs []presence.Reading) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin bird agents: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	ids := make([]interface{}, 0, len(rs))
	for _, x := range rs {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO bird_agents (id, name, email, active, inactive_since, synced_at)
			 VALUES (?, ?, ?, 1, NULL, ?)
			 ON DUPLICATE KEY UPDATE name = VALUES(name), email = VALUES(email),
			  active = 1, inactive_since = NULL, synced_at = VALUES(synced_at)`,
			x.AgentID, x.Name, emailOrNil(x.Email), at); err != nil {
			return fmt.Errorf("upsert bird agent: %w", err)
		}
		ids = append(ids, x.AgentID)
	}
	// Quien ya no viene queda inactivo; si ya lo estaba, su inactive_since no se toca (active = 1
	// en el WHERE).
	query := `UPDATE bird_agents SET active = 0, inactive_since = ? WHERE active = 1`
	args := []interface{}{at}
	if len(ids) > 0 {
		//nolint:gosec // G202: placeholders() es una tira de "?" de largo len(ids), no input del usuario.
		query += ` AND id NOT IN (` + placeholders(len(ids)) + `)`
		args = append(args, ids...)
	}
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("deactivate missing bird agents: %w", err)
	}
	return tx.Commit()
}

// SaveShiftWindows guarda las ventanas del día y el canal solo si su contenido cambió.
func (r *PresenceRepo) SaveShiftWindows(ctx context.Context, day time.Time, channel string, windows [][2]string, at time.Time) (bool, error) {
	if windows == nil {
		windows = [][2]string{}
	}
	payload, err := json.Marshal(windows)
	if err != nil {
		return false, fmt.Errorf("marshal shift windows: %w", err)
	}
	d := day.Format("2006-01-02")
	var current []byte
	err = r.db.QueryRowContext(ctx,
		`SELECT windows FROM agent_shift_windows WHERE day = ? AND channel = ?`, d, channel).Scan(&current)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return false, fmt.Errorf("read shift windows: %w", err)
	default:
		// MySQL normaliza el JSON (espacios): se compara el contenido, no el texto.
		var old [][2]string
		if json.Unmarshal(current, &old) == nil && reflect.DeepEqual(old, windows) {
			return false, nil
		}
	}
	if _, err := r.db.ExecContext(ctx,
		`INSERT INTO agent_shift_windows (day, channel, windows, updated_at) VALUES (?, ?, ?, ?)
		 ON DUPLICATE KEY UPDATE windows = VALUES(windows), updated_at = VALUES(updated_at)`,
		d, channel, string(payload), at); err != nil {
		return false, fmt.Errorf("save shift windows: %w", err)
	}
	return true, nil
}

// Purge borra los cambios y los huecos anteriores a before.
func (r *PresenceRepo) Purge(ctx context.Context, before time.Time) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM agent_presence_changes WHERE seen_at < ?`, before); err != nil {
		return fmt.Errorf("purge presence changes: %w", err)
	}
	if _, err := r.db.ExecContext(ctx, `DELETE FROM agent_presence_gaps WHERE gap_to < ?`, before); err != nil {
		return fmt.Errorf("purge presence gaps: %w", err)
	}
	return nil
}
