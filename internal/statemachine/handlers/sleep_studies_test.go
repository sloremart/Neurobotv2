package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/testutil"
)

// sleepCatalog: una resonancia y los dos estudios de sueño; marked son los que tienen su casilla.
func sleepCatalog(marked ...string) []domain.Procedure {
	return []domain.Procedure{
		{ID: 3, Code: "883101", Name: "RESONANCIA MAGNETICA DE CEREBRO", IsActive: true},
		{ID: 30, Code: "891704", Name: "ESTUDIO FISIOLOGICO COMPLETO DEL SUEÑO", IsActive: true, BotSchedules: slices.Contains(marked, "891704")},
		{ID: 31, Code: "891703", Name: "POLISOMNOGRAMA CON OXIMETRIA", IsActive: true, BotSchedules: slices.Contains(marked, "891703")},
	}
}

func assertEscalation(t *testing.T, res *sm.StateResult, reason string) {
	t.Helper()
	if res.NextState != sm.StateEscalateToAgent || res.UpdateCtx[sm.CtxEscalationReason] != reason {
		t.Fatalf("got %s / %q, want escalación %q", res.NextState, res.UpdateCtx[sm.CtxEscalationReason], reason)
	}
}

// Los dos estudios difieren en un dígito: con la casilla, un nombre que no va con el código lo ve un asesor.
func TestValidateOCR_SleepNameConflict(t *testing.T) {
	for name, cup := range map[string]services.CUPSEntry{
		"dice CPAP y trae el de la polisomnografía": {Code: "891704", Name: "POLISOMNOGRAMA EN TITULACIÓN CPAP", Quantity: 1},
		"pediátrico":                            {Code: "891704PED", Name: "POLISOMNOGRAMA CON CPAP", Quantity: 1},
		"lo dicen las observaciones":            {Code: "891704", Name: "POLISOMNOGRAFIA", Quantity: 1, Observations: "titulación CPAP"},
		"trae el de CPAP y no lo dice":          {Code: "891703", Name: "POLISOMNOGRAFIA", Quantity: 1},
		"asignado por nombre, en observaciones": {Name: "ESTUDIO FISIOLOGICO COMPLETO DEL SUEÑO", Quantity: 1, Observations: "titulación CPAP"},
	} {
		t.Run(name, func(t *testing.T) {
			res, _, _ := runValidateWith(t, sleepCatalog("891704", "891703"), []services.CUPSEntry{cup}, "", nil)
			assertEscalation(t, res, sm.EscalationReasonCupsPossibleMisread)
			note := res.UpdateCtx["escalation_note"]
			for _, want := range []string{"891704", "891703", "polisomnografía", "CPAP"} {
				if !strings.Contains(note, want) {
					t.Errorf("la nota no dice %q: %s", want, note)
				}
			}
		})
	}
}

// Al revalidar, el nombre ya es el del catálogo, que no tiene por qué decir CPAP.
func TestValidateOCR_SleepRevalidationContinues(t *testing.T) {
	for _, cup := range []services.CUPSEntry{
		{Code: "891703", Name: "TITULACION DE CPAP", Quantity: 1},
		{Code: "891703-1", Name: "POLISOMNOGRAFIA CPAP PEDIATRICA", Quantity: 1},
		{Code: "891704", Name: "POLISOMNOGRAFIA", Quantity: 1},
		{Code: "891703", Quantity: 1}, // lo escribió un asesor
	} {
		catalog := sleepCatalog("891704", "891703")
		res, _, _ := runValidateWith(t, catalog, []services.CUPSEntry{cup}, "", nil)
		cups := validatedCups(t, res)
		if len(cups) != 1 || cups[0].Code != services.SpecialBase(cup.Code) {
			t.Fatalf("%s: %+v", cup.Code, cups)
		}
		again, _, _ := runValidateWith(t, catalog, cups, "", nil)
		if again.NextState != sm.StateConfirmOCRResult {
			t.Fatalf("%s: al revalidar got %s %v", cup.Code, again.NextState, again.UpdateCtx)
		}
	}
}

