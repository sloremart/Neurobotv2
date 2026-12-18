//go:build integration

// Llamadas del canal de voz (migración 059) contra MySQL real. Correr con: make test-integration (LOCAL_TEST_DSN).
package local

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/birdvoice"
	"github.com/neuro-bot/neuro-bot/internal/notifications"
	"github.com/neuro-bot/neuro-bot/internal/voicelog"
)

func cleanVoiceCalls(t *testing.T, db *sql.DB) {
	clean := func() {
		for _, tb := range []string{"voice_calls", "voice_call_notes", "voice_rings", "voice_recordings", "voice_agent_handoffs"} {
			if _, err := db.Exec("DELETE FROM " + tb); err != nil {
				t.Fatal(err)
			}
		}
	}
	clean()
	t.Cleanup(clean)
}

func TestVoiceCallRepo_CallsAreIdempotentAndKeepWhatIsKnown(t *testing.T) {
	db, ctx := openLocalTestDB(t), context.Background()
	cleanVoiceCalls(t, db)
	r := NewVoiceCallRepo(db)
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	if newest, open, err := r.Progress(ctx, at); err != nil || newest != nil || open != nil {
		t.Fatalf("vacía: %v %v %v", newest, open, err)
	}

	row := &voicelog.Row{CallID: "c1", ChannelID: "ch", Direction: "incoming", Phone: "+573000000000", PhoneHash: "h", Status: "ongoing", CreatedAt: at}
	ring := voicelog.Ring{LegID: "l1", AgentID: "a1", Status: "ringing", CreatedAt: at}
	if err := r.SaveCalls(ctx, []*voicelog.Row{row}, []voicelog.Ring{ring}); err != nil {
		t.Fatal(err)
	}
	newest, open, err := r.Progress(ctx, at.Add(-time.Minute))
	if err != nil || newest == nil || open == nil || !newest.Equal(at) || !open.Equal(at) {
		t.Fatalf("una abierta: %v %v %v", newest, open, err)
	}

	end := at.Add(time.Minute)
	done := *row
	done.Status, done.EndedAt, done.AgentID, done.AgentName, done.AgentAnsweredAt = "completed", &end, "a1", "Ana", &end
	done.ByFlow, done.Outcome, done.Price, done.Note = true, "answered", 0.01234, voicelog.Note{GreetingMs: 12000}
	ring.CallID, ring.AgentName, ring.Status = "c1", "Ana", "completed"
	if err := r.SaveCalls(ctx, []*voicelog.Row{&done}, []voicelog.Ring{ring}); err != nil {
		t.Fatal(err)
	}
	if err := r.MaskPhones(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	// El repaso vuelve a traerla completa, y otra vez sin la conferencia.
	row.Status, row.EndedAt = "completed", &end
	for _, again := range []*voicelog.Row{&done, row} {
		if err := r.SaveCalls(ctx, []*voicelog.Row{again}, []voicelog.Ring{{LegID: "l1", AgentID: "a1", Status: "completed", CreatedAt: at}}); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var phone, agent, outcome, ringCall string
	var greeting int
	var byFlow bool
	err = db.QueryRow(`SELECT COUNT(*), MAX(phone), MAX(agent_name), MAX(outcome), MAX(greeting_ms), MAX(by_flow), (SELECT call_id FROM voice_rings) FROM voice_calls`).
		Scan(&n, &phone, &agent, &outcome, &greeting, &byFlow, &ringCall)
	if err != nil || n != 1 || phone != "***0000" || agent != "Ana" || outcome != "answered" || greeting != 12000 || !byFlow || ringCall != "c1" {
		t.Errorf("%d %s %s %s %d %s %v", n, phone, agent, outcome, greeting, ringCall, err)
	}
	if _, open, _ := r.Progress(ctx, at.Add(-time.Minute)); open != nil {
		t.Error("una cerrada sigue contando como abierta")
	}
}

func TestVoiceCallRepo_ManyRowsInBatches(t *testing.T) {
	db, ctx := openLocalTestDB(t), context.Background()
	cleanVoiceCalls(t, db)
	rows := make([]*voicelog.Row, voiceCallsBatch*2+1)
	for i := range rows {
		rows[i] = &voicelog.Row{CallID: fmt.Sprint("c", i), ChannelID: "ch", Direction: "incoming", Status: "completed", CreatedAt: time.Now()}
	}
	if err := NewVoiceCallRepo(db).SaveCalls(ctx, rows, nil); err != nil {
		t.Fatal(err)
	}
	var n int
	if _ = db.QueryRow(`SELECT COUNT(*) FROM voice_calls`).Scan(&n); n != len(rows) {
		t.Errorf("%d de %d", n, len(rows))
	}
}

func TestVoiceCallRepo_NotesAddUp(t *testing.T) {
	db, ctx := openLocalTestDB(t), context.Background()
	cleanVoiceCalls(t, db)
	r := NewVoiceCallRepo(db)
	for _, n := range []birdvoice.Note{{Greeting: 9 * time.Second}, {Reason: "max_wait"}, {KeyOne: true, WhatsApp: "recent"}, {Answered: true}, {Greeting: 0}} {
		if err := r.SaveNote(ctx, "c1", n); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO voice_agent_handoffs (handoff_key, call_id, sent_at) VALUES ('nectar:1', 'c2', NOW())`); err != nil {
		t.Fatal(err)
	}
	got, err := r.Notes(ctx, time.Now().Add(-time.Minute))
	want := voicelog.Note{Reason: "max_wait", KeyOne: true, Answered: true, WhatsAppStatus: "recent", GreetingMs: 9000}
	if err != nil || got["c1"] != want {
		t.Errorf("%+v %v", got["c1"], err)
	}
	if got["c2"] != (voicelog.Note{KeyOne: true, WhatsAppStatus: "sent"}) {
		t.Errorf("un WhatsApp enviado prueba la tecla 1: %+v", got["c2"])
	}
}

func TestVoiceCallRepo_Audios(t *testing.T) {
	db, ctx := openLocalTestDB(t), context.Background()
	cleanVoiceCalls(t, db)
	r := NewVoiceCallRepo(db)
	at := time.Now().Add(-time.Hour)
	list := []voicelog.Audio{{ID: "nuevo", CallID: "c2", RecordedAt: at.Add(time.Minute)}, {ID: "viejo", CallID: "c1", RecordedAt: at, DurationSec: 30}}
	for range 2 {
		if err := r.SaveAudios(ctx, list); err != nil {
			t.Fatal(err)
		}
	}
	from := at.Add(-time.Minute)
	if pending, _ := r.PendingAudios(ctx, at.Add(30*time.Second), 2, 10); len(pending) != 1 || pending[0].ID != "nuevo" {
		t.Errorf("antes de la fecha mínima no se baja: %+v", pending)
	}
	pending, err := r.PendingAudios(ctx, from, 2, 10)
	if err != nil || len(pending) != 2 || pending[0].ID != "viejo" {
		t.Fatalf("%+v %v", pending, err)
	}
	_ = r.AudioFailed(ctx, "nuevo", "x")
	if pending, _ = r.PendingAudios(ctx, from, 3, 10); len(pending) != 1 || pending[0].ID != "viejo" {
		t.Errorf("recién fallado se reintenta enseguida: %+v", pending)
	}
	// Pasada su espera (1 intento = RetryStep) vuelve a la lista.
	if _, err := db.Exec(`UPDATE voice_recordings SET last_attempt_at = NOW() - INTERVAL ? MINUTE WHERE recording_id = 'nuevo'`,
		int(voicelog.RetryStep/time.Minute)); err != nil {
		t.Fatal(err)
	}
	if pending, _ = r.PendingAudios(ctx, from, 3, 10); len(pending) != 2 {
		t.Errorf("cumplida la espera no vuelve: %+v", pending)
	}
	_ = r.AudioFailed(ctx, "nuevo", "x")
	_, _ = db.Exec(`UPDATE voice_recordings SET last_attempt_at = NOW() - INTERVAL 1 DAY WHERE recording_id = 'nuevo'`)
	_ = r.AudioSaved(ctx, "viejo", "/a.mp3", 5)
	if pending, _ = r.PendingAudios(ctx, from, 2, 10); len(pending) != 0 {
		t.Errorf("agotado o ya bajado sigue pendiente: %+v", pending)
	}
	if a, err := r.Audio(ctx, "viejo"); err != nil || a == nil || a.LocalPath != "/a.mp3" {
		t.Errorf("%+v %v", a, err)
	}
	if due, _ := r.DueAudios(ctx, time.Now()); len(due) != 1 {
		t.Errorf("vencidos: %+v", due)
	}
	_ = r.AudioDeleted(ctx, "viejo")
	if a, _ := r.Audio(ctx, "viejo"); a != nil {
		t.Error("borrado y se seguiría ofreciendo")
	}
}

func TestCallRepo_VoicemailStays(t *testing.T) {
	db, ctx := openLocalTestDB(t), context.Background()
	repo, id := NewCallRepo(db), fmt.Sprintf("itest-vm-%d", time.Now().UnixNano())
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM communication_calls WHERE bird_call_id = ?", id) })
	if err := repo.InsertCall(ctx, id, "+573000000000", "APT"); err != nil {
		t.Fatal(err)
	}
	_ = repo.UpdateCallDetails(ctx, id, notifications.CallDetails{Voicemail: true})
	_ = repo.UpdateCallDetails(ctx, id, notifications.CallDetails{HangupCause: "normal"})
	var vm bool
	if err := db.QueryRow(`SELECT voicemail FROM communication_calls WHERE bird_call_id = ?`, id).Scan(&vm); err != nil || !vm {
		t.Errorf("%v %v", vm, err)
	}
}

// El buzón que antes solo constaba en flow_events se copia a communication_calls; repetirlo no cambia nada, y un
// buzón de otra llamada de la misma cita (fuera de los 5 minutos) no la marca.
func TestCallRepo_BackfillVoicemail(t *testing.T) {
	db, ctx := openLocalTestDB(t), context.Background()
	repo, stamp := NewCallRepo(db), time.Now().UnixNano()
	hit, miss, appt := fmt.Sprintf("itest-bf-hit-%d", stamp), fmt.Sprintf("itest-bf-miss-%d", stamp), fmt.Sprintf("APT%d", stamp)
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM communication_calls WHERE bird_call_id IN (?, ?)", hit, miss)
		_, _ = db.Exec("DELETE FROM flow_events WHERE trace_id = ?", "notif:"+appt)
	})
	for id, ago := range map[string]int{hit: 1, miss: 60} {
		if _, err := db.Exec(`INSERT INTO communication_calls (phone_number, appointment_id, call_type, status, bird_call_id, created_at)
			VALUES ('+573000000000', ?, 'ivr_reminder', 'initiated', ?, NOW() - INTERVAL ? MINUTE)`, appt, id, ago); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO flow_events (trace_id, flow, step, level, outcome) VALUES (?, 'notif_recordatorio', 'ivr_voicemail', 3, 'info')`,
		"notif:"+appt); err != nil {
		t.Fatal(err)
	}
	// La segunda vez no hay nada que llenar: no escribe (ni bloquea filas).
	for run, want := range []int64{1, 0} {
		if n, err := repo.BackfillVoicemail(ctx); err != nil || n != want {
			t.Fatalf("vuelta %d: %d marcadas, quería %d (%v)", run, n, want, err)
		}
	}
	for id, want := range map[string]bool{hit: true, miss: false} {
		var vm bool
		if err := db.QueryRow(`SELECT voicemail FROM communication_calls WHERE bird_call_id = ?`, id).Scan(&vm); err != nil || vm != want {
			t.Errorf("%s: %v %v", id, vm, err)
		}
	}
}
