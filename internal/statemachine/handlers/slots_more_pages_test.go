package handlers

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/testutil"
)

// Páginas de horarios (conversación 1031, 2026-12-15): «Ver más» con 5 horarios del primer mensaje
// que no tenía más, «no hay agenda» en vez de la lista, y el «Buscar horarios de nuevo» del asesor
// que seguía paginando desde la página vieja y siempre daba «no hay agenda».

// fakeAgenda simula la consulta de SIESA: los cupos libres desde afterDate (incluido), en orden.
type fakeAgenda struct {
	free   []time.Time
	afters []string
}

func (f *fakeAgenda) repo() *testutil.MockScheduleRepo {
	return &testutil.MockScheduleRepo{
		FindAvailableSlotsFn: func(_ context.Context, _ int, afterDate string, _ []int) ([]domain.AvailableSlotRow, error) {
			f.afters = append(f.afters, afterDate)
			var rows []domain.AvailableSlotRow
			for _, ts := range f.free {
				if afterDate != "" && ts.Format("2006-01-02") < afterDate {
					continue
				}
				rows = append(rows, domain.AvailableSlotRow{
					SlotTime: ts, DoctorDocument: "DOC001", DoctorName: "Garcia",
					DoctorSiesaCode: "S1", AgendaID: 1, DurationMin: 30, AgendaSede: 2,
				})
			}
			return rows, nil
		},
	}
}

// freeSlots son n cupos del mismo día, cada 30 min desde las 08:00 (como una agenda de consulta).
func freeSlots(day string, n int) []time.Time {
	start, _ := time.ParseInLocation("2006-01-02 15:04", day+" 08:00", time.Local)
	out := make([]time.Time, n)
	for i := range out {
		out[i] = start.Add(time.Duration(i) * 30 * time.Minute)
	}
	return out
}

func pagesMachine(agenda *fakeAgenda) *sm.Machine {
	slotSvc := services.NewSlotService(
		&testutil.MockProcedureRepo{
			FindSubjectTypeForCupsFn: func(context.Context, string) (int, error) { return 11, nil },
		},
		agenda.repo(),
	)
	m := sm.NewMachine()
	RegisterSlotHandlers(m, slotSvc, nil, nil, nil, nil, nil, nil, nil)
	return m
}

func pagesSess() *session.Session {
	sess := testSess(sm.StateSearchSlots)
	sess.Context["cups_code"] = "890375"
	sess.Context["cups_name"] = "CONSULTA CONTROL NEUROLOGIA PEDIATRICA"
	sess.Context["patient_age"] = "8"
	sess.Context["espacios"] = "1"
	return sess
}

func TestSlotPages_ExactlyFiveDoesNotOfferMore(t *testing.T) {
	m := pagesMachine(&fakeAgenda{free: freeSlots("2026-12-21", 5)})
	sess := pagesSess()
	r := step(t, m, sess, textM(""))
	txt := resultText(r)
	if r.NextState != sm.StateShowSlots || strings.Contains(txt, "Ver más") || !strings.Contains(txt, "6. Ninguno me sirve") {
		t.Fatalf("con 5 cupos y ninguno más no se ofrece «Ver más»: %s\n%s", r.NextState, txt)
	}
	// El 6 es «Ninguno me sirve», no una búsqueda de más.
	if r := step(t, m, sess, textM("6")); r.NextState == sm.StateShowSlots || r.NextState == sm.StateSearchSlots {
		t.Fatalf("el 6 con 5 cupos sin más es «Ninguno me sirve», no otra página: %s", r.NextState)
	}
}

