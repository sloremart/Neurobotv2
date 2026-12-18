package voicelog

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/birdvoice"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/recfile"
)

const (
	every           = 5 * time.Minute
	overlap         = 2 * time.Hour  // cada repaso relee esto: precios y cierres llegan tarde
	openFor         = 24 * time.Hour // hasta cuándo se persigue una llamada sin cerrar
	history         = 30 * 24 * time.Hour
	notesQueue      = 256
	noteTimeout     = 3 * time.Second
	downloadsBudget = 3 * time.Minute // por repaso, para no atrasar el siguiente
	downloadsBatch  = 100
	maxAttempts     = 20
	maxAudioBytes   = 64 << 20
)

// Espera entre intentos de un audio (RetryDelay); la consulta de pendientes del repositorio aplica la misma regla.
const (
	// RetryStep es lo que suma cada intento fallido a la espera.
	RetryStep = 10 * time.Minute
	// RetryCap es la espera máxima entre dos intentos.
	RetryCap = 6 * time.Hour
)

// RetryDelay es cuánto espera un audio tras su último intento fallido: intentos × RetryStep, hasta RetryCap. Así los
// 20 intentos cubren unas 32 h y una caída del almacenamiento de Bird de horas no lo agota (Bird lo borra a los ~30
// días).
func RetryDelay(attempts int) time.Duration {
	return min(time.Duration(attempts)*RetryStep, RetryCap)
}

// Source es lo que se lee de Bird (birdvoice.Client).
type Source interface {
	CallsSince(ctx context.Context, channelID string, since time.Time) ([]birdvoice.Call, error)
	ConferencesSince(ctx context.Context, since time.Time) ([]birdvoice.Conference, error)
	RecordingsSince(ctx context.Context, since time.Time) ([]birdvoice.Recording, error)
	ListAgents(ctx context.Context) ([]birdvoice.Agent, error)
	DownloadRecording(ctx context.Context, id string, maxBytes int64, w io.Writer) (int64, error)
}

// Audio es una fila de voice_recordings.
type Audio struct {
	ID, CallID, LocalPath string
	RecordedAt            time.Time
	DurationSec, Attempts int
}

// Store es la base del bot (local.VoiceCallRepo).
type Store interface {
	// Progress da la llamada más nueva guardada y la más vieja sin cerrar desde openSince (nil = ninguna).
	Progress(ctx context.Context, openSince time.Time) (newest, oldestOpen *time.Time, err error)
	Notes(ctx context.Context, since time.Time) (map[string]Note, error)
	SaveNote(ctx context.Context, callID string, n birdvoice.Note) error
	SaveCalls(ctx context.Context, rows []*Row, rings []Ring) error
	SaveAudios(ctx context.Context, audios []Audio) error
	// PendingAudios da los audios sin bajar con menos de maxAttempts intentos y cuyo último intento fallido fue
	// hace al menos RetryDelay(intentos).
	PendingAudios(ctx context.Context, maxAttempts, limit int) ([]Audio, error)
	AudioSaved(ctx context.Context, id, path string, bytes int64) error
	AudioFailed(ctx context.Context, id, errText string) error
	DueAudios(ctx context.Context, before time.Time) ([]Audio, error)
	AudioDeleted(ctx context.Context, id string) error
	Audio(ctx context.Context, id string) (*Audio, error)
	MaskPhones(ctx context.Context, before time.Time) error
}

// Config es lo que se configura del registro.
type Config struct {
	Channels   []string
	Dir        string // carpeta de los audios
	AudioDays  int    // días que se guardan en el servidor
	HashSecret string // clave del HMAC del teléfono; vacía = no se puede saber quién volvió a llamar
}

// Service guarda las llamadas de Bird y baja sus audios.
type Service struct {
	src   Source
	store Store
	cfg   Config
	notes chan queued
	now   func() time.Time
}

type queued struct {
	callID string
	note   birdvoice.Note
}

// New arma el servicio.
func New(src Source, store Store, cfg Config) *Service {
	return &Service{src: src, store: store, cfg: cfg, notes: make(chan queued, notesQueue), now: time.Now}
}

