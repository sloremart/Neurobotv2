package presence

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/birdvoice"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
)

// ─── dobles ───────────────────────────────────────────────────────────────────

type savedRow struct {
	platform Platform
	at       time.Time
	r        Reading
}

type savedGap struct {
	platform Platform
	from, to time.Time
}

type memStore struct {
	rows        []savedRow
	gaps        []savedGap
	heartbeats  map[Platform]time.Time
	birdSaves   [][]Reading
	purges      []time.Time
	failChanges int
	shiftSaves  []shiftSave
	failShift   int
}

type shiftSave struct {
	day     time.Time
	channel string
	windows [][2]string
	at      time.Time
	changed bool
}

func newMemStore() *memStore { return &memStore{heartbeats: map[Platform]time.Time{}} }

func (m *memStore) LastStatuses(_ context.Context, p Platform) (map[string]Status, error) {
	out := map[string]Status{}
	for _, row := range m.rows {
		if row.platform == p {
			out[row.r.AgentID] = row.r.Status
		}
	}
	return out, nil
}

func (m *memStore) SaveChanges(_ context.Context, p Platform, at time.Time, rs []Reading) error {
	if m.failChanges > 0 {
		m.failChanges--
		return errors.New("escritura fallida")
	}
	for _, r := range rs {
		m.rows = append(m.rows, savedRow{p, at, r})
	}
	return nil
}

func (m *memStore) Heartbeat(_ context.Context, p Platform) (*time.Time, error) {
	t, ok := m.heartbeats[p]
	if !ok {
		return nil, nil
	}
	return &t, nil
}

func (m *memStore) SetHeartbeat(_ context.Context, p Platform, at time.Time) error {
	m.heartbeats[p] = at
	return nil
}

func (m *memStore) SaveGap(_ context.Context, p Platform, from, to time.Time) error {
	// Simula el upsert por (plataforma, desde) con el hasta mayor.
	for i, g := range m.gaps {
		if g.platform == p && g.from.Equal(from) {
			if to.After(g.to) {
				m.gaps[i].to = to
			}
			return nil
		}
	}
	m.gaps = append(m.gaps, savedGap{p, from, to})
	return nil
}

func (m *memStore) SaveBirdAgents(_ context.Context, _ time.Time, rs []Reading) error {
	m.birdSaves = append(m.birdSaves, rs)
	return nil
}

func (m *memStore) SaveShiftWindows(_ context.Context, day time.Time, channel string, w [][2]string, at time.Time) (bool, error) {
	if m.failShift > 0 {
		m.failShift--
		return false, errors.New("escritura fallida")
	}
	// Simula el almacén real: solo escribe si lo último guardado del día y canal es distinto.
	changed := true
	for i := len(m.shiftSaves) - 1; i >= 0; i-- {
		last := m.shiftSaves[i]
		if last.channel == channel && last.day.Format("2006-01-02") == day.Format("2006-01-02") && last.changed {
			changed = !reflect.DeepEqual(last.windows, w)
			break
		}
	}
	m.shiftSaves = append(m.shiftSaves, shiftSave{day, channel, w, at, changed})
	return changed, nil
}

// lastWindows devuelve las últimas ventanas que cambiaron para el canal.
func (m *memStore) lastWindows(channel string) [][2]string {
	var out [][2]string
	for _, s := range m.shiftSaves {
		if s.channel == channel && s.changed {
			out = s.windows
		}
	}
	return out
}

func (m *memStore) Purge(_ context.Context, before time.Time) error {
	m.purges = append(m.purges, before)
	return nil
}

func (m *memStore) rowsOf(p Platform, agent string) []savedRow {
	var out []savedRow
	for _, r := range m.rows {
		if r.platform == p && r.r.AgentID == agent {
			out = append(out, r)
		}
	}
	return out
}

type fakeNectar struct {
	agents  []nectar.ReportAgent
	err     error
	calls   int
	counted []bool
}

