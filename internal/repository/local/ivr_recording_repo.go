package local

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// IVRRecording es una fila de ivr_recordings (migración 053): una grabación de llamada IVR que vive en
// Telnyx (respaldo) y en el servidor.
type IVRRecording struct {
	CallID, TelnyxRecordingID, AppointmentID, LocalPath, LastError string
	Bytes, DurationMs                                              int64
	Attempts                                                       int
	RecordedAt                                                     time.Time
	DownloadedAt, TelnyxDeletedAt, LocalDeletedAt                  *time.Time
}

// IVRRecordingRepo persiste ivr_recordings.
type IVRRecordingRepo struct {
	db *sql.DB
}

// NewIVRRecordingRepo arma el repositorio.
func NewIVRRecordingRepo(db *sql.DB) *IVRRecordingRepo {
	return &IVRRecordingRepo{db: db}
}

const ivrRecordingColumns = `call_id, telnyx_recording_id, COALESCE(appointment_id,''), COALESCE(local_path,''),
	COALESCE(last_error,''), COALESCE(bytes,0), COALESCE(duration_ms,0), attempts, recorded_at,
	downloaded_at, telnyx_deleted_at, local_deleted_at`

// Upsert registra la grabación; si ya existe (aviso repetido), no la toca.
func (r *IVRRecordingRepo) Upsert(ctx context.Context, rec IVRRecording) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT IGNORE INTO ivr_recordings (call_id, telnyx_recording_id, appointment_id, duration_ms, recorded_at)
		 VALUES (?, ?, NULLIF(?, ''), ?, ?)`,
		rec.CallID, rec.TelnyxRecordingID, rec.AppointmentID, rec.DurationMs, rec.RecordedAt)
	return err
}

// MarkDownloaded deja constancia de la copia local.
func (r *IVRRecordingRepo) MarkDownloaded(ctx context.Context, callID, path string, bytes int64) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE ivr_recordings SET local_path = ?, bytes = ?, downloaded_at = NOW(), last_error = NULL WHERE call_id = ?`,
		path, bytes, callID)
	return err
}

// MarkAttempt suma un intento fallido de descarga.
func (r *IVRRecordingRepo) MarkAttempt(ctx context.Context, callID, errText string) error {
	if len(errText) > 255 {
		errText = errText[:255]
	}
	_, err := r.db.ExecContext(ctx,
		`UPDATE ivr_recordings SET attempts = attempts + 1, last_error = ? WHERE call_id = ?`, errText, callID)
	return err
}

// PendingDownloads devuelve las grabaciones sin copia local, aún en Telnyx y con menos de maxAttempts intentos.
func (r *IVRRecordingRepo) PendingDownloads(ctx context.Context, maxAttempts int) ([]IVRRecording, error) {
	return r.query(ctx, `SELECT `+ivrRecordingColumns+` FROM ivr_recordings
		WHERE downloaded_at IS NULL AND telnyx_deleted_at IS NULL AND attempts < ? ORDER BY recorded_at LIMIT 200`, maxAttempts)
}

// DueTelnyxDelete devuelve las grabaciones grabadas antes de before, CON copia local y aún en Telnyx.
func (r *IVRRecordingRepo) DueTelnyxDelete(ctx context.Context, before time.Time) ([]IVRRecording, error) {
	return r.query(ctx, `SELECT `+ivrRecordingColumns+` FROM ivr_recordings
		WHERE downloaded_at IS NOT NULL AND local_deleted_at IS NULL AND telnyx_deleted_at IS NULL AND recorded_at < ?
		ORDER BY recorded_at LIMIT 500`, before)
}

// MarkTelnyxDeleted deja constancia del borrado en Telnyx.
func (r *IVRRecordingRepo) MarkTelnyxDeleted(ctx context.Context, callID string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE ivr_recordings SET telnyx_deleted_at = NOW() WHERE call_id = ?`, callID)
	return err
}

// DueLocalDelete devuelve las copias locales grabadas antes de before y aún en disco.
func (r *IVRRecordingRepo) DueLocalDelete(ctx context.Context, before time.Time) ([]IVRRecording, error) {
	return r.query(ctx, `SELECT `+ivrRecordingColumns+` FROM ivr_recordings
		WHERE local_path IS NOT NULL AND local_deleted_at IS NULL AND recorded_at < ? ORDER BY recorded_at LIMIT 500`, before)
}

// MarkLocalDeleted deja constancia del borrado del disco.
func (r *IVRRecordingRepo) MarkLocalDeleted(ctx context.Context, callID string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE ivr_recordings SET local_deleted_at = NOW() WHERE call_id = ?`, callID)
	return err
}

// Get lee la grabación de una llamada; nil si no hay.
func (r *IVRRecordingRepo) Get(ctx context.Context, callID string) (*IVRRecording, error) {
	rows, err := r.query(ctx, `SELECT `+ivrRecordingColumns+` FROM ivr_recordings WHERE call_id = ?`, callID)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

func (r *IVRRecordingRepo) query(ctx context.Context, q string, args ...interface{}) ([]IVRRecording, error) {
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []IVRRecording
	for rows.Next() {
		var rec IVRRecording
		var downloaded, tDeleted, lDeleted sql.NullTime
		if err := rows.Scan(&rec.CallID, &rec.TelnyxRecordingID, &rec.AppointmentID, &rec.LocalPath, &rec.LastError,
			&rec.Bytes, &rec.DurationMs, &rec.Attempts, &rec.RecordedAt, &downloaded, &tDeleted, &lDeleted); err != nil {
			return nil, err
		}
		rec.DownloadedAt = nullTimePtr(downloaded)
		rec.TelnyxDeletedAt = nullTimePtr(tDeleted)
		rec.LocalDeletedAt = nullTimePtr(lDeleted)
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return out, nil
}

func nullTimePtr(t sql.NullTime) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time
	return &v
}