// La cantidad de un estudio de sueño con casilla la ve un asesor, y la nota lo nombra.
func TestValidateOCR_SleepQuantity(t *testing.T) {
	for name, cups := range map[string][]services.CUPSEntry{
		"cantidad 2":           {{Code: "891704", Name: "POLISOMNOGRAFIA", Quantity: 2}},
		"dos líneas del mismo": {{Code: "891704", Name: "POLISOMNOGRAFIA", Quantity: 1}, {Code: "891704-1", Name: "POLISOMNOGRAFIA", Quantity: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			res, _, _ := runValidateWith(t, sleepCatalog("891704"), cups, "", nil)
			assertEscalation(t, res, sm.EscalationReasonEEGQuantity)
			note := res.UpdateCtx["escalation_note"]
			if !strings.Contains(note, "ESTUDIO FISIOLOGICO COMPLETO DEL SUEÑO") || !strings.Contains(note, "891704 (cantidad 2)") || strings.Contains(note, "EEG") {
				t.Fatalf("nota: %s", note)
			}
		})
	}
}

// Con las casillas apagadas todo sigue como antes, de punta a punta: la orden se valida con lo que traiga
// (código, nombre y cantidad), la resonancia que la acompaña sigue, y el sueño va al asesor con el motivo y
// el texto de siempre en cada paso; ni se busca ni se graba.
func TestSleep_CheckboxOff_AsBefore(t *testing.T) {
	for _, cup := range []services.CUPSEntry{
		{Code: "891704", Name: "POLISOMNOGRAFIA", Quantity: 1},
		{Code: "891704", Name: "POLISOMNOGRAMA EN TITULACION CPAP", Quantity: 2},
		{Code: "891703", Name: "POLISOMNOGRAFIA", Quantity: 1},
		{Code: "891704PED", Name: "POLISOMNOGRAFIA CON CPAP", Quantity: 1},
	} {
		t.Run(cup.Code+" "+cup.Name, func(t *testing.T) {
			rm := services.CUPSEntry{Code: "883101", Name: "RESONANCIA MAGNETICA DE CEREBRO", Quantity: 1}
			catalog := sleepCatalog()
			res, _, _ := runValidateWith(t, catalog, []services.CUPSEntry{cup, rm}, "", nil)
			if res.NextState != sm.StateConfirmOCRResult {
				t.Fatalf("la resonancia debía seguir: %s %v", res.NextState, res.UpdateCtx)
			}
			got := validatedCups(t, res)
			if len(got) != 2 || got[0].Code != cup.Code || got[0].Quantity != cup.Quantity || got[1].Code != "883101" {
				t.Fatalf("orden validada: %+v", got)
			}

			calls := 0
			repo := catalogRepo(catalog, &calls)
			groups, err := services.GroupByServiceFromDB(context.Background(), got, repo)
			if err != nil || len(groups) != 2 || groups[0].Cups[0].Code != cup.Code {
				t.Fatalf("grupos: %+v %v", groups, err)
			}

			// slotSvc y apptSvc nil: buscar cupos o grabar entraría en pánico.
			want := specialStudyContextText + " " + specialStudyPromiseText
			for state, h := range map[string]sm.StateHandler{
				sm.StateCheckSpecialCups: checkSpecialCupsHandler(repo),
				sm.StateSearchSlots:      searchSlotsHandler(nil, nil, repo, fixedPrice{price: 0}, entityWithManual()),
			} {
				res, err := h(context.Background(), specialSess(state, cup.Code), textM(""))
				if err != nil {
					t.Fatal(err)
				}
				assertEscalation(t, res, sm.EscalationReasonSleepStudy)
				if got := firstText(t, res); got != want {
					t.Errorf("%s: texto %q", state, got)
				}
			}

			clinic := &sleepClinic{}
			res = clinic.book(context.Background(), t, sleepBookingSess(cup.Code))
			assertEscalation(t, res, sm.EscalationReasonSleepStudy)
			if len(clinic.created) != 0 {
				t.Fatalf("no se graba: %+v", clinic.created)
			}
		})
	}
}

