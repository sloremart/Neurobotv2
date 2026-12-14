//go:build integration

// voice_agent_* (migración 054) contra MySQL real. Correr con: make test-integration (requiere
// LOCAL_TEST_DSN).
package local

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestVoiceAgentRepo_SaveAndGet(t *testing.T) {
	db := openLocalTestDB(t)
	ctx := context.Background()
	repo := NewVoiceAgentRepo(db)
	n := time.Now().UnixNano()
	callID := fmt.Sprintf("v3:itest-voz-%d", n)
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM voice_agent_calls WHERE call_id = ?", callID)
		_, _ = db.ExecContext(ctx, "DELETE FROM voice_agent_actions WHERE call_id = ?", callID)
	})

	if got, err := repo.Get(ctx, callID); err != nil || got != nil {
		t.Fatalf("una llamada que no existe da (nil, nil), salió %+v, %v", got, err)
	}

	start := time.Now().Add(-time.Minute).Truncate(time.Second)
	call := VoiceCall{CallID: callID, Provider: "telnyx", SessionID: fmt.Sprintf("sess-%d", n), Phone: "+573000000000", StartedAt: start}
	if err := repo.Create(ctx, call); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, err := repo.Get(ctx, callID)
	if err != nil || got == nil {
		t.Fatalf("get: %+v, %v", got, err)
	}
	if got.Created != nil || got.EndedAt != nil || got.Stage != "" || got.ContextJSON != "" {
		t.Errorf("lo vacío debe volver vacío: %+v", got)
	}

	end := start.Add(3 * time.Minute)
	call.ConversationID, call.Stage, call.EndedAt = "conv-1", "identified", &end
	call.Outcome, call.Reason = "handoff", "pidio_asesor"
	call.StepJSON, call.ContextJSON = `{"step":"MAIN_MENU"}`, `{"k":"`+strings.Repeat("v", 200_000)+`"}` // la sesión completa no cabe en un TEXT
	call.Created, call.Confirmed, call.Cancelled = []string{"1", "2"}, []string{"3"}, []string{}
	if err := repo.Save(ctx, call); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, err = repo.Get(ctx, callID)
	if err != nil || got == nil {
		t.Fatalf("get tras save: %+v, %v", got, err)
	}
	if got.EndedAt == nil || !got.EndedAt.Equal(end) || !got.StartedAt.Equal(start) {
		t.Errorf("fechas: %+v", got)
	}
	got.EndedAt, got.StartedAt = call.EndedAt, call.StartedAt
	if !reflect.DeepEqual(*got, call) {
		t.Errorf("guardar y leer debe conservar todo:\n got %+v\nwant %+v", *got, call)
	}

	// List es [from, to): el límite superior no entra.
	if rows, err := repo.List(ctx, start, start.Add(time.Second)); err != nil || !hasVoiceCall(rows, callID) {
		t.Errorf("list incluye el inicio: %v, %v", rows, err)
	}
	if rows, err := repo.List(ctx, start.Add(-time.Hour), start); err != nil || hasVoiceCall(rows, callID) {
		t.Errorf("list excluye el límite superior: %v, %v", rows, err)
	}

	if err := repo.LogAction(ctx, callID, "lookup_patient", "ok", 1500*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	var name, status string
	var ms int64
	if err := db.QueryRowContext(ctx, "SELECT name, status, duration_ms FROM voice_agent_actions WHERE call_id = ?", callID).
		Scan(&name, &status, &ms); err != nil || name != "lookup_patient" || status != "ok" || ms != 1500 {
		t.Errorf("acción: %s %s %d %v", name, status, ms, err)
	}
}

