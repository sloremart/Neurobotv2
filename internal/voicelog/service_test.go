package voicelog

import (
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/birdvoice"
)

type fakeSource struct {
	legs        []birdvoice.Call
	confs       []birdvoice.Conference
	recs        []birdvoice.Recording
	since       time.Time
	fail        string
	audio       string
	downld      int
	waits       []time.Duration // Sweep.Wait de cada lectura de llamadas
	limitCalls  bool            // la primera lectura de llamadas da la primera pata y luego 429
	block       bool            // las llamadas no responden hasta que venza ctx
	confReads   int
	audioDelay  time.Duration
	audioLimits int // descargas que responden 429
	downloadAt  []time.Time
	afterWrite  func()
	expiring    bool // la página siguiente vence entre pasadas: 429 y luego 400
	lowAfter    int  // >0: el cupo de Bird queda bajo tras esa cantidad de descargas
}

func (f *fakeSource) RateLow() bool { return f.lowAfter > 0 && f.downld >= f.lowAfter }

func (f *fakeSource) err(op string) error {
	if f.fail == op {
		return errors.New("falla " + op)
	}
	return nil
}

var errLimited = &birdvoice.StatusError{Op: "fake", Code: 429}

func (f *fakeSource) CallsSince(ctx context.Context, _ string, since time.Time, sw *birdvoice.Sweep) ([]birdvoice.Call, error) {
	f.since, f.waits = since, append(f.waits, sw.Wait)
	if f.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err := f.err("calls"); err != nil {
		return nil, err
	}
	if f.expiring {
		if sw.Token == "" {
			sw.Token = "p2"
			return f.legs[:1], errLimited
		}
		return nil, &birdvoice.StatusError{Op: "fake", Code: 400}
	}
	if f.limitCalls && sw.Token == "" {
		f.limitCalls, sw.Token = false, "p2"
		return f.legs[:1], errLimited
	}
	legs := f.legs
	if sw.Token == "p2" {
		legs = f.legs[1:]
	}
	sw.Done = true
	return legs, nil
}

func (f *fakeSource) ConferencesSince(_ context.Context, _ time.Time, sw *birdvoice.Sweep) ([]birdvoice.Conference, error) {
	f.confReads++
	if err := f.err("confs"); err != nil {
		return nil, err
	}
	sw.Done = true
	return f.confs, nil
}

func (f *fakeSource) RecordingsSince(_ context.Context, _ time.Time, sw *birdvoice.Sweep) ([]birdvoice.Recording, error) {
	if err := f.err("recs"); err != nil {
		return nil, err
	}
	sw.Done = true
	return f.recs, nil
}

func (f *fakeSource) ListAgents(context.Context) ([]birdvoice.Agent, error) {
	return []birdvoice.Agent{{ID: "a1", Name: "Ana"}}, f.err("agents")
}

func (f *fakeSource) DownloadRecording(ctx context.Context, _ string, _ int64, w io.Writer) (int64, error) {
	f.downld++
	f.downloadAt = append(f.downloadAt, time.Now())
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-time.After(f.audioDelay):
	}
	if f.afterWrite != nil {
		defer f.afterWrite()
	}
	if f.audioLimits > 0 {
		f.audioLimits--
		return 0, errLimited
	}
	if err := f.err("audio"); err != nil {
		return 0, err
	}
	n, err := io.WriteString(w, f.audio)
	return int64(n), err
}

// fakeStore solo guarda lo que las pruebas miran; lo demás lo cubre la prueba con MySQL.
type fakeStore struct {
	Store
	newest, open *time.Time
	notes        map[string]Note
	saved        map[string]birdvoice.Note
	rows         []*Row
	audios       map[string]*Audio
	failed       []string
	deleted      []string
	saves        int
	before       time.Time
}

func (f *fakeStore) Progress(context.Context, time.Time) (newest, open *time.Time, err error) {
	return f.newest, f.open, nil
}
func (f *fakeStore) Notes(context.Context, time.Time) (map[string]Note, error) { return f.notes, nil }
func (f *fakeStore) SaveNote(_ context.Context, id string, n birdvoice.Note) error {
	f.saved[id] = n
	return nil
}

