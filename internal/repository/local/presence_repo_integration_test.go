//go:build integration

// El repositorio de presencia (migración 060) contra MySQL real. Correr con: make test-integration
// (requiere LOCAL_TEST_DSN).
package local

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/presence"
)

// presenceClean vacía las tablas de presencia antes y después de la prueba.
func presenceClean(t *testing.T, db *sql.DB) {
	t.Helper()
	wipe := func() {
		for _, tbl := range []string{"agent_presence_changes", "agent_presence_gaps", "agent_presence_heartbeat", "bird_agents", "agent_shift_windows"} {
			_, _ = db.Exec("DELETE FROM " + tbl)
		}
	}
	wipe()
	t.Cleanup(func() { wipe(); _ = db.Close() })
}

func trunc(t time.Time) time.Time { return t.Truncate(time.Second) }

func TestPresenceRepo_ChangesAndLastStatuses(t *testing.T) {
	db := openLocalTestDB(t)
	presenceClean(t, db)
	ctx := context.Background()
	repo := NewPresenceRepo(db)
	day := time.Date(2026, 12, 17, 10, 0, 0, 0, time.Local)

	if err := repo.SaveChanges(ctx, presence.Nectar, day, []presence.Reading{
		{AgentID: "a1", Status: presence.StatusAvailable, Raw: "available"},
		{AgentID: "a2", Status: presence.StatusOffline, Raw: "offline"},
	}); err != nil {
		t.Fatalf("save 1: %v", err)
	}
	pc := day.Add(-time.Hour)
	if err := repo.SaveChanges(ctx, presence.Nectar, day.Add(5*time.Minute), []presence.Reading{
		{AgentID: "a1", Status: presence.StatusAway, Raw: "away", PlatformChangedAt: &pc},
	}); err != nil {
		t.Fatalf("save 2: %v", err)
	}
	// Misma plataforma distinta: no debe mezclarse.
	if err := repo.SaveChanges(ctx, presence.Bird, day, []presence.Reading{{AgentID: "a1", Status: presence.StatusBusy, Raw: "x"}}); err != nil {
		t.Fatalf("save bird: %v", err)
	}
	got, err := repo.LastStatuses(ctx, presence.Nectar)
	if err != nil {
		t.Fatalf("last: %v", err)
	}
	if len(got) != 2 || got["a1"] != presence.StatusAway || got["a2"] != presence.StatusOffline {
		t.Fatalf("last statuses = %v", got)
	}
	var stored sql.NullTime
	if err := db.QueryRow("SELECT platform_changed_at FROM agent_presence_changes WHERE agent_id='a1' AND platform='nectar' AND status='away'").Scan(&stored); err != nil || !stored.Valid || !trunc(stored.Time).Equal(trunc(pc)) {
		t.Fatalf("platform_changed_at = %+v err %v, want %v", stored, err, pc)
	}

	// Empate de seen_at: gana el id mayor.
	if err := repo.SaveChanges(ctx, presence.Nectar, day.Add(5*time.Minute), []presence.Reading{
		{AgentID: "a1", Status: presence.StatusOffline, Raw: "offline"},
	}); err != nil {
		t.Fatalf("save 3: %v", err)
	}
	got, _ = repo.LastStatuses(ctx, presence.Nectar)
	if got["a1"] != presence.StatusOffline {
		t.Fatalf("tie-break by id: %v", got)
	}
}

func TestPresenceRepo_HeartbeatAndGaps(t *testing.T) {
	db := openLocalTestDB(t)
	presenceClean(t, db)
	ctx := context.Background()
	repo := NewPresenceRepo(db)

	hb, err := repo.Heartbeat(ctx, presence.Nectar)
	if err != nil || hb != nil {
		t.Fatalf("initial heartbeat = %v, %v", hb, err)
	}
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.Local)
	t2 := t1.Add(time.Minute)
	if err := repo.SetHeartbeat(ctx, presence.Nectar, t1); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetHeartbeat(ctx, presence.Nectar, t2); err != nil {
		t.Fatal(err)
	}
	hb, err = repo.Heartbeat(ctx, presence.Nectar)
	if err != nil || hb == nil || !trunc(*hb).Equal(trunc(t2)) {
		t.Fatalf("heartbeat = %v, %v want %v", hb, err, t2)
	}
	if other, _ := repo.Heartbeat(ctx, presence.Bird); other != nil {
		t.Fatalf("bird heartbeat should be nil, got %v", other)
	}

	if err := repo.SaveGap(ctx, presence.Bird, t1, t2); err != nil {
		t.Fatal(err)
	}
	var from, to time.Time
	if err := db.QueryRow("SELECT gap_from, gap_to FROM agent_presence_gaps WHERE platform='bird'").Scan(&from, &to); err != nil {
		t.Fatal(err)
	}
	if !trunc(from).Equal(trunc(t1)) || !trunc(to).Equal(trunc(t2)) {
		t.Fatalf("gap = %v..%v", from, to)
	}
}