// Note encola lo que anota el motor. Nunca espera: con la base lenta se pierde la nota, no la llamada.
func (s *Service) Note(callID string, n birdvoice.Note) {
	trace := "call:" + callID
	switch {
	case n.Taken:
		observability.Emit(trace, "voz", "inbound_received", observability.EmitOpts{})
	case n.Answered:
		observability.Emit(trace, "voz", "inbound_answered", observability.EmitOpts{})
	case n.Reason != "":
		observability.Emit(trace, "voz", "inbound_dismissed", observability.EmitOpts{Reason: n.Reason})
	case n.KeyOne:
		observability.Emit(trace, "voz", "inbound_whatsapp", observability.EmitOpts{Reason: n.WhatsApp})
	}
	if n.Taken {
		return // eso lo cuenta Bird
	}
	select {
	case s.notes <- queued{callID, n}:
	default:
		slog.Warn("métricas de voz: cola llena, se pierde una nota", "call_id", callID)
	}
}

// RunNotes escribe las notas hasta que termine ctx; las que queden las escribe Flush.
func (s *Service) RunNotes(ctx context.Context) {
	for {
		select {
		case q := <-s.notes:
			s.saveNote(context.WithoutCancel(ctx), q)
		case <-ctx.Done():
			return
		}
	}
}

// Flush escribe las notas pendientes al apagar, sin pasar de timeout.
func (s *Service) Flush(timeout time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for ctx.Err() == nil {
		select {
		case q := <-s.notes:
			s.saveNote(ctx, q)
		default:
			return
		}
	}
}

func (s *Service) saveNote(ctx context.Context, q queued) {
	ctx, cancel := context.WithTimeout(ctx, noteTimeout)
	defer cancel()
	if err := s.store.SaveNote(ctx, q.callID, q.note); err != nil {
		slog.Warn("métricas de voz: nota no guardada", "call_id", q.callID, "error", err)
	}
}