func (f *fakeNectar) GetAgents(ctx context.Context) ([]nectar.ReportAgent, error) {
	f.calls++
	f.counted = append(f.counted, nectar.CountsTowardDown(ctx))
	return f.agents, f.err
}

type fakeBird struct {
	agents []birdvoice.Agent
	err    error
	calls  int
}

func (f *fakeBird) ListAgents(context.Context) ([]birdvoice.Agent, error) {
	f.calls++
	return f.agents, f.err
}

func nectarAgent(id int64, presence string) nectar.ReportAgent {
	return nectar.ReportAgent{ID: id, Name: "Ana", Active: true, Presence: presence, Email: " Ana@X.com "}
}

func birdAgent(id, activity string) birdvoice.Agent {
	return birdvoice.Agent{
		ID: id, Name: "Ana", Emails: []string{" Ana@X.com "},
		Availability: birdvoice.Availability{Status: "active", Activity: activity},
	}
}

var t0 = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

func testConfig() Config {
	return Config{Every: time.Minute, GapAfter: 150 * time.Second, Retention: 90 * 24 * time.Hour}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func captureLogs(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

// ─── pruebas ──────────────────────────────────────────────────────────────────

func TestCapture_WritesOnlyChanges(t *testing.T) {
	st := newMemStore()
	n := &fakeNectar{agents: []nectar.ReportAgent{nectarAgent(1, "available")}}
	b := &fakeBird{agents: []birdvoice.Agent{birdAgent("b1", "available")}}
	c := New(n, b, st, testConfig())
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		c.RunOnce(ctx, t0.Add(time.Duration(i)*time.Minute))
	}
	n.agents[0].Presence = "away"
	b.agents[0].Availability.Activity = "not-available"
	b.agents[0].Availability.Status = "away"
	c.RunOnce(ctx, t0.Add(3*time.Minute))

	if got := len(st.rowsOf(Nectar, "1")); got != 2 {
		t.Fatalf("filas de Néctar = %d, quería 2", got)
	}
	if got := len(st.rowsOf(Bird, "b1")); got != 2 {
		t.Fatalf("filas de Bird = %d, quería 2", got)
	}
	first := st.rowsOf(Nectar, "1")[0].r
	if first.Email != "ana@x.com" || first.Raw != "available" || first.AgentID != "1" {
		t.Fatalf("lectura de Néctar inesperada: %+v", first)
	}
	if bf := st.rowsOf(Bird, "b1")[0].r; bf.Raw != "active/available" || bf.Email != "ana@x.com" {
		t.Fatalf("lectura de Bird inesperada: %+v", bf)
	}
}

func TestCapture_GapWhenPassesStop(t *testing.T) {
	st := newMemStore()
	n := &fakeNectar{agents: []nectar.ReportAgent{nectarAgent(1, "available"), nectarAgent(2, "away")}}
	c := New(n, nil, st, testConfig())
	ctx := context.Background()

	c.RunOnce(ctx, t0)
	n.err = errors.New("boom")
	c.RunOnce(ctx, t0.Add(1*time.Minute))
	c.RunOnce(ctx, t0.Add(2*time.Minute))
	n.err = nil
	c.RunOnce(ctx, t0.Add(5*time.Minute))

	if len(st.gaps) != 1 || !st.gaps[0].from.Equal(t0) || !st.gaps[0].to.Equal(t0.Add(5*time.Minute)) {
		t.Fatalf("huecos = %+v, quería uno (10:00, 10:05)", st.gaps)
	}
	for _, id := range []string{"1", "2"} {
		rows := st.rowsOf(Nectar, id)
		if len(rows) != 2 || !rows[1].at.Equal(t0.Add(5*time.Minute)) {
			t.Fatalf("asesor %s: filas = %+v, quería una tras el hueco", id, rows)
		}
	}
	for _, r := range st.rows {
		if r.at.After(t0) && !r.at.Equal(t0.Add(5*time.Minute)) {
			t.Fatalf("fila escrita durante el fallo: %+v", r)
		}
	}
}

func TestCapture_RestartAfterOutageRecordsGap(t *testing.T) {
	st := newMemStore()
	st.heartbeats[Nectar] = t0.Add(-6 * time.Hour)
	n := &fakeNectar{agents: []nectar.ReportAgent{nectarAgent(1, "available")}}
	c := New(n, nil, st, testConfig())

	c.RunOnce(context.Background(), t0)

	if len(st.gaps) != 1 || !st.gaps[0].from.Equal(t0.Add(-6*time.Hour)) || !st.gaps[0].to.Equal(t0) {
		t.Fatalf("huecos = %+v", st.gaps)
	}
	for _, r := range st.rows {
		if r.at.Before(t0) {
			t.Fatalf("fila con seen_at anterior a now: %+v", r)
		}
	}
	if len(st.rows) != 1 {
		t.Fatalf("filas = %d, quería 1", len(st.rows))
	}
}

func TestCapture_FirstPassHasNoGap(t *testing.T) {
	st := newMemStore()
	c := New(&fakeNectar{agents: []nectar.ReportAgent{nectarAgent(1, "available")}}, nil, st, testConfig())
	c.RunOnce(context.Background(), t0)
	if len(st.gaps) != 0 {
		t.Fatalf("la primera pasada no debe dejar hueco: %+v", st.gaps)
	}
	if got, ok := st.heartbeats[Nectar]; !ok || !got.Equal(t0) {
		t.Fatalf("latido = %v", got)
	}
}

func TestCapture_AgentMissingFromListClosesAsUnknown(t *testing.T) {
	st := newMemStore()
	n := &fakeNectar{agents: []nectar.ReportAgent{nectarAgent(1, "available"), nectarAgent(2, "available")}}
	b := &fakeBird{agents: []birdvoice.Agent{birdAgent("b1", "available"), birdAgent("b2", "available")}}
	c := New(n, b, st, testConfig())
	ctx := context.Background()

	c.RunOnce(ctx, t0)
	n.agents = n.agents[:1]
	b.agents = b.agents[:1]
	c.RunOnce(ctx, t0.Add(time.Minute))
	c.RunOnce(ctx, t0.Add(2*time.Minute))

	for _, tc := range []struct {
		p  Platform
		id string
	}{{Nectar, "2"}, {Bird, "b2"}} {
		rows := st.rowsOf(tc.p, tc.id)
		if len(rows) != 2 {
			t.Fatalf("%s/%s: filas = %d, quería 2", tc.p, tc.id, len(rows))
		}
		if rows[1].r.Status != StatusUnknown || rows[1].r.Raw != "missing" || !rows[1].at.Equal(t0.Add(time.Minute)) {
			t.Fatalf("%s/%s: cierre inesperado: %+v", tc.p, tc.id, rows[1])
		}
	}
	last := st.birdSaves[len(st.birdSaves)-1]
	if len(last) != 1 || last[0].AgentID != "b1" {
		t.Fatalf("SaveBirdAgents debía recibir solo b1: %+v", last)
	}
}

func TestCapture_AccountKeyRequiredStopsOnlyNectar(t *testing.T) {
	logs := captureLogs(t)
	st := newMemStore()
	n := &fakeNectar{err: nectar.ErrAccountKeyRequired}
	b := &fakeBird{agents: []birdvoice.Agent{birdAgent("b1", "available")}}
	c := New(n, b, st, testConfig())
	ctx := context.Background()

	c.RunOnce(ctx, t0)
	c.RunOnce(ctx, t0.Add(time.Minute))

	if n.calls != 1 || b.calls != 2 {
		t.Fatalf("llamadas néctar=%d bird=%d, quería 1 y 2", n.calls, b.calls)
	}
	if got := strings.Count(logs.String(), "level=ERROR"); got != 1 {
		t.Fatalf("logs de error = %d, quería 1:\n%s", got, logs.String())
	}
}

func TestCapture_NectarReadDoesNotCountTowardDown(t *testing.T) {
	n := &fakeNectar{agents: []nectar.ReportAgent{nectarAgent(1, "available")}}
	c := New(n, nil, newMemStore(), testConfig())
	c.RunOnce(context.Background(), t0)
	if len(n.counted) != 1 || n.counted[0] {
		t.Fatalf("CountsTowardDown = %v, quería [false]", n.counted)
	}
}

func TestCapture_OneSourceFailingDoesNotStopTheOther(t *testing.T) {
	st := newMemStore()
	n := &fakeNectar{agents: []nectar.ReportAgent{nectarAgent(1, "available")}}
	b := &fakeBird{err: errors.New("boom")}
	c := New(n, b, st, testConfig())
	c.RunOnce(context.Background(), t0)
	if len(st.rowsOf(Nectar, "1")) != 1 || len(st.birdSaves) != 0 {
		t.Fatalf("Néctar debía escribir y Bird no: rows=%d bird=%d", len(st.rowsOf(Nectar, "1")), len(st.birdSaves))
	}

	st2 := newMemStore()
	n2 := &fakeNectar{err: errors.New("boom")}
	b2 := &fakeBird{agents: []birdvoice.Agent{birdAgent("b1", "available")}}
	New(n2, b2, st2, testConfig()).RunOnce(context.Background(), t0)
	if len(st2.rowsOf(Bird, "b1")) != 1 || len(st2.rows) != 1 {
		t.Fatalf("Bird debía escribir y Néctar no: %+v", st2.rows)
	}
}

func TestCapture_EmptyListCountsAsFailedRead(t *testing.T) {
	logs := captureLogs(t)
	st := newMemStore()
	n := &fakeNectar{agents: []nectar.ReportAgent{}}
	b := &fakeBird{agents: []birdvoice.Agent{}}
	c := New(n, b, st, testConfig())
	ctx := context.Background()

	c.RunOnce(ctx, t0)
	c.RunOnce(ctx, t0.Add(time.Minute))

	if len(st.birdSaves) != 0 || len(st.rows) != 0 || len(st.heartbeats) != 0 {
		t.Fatalf("una lista vacía no debe escribir nada: %+v", st)
	}
	if got := strings.Count(logs.String(), "level=WARN"); got != 2 {
		t.Fatalf("avisos = %d, quería uno por plataforma:\n%s", got, logs.String())
	}
}

func TestCapture_MapsBirdFallbackAndPlatformChangedAt(t *testing.T) {
	st := newMemStore()
	upd := t0.Add(-time.Hour)
	a := birdvoice.Agent{ID: "b1", Name: "Ana", Availability: birdvoice.Availability{
		Activity: "not-available", LastStatusSet: "away", UpdatedAt: upd,
	}}
	New(nil, &fakeBird{agents: []birdvoice.Agent{a}}, st, testConfig()).RunOnce(context.Background(), t0)
	r := st.rowsOf(Bird, "b1")[0].r
	if r.Status != StatusAway || r.Raw != "away/not-available" {
		t.Fatalf("lectura: %+v", r)
	}
	if r.PlatformChangedAt == nil || !r.PlatformChangedAt.Equal(upd) {
		t.Fatalf("PlatformChangedAt = %v", r.PlatformChangedAt)
	}
}

func TestCapture_PurgesOncePerDay(t *testing.T) {
	st := newMemStore()
	c := New(&fakeNectar{agents: []nectar.ReportAgent{nectarAgent(1, "available")}}, nil, st, testConfig())
	ctx := context.Background()
	day := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)

	c.RunOnce(ctx, day.Add(2*time.Hour))              // antes de las 03:00
	c.RunOnce(ctx, day.Add(3*time.Hour))              // primer tic: purga
	c.RunOnce(ctx, day.Add(3*time.Hour+time.Minute))  // mismo día: no
	c.RunOnce(ctx, day.Add(24*time.Hour+3*time.Hour)) // día siguiente: purga

	if len(st.purges) != 2 {
		t.Fatalf("purgas = %d, quería 2", len(st.purges))
	}
	if want := day.Add(3 * time.Hour).Add(-testConfig().Retention); !st.purges[0].Equal(want) {
		t.Fatalf("corte = %v, quería %v", st.purges[0], want)
	}
}