func TestPresenceRepo_BirdAgentsKeepsMissingAsInactive(t *testing.T) {
	db := openLocalTestDB(t)
	presenceClean(t, db)
	ctx := context.Background()
	repo := NewPresenceRepo(db)
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.Local)
	t2, t3 := t1.Add(time.Hour), t1.Add(2*time.Hour)

	if err := repo.SaveBirdAgents(ctx, t1, []presence.Reading{
		{AgentID: "a1", Name: "Ana", Email: " Ana@X.COM "},
		{AgentID: "a2", Name: "Beto"},
	}); err != nil {
		t.Fatalf("pass 1: %v", err)
	}
	type row struct {
		active bool
		email  sql.NullString
		since  sql.NullTime
	}
	read := func(id string) (r row) {
		t.Helper()
		if err := db.QueryRow("SELECT active, email, inactive_since FROM bird_agents WHERE id = ?", id).Scan(&r.active, &r.email, &r.since); err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		return
	}
	if r := read("a1"); !r.active || r.email.String != "ana@x.com" || r.since.Valid {
		t.Fatalf("a1 pass 1 = %+v", r)
	}
	if r := read("a2"); !r.active || r.email.Valid {
		t.Fatalf("a2 pass 1 = %+v (empty email must be NULL)", r)
	}

	if err := repo.SaveBirdAgents(ctx, t2, []presence.Reading{{AgentID: "a1", Name: "Ana", Email: "ana@x.com"}}); err != nil {
		t.Fatalf("pass 2: %v", err)
	}
	if r := read("a2"); r.active || !r.since.Valid || !trunc(r.since.Time).Equal(trunc(t2)) {
		t.Fatalf("a2 pass 2 = %+v, want inactive since %v", r, t2)
	}
	if err := repo.SaveBirdAgents(ctx, t3, []presence.Reading{{AgentID: "a1", Name: "Ana", Email: "ana@x.com"}}); err != nil {
		t.Fatalf("pass 3: %v", err)
	}
	if r := read("a2"); r.active || !trunc(r.since.Time).Equal(trunc(t2)) {
		t.Fatalf("a2 pass 3 = %+v, want since kept %v", r, t2)
	}

	// Si vuelve, active=1 e inactive_since NULL.
	if err := repo.SaveBirdAgents(ctx, t3, []presence.Reading{{AgentID: "a1", Name: "Ana"}, {AgentID: "a2", Name: "Beto"}}); err != nil {
		t.Fatalf("pass 4: %v", err)
	}
	if r := read("a2"); !r.active || r.since.Valid {
		t.Fatalf("a2 pass 4 = %+v", r)
	}
}

func TestPresenceRepo_ShiftWindowsOnlyWhenChanged(t *testing.T) {
	db := openLocalTestDB(t)
	presenceClean(t, db)
	ctx := context.Background()
	repo := NewPresenceRepo(db)
	day := time.Date(2026, 12, 17, 0, 0, 0, 0, time.Local)
	at := day.Add(8 * time.Hour)

	w := [][2]string{{"07:00", "19:00"}}
	changed, err := repo.SaveShiftWindows(ctx, day, "chats", w, at)
	if err != nil || !changed {
		t.Fatalf("first = %v, %v", changed, err)
	}
	changed, err = repo.SaveShiftWindows(ctx, day, "chats", w, at.Add(time.Hour))
	if err != nil || changed {
		t.Fatalf("same = %v, %v", changed, err)
	}
	changed, err = repo.SaveShiftWindows(ctx, day, "chats", [][2]string{{"07:00", "12:00"}, {"14:00", "19:00"}}, at.Add(2*time.Hour))
	if err != nil || !changed {
		t.Fatalf("other = %v, %v", changed, err)
	}
	// Otro canal es otra fila.
	changed, err = repo.SaveShiftWindows(ctx, day, "calls", w, at)
	if err != nil || !changed {
		t.Fatalf("calls = %v, %v", changed, err)
	}
}

func TestPresenceRepo_Purge(t *testing.T) {
	db := openLocalTestDB(t)
	presenceClean(t, db)
	ctx := context.Background()
	repo := NewPresenceRepo(db)
	old := time.Date(2026, 11, 1, 10, 0, 0, 0, time.Local)
	recent := time.Date(2026, 12, 10, 10, 0, 0, 0, time.Local)
	for _, at := range []time.Time{old, recent} {
		if err := repo.SaveChanges(ctx, presence.Nectar, at, []presence.Reading{{AgentID: "a1", Status: presence.StatusAway, Raw: "away"}}); err != nil {
			t.Fatal(err)
		}
		if err := repo.SaveGap(ctx, presence.Nectar, at, at.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.Purge(ctx, time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local)); err != nil {
		t.Fatal(err)
	}
	var nc, ng int
	_ = db.QueryRow("SELECT COUNT(*) FROM agent_presence_changes").Scan(&nc)
	_ = db.QueryRow("SELECT COUNT(*) FROM agent_presence_gaps").Scan(&ng)
	if nc != 1 || ng != 1 {
		t.Fatalf("after purge changes=%d gaps=%d, want 1/1", nc, ng)
	}
}

func TestPresenceRepo_SaveGapIsUpsertKeepingLargestEnd(t *testing.T) {
	db := openLocalTestDB(t)
	presenceClean(t, db)
	ctx := context.Background()
	repo := NewPresenceRepo(db)
	from := time.Date(2026, 12, 17, 10, 0, 0, 0, time.Local)
	for _, to := range []time.Time{from.Add(5 * time.Minute), from.Add(7 * time.Minute), from.Add(6 * time.Minute)} {
		if err := repo.SaveGap(ctx, presence.Nectar, from, to); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var to time.Time
	if err := db.QueryRow("SELECT COUNT(*), MAX(gap_to) FROM agent_presence_gaps WHERE platform='nectar'").Scan(&n, &to); err != nil {
		t.Fatal(err)
	}
	if n != 1 || !trunc(to).Equal(trunc(from.Add(7*time.Minute))) {
		t.Fatalf("filas = %d, gap_to = %v, quería 1 y %v", n, to, from.Add(7*time.Minute))
	}
}