// Run repasa Bird cada cinco minutos hasta que termine ctx.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(every)
	defer t.Stop()
	var cleaned time.Time
	for {
		if err := s.Sync(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("métricas de voz: repaso incompleto; se repite en el próximo", "error", err)
		}
		s.downloadAudios(ctx)
		if now := s.now(); now.Sub(cleaned) >= openFor && ctx.Err() == nil {
			cleaned = now
			s.clean(ctx, now)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Sync lee de Bird lo reciente (la primera vez, 30 días) y lo guarda. Puede repetirse sin duplicar.
func (s *Service) Sync(ctx context.Context) error {
	now := s.now()
	newest, open, err := s.store.Progress(ctx, now.Add(-openFor))
	if err != nil {
		return err
	}
	since := now.Add(-history)
	if newest != nil {
		since = earliest(now, *newest).Add(-overlap)
		if open != nil {
			since = earliest(since, open.Add(-time.Minute))
		}
		since = latest(since, now.Add(-history))
	}

	// Las conferencias se leen después: así ninguna llamada leída se queda sin la suya.
	legs := map[string][]birdvoice.Call{}
	for _, ch := range s.cfg.Channels {
		if legs[ch], err = s.src.CallsSince(ctx, ch, since); err != nil {
			return err
		}
	}
	confs, err := s.src.ConferencesSince(ctx, since)
	if err != nil {
		return err
	}
	names := s.agentNames(ctx)
	notes, err := s.store.Notes(ctx, since.Add(-overlap))
	if err != nil {
		return err
	}
	stored := map[string]bool{}
	for _, ch := range s.cfg.Channels {
		rows, rings := Build(ch, legs[ch], confs, names)
		for _, r := range rows {
			stored[r.CallID] = true
			r.Note = notes[r.CallID]
			r.PhoneHash = s.hash(r.Phone)
			r.Outcome = Resolve(r, now)
		}
		if err := s.store.SaveCalls(ctx, rows, rings); err != nil {
			return err
		}
	}
	return s.syncAudios(ctx, since, stored)
}

// agentNames da asesor → nombre. Si Bird no la da, el repaso sigue sin nombres: el guardado conserva el que ya
// tenía cada llamada, y una nueva lo toma en un repaso siguiente mientras siga en lo que se relee.
func (s *Service) agentNames(ctx context.Context) map[string]string {
	names := map[string]string{}
	agents, err := s.src.ListAgents(ctx)
	if err != nil {
		slog.Warn("métricas de voz: sin la lista de asesores; se guarda sin nombres", "error", err)
		return names
	}
	for _, a := range agents {
		names[a.ID] = a.Name
	}
	return names
}

// syncAudios registra las grabaciones de las llamadas guardadas en este repaso (stored); las demás del canal, como
// las del IVR de recordatorios, no son de un asesor.
func (s *Service) syncAudios(ctx context.Context, since time.Time, stored map[string]bool) error {
	recs, err := s.src.RecordingsSince(ctx, since)
	if err != nil {
		return err
	}
	mine := map[string]bool{}
	for _, ch := range s.cfg.Channels {
		mine[ch] = true
	}
	var audios []Audio
	for _, r := range recs {
		if mine[r.ChannelID] && r.Status == "available" && stored[r.CallID] {
			audios = append(audios, Audio{ID: r.ID, CallID: r.CallID, RecordedAt: r.CreatedAt, DurationSec: r.Duration})
		}
	}
	return s.store.SaveAudios(ctx, audios)
}

// downloadAudios baja los pendientes, los más viejos primero: son los que Bird borra antes.
func (s *Service) downloadAudios(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, downloadsBudget)
	defer cancel()
	for ctx.Err() == nil {
		list, err := s.store.PendingAudios(ctx, maxAttempts, downloadsBatch)
		if err != nil {
			slog.Warn("métricas de voz: audios pendientes", "error", err)
			return
		}
		failed := false
		for _, a := range list {
			if ctx.Err() != nil {
				return
			}
			failed = !s.download(ctx, a) || failed
		}
		if failed || len(list) < downloadsBatch { // un fallo se reintenta en el próximo repaso, no enseguida
			return
		}
	}
}

func (s *Service) download(ctx context.Context, a Audio) bool {
	path, n, err := recfile.Save(s.cfg.Dir, a.RecordedAt, a.ID, func(w io.Writer) (int64, error) {
		return s.src.DownloadRecording(ctx, a.ID, maxAudioBytes, w)
	})
	if err == nil {
		err = s.store.AudioSaved(ctx, a.ID, path, n)
	}
	if err == nil || ctx.Err() != nil { // cortada por el plazo: no cuenta como intento
		return err == nil
	}
	text := recfile.ErrText(err)
	if mErr := s.store.AudioFailed(ctx, a.ID, text); mErr != nil {
		slog.Warn("métricas de voz: anotar intento de audio", "recording_id", a.ID, "error", mErr)
	}
	if a.Attempts+1 >= maxAttempts {
		slog.Error("métricas de voz: audio sin copia tras los intentos; sigue en Bird", "recording_id", a.ID, "error", text)
	} else {
		slog.Warn("métricas de voz: audio no bajado", "recording_id", a.ID, "error", text)
	}
	return false
}

// clean enmascara teléfonos a los 30 días y borra del disco los audios vencidos.
func (s *Service) clean(ctx context.Context, now time.Time) {
	if err := s.store.MaskPhones(ctx, now.Add(-history)); err != nil {
		slog.Error("métricas de voz: enmascarar teléfonos", "error", err)
	}
	due, err := s.store.DueAudios(ctx, now.AddDate(0, 0, -s.cfg.AudioDays))
	if err != nil {
		slog.Error("métricas de voz: audios vencidos", "error", err)
		return
	}
	for _, a := range due {
		if err := os.Remove(a.LocalPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("métricas de voz: borrar audio", "recording_id", a.ID, "error", err)
			continue
		}
		if err := s.store.AudioDeleted(ctx, a.ID); err != nil {
			slog.Warn("métricas de voz: anotar audio borrado", "recording_id", a.ID, "error", err)
		}
	}
}

// AudioFile da la ruta de un audio guardado; vacía si no está.
func (s *Service) AudioFile(ctx context.Context, id string) (string, error) {
	a, err := s.store.Audio(ctx, id)
	if err != nil || a == nil || a.LocalPath == "" {
		return "", err
	}
	if _, err := os.Stat(a.LocalPath); err != nil {
		return "", nil //nolint:nilerr // archivo ausente = no está, no es un error
	}
	return a.LocalPath, nil
}

// hash identifica el teléfono sin guardarlo. Solo números completos: «anónimo» no es una persona.
func (s *Service) hash(phone string) string {
	digits := strings.Map(func(r rune) rune {
		if r < '0' || r > '9' {
			return -1
		}
		return r
	}, phone)
	if s.cfg.HashSecret == "" || len(digits) < 10 {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(s.cfg.HashSecret))
	mac.Write([]byte(digits[len(digits)-10:]))
	return hex.EncodeToString(mac.Sum(nil))
}

func earliest(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