func TestCapture_FailedWriteAfterOutageLeavesOneGapAndNoHeartbeat(t *testing.T) {
	st := newMemStore()
	n := &fakeNectar{agents: []nectar.ReportAgent{nectarAgent(1, "available")}}
	c := New(n, nil, st, testConfig())
	ctx := context.Background()
	c.RunOnce(ctx, t0)

	st.failChanges = 2
	c.RunOnce(ctx, t0.Add(10*time.Minute))
	c.RunOnce(ctx, t0.Add(11*time.Minute))
	if !st.heartbeats[Nectar].Equal(t0) {
		t.Fatalf("el latido no debía avanzar: %v", st.heartbeats[Nectar])
	}
	if len(st.gaps) != 0 {
		t.Fatalf("el hueco no debe escribirse si fallaron los cambios: %+v", st.gaps)
	}

	c.RunOnce(ctx, t0.Add(12*time.Minute))
	if len(st.gaps) != 1 || !st.gaps[0].from.Equal(t0) || !st.gaps[0].to.Equal(t0.Add(12*time.Minute)) {
		t.Fatalf("huecos = %+v, quería uno (10:00, 10:12)", st.gaps)
	}
	if !st.heartbeats[Nectar].Equal(t0.Add(12 * time.Minute)) {
		t.Fatalf("latido = %v", st.heartbeats[Nectar])
	}
}

