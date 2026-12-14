package ivr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"time"

	localrepo "github.com/neuro-bot/neuro-bot/internal/repository/local"
	"github.com/neuro-bot/neuro-bot/internal/telnyx"
)

const (
	maxRecordingBytes   = 50 << 20
	maxDownloadAttempts = 20
)

// RecordingAPI es lo que el servicio usa de Telnyx (*telnyx.Client la cumple).
type RecordingAPI interface {
	GetRecording(ctx context.Context, id string) (telnyx.Recording, error)
	DeleteRecording(ctx context.Context, id string) error
	Download(ctx context.Context, url string, maxBytes int64, w io.Writer) (int64, error)
}

// RecordingRepo es ivr_recordings (local.IVRRecordingRepo).
type RecordingRepo interface {
	Upsert(ctx context.Context, r localrepo.IVRRecording) error
	MarkDownloaded(ctx context.Context, callID, path string, bytes int64) error
	MarkAttempt(ctx context.Context, callID, errText string) error
	PendingDownloads(ctx context.Context, maxAttempts int) ([]localrepo.IVRRecording, error)
	DueTelnyxDelete(ctx context.Context, before time.Time) ([]localrepo.IVRRecording, error)
	MarkTelnyxDeleted(ctx context.Context, callID string) error
	DueLocalDelete(ctx context.Context, before time.Time) ([]localrepo.IVRRecording, error)
	MarkLocalDeleted(ctx context.Context, callID string) error
	Get(ctx context.Context, callID string) (*localrepo.IVRRecording, error)
}

// RecordingService guarda cada grabación en los dos lados (decisión del dueño 2026-12-02): Telnyx como
// respaldo telnyxDays días y el servidor localDays días. Nunca borra en Telnyx sin copia local.
type RecordingService struct {
	api                   RecordingAPI
	repo                  RecordingRepo
	dir                   string
	telnyxDays, localDays int
}

// NewRecordingService arma el servicio.
func NewRecordingService(api RecordingAPI, repo RecordingRepo, dir string, telnyxDays, localDays int) *RecordingService {
	return &RecordingService{api: api, repo: repo, dir: dir, telnyxDays: telnyxDays, localDays: localDays}
}

// OnRecordingSaved registra la grabación y la baja de inmediato (el enlace del aviso vence a los 10
// min). Si falla, RetryDownloads la reintenta con un enlace nuevo.
func (s *RecordingService) OnRecordingSaved(ctx context.Context, callID, appointmentID string, ev telnyx.Event) {
	if ev.RecordingID == "" {
		slog.Warn("telnyx: aviso de grabación sin recording_id", "call_id", callID)
		return
	}
	row := localrepo.IVRRecording{
		CallID: callID, TelnyxRecordingID: ev.RecordingID, AppointmentID: appointmentID,
		DurationMs: ev.DurationMillis, RecordedAt: time.Now(),
	}
	if err := s.repo.Upsert(ctx, row); err != nil {
		slog.Error("telnyx: registrar grabación", "call_id", callID, "error", err)
		return
	}
	if err := s.download(ctx, row, ev.RecordingMP3URL); err != nil {
		s.attemptFailed(ctx, row, 1, err)
	}
}

// RetryDownloads reintenta las grabaciones sin copia local, pidiendo a Telnyx un enlace nuevo.
func (s *RecordingService) RetryDownloads(ctx context.Context) error {
	rows, err := s.repo.PendingDownloads(ctx, maxDownloadAttempts)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rec, err := s.api.GetRecording(ctx, row.TelnyxRecordingID)
		if err == nil {
			err = s.download(ctx, row, rec.MP3URL)
		}
		if err != nil {
			s.attemptFailed(ctx, row, row.Attempts+1, err)
		}
	}
	return nil
}

// signedQuery es la parte firmada de un enlace de descarga (X-Amz-Signature…): da acceso a la grabación.
var signedQuery = regexp.MustCompile(`\?[^\s"']*`)

// sanitizeErr quita de un error los parámetros firmados de los enlaces que trae (url.Error los incluye).
func sanitizeErr(err error) string {
	return signedQuery.ReplaceAllString(err.Error(), "")
}

func (s *RecordingService) attemptFailed(ctx context.Context, row localrepo.IVRRecording, attempt int, rawErr error) {
	callID := row.CallID
	err := errors.New(sanitizeErr(rawErr))
	if mErr := s.repo.MarkAttempt(ctx, callID, err.Error()); mErr != nil {
		slog.Warn("telnyx: anotar intento de grabación", "call_id", callID, "error", mErr)
	}
	if attempt >= maxDownloadAttempts {
		slog.Error("telnyx: grabación sin copia local tras los intentos; sigue en Telnyx", "call_id", callID, "attempts", attempt, "error", err)
		trace(row.AppointmentID, "ivr_recording_failed", callID)
		return
	}
	slog.Warn("telnyx: descarga de grabación fallida", "call_id", callID, "attempt", attempt, "error", err)
}

