//go:build integration

// Conversaciones que intentaron agendar sin cita, contra MySQL real (FindNoBooking).
// Correr con: make test-integration (requiere LOCAL_TEST_DSN con parseTime=true&loc=America%2FBogota).
package local

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/session"
)

func TestFindNoBooking_SQL(t *testing.T) {
	db := openLocalTestDB(t)
	// Se cierra con t.Cleanup (registrada primero, corre al final): un defer cerraría la conexión ANTES
	// de la limpieza de abajo, que fallaría en silencio y dejaría las filas de prueba.
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	sessions := NewSessionRepo(db)
	events := NewEventRepo(db)
	escalations := NewEscalationRepo(db)
	repo := NewNoBookingRepo(db)

	n := time.Now().UnixNano()
	prefix := fmt.Sprintf("nb%d-", n%1000000000000)
	id := func(s string) string { return prefix + s }
	phone := func(s string) string { return fmt.Sprintf("+57300%d%s", n%100000, s) }
	var created []string
	t.Cleanup(func() {
		for _, sid := range created {
			for _, q := range []string{
				"DELETE FROM chat_events WHERE session_id = ?", "DELETE FROM escalations WHERE session_id = ?",
				"DELETE FROM session_context WHERE session_id = ?", "DELETE FROM sessions WHERE id = ?",
			} {
				_, _ = db.ExecContext(ctx, q, sid)
			}
			_, _ = db.ExecContext(ctx, "DELETE FROM flow_events WHERE trace_id = ?", "sess:"+sid)
		}
	})

	now := time.Now()
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	at := func(min int) time.Time { return dayStart.Add(8*time.Hour + time.Duration(min)*time.Minute) }
	newSess := func(name, ph, status string) string {
		sid := id(name)
		created = append(created, sid)
		if err := sessions.Create(ctx, &session.Session{
			ID: sid, PhoneNumber: ph, CurrentState: "MAIN_MENU",
			Status: status, ExpiresAt: now.Add(time.Hour),
		}); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		return sid
	}
	ev := func(sid, ph, typ string, data map[string]interface{}, when time.Time) {
		if err := events.Insert(ctx, &ChatEvent{SessionID: sid, PhoneNumber: ph, EventType: typ, EventData: data, CreatedAt: when}); err != nil {
			t.Fatalf("event %s: %v", typ, err)
		}
	}
	agendar := map[string]interface{}{"option": "agendar"}

	// sinCita: menú → agendar, cups_none, contexto y traza.
	p1 := phone("01")
	s1 := newSess("sincita", p1, session.StatusAbandoned)
	ev(s1, p1, "menu_selected", agendar, at(0))
	ev(s1, p1, "ocr_no_valid_cups", map[string]interface{}{"skipped": []string{"879900"}}, at(5))
	_, _ = db.ExecContext(ctx, `INSERT INTO session_context (session_id, ctx_key, ctx_value) VALUES (?, 'last_bot_msg', 'No pudimos reconocer'), (?, 'ocr_cups_json', '[{"cups_code":"879900","cups_name":"TAC"}]'), (?, 'reg_first_surname', 'PRUEBAUNO')`, s1, s1, s1)
	_, _ = db.ExecContext(ctx, `UPDATE sessions SET patient_name = 'FICTICIA DEMO' WHERE id = ?`, s1)
	_, _ = db.ExecContext(ctx, `INSERT INTO flow_events (trace_id, flow, step, level, outcome, reason, created_at) VALUES (?, 'agendar', 'cups_none', 2, 'escalated', NULL, ?), (?, 'lista_espera', 'otro', 3, 'ok', NULL, ?)`,
		"sess:"+s1, at(5), "sess:"+s1, at(6))
	if err := escalations.Create(ctx, s1, p1, "VALIDATE_OCR", "cups_sin_validos", "", "", ""); err != nil {
		t.Fatalf("escalation: %v", err)
	}
	_, _ = db.ExecContext(ctx, "UPDATE sessions SET retry_count = 2 WHERE id = ?", s1)

	// conCita: la cita cerró la orden.
	p2 := phone("02")
	s2 := newSess("concita", p2, session.StatusCompleted)
	ev(s2, p2, "menu_selected", agendar, at(1))
	ev(s2, p2, "booking_success", map[string]interface{}{"cups_code": "890274", "next_procedure": false}, at(9))

	// parcial: agendó el primero y quedaron pendientes.
	p3 := phone("03")
	s3 := newSess("parcial", p3, session.StatusAbandoned)
	ev(s3, p3, "menu_selected", agendar, at(2))
	ev(s3, p3, "booking_success", map[string]interface{}{"cups_code": "890274", "next_procedure": true}, at(8))

	// dosEntradas: menú y luego foto → una sola vez, con la primera.
	p4 := phone("04")
	s4 := newSess("dosentradas", p4, session.StatusAbandoned)
	ev(s4, p4, "menu_selected", agendar, at(3))
	ev(s4, p4, "photo_intent_scheduling", nil, at(4))

	// otraOpcion, soloFoto y fueraDeRango: no entran.
	p5 := phone("05")
	s5 := newSess("otraopcion", p5, session.StatusAbandoned)
	ev(s5, p5, "menu_selected", map[string]interface{}{"option": "resultados"}, at(4))
	p6 := phone("06")
	s6 := newSess("solofoto", p6, session.StatusAbandoned)
	ev(s6, p6, "photo_first_message", nil, at(4))
	p7 := phone("07")
	s7 := newSess("fuera", p7, session.StatusAbandoned)
	ev(s7, p7, "menu_selected", agendar, dayStart.Add(-time.Hour))

	// agendoDespues: misma persona, otra sesión que agendó más tarde ese día.
	p8 := phone("08")
	s8 := newSess("antes", p8, session.StatusAbandoned)
	ev(s8, p8, "menu_selected", agendar, at(10))
	s8b := newSess("despues", p8, session.StatusCompleted)
	ev(s8b, p8, "menu_selected", agendar, at(30))
	ev(s8b, p8, "booking_success", map[string]interface{}{"next_procedure": false}, at(40))

	// muchosEventos: solo los últimos 10.
	p9 := phone("09")
	s9 := newSess("muchos", p9, session.StatusAbandoned)
	ev(s9, p9, "menu_selected", agendar, at(50))
	for i := range 15 {
		ev(s9, p9, fmt.Sprintf("paso_%02d", i), nil, at(51+i))
	}

	from, to := dayStart, dayStart.AddDate(0, 0, 1)
	got, truncated, err := repo.FindNoBooking(ctx, from, to, 500)
	if err != nil {
		t.Fatal(err)
	}
	mine := map[string]NoBookingSession{}
	for _, s := range got {
		if strings.HasPrefix(s.SessionID, prefix) {
			if _, dup := mine[s.SessionID]; dup {
				t.Errorf("sesión repetida: %s", s.SessionID)
			}
			mine[s.SessionID] = s
		}
	}
	if truncated {
		t.Error("no debía truncar con 500")
	}
	for _, out := range []string{s2, s5, s6, s7, s8b} {
		if _, ok := mine[out]; ok {
			t.Errorf("no debía aparecer: %s", out)
		}
	}
	a, ok := mine[s1]
	if !ok {
		t.Fatalf("sinCita no aparece: %v", mine)
	}
	if a.Entry != "menu" || a.LastBotMsg != "No pudimos reconocer" || len(a.OrderCups) != 1 || a.OrderCups[0] != "879900" ||
		len(a.FlowEvents) != 1 || a.FlowEvents[0].Step != "cups_none" || len(a.Escalations) != 1 || a.Escalations[0].Reason != "cups_sin_validos" ||
		a.RetryCount != 2 || a.Phone != p1 || a.Status != session.StatusAbandoned || a.FinalState != "MAIN_MENU" || a.BookedLaterSameDay {
		t.Errorf("sinCita: %+v", a)
	}
	if w := strings.Join(a.NameWords, " "); !strings.Contains(w, "FICTICIA") || !strings.Contains(w, "DEMO") || !strings.Contains(w, "PRUEBAUNO") {
		t.Errorf("palabras del nombre (sessions + registro): %v", a.NameWords)
	}
	if b := mine[s3]; !b.PendingAfterBooking || len(b.BookedCups) != 1 || b.BookedCups[0] != "890274" || b.BookedLaterSameDay {
		t.Errorf("parcial: %+v", b)
	}
	if c := mine[s4]; c.Entry != "menu" {
		t.Errorf("dosEntradas, primera entrada: %+v", c)
	}
	if d := mine[s8]; !d.BookedLaterSameDay {
		t.Errorf("agendoDespues: %+v", d)
	}
	if e := mine[s9]; len(e.LastEvents) != 10 || e.LastEvents[9].EventType != "paso_14" {
		t.Errorf("últimos 10, el más reciente al final: %d %+v", len(e.LastEvents), e.LastEvents)
	}

	// Lotes: con lotes de 2 ids el resultado es el mismo (cada consulta IN se parte en varias).
	old := noBookingBatch
	noBookingBatch = 2
	batched, _, err := repo.FindNoBooking(ctx, from, to, 500)
	noBookingBatch = old
	if err != nil {
		t.Fatal(err)
	}
	if len(batched) != len(got) {
		t.Fatalf("por lotes: %d, de una vez: %d", len(batched), len(got))
	}
	for i := range got {
		g, b := got[i], batched[i]
		if g.SessionID != b.SessionID || g.BookedLaterSameDay != b.BookedLaterSameDay || len(g.LastEvents) != len(b.LastEvents) ||
			len(g.FlowEvents) != len(b.FlowEvents) || len(g.Escalations) != len(b.Escalations) || g.LastBotMsg != b.LastBotMsg {
			t.Errorf("por lotes difiere en %s", g.SessionID)
		}
	}

	// Tope: con limit=2 sobre los mismos datos (pueden existir otras filas del día en la BD de prueba).
	few, truncated, err := repo.FindNoBooking(ctx, from, to, 2)
	if err != nil || len(few) != 2 || !truncated {
		t.Errorf("limit=2: %d %v %v", len(few), truncated, err)
	}
}