func TestCapture_LongRawIsTruncatedAndBadIDsSkipped(t *testing.T) {
	logs := captureLogs(t)
	st := newMemStore()
	long := nectarAgent(1, strings.Repeat("ñ", 100))
	b := &fakeBird{agents: []birdvoice.Agent{
		birdAgent("b1", "available"), birdAgent("", "available"), birdAgent(strings.Repeat("x", 65), "available"),
	}}
	c := New(&fakeNectar{agents: []nectar.ReportAgent{long}}, b, st, testConfig())
	c.RunOnce(context.Background(), t0)
	c.RunOnce(context.Background(), t0.Add(time.Minute))

	if raw := st.rowsOf(Nectar, "1")[0].r.Raw; len([]rune(raw)) != 80 {
		t.Fatalf("crudo = %d runas, quería 80", len([]rune(raw)))
	}
	if len(st.rows) != 2 || len(st.birdSaves[0]) != 1 || st.birdSaves[0][0].AgentID != "b1" {
		t.Fatalf("debían omitirse los identificadores malos: rows=%d bird=%+v", len(st.rows), st.birdSaves[0])
	}
	if got := strings.Count(logs.String(), "level=WARN"); got != 1 {
		t.Fatalf("avisos = %d, quería 1:\n%s", got, logs.String())
	}
}