func (f *fakeStore) SaveCalls(_ context.Context, rows []*Row, _ []Ring) error {
	f.rows, f.saves = rows, f.saves+1
	return nil
}

func (f *fakeStore) SaveAudios(_ context.Context, list []Audio) error {
	for _, a := range list {
		f.audios[a.ID] = &a
	}
	return nil
}

func (f *fakeStore) PendingAudios(_ context.Context, from time.Time, _, _ int) ([]Audio, error) {
	var out []Audio
	for _, a := range f.audios {
		if a.LocalPath == "" && !a.RecordedAt.Before(from) {
			out = append(out, *a)
		}
	}
	return out, nil
}

func (f *fakeStore) AudioSaved(ctx context.Context, id, path string, _ int64) error {
	if err := ctx.Err(); err != nil {
		return err // como MySQL con el plazo vencido
	}
	f.audios[id].LocalPath = path
	return nil
}

func (f *fakeStore) AudioFailed(_ context.Context, id, text string) error {
	f.failed = append(f.failed, id+" "+text)
	return nil
}

func (f *fakeStore) Audio(_ context.Context, id string) (*Audio, error) { return f.audios[id], nil }
func (f *fakeStore) MaskPhones(_ context.Context, before time.Time) error {
	f.before = before
	return nil
}

func (f *fakeStore) DueAudios(context.Context, time.Time) ([]Audio, error) {
	var out []Audio
	for _, a := range f.audios {
		out = append(out, *a)
	}
	return out, nil
}

func (f *fakeStore) AudioDeleted(_ context.Context, id string) error {
	f.deleted = append(f.deleted, id)
	return nil
}

var testNow = time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

func newService(t *testing.T, src *fakeSource) (*Service, *fakeStore) {
	st := &fakeStore{saved: map[string]birdvoice.Note{}, audios: map[string]*Audio{}}
	s := New(src, st, Config{
		Channels: []string{"ch"}, Dir: t.TempDir(), AudioDays: 365, HashSecret: "clave",
		AudiosFrom: testNow.AddDate(0, 0, -30),
	})
	s.now = func() time.Time { return testNow }
	// Las pruebas que miran el ritmo o los plazos de las descargas los fijan.
	s.downloadWait, s.audioTimeout, s.cleanReserve = 0, 200*time.Millisecond, 0
	return s, st
}

func ago(d time.Duration) *time.Time { v := testNow.Add(-d); return &v }