func TestSlotPages_MoreShowsRestOfSameDay(t *testing.T) {
	m := pagesMachine(&fakeAgenda{free: freeSlots("2026-12-21", 7)})
	sess := pagesSess()
	r := step(t, m, sess, textM(""))
	if txt := resultText(r); !strings.Contains(txt, "6. Ver más horarios") || !strings.Contains(txt, "7. Ninguno me sirve") {
		t.Fatalf("con 7 cupos se ofrece «Ver más»:\n%s", txt)
	}
	r = step(t, m, sess, textM("6"))
	txt := resultText(r)
	// Los dos que faltan son del MISMO día del 5.º (antes la página 2 saltaba al día siguiente).
	if r.NextState != sm.StateShowSlots || !strings.Contains(txt, "10:30 AM") || !strings.Contains(txt, "11:00 AM") ||
		strings.Contains(txt, "8:00 AM") || strings.Contains(txt, "Ver más") {
		t.Fatalf("la página 2 muestra los cupos restantes del mismo día, sin repetir ni «Ver más»: %s\n%s", r.NextState, txt)
	}
}

func TestSlotPages_MoreFindsNothingShowsSameListAgain(t *testing.T) {
	agenda := &fakeAgenda{free: freeSlots("2026-12-21", 6)}
	m := pagesMachine(agenda)
	sess := pagesSess()
	step(t, m, sess, textM(""))
	agenda.free = agenda.free[:5] // el 6.º lo tomó otro paciente entre los dos mensajes
	r := step(t, m, sess, textM("6"))
	txt := resultText(r)
	if r.NextState != sm.StateShowSlots || !strings.Contains(txt, "No hay más horarios") ||
		!strings.Contains(txt, "1. ") || !strings.Contains(txt, "8:00 AM") || strings.Contains(txt, "Ver más") {
		t.Fatalf("sin más horarios se avisa y se repite la misma lista, sin «Ver más»: %s\n%s", r.NextState, txt)
	}
	if r := step(t, m, sess, textM("1")); r.NextState != sm.StateConfirmBooking {
		t.Fatalf("de la lista repetida se puede elegir: %s", r.NextState)
	}
}

func TestSlotPages_SearchAgainStartsFromFirstPage(t *testing.T) {
	agenda := &fakeAgenda{free: freeSlots("2026-12-21", 6)}
	m := pagesMachine(agenda)
	sess := pagesSess()
	step(t, m, sess, textM(""))
	step(t, m, sess, textM("6")) // página 2: el 6.º
	// El asesor devuelve con «Buscar horarios de nuevo» (otro paso, sin «Ver más» de por medio).
	sess.CurrentState = sm.StateSearchSlots
	agenda.afters = nil
	r := step(t, m, sess, textM(""))
	txt := resultText(r)
	if len(agenda.afters) == 0 || agenda.afters[0] != "" {
		t.Fatalf("una búsqueda nueva empieza desde el principio, no desde la página vieja: %v", agenda.afters)
	}
	if r.NextState != sm.StateShowSlots || !strings.Contains(txt, "8:00 AM") {
		t.Fatalf("buscar de nuevo muestra la primera página: %s\n%s", r.NextState, txt)
	}
}

// Una sesión que quedó con la paginación de una lista anterior (la 1031 tras «Ver más» sin
// resultados) vuelve a buscar desde el principio.
func TestSlotPages_StalePagingIgnored(t *testing.T) {
	agenda := &fakeAgenda{free: freeSlots("2026-12-21", 3)}
	m := pagesMachine(agenda)
	sess := pagesSess()
	sess.Context["slots_after_date"] = "2026-12-21"
	sess.Context["slots_seen_keys"] = fmt.Sprintf("[%q]", "1|S1|202612210800")
	r := step(t, m, sess, textM(""))
	if len(agenda.afters) == 0 || agenda.afters[0] != "" {
		t.Fatalf("sin «Ver más» se busca desde el principio: %v", agenda.afters)
	}
	if r.NextState != sm.StateShowSlots || !strings.Contains(resultText(r), "8:00 AM") {
		t.Fatalf("la paginación vieja no debe esconder la agenda: %s\n%s", r.NextState, resultText(r))
	}
	if sess.GetContext("slots_after_date") != "" || sess.GetContext("slots_seen_keys") != "" {
		t.Fatalf("la búsqueda nueva borra la paginación vieja: %v", sess.Context)
	}
}