func TestCheckSpecialCups_Sleep(t *testing.T) {
	repo, _ := specialCatalog("891704")
	for code, want := range map[string]string{
		"891704": sm.StateAskContrasted, "891704-1": sm.StateAskContrasted, "891703": sm.StateEscalateToAgent,
	} {
		res, err := checkSpecialCupsHandler(repo)(context.Background(), specialSess(sm.StateCheckSpecialCups, code), textM(""))
		if err != nil || res.NextState != want {
			t.Fatalf("%s: got %s (%v), want %s", code, res.NextState, err, want)
		}
	}
	// Regresión: con sedación, un asesor.
	sess := specialSess(sm.StateCheckSpecialCups, "891704")
	sess.Context["ocr_is_sedated"] = "1"
	res, err := checkSpecialCupsHandler(repo)(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	assertEscalation(t, res, sm.EscalationReasonSleepStudy)
}

// Sin tarifa en su contrato, un estudio de sueño va al asesor y no a la oferta de particular: la entidad
// puede tener otro contrato que sí lo trae. Una resonancia sigue con la oferta de siempre.
func TestSleepWithoutCoverage(t *testing.T) {
	repo, _ := specialCatalog("891704")
	for code, want := range map[string]string{"891704": sm.StateEscalateToAgent, "883101": sm.StateCoverageNoConvenio} {
		search := specialSess(sm.StateSearchSlots, code)
		search.Context["patient_contract"] = "13"
		book := sleepBookingSess(code)
		book.Context["patient_contract"] = "13"
		searched, err := searchSlotsHandler(nil, nil, repo, fixedPrice{price: 0}, entityWithManual())(context.Background(), search, textM(""))
		if err != nil {
			t.Fatal(err)
		}
		booked, err := createAppointmentHandler(services.NewAppointmentService(&testutil.MockAppointmentRepo{}, nil), fixedPrice{price: 0},
			entityWithManual(), repo, &testutil.MockWaitingListCreator{}, &sleepClinic{})(context.Background(), book, textM(""))
		if err != nil {
			t.Fatal(err)
		}
		for step, res := range map[string]*sm.StateResult{"al buscar": searched, "al grabar": booked} {
			if res.NextState != want {
				t.Fatalf("%s %s: got %s, want %s", code, step, res.NextState, want)
			}
			if want != sm.StateEscalateToAgent {
				continue
			}
			assertEscalation(t, res, sm.EscalationReasonNoCoverage)
			if !strings.Contains(res.UpdateCtx["escalation_note"], "891704") {
				t.Errorf("%s: nota %q", step, res.UpdateCtx["escalation_note"])
			}
		}
	}
	// Si esa escalación no llega a un asesor, la cita que se reprogramaba se suelta.
	for _, state := range []string{sm.StateSearchSlots, sm.StateCreateAppointment} {
		r := escalationDiverted(state, sm.EscalationReasonNoCoverage, sm.NewResult(sm.StateMainMenu))
		if !slices.Contains(r.ClearCtx, "reschedule_appt_id") {
			t.Errorf("%s: el trámite debía soltarse", state)
		}
	}
}

// sleepClinic simula una noche: beds camas y cpap equipos ocupados, y las citas que se van creando.
type sleepClinic struct {
	mu         sync.Mutex
	beds, cpap int
	readErr    error
	mine       string // cita que ya ocupa una de esas camas
	night      time.Time
	created    []domain.CreateAppointmentInput
}

func (c *sleepClinic) VideoDayFull(context.Context, string, time.Time, string) (bool, error) {
	return false, errors.New("una noche de sueño no cuenta equipos de video")
}

func (c *sleepClinic) SleepNightFull(_ context.Context, code string, night time.Time, exclude string) (bool, error) {
	c.mu.Lock()
	c.night = night
	full := c.beds+len(c.created) >= services.SleepBeds || services.IsCPAP(code) && c.cpap >= services.SleepCPAP
	if exclude != "" && exclude == c.mine {
		full = false
	}
	c.mu.Unlock()
	time.Sleep(20 * time.Millisecond) // da tiempo a que la otra sesión lea lo mismo si no hay candado
	return full, c.readErr
}

// book confirma la cita de sess con la casilla de los dos estudios de sueño según marked.
func (c *sleepClinic) book(ctx context.Context, t *testing.T, sess *session.Session, marked ...string) *sm.StateResult {
	t.Helper()
	repo, _ := specialCatalog(marked...)
	repo.FindSubjectTypeForCupsFn = func(_ context.Context, code string) (int, error) {
		if code == "891704" || code == "891703" {
			return 13, nil
		}
		return 99, nil // una fila propia «-1» se ignora
	}
	apptRepo := &testutil.MockAppointmentRepo{
		CreateFn: func(_ context.Context, in domain.CreateAppointmentInput) (*domain.Appointment, error) {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.created = append(c.created, in)
			return &domain.Appointment{ID: "100"}, nil
		},
	}
	h := createAppointmentHandler(services.NewAppointmentService(apptRepo, nil), nil, nil, repo, &testutil.MockWaitingListCreator{}, c)
	res, err := h(ctx, sess, textM(""))
	if err != nil {
		t.Error(err)
	}
	return res
}

func sleepBookingSess(code string) *session.Session {
	slots := sampleSlots()
	slots[0].TimeSlot, slots[0].TimeDisplay = "202603201815", "6:15 PM"
	sess := specialSess(sm.StateCreateAppointment, code)
	sess.Context["available_slots_json"] = slotsJSON(slots)
	sess.Context["selected_slot_id"] = slotKey(&slots[0])
	sess.Context["patient_id"] = "PAT001"
	sess.Context["total_procedures"] = "1"
	return sess
}

// Se graba el código base, una vez y en un cupo, aunque la cita que se reprograma traiga otra cosa.
func TestCreateAppointment_SleepSavedWithBase(t *testing.T) {
	for _, code := range []string{"891704-1", "891704PED"} {
		sess := sleepBookingSess(code)
		sess.Context["espacios"] = "3"
		sess.Context["reschedule_appt_id"] = "APT-9"
		sess.Context["ocr_cups_json"] = `[{"cups_code":"` + code + `","quantity":2}]`
		clinic := &sleepClinic{}
		if res := clinic.book(context.Background(), t, sess, "891704"); res.NextState != sm.StateBookingSuccess {
			t.Fatalf("%s: got %s %v", code, res.NextState, res.UpdateCtx)
		}
		in := clinic.created[0]
		if in.Espacios != 1 || in.SubjectType != 13 || len(in.Procedures) != 1 ||
			in.Procedures[0].CupCode != "891704" || in.Procedures[0].Quantity != 1 {
			t.Errorf("%s: cita %+v", code, in)
		}
	}
}

// sleepNights lee las camas y los videos: noches vacías.
type sleepNights struct{}

func (sleepNights) FindSleepBookings(context.Context, time.Time, time.Time) ([]domain.SleepBooking, error) {
	return nil, nil
}

func (sleepNights) FindVideoBookings(context.Context, time.Time, time.Time) ([]domain.VideoBooking, error) {
	return nil, nil
}

// La lista trae una opción por noche, y «Ver más», las noches que faltan.
func TestSlotPages_SleepOnePerNight(t *testing.T) {
	var rows []domain.AvailableSlotRow
	first := time.Now().AddDate(0, 0, 2)
	for night := range 7 {
		for i := range 6 {
			rows = append(rows, domain.AvailableSlotRow{
				SlotTime:        time.Date(first.Year(), first.Month(), first.Day()+night, 18, 5*i, 0, 0, time.Local),
				DoctorDocument:  "1000000025",
				DoctorSiesaCode: "25", AgendaID: 1, DurationMin: 5, AgendaSede: 2,
			})
		}
	}
	repo, _ := specialCatalog("891704")
	repo.FindSubjectTypeForCupsFn = func(context.Context, string) (int, error) { return 13, nil }
	slotSvc := services.NewSlotService(repo, &testutil.MockScheduleRepo{
		FindAvailableSlotsFn: func(_ context.Context, _ int, after string, _ []int) ([]domain.AvailableSlotRow, error) {
			return slices.DeleteFunc(slices.Clone(rows), func(r domain.AvailableSlotRow) bool { return r.SlotTime.Format("2006-01-02") < after }), nil
		},
	})
	slotSvc.SetHolidaySource(func() config.BusinessHours {
		return config.DefaultBusinessHours().WithHolidays(map[string]bool{"2020-01-01": true})
	})
	slotSvc.SetSleepBookingSource(sleepNights{})
	slotSvc.SetVideoBookingSource(sleepNights{})
	m := sm.NewMachine()
	RegisterSlotHandlers(m, slotSvc, nil, repo, nil, nil, nil, nil, nil)

	sess := specialSess(sm.StateSearchSlots, "891704")
	step(t, m, sess, textM(""))
	seen := listedNights(t, sess)
	if len(seen) != 5 || !moreSlotsOffered(sess, 5) {
		t.Fatalf("primera página: %v", seen)
	}
	step(t, m, sess, textM("6")) // «Ver más horarios»
	more := listedNights(t, sess)
	if len(more) != 2 || moreSlotsOffered(sess, 2) {
		t.Fatalf("segunda página: %v", more)
	}
	all := slices.Concat(seen, more)
	if slices.Sort(all); len(slices.Compact(all)) != 7 {
		t.Fatalf("noches repetidas: %v", all)
	}
}

func listedNights(t *testing.T, sess *session.Session) []string {
	t.Helper()
	var slots []services.AvailableSlot
	if err := json.Unmarshal([]byte(sess.GetContext("available_slots_json")), &slots); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range slots {
		out = append(out, s.Date)
	}
	return out
}

func TestCreateAppointment_SleepCapacity(t *testing.T) {
	for name, c := range map[string]struct {
		clinic     *sleepClinic
		code       string
		reschedule string
		wantState  string
	}{
		"queda una cama":                 {clinic: &sleepClinic{beds: 7}, code: "891704", wantState: sm.StateBookingSuccess},
		"noche llena":                    {clinic: &sleepClinic{beds: 8}, code: "891704", wantState: sm.StateBookingFailed},
		"sin CPAP":                       {clinic: &sleepClinic{beds: 4, cpap: 2}, code: "891703", wantState: sm.StateBookingFailed},
		"sin CPAP, una polisomnografía":  {clinic: &sleepClinic{beds: 4, cpap: 2}, code: "891704", wantState: sm.StateBookingSuccess},
		"no se puede leer":               {clinic: &sleepClinic{readErr: errors.New("SIESA caída")}, code: "891704", wantState: sm.StateEscalateToAgent},
		"reprogramar en su noche llena":  {clinic: &sleepClinic{beds: 8, mine: "APT-9"}, code: "891704", reschedule: "APT-9", wantState: sm.StateBookingSuccess},
		"reprogramar a otra noche llena": {clinic: &sleepClinic{beds: 8}, code: "891704", reschedule: "APT-9", wantState: sm.StateBookingFailed},
	} {
		t.Run(name, func(t *testing.T) {
			sess := sleepBookingSess(c.code)
			if c.reschedule != "" {
				sess.Context["reschedule_appt_id"] = c.reschedule
			}
			res := c.clinic.book(context.Background(), t, sess, "891704", "891703")
			saved := len(c.clinic.created)
			if res.NextState != c.wantState || saved > 1 || (saved == 1) != (c.wantState == sm.StateBookingSuccess) {
				t.Fatalf("got %s %v con %d citas", res.NextState, res.UpdateCtx, saved)
			}
			switch c.wantState {
			case sm.StateBookingFailed:
				if got := res.UpdateCtx["booking_failure_reason"]; got != "slot_taken" {
					t.Errorf("motivo %q, want slot_taken", got)
				}
			case sm.StateEscalateToAgent:
				assertEscalation(t, res, sm.EscalationReasonSleepStudy)
			}
			if got := c.clinic.night.Format("2006-01-02"); got != "2026-03-20" {
				t.Errorf("noche comprobada: %s", got)
			}
		})
	}
}

// Dos pacientes confirman a la vez la última cama: solo uno queda con cita.
func TestCreateAppointment_SleepTwoSessionsOneBed(t *testing.T) {
	clinic := &sleepClinic{beds: services.SleepBeds - 1}
	states := make([]string, 2)
	var wg sync.WaitGroup
	for i := range states {
		wg.Go(func() {
			states[i] = clinic.book(context.Background(), t, sleepBookingSess("891704"), "891704").NextState
		})
	}
	wg.Wait()
	slices.Sort(states)
	if len(clinic.created) != 1 || !slices.Equal(states, []string{sm.StateBookingFailed, sm.StateBookingSuccess}) {
		t.Fatalf("%d citas, %v", len(clinic.created), states)
	}
}

// Con el servicio real: la lista se vio ayer y se confirma pasada la medianoche, así que la noche elegida ya es la
// de hoy; no se graba aunque haya camas. Sin servicio, un asesor.
func TestCreateAppointment_SleepTonightOrNoService(t *testing.T) {
	slotSvc := services.NewSlotService(nil, nil)
	slotSvc.SetSleepBookingSource(sleepNights{})
	slotSvc.SetVideoBookingSource(sleepNights{})
	var none *services.SlotService
	for name, c := range map[string]struct {
		capacity videoCapacity
		night    time.Time
		want     string
	}{
		"esta noche":   {slotSvc, time.Now(), sm.StateBookingFailed},
		"mañana":       {slotSvc, time.Now().AddDate(0, 0, 1), sm.StateBookingSuccess},
		"sin servicio": {none, time.Now().AddDate(0, 0, 1), sm.StateEscalateToAgent},
		"nil":          {nil, time.Now().AddDate(0, 0, 1), sm.StateEscalateToAgent},
	} {
		t.Run(name, func(t *testing.T) {
			slots := sampleSlots()
			slots[0].Date, slots[0].TimeSlot = c.night.Format("2006-01-02"), c.night.Format("20060102")+"1815"
			sess := sleepBookingSess("891704")
			sess.Context["available_slots_json"] = slotsJSON(slots)
			sess.Context["selected_slot_id"] = slotKey(&slots[0])
			repo, _ := specialCatalog("891704")
			saved := 0
			apptRepo := &testutil.MockAppointmentRepo{CreateFn: func(context.Context, domain.CreateAppointmentInput) (*domain.Appointment, error) {
				saved++
				return &domain.Appointment{ID: "100"}, nil
			}}
			res, err := createAppointmentHandler(services.NewAppointmentService(apptRepo, nil), nil, nil, repo,
				&testutil.MockWaitingListCreator{}, c.capacity)(context.Background(), sess, textM(""))
			if err != nil {
				t.Fatal(err)
			}
			if res.NextState != c.want || (saved == 1) != (c.want == sm.StateBookingSuccess) {
				t.Fatalf("got %s con %d citas, want %s", res.NextState, saved, c.want)
			}
		})
	}
}

// La espera de un estudio de sueño dura 90 días, lo dice el texto, y se guarda con el código base en un cupo; la de
// una resonancia, 30 y como siempre. En la inscripción automática y en la que acepta el paciente.
func TestWaitingListEntry_Sleep(t *testing.T) {
	paths := map[string]func(*session.Session, WaitingListCreator) (*sm.StateResult, error){
		"automática": func(s *session.Session, r WaitingListCreator) (*sm.StateResult, error) {
			return autoAddToWaitingList(context.Background(), s, r, "ESTUDIO")
		},
		"aceptada": func(s *session.Session, r WaitingListCreator) (*sm.StateResult, error) {
			return offerWaitingListHandler(r)(context.Background(), s, postbackM("wl_yes"))
		},
	}
	for code, want := range map[string]struct {
		cup            string
		days, espacios int
	}{"891704-1": {"891704", 90, 1}, "891703PED": {"891703", 90, 1}, "883101": {"883101", 30, 3}} {
		for path, run := range paths {
			t.Run(code+" "+path, func(t *testing.T) {
				var got *domain.WaitingListEntry
				repo := &testutil.MockWaitingListCreator{CreateFn: func(_ context.Context, e *domain.WaitingListEntry) error {
					got = e
					return nil
				}}
				sess := specialSess(sm.StateOfferWaitingList, code)
				sess.Context["patient_id"] = "PAT001"
				sess.Context["total_procedures"] = "1"
				sess.Context["espacios"] = "3"
				res, err := run(sess, repo)
				if err != nil || got == nil {
					t.Fatalf("sin entrada: %v", err)
				}
				if got.CupsCode != want.cup || got.Espacios != want.espacios || !citaCupsSet(got.ProceduresJSON)[want.cup] {
					t.Errorf("entrada: %s, %d cupos, %s", got.CupsCode, got.Espacios, got.ProceduresJSON)
				}
				if left := time.Until(got.ExpiresAt); left < time.Duration(want.days*24-2)*time.Hour || left > time.Duration(want.days*24+2)*time.Hour {
					t.Errorf("vence en %s, want %d días", left, want.days)
				}
				if text := resultText(res); !strings.Contains(text, fmt.Sprintf("válida por %d días", want.days)) {
					t.Errorf("texto: %s", text)
				}
			})
		}
	}
}