func TestSync_HowFarBackItReads(t *testing.T) {
	for name, c := range map[string]struct {
		newest, open *time.Time
		want         time.Duration
	}{
		"primera vez: 30 días":             {nil, nil, history},
		"al día: con margen":               {ago(time.Minute), nil, time.Minute + overlap},
		"una abierta más vieja":            {ago(time.Minute), ago(5 * time.Hour), 5*time.Hour + time.Minute},
		"tras un apagón largo: 30 días":    {ago(60 * 24 * time.Hour), nil, history},
		"reloj del servidor atrás de Bird": {ago(-time.Minute), nil, overlap},
	} {
		t.Run(name, func(t *testing.T) {
			src := &fakeSource{}
			s, st := newService(t, src)
			st.newest, st.open = c.newest, c.open
			if err := s.Sync(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := testNow.Sub(src.since); got != c.want {
				t.Errorf("leyó %v atrás, quería %v", got, c.want)
			}
		})
	}
}

// Con una lectura a medias no se guarda nada: una llamada sin su conferencia quedaría cerrada con otro resultado.
func TestSync_PartialReadSavesNothing(t *testing.T) {
	for _, op := range []string{"calls", "confs"} {
		s, st := newService(t, &fakeSource{fail: op})
		if err := s.Sync(context.Background()); err == nil || st.saves != 0 {
			t.Errorf("%s: err=%v, guardados=%d", op, err, st.saves)
		}
	}
}

func TestSync_JoinsTheNoteAndHashesThePhone(t *testing.T) {
	src := &fakeSource{legs: []birdvoice.Call{
		{ID: "c1", Type: "pstn", Direction: Incoming, From: "+573000000000", CreatedAt: *ago(time.Hour), AnsweredAt: ago(time.Hour), EndedAt: ago(50 * time.Minute), HangupSource: "api"},
		{ID: "c2", Type: "pstn", Direction: Incoming, From: "anonymous", CreatedAt: *ago(time.Hour)},
		{ID: "c3", Type: "pstn", Direction: Outgoing, To: "3000000000", ParentID: "p3", CreatedAt: *ago(time.Hour)},
		{ID: "p3", Type: "webrtc", Direction: Incoming, From: "client:a1", CreatedAt: *ago(time.Hour)},
	}}
	s, st := newService(t, src)
	st.notes = map[string]Note{"c1": {Reason: MaxWait}}
	if err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st.rows[0].Outcome != MaxWait || len(st.rows[0].PhoneHash) != 64 || strings.Contains(st.rows[0].PhoneHash, "3000000000") {
		t.Errorf("%+v", st.rows[0])
	}
	if st.rows[1].PhoneHash != "" {
		t.Error("dos anónimos contarían como la misma persona")
	}
	if st.rows[2].PhoneHash != st.rows[0].PhoneHash {
		t.Error("el mismo número con y sin +57 debe ser la misma persona")
	}
}

func TestAudios_OnlyOursAreSavedAndServed(t *testing.T) {
	src := &fakeSource{audio: "mp3", legs: []birdvoice.Call{
		{ID: "c1", Type: "pstn", Direction: Incoming, CreatedAt: *ago(time.Hour)},
		{ID: "c2", Type: "pstn", Direction: Incoming, CreatedAt: *ago(time.Hour)},
		{ID: "c3", Type: "pstn", Direction: Incoming, CreatedAt: *ago(time.Hour)},
	}, recs: []birdvoice.Recording{
		{ID: "r1", CallID: "c1", ChannelID: "ch", Status: "available", CreatedAt: *ago(time.Hour)},
		{ID: "r2", CallID: "c2", ChannelID: "otro", Status: "available"},
		{ID: "r3", CallID: "c3", ChannelID: "ch", Status: "failed"},
	}}
	s, st := newService(t, src)
	ctx := context.Background()
	if err := s.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	s.downloadAudios(ctx)
	if len(st.audios) != 1 || src.downld != 1 {
		t.Fatalf("audios %d, descargas %d", len(st.audios), src.downld)
	}
	path, err := s.AudioFile(ctx, "r1")
	if b, rErr := os.ReadFile(path); err != nil || rErr != nil || string(b) != "mp3" {
		t.Errorf("%q %v %v", b, err, rErr)
	}
	s.clean(ctx, testNow)
	if path, _ := s.AudioFile(ctx, "r1"); path != "" || len(st.deleted) != 1 || !st.before.Equal(testNow.Add(-history)) {
		t.Errorf("vencido: ruta %q, borrados %v, enmascara antes de %v", path, st.deleted, st.before)
	}
}

// Un audio que falla cuenta un intento y espera al próximo repaso: no se reintenta en bucle.
func TestAudios_FailureWaitsForTheNextRound(t *testing.T) {
	src := &fakeSource{fail: "audio"}
	s, st := newService(t, src)
	for i := range downloadsBatch { // una tanda llena pediría otra
		id := strconv.Itoa(i)
		st.audios[id] = &Audio{ID: id, RecordedAt: testNow}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	s.downloadAudios(ctx)
	if src.downld != downloadsBatch || len(st.failed) != downloadsBatch {
		t.Errorf("descargas %d, intentos %d", src.downld, len(st.failed))
	}
}

func TestNote_NeverBlocksAndFlushes(t *testing.T) {
	s, st := newService(t, &fakeSource{})
	done := make(chan struct{})
	go func() {
		s.Note("c0", birdvoice.Note{Taken: true}) // eso lo cuenta Bird: no ocupa la cola
		s.Note("c1", birdvoice.Note{Reason: Closed})
		for range notesQueue * 2 {
			s.Note("c2", birdvoice.Note{KeyOne: true, WhatsApp: "sent"})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("una base lenta frenaría la llamada")
	}
	s.Flush(time.Second)
	if _, ok := st.saved["c0"]; ok || st.saved["c1"].Reason != Closed || !st.saved["c2"].KeyOne {
		t.Errorf("%+v", st.saved)
	}
}

// El audio de una llamada que no se guarda (el IVR de recordatorios comparte el canal) no se baja.
func TestAudios_OnlyOfStoredCalls(t *testing.T) {
	src := &fakeSource{legs: []birdvoice.Call{
		{ID: "p1", Type: "webrtc", Direction: Incoming, From: "client:a1", CreatedAt: *ago(time.Hour)},
		{ID: "agent-out", Type: "pstn", Direction: Outgoing, ParentID: "p1", CreatedAt: *ago(time.Hour)},
		{ID: "ivr-out", Type: "pstn", Direction: Outgoing, CreatedAt: *ago(time.Hour)},
	}, recs: []birdvoice.Recording{
		{ID: "r-agent", CallID: "agent-out", ChannelID: "ch", Status: "available", CreatedAt: *ago(time.Hour)},
		{ID: "r-ivr", CallID: "ivr-out", ChannelID: "ch", Status: "available", CreatedAt: *ago(time.Hour)},
	}}
	s, st := newService(t, src)
	if err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(st.audios) != 1 || st.audios["r-agent"] == nil {
		t.Errorf("audios guardados: %v", st.audios)
	}
}

// «Contestó un asesor» se guarda: sin él una llamada cuyo timbre no se une quedaría como perdida.
func TestNote_AnsweredIsSaved(t *testing.T) {
	s, st := newService(t, &fakeSource{})
	s.Note("c1", birdvoice.Note{Answered: true})
	s.Flush(time.Second)
	if n, ok := st.saved["c1"]; !ok || !n.Answered {
		t.Errorf("%+v", st.saved)
	}
}

// Sin la lista de asesores el repaso sigue: se guardan las llamadas sin nombre (el guardado conserva el conocido).
func TestSync_AgentsDownStillSaves(t *testing.T) {
	src := &fakeSource{fail: "agents", legs: []birdvoice.Call{
		{ID: "p1", Type: "webrtc", Direction: Incoming, From: "client:a1", CreatedAt: *ago(time.Hour)},
		{ID: "c1", Type: "pstn", Direction: Outgoing, ParentID: "p1", CreatedAt: *ago(time.Hour)},
	}}
	s, st := newService(t, src)
	if err := s.Sync(context.Background()); err != nil || st.saves != 1 || len(st.rows) != 1 || st.rows[0].AgentID != "a1" || st.rows[0].AgentName != "" {
		t.Errorf("err=%v guardados=%d filas=%+v", err, st.saves, st.rows)
	}
}

// Los reintentos de un audio se espacian: 20 intentos cubren más de un día, no 100 minutos.
func TestRetryDelay(t *testing.T) {
	for attempts, want := range map[int]time.Duration{0: 0, 1: 10 * time.Minute, 3: 30 * time.Minute, 36: 6 * time.Hour, 50: 6 * time.Hour} {
		if got := RetryDelay(attempts); got != want {
			t.Errorf("%d intentos: %v, quería %v", attempts, got, want)
		}
	}
	var total time.Duration
	for a := 1; a < maxAttempts; a++ {
		total += RetryDelay(a)
	}
	if total < 24*time.Hour {
		t.Errorf("los %d intentos se gastan en %v: una caída de Bird de un día perdería audios", maxAttempts, total)
	}
}

// Un 429 de Bird para el repaso sin guardar nada ni seguir leyendo; el siguiente lo retoma donde quedó (no relee lo
// ya leído) con el mismo since, y guarda todo.
func TestSync_RateLimitPausesAndResumes(t *testing.T) {
	src := &fakeSource{limitCalls: true, legs: []birdvoice.Call{
		{ID: "c2", Type: "pstn", Direction: Incoming, CreatedAt: *ago(time.Hour)},
		{ID: "c1", Type: "pstn", Direction: Incoming, CreatedAt: *ago(2 * time.Hour)},
	}}
	s, st := newService(t, src)
	ctx := context.Background()
	if err := s.Sync(ctx); !birdvoice.IsRateLimited(err) || st.saves != 0 || src.confReads != 0 {
		t.Fatalf("err=%v guardados=%d conferencias=%d", err, st.saves, src.confReads)
	}
	first := src.since
	s.now = func() time.Time { return testNow.Add(every) }
	if err := s.Sync(ctx); err != nil || st.saves != 1 || len(st.rows) != 2 || !src.since.Equal(first) {
		t.Fatalf("retomado: err=%v guardados=%d filas=%d since %v/%v", err, st.saves, len(st.rows), src.since, first)
	}
	st.newest = ago(time.Minute)
	if err := s.Sync(ctx); err != nil || src.since.Equal(first) {
		t.Errorf("terminado, el siguiente repaso empieza otro: %v %v", err, src.since)
	}
}

// Ponerse al día va despacio (≥1 s antes de cada página); al día, al ritmo normal.
func TestSync_BacklogIsPacedSlowly(t *testing.T) {
	src := &fakeSource{}
	s, st := newService(t, src)
	if err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	st.newest = ago(time.Minute)
	if err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(src.waits) != 2 || src.waits[0] < time.Second || src.waits[1] != 0 {
		t.Errorf("esperas %v", src.waits)
	}
}

// Bird colgado no deja el bucle parado: la pasada tiene plazo.
func TestRunPass_HungBirdDoesNotBlock(t *testing.T) {
	s, _ := newService(t, &fakeSource{block: true})
	s.passTimeout, s.syncBudget = 100*time.Millisecond, 50*time.Millisecond
	done := make(chan struct{})
	go func() { s.runPass(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("la pasada no venció")
	}
}

// Un audio ya en disco queda anotado aunque la app se apague justo después (marca con ctx nuevo): si no, el
// archivo quedaría sin constar y se bajaría otra vez.
func TestDownload_MarkSurvivesShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	src := &fakeSource{audio: "mp3", afterWrite: cancel}
	s, st := newService(t, src)
	st.audios["r1"] = &Audio{ID: "r1", RecordedAt: testNow}
	s.runPass(ctx)
	if st.audios["r1"].LocalPath == "" || len(st.failed) != 0 {
		t.Errorf("no consta: %+v %v", st.audios["r1"], st.failed)
	}
}

// Los plazos suman: una descarga solo empieza si cabe entera (con su plazo) antes del fin de la pasada, así la
// pasada no vence a mitad ni deja de limpiar.
func TestRunPass_BudgetsAddUp(t *testing.T) {
	src := &fakeSource{audio: "mp3", audioDelay: 300 * time.Millisecond}
	s, st := newService(t, src)
	for _, id := range []string{"r1", "r2", "r3", "r4"} {
		st.audios[id] = &Audio{ID: id, RecordedAt: testNow}
	}
	s.passTimeout, s.audioTimeout, s.cleanReserve, s.downloadsBudget = 800*time.Millisecond, 400*time.Millisecond, 0, 10*time.Second
	if expired := s.runPass(context.Background()); expired || src.downld != 2 {
		t.Errorf("venció=%v descargas=%d", expired, src.downld)
	}
}

// Un audio que siempre pasa de su plazo gasta un intento: si no, se reintentaría para siempre.
func TestAudios_TimeoutSpendsAnAttempt(t *testing.T) {
	src := &fakeSource{audio: "mp3", audioDelay: time.Second}
	s, st := newService(t, src)
	st.audios["r1"] = &Audio{ID: "r1", RecordedAt: testNow}
	s.audioTimeout = 30 * time.Millisecond
	s.downloadAudios(context.Background())
	if len(st.failed) != 1 {
		t.Errorf("intentos %v", st.failed)
	}
}

// Las descargas van al ritmo del historial: cada una pide la grabación a Bird con la clave de la atención en vivo.
func TestAudios_ArePaced(t *testing.T) {
	src := &fakeSource{audio: "mp3"}
	s, st := newService(t, src)
	for _, id := range []string{"r1", "r2", "r3"} {
		st.audios[id] = &Audio{ID: id, RecordedAt: testNow}
	}
	s.downloadWait = 50 * time.Millisecond
	s.downloadAudios(context.Background())
	if len(src.downloadAt) != 3 {
		t.Fatalf("descargas %d", len(src.downloadAt))
	}
	for i := 1; i < 3; i++ {
		if gap := src.downloadAt[i].Sub(src.downloadAt[i-1]); gap < s.downloadWait {
			t.Errorf("descarga %d a %v de la anterior", i, gap)
		}
	}
}

// Si Bird limitó la lectura (429), la pasada no sigue con las descargas: también usan su clave.
func TestRunPass_RateLimitedSyncSkipsDownloads(t *testing.T) {
	src := &fakeSource{audio: "mp3", limitCalls: true, legs: []birdvoice.Call{
		{ID: "c2", Type: "pstn", Direction: Incoming, CreatedAt: *ago(time.Hour)},
		{ID: "c1", Type: "pstn", Direction: Incoming, CreatedAt: *ago(2 * time.Hour)},
	}}
	s, st := newService(t, src)
	st.audios["r1"] = &Audio{ID: "r1", RecordedAt: testNow}
	s.runPass(context.Background())
	if src.downld != 0 {
		t.Errorf("bajó %d audios tras el 429", src.downld)
	}
}

// Si las páginas de Bird vencen entre pasadas, ponerse al día volvería a empezar para siempre sin guardar nada: tras
// maxResets reinicios se lee solo lo que relee un repaso normal.
func TestSync_ExpiringTokensShrinkTheCatchUp(t *testing.T) {
	src := &fakeSource{expiring: true, legs: []birdvoice.Call{
		{ID: "c2", Type: "pstn", Direction: Incoming, CreatedAt: *ago(time.Hour)},
		{ID: "c1", Type: "pstn", Direction: Incoming, CreatedAt: *ago(2 * time.Hour)},
	}}
	s, _ := newService(t, src)
	ctx := context.Background()
	for range maxResets {
		_ = s.Sync(ctx) // 429 tras la primera página
		_ = s.Sync(ctx) // la página venció: se empieza de nuevo
	}
	_ = s.Sync(ctx)
	if got := testNow.Sub(src.since); got > openFor+overlap {
		t.Errorf("tras %d reinicios sigue leyendo %v atrás", maxResets, got)
	}
}

// Un 429 al bajar audios para las descargas de esta pasada y no gasta un intento.
func TestAudios_RateLimitStopsWithoutSpendingAttempts(t *testing.T) {
	src := &fakeSource{audio: "mp3", audioLimits: 1}
	s, st := newService(t, src)
	st.audios["r1"] = &Audio{ID: "r1", RecordedAt: testNow}
	st.audios["r2"] = &Audio{ID: "r2", RecordedAt: testNow}
	s.downloadAudios(context.Background())
	if src.downld != 1 || len(st.failed) != 0 {
		t.Errorf("descargas %d, intentos %v", src.downld, st.failed)
	}
}

// Los audios se bajan solo con la línea cerrada: de día la clave de Bird es de la atención en vivo.
func TestRunPass_DownloadsOnlyWhenLineIsClosed(t *testing.T) {
	for _, open := range []bool{true, false} {
		src := &fakeSource{audio: "mp3"}
		s, st := newService(t, src)
		s.cfg.LineOpen = func(time.Time) bool { return open }
		st.audios["r1"] = &Audio{ID: "r1", RecordedAt: testNow}
		s.runPass(context.Background())
		if want := map[bool]int{true: 0, false: 1}[open]; src.downld != want {
			t.Errorf("línea abierta=%v: %d descargas, quería %d", open, src.downld, want)
		}
	}
}

// Un horario que nunca cierra no deja los audios sin bajar para siempre: pasado starveAfter se bajan igual.
func TestRunPass_NeverClosedLineDoesNotStarveDownloads(t *testing.T) {
	src := &fakeSource{audio: "mp3"}
	s, st := newService(t, src)
	s.cfg.LineOpen = func(time.Time) bool { return true }
	st.audios["r1"] = &Audio{ID: "r1", RecordedAt: testNow}
	s.runPass(context.Background())
	s.now = func() time.Time { return testNow.Add(starveAfter + time.Minute) }
	s.runPass(context.Background())
	if src.downld != 1 {
		t.Errorf("descargas %d", src.downld)
	}
}

// Con poco cupo en Bird (lo informa el cliente) no se empieza otra descarga.
func TestAudios_StopWhenBirdQuotaIsLow(t *testing.T) {
	src := &fakeSource{audio: "mp3"}
	s, st := newService(t, src)
	st.audios["r1"] = &Audio{ID: "r1", RecordedAt: testNow}
	st.audios["r2"] = &Audio{ID: "r2", RecordedAt: testNow}
	src.lowAfter = 1
	s.downloadAudios(context.Background())
	if src.downld != 1 || len(st.failed) != 0 {
		t.Errorf("descargas %d, intentos %v", src.downld, st.failed)
	}
}

// Solo se respaldan los audios desde VOICE_AUDIOS_FROM (decisión del dueño, 2026-12-18): las grabaciones viejas que ya
// estaban en Bird no se registran ni se bajan, aunque sus filas ya existan de antes.
func TestAudios_OnlyFromTheStartDate(t *testing.T) {
	src := &fakeSource{audio: "mp3", legs: []birdvoice.Call{
		{ID: "c1", Type: "pstn", Direction: Incoming, CreatedAt: *ago(3 * time.Hour)},
		{ID: "c2", Type: "pstn", Direction: Incoming, CreatedAt: *ago(time.Hour)},
	}, recs: []birdvoice.Recording{
		{ID: "r-viejo", CallID: "c1", ChannelID: "ch", Status: "available", CreatedAt: *ago(3 * time.Hour)},
		{ID: "r-nuevo", CallID: "c2", ChannelID: "ch", Status: "available", CreatedAt: *ago(time.Hour)},
	}}
	s, st := newService(t, src)
	s.cfg.AudiosFrom = testNow.Add(-2 * time.Hour)
	st.audios["fila-vieja"] = &Audio{ID: "fila-vieja", RecordedAt: testNow.Add(-5 * time.Hour)}
	ctx := context.Background()
	if err := s.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.audios["r-viejo"]; ok {
		t.Error("se registró una grabación anterior a la fecha")
	}
	s.downloadAudios(ctx)
	if src.downld != 1 || st.audios["r-nuevo"].LocalPath == "" || st.audios["fila-vieja"].LocalPath != "" {
		t.Errorf("descargas %d: solo debía bajar r-nuevo", src.downld)
	}
}

// Sin VOICE_AUDIOS_FROM no se registra ni se baja ningún audio.
func TestAudios_NoStartDateDownloadsNothing(t *testing.T) {
	src := &fakeSource{audio: "mp3", legs: []birdvoice.Call{
		{ID: "c1", Type: "pstn", Direction: Incoming, CreatedAt: *ago(time.Hour)},
	}, recs: []birdvoice.Recording{
		{ID: "r1", CallID: "c1", ChannelID: "ch", Status: "available", CreatedAt: *ago(time.Hour)},
	}}
	s, st := newService(t, src)
	s.cfg.AudiosFrom = time.Time{}
	st.audios["fila"] = &Audio{ID: "fila", RecordedAt: testNow}
	ctx := context.Background()
	if err := s.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	s.runPass(ctx)
	if _, ok := st.audios["r1"]; ok || src.downld != 0 {
		t.Errorf("sin fecha: registrado=%v, descargas %d", ok, src.downld)
	}
}