func TestVoiceAgentRepo_Handoffs(t *testing.T) {
	db := openLocalTestDB(t)
	ctx := context.Background()
	repo := NewVoiceAgentRepo(db)
	n := time.Now().UnixNano()
	callID := fmt.Sprintf("v3:itest-voz-h-%d", n)
	key := fmt.Sprintf("nectar:itest-%d", n)
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM voice_agent_handoffs WHERE call_id = ?", callID) })

	now := time.Now().Truncate(time.Second)
	if ok, err := repo.AcceptHandoff(ctx, key, now); err != nil || ok {
		t.Fatalf("sin envíos no hay qué aceptar: %v, %v", ok, err)
	}
	if err := repo.AddHandoff(ctx, VoiceHandoff{CallID: callID, Key: key, SentAt: now.Add(-30 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := repo.AcceptHandoff(ctx, key, now); ok {
		t.Fatal("pasadas 24 h ya no se acepta")
	}
	if err := repo.AddHandoff(ctx, VoiceHandoff{CallID: callID, Key: key, SentAt: now.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.AcceptHandoff(ctx, key, now); err != nil || !ok {
		t.Fatalf("el de hace 1 h se acepta: %v, %v", ok, err)
	}
	if ok, _ := repo.AcceptHandoff(ctx, key, now); ok {
		t.Fatal("solo la primera vez")
	}

	// Un cerrado no se acepta; los sin respuesta aparecen hasta cerrarse.
	if err := repo.AddHandoff(ctx, VoiceHandoff{CallID: callID, Key: key, SentAt: now.Add(-2 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	pending, err := repo.UnansweredHandoffs(ctx, now.Add(-30*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	var mine []VoiceHandoff
	for _, h := range pending {
		if h.CallID == callID {
			mine = append(mine, h)
		}
	}
	// El de hace 30 h y el de hace 2 h; el aceptado no.
	if len(mine) != 2 || mine[0].AcceptedAt != nil {
		t.Fatalf("sin respuesta: %+v", mine)
	}
	for _, h := range mine {
		if err := repo.MarkHandoffClosed(ctx, h.ID, now); err != nil {
			t.Fatal(err)
		}
	}
	if ok, _ := repo.AcceptHandoff(ctx, key, now); ok {
		t.Fatal("un cerrado no se acepta")
	}
	pending, _ = repo.UnansweredHandoffs(ctx, now.Add(time.Hour))
	for _, h := range pending {
		if h.CallID == callID {
			t.Fatalf("cerrado no debe listarse: %+v", h)
		}
	}
}

// Un WhatsApp viejo sin respuesta no se lista mientras la misma conversación tenga otro reciente: cerrarla se
// llevaría también el nuevo.
func TestVoiceAgentRepo_UnansweredHandoffs_NewerOneProtectsTheConversation(t *testing.T) {
	db := openLocalTestDB(t)
	ctx := context.Background()
	repo := NewVoiceAgentRepo(db)
	n := time.Now().UnixNano()
	callID := fmt.Sprintf("v3:itest-voz-n-%d", n)
	shared, alone := fmt.Sprintf("nectar:itest-a-%d", n), fmt.Sprintf("nectar:itest-b-%d", n)
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM voice_agent_handoffs WHERE call_id = ?", callID) })

	monday := time.Now().Truncate(time.Second).Add(-72 * time.Hour)
	tuesday := monday.Add(23*time.Hour + 30*time.Minute)
	for _, h := range []VoiceHandoff{{Key: shared, SentAt: monday}, {Key: alone, SentAt: monday}, {Key: shared, SentAt: tuesday}} {
		h.CallID = callID
		if err := repo.AddHandoff(ctx, h); err != nil {
			t.Fatal(err)
		}
	}
	keys := func(before time.Time) (out []string) {
		rows, err := repo.UnansweredHandoffs(ctx, before)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range rows {
			if h.CallID == callID {
				out = append(out, h.Key)
			}
		}
		return out
	}
	if got := keys(monday.Add(time.Hour)); !reflect.DeepEqual(got, []string{alone}) {
		t.Errorf("con uno reciente en la misma conversación: %v", got)
	}
	if got := keys(tuesday); !reflect.DeepEqual(got, []string{alone}) { // justo en el corte aún es reciente
		t.Errorf("en el corte: %v", got)
	}
	if got := keys(tuesday.Add(time.Second)); !reflect.DeepEqual(got, []string{shared, alone, shared}) {
		t.Errorf("cuando los dos son viejos salen los dos: %v", got)
	}
}

func TestVoiceAgentRepo_ApplyRetention(t *testing.T) {
	db := openLocalTestDB(t)
	ctx := context.Background()
	repo := NewVoiceAgentRepo(db)
	n := time.Now().UnixNano()
	now := time.Now().Truncate(time.Second)
	recent, old, ancient := fmt.Sprintf("v3:itest-ret-a-%d", n), fmt.Sprintf("v3:itest-ret-b-%d", n), fmt.Sprintf("v3:itest-ret-c-%d", n)
	noEndOld, noEndRecent := fmt.Sprintf("v3:itest-ret-d-%d", n), fmt.Sprintf("v3:itest-ret-e-%d", n)
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM voice_agent_calls WHERE call_id IN (?, ?, ?, ?, ?)", recent, old, ancient, noEndOld, noEndRecent)
	})
	mk := func(id string, endedAgo time.Duration) {
		end := now.Add(-endedAgo)
		c := VoiceCall{
			CallID: id, Provider: "telnyx", Phone: "+573000000000", StartedAt: end.Add(-time.Minute), EndedAt: &end,
			StepJSON: `{"s":1}`, ContextJSON: `{"c":1}`, Outcome: "ok",
		}
		if err := repo.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	mk(recent, time.Hour)
	mk(old, 25*time.Hour)
	mk(ancient, 31*24*time.Hour)

	// Sin fin registrado (caída del proceso, colgado perdido): cuenta desde el inicio.
	for id, ago := range map[string]time.Duration{noEndOld: 26 * time.Hour, noEndRecent: time.Hour} {
		c := VoiceCall{CallID: id, Provider: "telnyx", Phone: "+573000000000", StartedAt: now.Add(-ago), StepJSON: `{"s":1}`, ContextJSON: `{"c":1}`}
		if err := repo.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
	}

	if err := repo.ApplyRetention(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := repo.ApplyRetention(ctx, now); err != nil { // idempotente
		t.Fatal(err)
	}
	get := func(id string) VoiceCall {
		c, err := repo.Get(ctx, id)
		if err != nil || c == nil {
			t.Fatalf("la fila %s no se borra: %v", id, err)
		}
		return *c
	}
	if c := get(recent); c.ContextJSON == "" || c.StepJSON == "" || c.Phone != "+573000000000" {
		t.Errorf("reciente intacta: %+v", c)
	}
	if c := get(noEndOld); c.ContextJSON != "" || c.StepJSON != "" {
		t.Errorf("sin fin y vieja: se vacía el contexto: %+v", c)
	}
	if c := get(noEndRecent); c.ContextJSON == "" || c.StepJSON == "" {
		t.Errorf("sin fin y reciente: se conserva: %+v", c)
	}
	if c := get(old); c.ContextJSON != "" || c.StepJSON != "" || c.Phone != "+573000000000" || c.Outcome != "ok" {
		t.Errorf("a las 24 h solo se vacía el contexto: %+v", c)
	}
	if c := get(ancient); c.ContextJSON != "" || c.StepJSON != "" || c.Phone != "***0000" {
		t.Errorf("a los 30 días también se enmascara el teléfono: %+v", c)
	}
}

func hasVoiceCall(rows []VoiceCall, id string) bool {
	for _, c := range rows {
		if c.CallID == id {
			return true
		}
	}
	return false
}
