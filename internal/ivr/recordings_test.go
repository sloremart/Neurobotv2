package ivr

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/recfile"
	localrepo "github.com/neuro-bot/neuro-bot/internal/repository/local"
	"github.com/neuro-bot/neuro-bot/internal/telnyx"
)

// memRecordings es ivr_recordings en memoria.
type memRecordings struct {
	mu   sync.Mutex
	rows map[string]*localrepo.IVRRecording
}

func newMemRecordings() *memRecordings {
	return &memRecordings{rows: map[string]*localrepo.IVRRecording{}}
}

func (m *memRecordings) Upsert(_ context.Context, r localrepo.IVRRecording) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.rows[r.CallID]; !ok {
		cp := r
		m.rows[r.CallID] = &cp
	}
	return nil
}

func (m *memRecordings) MarkDownloaded(_ context.Context, callID, path string, bytes int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	r := m.rows[callID]
	r.LocalPath, r.Bytes, r.DownloadedAt, r.LastError = path, bytes, &now, ""
	return nil
}

func (m *memRecordings) MarkAttempt(_ context.Context, callID, errText string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.rows[callID]
	r.Attempts++
	r.LastError = errText
	return nil
}

func (m *memRecordings) PendingDownloads(_ context.Context, maxAttempts int) ([]localrepo.IVRRecording, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []localrepo.IVRRecording
	for _, r := range m.rows {
		if r.DownloadedAt == nil && r.TelnyxDeletedAt == nil && r.Attempts < maxAttempts {
			out = append(out, *r)
		}
	}
	return out, nil
}

func (m *memRecordings) DueTelnyxDelete(_ context.Context, before time.Time) ([]localrepo.IVRRecording, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []localrepo.IVRRecording
	for _, r := range m.rows {
		// A propósito sin filtrar por descargada: la guarda del servicio debe sostenerse sola.
		if r.TelnyxDeletedAt == nil && r.RecordedAt.Before(before) {
			out = append(out, *r)
		}
	}
	return out, nil
}

func (m *memRecordings) MarkTelnyxDeleted(_ context.Context, callID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	m.rows[callID].TelnyxDeletedAt = &now
	return nil
}

func (m *memRecordings) DueLocalDelete(_ context.Context, before time.Time) ([]localrepo.IVRRecording, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []localrepo.IVRRecording
	for _, r := range m.rows {
		if r.LocalPath != "" && r.LocalDeletedAt == nil && r.RecordedAt.Before(before) {
			out = append(out, *r)
		}
	}
	return out, nil
}

func (m *memRecordings) MarkLocalDeleted(_ context.Context, callID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	m.rows[callID].LocalDeletedAt = &now
	return nil
}

func (m *memRecordings) Get(_ context.Context, callID string) (*localrepo.IVRRecording, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[callID]
	if !ok {
		return nil, nil
	}
	cp := *r
	return &cp, nil
}

func (m *memRecordings) row(callID string) localrepo.IVRRecording {
	m.mu.Lock()
	defer m.mu.Unlock()
	return *m.rows[callID]
}

// fakeRecAPI es Telnyx para grabaciones: URLs que fallan, enlace fresco y borrados.
type fakeRecAPI struct {
	mu       sync.Mutex
	failURLs map[string]bool
	fresh    string
	deleted  []string
	gets     int
}

func (f *fakeRecAPI) GetRecording(_ context.Context, id string) (telnyx.Recording, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets++
	return telnyx.Recording{ID: id, MP3URL: f.fresh}, nil
}

func (f *fakeRecAPI) DeleteRecording(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, id)
	return nil
}

func (f *fakeRecAPI) Download(_ context.Context, url string, _ int64, w io.Writer) (int64, error) {
	f.mu.Lock()
	fail := f.failURLs[url]
	f.mu.Unlock()
	if fail {
		return 0, &telnyx.APIError{Status: 403}
	}
	n, err := io.WriteString(w, "mp3:"+url)
	return int64(n), err
}

func savedEvent(callID, recID, url string) telnyx.Event {
	return telnyx.Event{Type: "call.recording.saved", CallControlID: callID, RecordingID: recID, RecordingMP3URL: url, DurationMillis: 45000}
}

func TestOnRecordingSaved_DownloadsAndMarks(t *testing.T) {
	repo, api := newMemRecordings(), &fakeRecAPI{}
	svc := NewRecordingService(api, repo, t.TempDir(), 30, 365)
	svc.OnRecordingSaved(context.Background(), "v3:call-1", "", savedEvent("v3:call-1", "rec-1", "https://s3/a.mp3"))

	r := repo.row("v3:call-1")
	if r.DownloadedAt == nil || r.LocalPath == "" || r.TelnyxRecordingID != "rec-1" || r.DurationMs != 45000 {
		t.Fatalf("fila: %+v", r)
	}
	b, err := os.ReadFile(r.LocalPath)
	if err != nil || string(b) != "mp3:https://s3/a.mp3" {
		t.Fatalf("archivo: %q %v", b, err)
	}
	if strings.Contains(r.LocalPath, ":") && !strings.HasPrefix(r.LocalPath[1:], ":") {
		t.Fatalf("el nombre no lleva el call_control_id crudo: %s", r.LocalPath)
	}
}