func TestCapture_InactiveNectarAgentIsOffline(t *testing.T) {
	st := newMemStore()
	a := nectarAgent(1, "available")
	a.Active = false
	New(&fakeNectar{agents: []nectar.ReportAgent{a}}, nil, st, testConfig()).RunOnce(context.Background(), t0)
	if r := st.rowsOf(Nectar, "1")[0].r; r.Status != StatusOffline || r.Active {
		t.Fatalf("lectura: %+v", r)
	}
}

func TestCapture_ReadErrorLoggedOncePerStreak(t *testing.T) {
	logs := captureLogs(t)
	n := &fakeNectar{err: errors.New("boom")}
	c := New(n, nil, newMemStore(), testConfig())
	ctx := context.Background()
	c.RunOnce(ctx, t0)
	c.RunOnce(ctx, t0.Add(time.Minute))
	n.err = nil
	n.agents = []nectar.ReportAgent{nectarAgent(1, "available")}
	c.RunOnce(ctx, t0.Add(2*time.Minute))
	n.err = errors.New("boom")
	c.RunOnce(ctx, t0.Add(3*time.Minute))
	if got := strings.Count(logs.String(), "lectura fallida"); got != 2 {
		t.Fatalf("avisos = %d, quería 2 (uno por racha):\n%s", got, logs.String())
	}
}
