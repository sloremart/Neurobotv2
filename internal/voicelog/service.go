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
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

const (
	every           = 5 * time.Minute
	overlap         = 2 * time.Hour  // cada repaso relee esto: precios y cierres llegan tarde
	openFor         = 24 * time.Hour // hasta cuándo se persigue una llamada sin cerrar
	history         = 30 * 24 * time.Hour
	notesQueue      = 256
	noteTimeout     = 3 * time.Second
	passTimeout     = 4 * time.Minute  // una pasada entera, menos que every (utils.RunPass)
	syncBudget      = 75 * time.Second // leer Bird; lo que falte se retoma en la pasada siguiente
	downloadsBudget = 90 * time.Second // empezar descargas; la que empezó termina con su propio plazo
	downloadsBatch  = 100
	// backlogWait se espera antes de cada página al ponerse al día (primer repaso, tras un apagón): el historial
	// usa la clave de Bird de la atención en vivo y no puede quitarle cupo.
	backlogWait = time.Second
	// maxResets: si Bird hace empezar de nuevo (página vencida, 4xx) tantas veces seguidas un repaso para ponerse
	// al día, el siguiente lee solo lo que relee uno normal (openFor+overlap): lo más viejo se abandona.
	maxResets = 3
	// starveAfter: si la línea no ha cerrado en este tiempo (horario mal puesto), los audios se bajan igual: Bird
	// los borra a los ~30 días.
	starveAfter = 48 * time.Hour
	// audioTimeout acota una descarga; cleanReserve es lo que la pasada guarda tras la última, para anotarla y
	// limpiar sin vencer (los plazos suman: ver downloadAudios).
	audioTimeout  = time.Minute
	cleanReserve  = 40 * time.Second
	maxAttempts   = 20
	maxAudioBytes = 64 << 20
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
	CallsSince(ctx context.Context, channelID string, since time.Time, sw *birdvoice.Sweep) ([]birdvoice.Call, error)
	ConferencesSince(ctx context.Context, since time.Time, sw *birdvoice.Sweep) ([]birdvoice.Conference, error)
	RecordingsSince(ctx context.Context, since time.Time, sw *birdvoice.Sweep) ([]birdvoice.Recording, error)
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
	// PendingAudios da los audios sin bajar grabados desde from, con menos de maxAttempts intentos y cuyo último fallo fue
	// hace al menos RetryDelay(intentos).
	PendingAudios(ctx context.Context, from time.Time, maxAttempts, limit int) ([]Audio, error)
	AudioSaved(ctx context.Context, id, path string, bytes int64) error
	AudioFailed(ctx context.Context, id, errText string) error
	DueAudios(ctx context.Context, before time.Time) ([]Audio, error)
	AudioDeleted(ctx context.Context, id string) error
	Audio(ctx context.Context, id string) (*Audio, error)
	MaskPhones(ctx context.Context, before time.Time) error
}

// Config es lo que se configura del registro.
type Config struct {
	Channels  []string
	Dir       string // carpeta de los audios
	AudioDays int    // días que se guardan en el servidor
	// AudiosFrom es desde cuándo se respaldan los audios (VOICE_AUDIOS_FROM): las grabaciones anteriores que ya estaban
	// en Bird no se registran ni se bajan (decisión del dueño, 2026-12-18). Cero = no se baja ninguno.
	AudiosFrom time.Time
	HashSecret string // clave del HMAC del teléfono; vacía = no se puede saber quién volvió a llamar
	// LineOpen es el horario de la línea (el del motor). Con la línea abierta no se bajan audios: la clave de Bird
	// es de la atención en vivo. nil = se bajan a cualquier hora.
	LineOpen func(time.Time) bool
}

// Service guarda las llamadas de Bird y baja sus audios.
type Service struct {
	src   Source
	store Store
	cfg   Config
	notes chan queued
	now   func() time.Time
	sweep *sweep // repaso a medias; solo lo toca el bucle de Run

	passTimeout, syncBudget, downloadsBudget time.Duration
	downloadWait, audioTimeout, cleanReserve time.Duration
	cleaned                                  time.Time
	resets                                   int       // repasos para ponerse al día que Bird hizo empezar de nuevo
	lastClosed                               time.Time // última vez que se vio la línea cerrada (o el arranque)
	starving                                 bool      // ya se avisó que la línea no cierra
}