// Review Focus 5: el enlace del aviso vence a los 10 min; el reintento pide uno nuevo.
func TestRetryDownloads_ExpiredLinkFetchesNew(t *testing.T) {
	repo := newMemRecordings()
	api := &fakeRecAPI{failURLs: map[string]bool{"https://s3/viejo.mp3": true}, fresh: "https://s3/nuevo.mp3"}
	svc := NewRecordingService(api, repo, t.TempDir(), 30, 365)
	svc.OnRecordingSaved(context.Background(), "v3:call-1", "", savedEvent("v3:call-1", "rec-1", "https://s3/viejo.mp3"))
	if r := repo.row("v3:call-1"); r.DownloadedAt != nil || r.Attempts != 1 {
		t.Fatalf("el primer intento falla y se anota: %+v", r)
	}
	if err := svc.RetryDownloads(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := repo.row("v3:call-1")
	if r.DownloadedAt == nil || api.gets != 1 {
		t.Fatalf("debía bajar del enlace nuevo: %+v gets=%d", r, api.gets)
	}
	b, _ := os.ReadFile(r.LocalPath)
	if string(b) != "mp3:https://s3/nuevo.mp3" {
		t.Fatalf("contenido: %q", b)
	}
}

func TestRetryDownloads_GivesUpAt20(t *testing.T) {
	repo := newMemRecordings()
	api := &fakeRecAPI{failURLs: map[string]bool{"https://s3/x.mp3": true}, fresh: "https://s3/x.mp3"}
	svc := NewRecordingService(api, repo, t.TempDir(), 30, 365)
	svc.OnRecordingSaved(context.Background(), "v3:call-1", "", savedEvent("v3:call-1", "rec-1", "https://s3/x.mp3"))
	for i := 0; i < 25; i++ {
		_ = svc.RetryDownloads(context.Background())
	}
	if r := repo.row("v3:call-1"); r.Attempts != maxDownloadAttempts {
		t.Fatalf("se detiene en %d intentos: %d", maxDownloadAttempts, r.Attempts)
	}
}

// Review Focus 5: la retención jamás borra la copia de Telnyx sin copia local.
func TestApplyRetention_NeverDeletesTelnyxWithoutLocal(t *testing.T) {
	repo := newMemRecordings()
	api := &fakeRecAPI{failURLs: map[string]bool{"https://s3/falla.mp3": true}}
	svc := NewRecordingService(api, repo, t.TempDir(), 30, 365)
	ctx := context.Background()
	svc.OnRecordingSaved(ctx, "v3:sin-copia", "", savedEvent("v3:sin-copia", "rec-a", "https://s3/falla.mp3"))
	svc.OnRecordingSaved(ctx, "v3:con-copia", "", savedEvent("v3:con-copia", "rec-b", "https://s3/ok.mp3"))

	now := time.Now().AddDate(0, 0, 31) // 31 días después
	if err := svc.ApplyRetention(ctx, now); err != nil {
		t.Fatal(err)
	}
	if len(api.deleted) != 1 || api.deleted[0] != "rec-b" {
		t.Fatalf("solo se borra en Telnyx la que tiene copia local: %v", api.deleted)
	}
	if repo.row("v3:sin-copia").TelnyxDeletedAt != nil {
		t.Fatal("sin copia local no se marca borrada")
	}

	path := repo.row("v3:con-copia").LocalPath
	if err := svc.ApplyRetention(ctx, time.Now().AddDate(1, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pasado el año se borra el archivo local: %v", err)
	}
	if repo.row("v3:con-copia").LocalDeletedAt == nil {
		t.Fatal("se marca borrada localmente")
	}
}

func TestLocalFile(t *testing.T) {
	repo, api := newMemRecordings(), &fakeRecAPI{}
	svc := NewRecordingService(api, repo, t.TempDir(), 30, 365)
	svc.OnRecordingSaved(context.Background(), "v3:call-1", "", savedEvent("v3:call-1", "rec-1", "https://s3/a.mp3"))
	if p, ok, err := svc.LocalFile(context.Background(), "v3:call-1"); err != nil || !ok || p == "" {
		t.Fatalf("LocalFile: %q %v %v", p, ok, err)
	}
	if _, ok, _ := svc.LocalFile(context.Background(), "v3:otra"); ok {
		t.Fatal("una llamada sin grabación no tiene archivo")
	}
}

// Revisión final M5: un error de descarga trae el enlace firmado de S3; no va al log ni a la BD.
func TestRecordingError_StripsSignedURL(t *testing.T) {
	err := recfile.ErrText(errors.New(`Get "https://s3.amazonaws.com/rec.mp3?X-Amz-Signature=abc&X-Amz-Expires=600": dial tcp: timeout`))
	if strings.Contains(err, "Signature") || strings.Contains(err, "X-Amz") || !strings.Contains(err, "s3.amazonaws.com/rec.mp3") {
		t.Fatalf("error saneado: %q", err)
	}
}