// download baja el mp3 a <dir>/AAAA/MM/<hash>.mp3 (escritura a temporal y rename).
func (s *RecordingService) download(ctx context.Context, row localrepo.IVRRecording, url string) error {
	if url == "" {
		rec, err := s.api.GetRecording(ctx, row.TelnyxRecordingID)
		if err != nil {
			return err
		}
		url = rec.MP3URL
	}
	at := row.RecordedAt
	if at.IsZero() {
		at = time.Now()
	}
	folder := filepath.Join(s.dir, at.Format("2006"), at.Format("01"))
	if err := os.MkdirAll(folder, 0o750); err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(row.CallID))
	path := filepath.Join(folder, hex.EncodeToString(sum[:])[:32]+".mp3")
	tmp, err := os.CreateTemp(folder, ".rec-*.tmp")
	if err != nil {
		return err
	}
	n, dlErr := s.api.Download(ctx, url, maxRecordingBytes, tmp)
	closeErr := tmp.Close()
	if dlErr != nil || closeErr != nil {
		_ = os.Remove(tmp.Name())
		if dlErr != nil {
			return dlErr
		}
		return closeErr
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := s.repo.MarkDownloaded(ctx, row.CallID, path, n); err != nil {
		return fmt.Errorf("grabación bajada pero sin registrar: %w", err)
	}
	slog.Info("telnyx: grabación guardada", "call_id", row.CallID, "bytes", n)
	trace(row.AppointmentID, "ivr_recording_saved", row.CallID)
	return nil
}

// ApplyRetention borra en Telnyx lo que pasó telnyxDays (solo con copia local) y del disco lo que pasó
// localDays.
func (s *RecordingService) ApplyRetention(ctx context.Context, now time.Time) error {
	due, err := s.repo.DueTelnyxDelete(ctx, now.AddDate(0, 0, -s.telnyxDays))
	if err != nil {
		return err
	}
	for _, row := range due {
		if row.DownloadedAt == nil || row.LocalPath == "" || row.LocalDeletedAt != nil {
			continue // sin copia local, la de Telnyx es la única: no se borra
		}
		if _, err := os.Stat(row.LocalPath); err != nil {
			slog.Error("telnyx: la copia local no está; no se borra la de Telnyx", "call_id", row.CallID, "error", err)
			continue
		}
		if err := s.api.DeleteRecording(ctx, row.TelnyxRecordingID); err != nil {
			slog.Warn("telnyx: borrar grabación en Telnyx", "call_id", row.CallID, "error", err)
			continue
		}
		if err := s.repo.MarkTelnyxDeleted(ctx, row.CallID); err != nil {
			slog.Warn("telnyx: anotar borrado en Telnyx", "call_id", row.CallID, "error", err)
		}
	}

	old, err := s.repo.DueLocalDelete(ctx, now.AddDate(0, 0, -s.localDays))
	if err != nil {
		return err
	}
	for _, row := range old {
		if err := os.Remove(row.LocalPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("telnyx: borrar grabación local", "call_id", row.CallID, "error", err)
			continue
		}
		if err := s.repo.MarkLocalDeleted(ctx, row.CallID); err != nil {
			slog.Warn("telnyx: anotar borrado local", "call_id", row.CallID, "error", err)
		}
	}
	return nil
}

// LocalFile devuelve la ruta de la copia local de la grabación de una llamada, si existe.
func (s *RecordingService) LocalFile(ctx context.Context, callID string) (string, bool, error) {
	row, err := s.repo.Get(ctx, callID)
	if err != nil || row == nil || row.LocalPath == "" || row.LocalDeletedAt != nil {
		return "", false, err
	}
	if _, statErr := os.Stat(row.LocalPath); statErr != nil {
		return "", false, nil //nolint:nilerr // archivo ausente = sin copia local, no es un error
	}
	return row.LocalPath, true, nil
}

// Recording devuelve la fila de la grabación de una llamada (nil si no hay).
func (s *RecordingService) Recording(ctx context.Context, callID string) (*localrepo.IVRRecording, error) {
	return s.repo.Get(ctx, callID)
}

// FreshURL pide a Telnyx un enlace temporal de la grabación (para servirla si aún no hay copia local).
func (s *RecordingService) FreshURL(ctx context.Context, recordingID string) (string, error) {
	rec, err := s.api.GetRecording(ctx, recordingID)
	if err != nil {
		return "", err
	}
	return rec.MP3URL, nil
}