// sweep es un repaso a medias: lo leído de Bird y dónde sigue cada listado. Vive en memoria: un reinicio lo empieza
// de nuevo, y como nada se guarda hasta terminar de leer las llamadas, no se pierde nada.
type sweep struct {
	since   time.Time
	catchUp bool // lee más de lo que relee un repaso normal
	calls   map[string]*birdvoice.Sweep
	legs    map[string][]birdvoice.Call
	confsAt birdvoice.Sweep
	confs   []birdvoice.Conference
	saved   map[string]bool // llamadas ya guardadas (nil = aún no); faltan sus grabaciones
	recsAt  birdvoice.Sweep
	recs    []birdvoice.Recording
}

type queued struct {
	callID string
	note   birdvoice.Note
}

// New arma el servicio.
func New(src Source, store Store, cfg Config) *Service {
	return &Service{
		src: src, store: store, cfg: cfg, notes: make(chan queued, notesQueue), now: time.Now,
		passTimeout: passTimeout, syncBudget: syncBudget, downloadsBudget: downloadsBudget,
		downloadWait: backlogWait, audioTimeout: audioTimeout, cleanReserve: cleanReserve,
	}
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
	for {
		s.runPass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// runPass es UNA pasada con plazo (utils.RunPass): leer y guardar Bird, bajar audios y, una vez al día, limpiar.
func (s *Service) runPass(ctx context.Context) bool {
	return utils.RunPass(ctx, "voice-calls", s.passTimeout, func(passCtx context.Context) {
		syncCtx, cancel := context.WithTimeout(passCtx, s.syncBudget)
		err := s.Sync(syncCtx)
		cancel()
		switch {
		case err == nil || ctx.Err() != nil: // al apagar no hay nada que avisar
		case birdvoice.IsRateLimited(err), errors.Is(err, context.DeadlineExceeded):
			slog.Info("métricas de voz: lectura de Bird en pausa; se retoma en el próximo repaso", "error", err)
		default:
			slog.Warn("métricas de voz: repaso incompleto; se retoma en el próximo", "error", err)
		}
		// Bird pidió bajar el ritmo, o la línea atiende: las descargas usan la misma clave.
		if !birdvoice.IsRateLimited(err) && s.downloadsAllowed(s.now()) {
			s.downloadAudios(passCtx)
		}
		if now := s.now(); now.Sub(s.cleaned) >= openFor && passCtx.Err() == nil {
			s.cleaned = now
			s.clean(passCtx, now)
		}
	})
}

// downloadsAllowed dice si se pueden bajar audios: con la línea cerrada, o sin horario. Si la línea no cierra en
// starveAfter (horario mal puesto), se bajan igual y se avisa una vez.
func (s *Service) downloadsAllowed(now time.Time) bool {
	if s.cfg.LineOpen == nil {
		return true
	}
	if s.lastClosed.IsZero() {
		s.lastClosed = now
	}
	if !s.cfg.LineOpen(now) {
		s.lastClosed, s.starving = now, false
		return true
	}
	if now.Sub(s.lastClosed) < starveAfter {
		return false
	}
	if !s.starving {
		s.starving = true
		slog.Error("métricas de voz: la línea no ha cerrado en dos días; los audios se bajan en horario", "since", s.lastClosed)
	}
	return true
}

// Sync lee de Bird lo reciente (la primera vez, 30 días) y lo guarda. Puede repetirse sin duplicar. Si la lectura
// queda a medias (429, plazo, falla) devuelve el error y la pasada siguiente la retoma donde quedó, con el mismo
// since; nada se guarda hasta tener todas las llamadas y sus conferencias.
func (s *Service) Sync(ctx context.Context) error {
	now := s.now()
	if s.sweep == nil {
		since, err := s.since(ctx, now)
		if err != nil {
			return err
		}
		s.sweep = s.newSweep(since, now)
	}
	sw := s.sweep
	err := s.read(ctx, sw, now)
	var se *birdvoice.StatusError
	if errors.As(err, &se) && se.Code >= 400 && se.Code < 500 && se.Code != 429 {
		s.sweep = nil // Bird rechaza la página: se empieza de nuevo
		if sw.catchUp {
			if s.resets++; s.resets == maxResets {
				slog.Error("métricas de voz: Bird hace empezar de nuevo la lectura del historial; se abandona lo más viejo",
					"resets", s.resets, "keeps", openFor+overlap)
			}
		}
	}
	return err
}

// since es desde dónde leer: lo último guardado menos un margen, o la más vieja sin cerrar; la primera vez o tras un
// apagón largo, 30 días.
func (s *Service) since(ctx context.Context, now time.Time) (time.Time, error) {
	newest, open, err := s.store.Progress(ctx, now.Add(-openFor))
	if err != nil {
		return time.Time{}, err
	}
	since := now.Add(-history)
	if newest != nil {
		since = earliest(now, *newest).Add(-overlap)
		if open != nil {
			since = earliest(since, open.Add(-time.Minute))
		}
		since = latest(since, now.Add(-history))
	}
	if s.resets >= maxResets {
		since = latest(since, now.Add(-openFor-overlap))
	}
	return since, nil
}

// newSweep arma un repaso. Ponerse al día (más de lo que relee uno normal) va despacio: backlogWait por página.
func (s *Service) newSweep(since, now time.Time) *sweep {
	wait := time.Duration(0)
	if now.Sub(since) > openFor+overlap {
		wait = backlogWait
	}
	sw := &sweep{since: since, catchUp: wait > 0, calls: map[string]*birdvoice.Sweep{}, legs: map[string][]birdvoice.Call{}}
	for _, ch := range s.cfg.Channels {
		sw.calls[ch] = &birdvoice.Sweep{Wait: wait}
	}
	sw.confsAt.Wait, sw.recsAt.Wait = wait, wait
	return sw
}

// read sigue el repaso donde quedó. Las conferencias se leen después de las llamadas: así ninguna llamada leída se
// queda sin la suya; las grabaciones, después de guardarlas.
func (s *Service) read(ctx context.Context, sw *sweep, now time.Time) error {
	for _, ch := range s.cfg.Channels {
		if cur := sw.calls[ch]; !cur.Done {
			got, err := s.src.CallsSince(ctx, ch, sw.since, cur)
			sw.legs[ch] = append(sw.legs[ch], got...)
			if err != nil {
				return err
			}
		}
	}
	if !sw.confsAt.Done {
		got, err := s.src.ConferencesSince(ctx, sw.since, &sw.confsAt)
		sw.confs = append(sw.confs, got...)
		if err != nil {
			return err
		}
	}
	if sw.saved == nil {
		saved, err := s.saveCalls(ctx, sw, now)
		if err != nil {
			return err
		}
		sw.saved = saved
	}
	if !sw.recsAt.Done {
		got, err := s.src.RecordingsSince(ctx, sw.since, &sw.recsAt)
		sw.recs = append(sw.recs, got...)
		if err != nil {
			return err
		}
	}
	if err := s.saveAudios(ctx, sw); err != nil {
		return err
	}
	s.sweep, s.resets = nil, 0
	return nil
}

// saveCalls arma y guarda las llamadas leídas; da las guardadas. El guardado tiene su propio plazo
// (utils.RowContext): una vez empezado no lo corta el de la lectura.
func (s *Service) saveCalls(ctx context.Context, sw *sweep, now time.Time) (map[string]bool, error) {
	names := s.agentNames(ctx)
	notes, err := s.store.Notes(ctx, sw.since.Add(-overlap))
	if err != nil {
		return nil, err
	}
	rowCtx, cancel := utils.RowContext(ctx)
	defer cancel()
	saved := map[string]bool{}
	for _, ch := range s.cfg.Channels {
		rows, rings := Build(ch, sw.legs[ch], sw.confs, names)
		for _, r := range rows {
			saved[r.CallID] = true
			r.Note = notes[r.CallID]
			r.PhoneHash = s.hash(r.Phone)
			r.Outcome = Resolve(r, now)
		}
		if err := s.store.SaveCalls(rowCtx, rows, rings); err != nil {
			return nil, err
		}
	}
	return saved, nil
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

// saveAudios registra las grabaciones de las llamadas guardadas en este repaso desde cfg.AudiosFrom; las demás del
// canal, como las del IVR de recordatorios, no son de un asesor.
func (s *Service) saveAudios(ctx context.Context, sw *sweep) error {
	if s.cfg.AudiosFrom.IsZero() {
		return nil
	}
	mine := map[string]bool{}
	for _, ch := range s.cfg.Channels {
		mine[ch] = true
	}
	var audios []Audio
	for _, r := range sw.recs {
		if mine[r.ChannelID] && r.Status == "available" && sw.saved[r.CallID] && !r.CreatedAt.Before(s.cfg.AudiosFrom) {
			audios = append(audios, Audio{ID: r.ID, CallID: r.CallID, RecordedAt: r.CreatedAt, DurationSec: r.Duration})
		}
	}
	rowCtx, cancel := utils.RowContext(ctx)
	defer cancel()
	return s.store.SaveAudios(rowCtx, audios)
}

// downloadAudios baja los pendientes, los más viejos primero: son los que Bird borra antes. Cada uno pide la grabación
// a Bird con la clave de la atención en vivo: van espaciados (downloadWait). Los plazos suman: uno empieza solo
// dentro de downloadsBudget y si cabe entero antes del fin de la pasada, con lo que guarda para anotarlo y limpiar.
func (s *Service) downloadAudios(passCtx context.Context) {
	if s.cfg.AudiosFrom.IsZero() {
		return
	}
	ctx, cancel := context.WithTimeout(passCtx, s.downloadsBudget)
	defer cancel()
	deadline, bounded := passCtx.Deadline()
	fits := func() bool {
		return ctx.Err() == nil && (!bounded || time.Until(deadline) >= s.audioTimeout+s.cleanReserve)
	}
	started := false
	for fits() {
		list, err := s.store.PendingAudios(ctx, s.cfg.AudiosFrom, maxAttempts, downloadsBatch)
		if err != nil {
			slog.Warn("métricas de voz: audios pendientes", "error", err)
			return
		}
		failed := false
		for _, a := range list {
			if started && s.downloadWait > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(s.downloadWait):
				}
			}
			if !fits() {
				return
			}
			if g, ok := s.src.(interface{ RateLow() bool }); ok && g.RateLow() {
				slog.Info("métricas de voz: poco cupo en Bird; los audios siguen en el próximo repaso")
				return
			}
			started = true
			ok, stop := s.download(ctx, a)
			if stop {
				return
			}
			failed = !ok || failed
		}
		if failed || len(list) < downloadsBatch { // un fallo se reintenta en un repaso siguiente, no enseguida
			return
		}
	}
}

// download baja un audio con su propio plazo (audioTimeout, derivado de la app: no lo corta la pasada). stop: Bird
// pide bajar el ritmo (429) o la app se apaga; ninguno cuenta como intento. Pasar del plazo sí cuenta: un audio que
// nunca cabe se reintentaría para siempre.
func (s *Service) download(ctx context.Context, a Audio) (ok, stop bool) {
	appCtx, cancelApp := utils.RowContext(ctx)
	defer cancelApp()
	rowCtx, cancel := context.WithTimeout(appCtx, s.audioTimeout)
	defer cancel()
	path, n, err := recfile.Save(s.cfg.Dir, a.RecordedAt, a.ID, func(w io.Writer) (int64, error) {
		return s.src.DownloadRecording(rowCtx, a.ID, maxAudioBytes, w)
	})
	if err == nil {
		markCtx, markCancel := utils.MarkContext(rowCtx) // el archivo ya está en disco: que conste
		err = s.store.AudioSaved(markCtx, a.ID, path, n)
		markCancel()
	}
	switch {
	case err == nil:
		return true, false
	case birdvoice.IsRateLimited(err):
		slog.Info("métricas de voz: Bird pide bajar el ritmo; los audios siguen en el próximo repaso", "recording_id", a.ID)
		return false, true
	case errors.Is(rowCtx.Err(), context.Canceled): // la app se apaga
		return false, true
	}
	text := recfile.ErrText(err)
	if rowCtx.Err() != nil {
		text = "descarga de más de " + s.audioTimeout.String()
	}
	markCtx, markCancel := utils.MarkContext(rowCtx)
	defer markCancel()
	if mErr := s.store.AudioFailed(markCtx, a.ID, text); mErr != nil {
		slog.Warn("métricas de voz: anotar intento de audio", "recording_id", a.ID, "error", mErr)
	}
	if a.Attempts+1 >= maxAttempts {
		slog.Error("métricas de voz: audio sin copia tras los intentos; sigue en Bird", "recording_id", a.ID, "error", text)
	} else {
		slog.Warn("métricas de voz: audio no bajado", "recording_id", a.ID, "error", text)
	}
	return false, false
}

// clean enmascara teléfonos a los 30 días y borra del disco los audios vencidos.
func (s *Service) clean(passCtx context.Context, now time.Time) {
	rowCtx, cancel := utils.RowContext(passCtx)
	err := s.store.MaskPhones(rowCtx, now.Add(-history))
	cancel()
	if err != nil {
		slog.Error("métricas de voz: enmascarar teléfonos", "error", err)
	}
	due, err := s.store.DueAudios(passCtx, now.AddDate(0, 0, -s.cfg.AudioDays))
	if err != nil {
		slog.Error("métricas de voz: audios vencidos", "error", err)
		return
	}
	for _, a := range due {
		if passCtx.Err() != nil {
			return
		}
		if err := os.Remove(a.LocalPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("métricas de voz: borrar audio", "recording_id", a.ID, "error", err)
			continue
		}
		markCtx, markCancel := utils.MarkContext(passCtx) // el archivo ya no está: que conste
		if err := s.store.AudioDeleted(markCtx, a.ID); err != nil {
			slog.Warn("métricas de voz: anotar audio borrado", "recording_id", a.ID, "error", err)
		}
		markCancel()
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
