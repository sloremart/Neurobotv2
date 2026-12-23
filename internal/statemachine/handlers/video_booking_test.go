package handlers

import (
	"context"
	"errors"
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

// videoClinic simula la agenda: used equipos ocupados ese día y las citas que se van creando.
type videoClinic struct {
	mu        sync.Mutex
	used      int
	readErr   error
	createErr error
	mine      string // cita que ya ocupa uno de esos equipos
	created   []domain.CreateAppointmentInput
	day       time.Time
}

func (c *videoClinic) VideoDayFull(_ context.Context, _ string, day time.Time, exclude string) (bool, error) {
	c.mu.Lock()
	n := c.used + len(c.created)
	c.day = day
	if exclude != "" && exclude == c.mine {
		n--
	}
	c.mu.Unlock()
	time.Sleep(20 * time.Millisecond) // da tiempo a que la otra sesión lea lo mismo si no hay candado
	return n >= services.VideoEquipment, c.readErr
}

func (c *videoClinic) book(ctx context.Context, t *testing.T, sess *session.Session, capacity videoCapacity) *sm.StateResult {
	t.Helper()
	repo, _ := specialCatalog("891901", "891402", "891704")
	repo.FindSubjectTypeForCupsFn = func(_ context.Context, code string) (int, error) {
		if code == "891901" || code == "891402" {
			return 14, nil
		}
		return 99, nil // una fila propia «-12» se ignora
	}
	apptRepo := &testutil.MockAppointmentRepo{
		CreateFn: func(_ context.Context, in domain.CreateAppointmentInput) (*domain.Appointment, error) {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.createErr != nil {
				return nil, c.createErr
			}
			c.created = append(c.created, in)
			return &domain.Appointment{ID: "100"}, nil
		},
	}
	h := createAppointmentHandler(services.NewAppointmentService(apptRepo, nil), nil, nil, repo, &testutil.MockWaitingListCreator{}, capacity)
	res, err := h(ctx, sess, textM(""))
	if err != nil {
		t.Error(err)
	}
	return res
}

func videoBookingSess(code string) *session.Session {
	slots := sampleSlots()
	slots[0].TimeSlot, slots[0].TimeDisplay = "202603200530", "5:30 AM"
	sess := specialSess(sm.StateCreateAppointment, code)
	sess.Context["available_slots_json"] = slotsJSON(slots)
	sess.Context["selected_slot_id"] = slotKey(&slots[0])
	sess.Context["patient_id"] = "PAT001"
	sess.Context["total_procedures"] = "1"
	return sess
}

func TestCreateAppointment_Video(t *testing.T) {
	for name, c := range map[string]struct {
		clinic     *videoClinic
		noCapacity bool
		reschedule string
		wantState  string
		wantSaved  int
	}{
		"hay equipo":                      {clinic: &videoClinic{used: 5}, wantState: sm.StateBookingSuccess, wantSaved: 1},
		"día lleno":                       {clinic: &videoClinic{used: 6}, wantState: sm.StateBookingFailed},
		"no se puede leer":                {clinic: &videoClinic{readErr: errors.New("SIESA caída")}, wantState: sm.StateEscalateToAgent},
		"sin quién cuente":                {clinic: &videoClinic{}, noCapacity: true, wantState: sm.StateEscalateToAgent},
		"reprogramar en un día lleno":     {clinic: &videoClinic{used: 6, mine: "APT-9"}, reschedule: "APT-9", wantState: sm.StateBookingSuccess, wantSaved: 1},
		"reprogramar a otro día ya lleno": {clinic: &videoClinic{used: 6}, reschedule: "APT-9", wantState: sm.StateBookingFailed},
	} {
		t.Run(name, func(t *testing.T) {
			sess := videoBookingSess("891901-12")
			sess.Context["espacios"] = "2" // la cita que se movía ocupaba dos cupos
			if c.reschedule != "" {
				sess.Context["reschedule_appt_id"] = c.reschedule
			}
			var capacity videoCapacity = c.clinic
			if c.noCapacity {
				capacity = nil
			}
			res := c.clinic.book(context.Background(), t, sess, capacity)
			if res.NextState != c.wantState || len(c.clinic.created) != c.wantSaved {
				t.Fatalf("got %s %v con %d citas", res.NextState, res.UpdateCtx, len(c.clinic.created))
			}
			switch c.wantState {
			case sm.StateBookingFailed:
				if got := res.UpdateCtx["booking_failure_reason"]; got != "slot_taken" {
					t.Errorf("motivo %q, want slot_taken", got)
				}
			case sm.StateEscalateToAgent:
				if got := res.UpdateCtx[sm.CtxEscalationReason]; got != sm.EscalationReasonSleepStudy {
					t.Errorf("motivo %q", got)
				}
			case sm.StateBookingSuccess:
				in := c.clinic.created[0]
				if in.Espacios != 1 || in.SubjectType != 14 || len(in.Procedures) != 1 ||
					in.Procedures[0].CupCode != "891901-12" || in.Procedures[0].Quantity != 1 {
					t.Errorf("cita: %+v", in)
				}
				if got := c.clinic.day.Format("2006-01-02"); got != "2026-03-20" {
					t.Errorf("día comprobado: %s", got)
				}
			}
		})
	}
}

// Dos pacientes confirman a la vez el último equipo: solo uno queda con cita.
func TestCreateAppointment_VideoTwoSessionsOneEquipment(t *testing.T) {
	clinic := &videoClinic{used: services.VideoEquipment - 1}
	states := make([]string, 2)
	var wg sync.WaitGroup
	for i := range states {
		wg.Go(func() {
			states[i] = clinic.book(context.Background(), t, videoBookingSess("891901-6"), clinic).NextState
		})
	}
	wg.Wait()
	slices.Sort(states)
	if len(clinic.created) != 1 || !slices.Equal(states, []string{sm.StateBookingFailed, sm.StateBookingSuccess}) {
		t.Fatalf("%d citas, %v", len(clinic.created), states)
	}
}

// oneBedLab es un día con siete pacientes de sueño: queda una cama. Los videos grabados cuentan como en SIESA.
type oneBedLab struct {
	*videoClinic
	day time.Time
}

func (l oneBedLab) FindSleepBookings(context.Context, time.Time, time.Time) ([]domain.SleepBooking, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := services.SleepBeds - 1
	for _, in := range l.created {
		if services.IsSleepStudy(in.Procedures[0].CupCode) {
			n++
		}
	}
	time.Sleep(20 * time.Millisecond) // da tiempo a que la otra sesión lea lo mismo si no hay candado
	return slices.Repeat([]domain.SleepBooking{{Date: l.day}}, n), nil
}

func (l oneBedLab) FindVideoBookings(context.Context, time.Time, time.Time) ([]domain.VideoBooking, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []domain.VideoBooking
	for _, in := range l.created {
		if hours := services.VideoCodeHours(in.Procedures[0].CupCode); hours > 0 {
			out = append(out, domain.VideoBooking{Date: in.Date, Start: in.Date.Add(5 * time.Hour), Hours: hours})
		}
	}
	return out, nil
}

// La última cama de la noche la quieren a la vez dos videos de 24 h, o uno y un paciente de sueño: solo entra uno. El
// de 12 h no la necesita.
func TestCreateAppointment_DayLongVideoLastBed(t *testing.T) {
	day := time.Now().AddDate(0, 0, 7)
	for day.Weekday() != time.Wednesday {
		day = day.AddDate(0, 0, 1)
	}
	date := day.Format("2006-01-02")
	day, _ = time.Parse("2006-01-02", date)
	for second, saved := range map[string]int{"891901-24": 1, "891704": 1, "891901-12": 2} {
		lab := oneBedLab{videoClinic: &videoClinic{}, day: day}
		svc := services.NewSlotService(nil, nil)
		svc.SetHolidaySource(func() config.BusinessHours {
			return config.DefaultBusinessHours().WithHolidays(map[string]bool{"2020-01-01": true})
		})
		svc.SetSleepBookingSource(lab)
		svc.SetVideoBookingSource(lab)
		var wg sync.WaitGroup
		for _, code := range []string{"891901-24", second} {
			sess := videoBookingSess(code)
			slots := sampleSlots()
			slots[0].Date, slots[0].TimeSlot = date, strings.ReplaceAll(date, "-", "")+"0530"
			sess.Context["available_slots_json"] = slotsJSON(slots)
			sess.Context["selected_slot_id"] = slotKey(&slots[0])
			wg.Go(func() { lab.book(context.Background(), t, sess, svc) })
		}
		wg.Wait()
		if len(lab.created) != saved {
			t.Errorf("24 h y %s: %d citas, want %d", second, len(lab.created), saved)
		}
		for _, in := range lab.created {
			if p := in.Procedures[0]; p.Quantity != 1 || in.Espacios != 1 {
				t.Errorf("cita: %+v", in)
			}
		}
	}
}

// Con otra grabación en curso, esperar más que el plazo del turno es «horario tomado», no un turno colgado;
// un EEG no espera a nadie.
func TestCreateAppointment_VideoLock(t *testing.T) {
	videoBookingLock <- struct{}{}
	defer func() { <-videoBookingLock }()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	clinic := &videoClinic{}
	if res := clinic.book(ctx, t, videoBookingSess("891901-12"), clinic); res.UpdateCtx["booking_failure_reason"] != "slot_taken" || len(clinic.created) != 0 {
		t.Fatalf("got %s %v", res.NextState, res.UpdateCtx)
	}
	if res := clinic.book(context.Background(), t, videoBookingSess("891402"), nil); res.NextState != sm.StateBookingSuccess {
		t.Fatalf("EEG: got %s", res.NextState)
	}
}

// Sin SlotService (arranques parciales) quien registra pasa un puntero nil: tampoco se graba a ciegas.
func TestCreateAppointment_VideoNilSlotService_Escalates(t *testing.T) {
	var none *services.SlotService
	clinic := &videoClinic{}
	res := clinic.book(context.Background(), t, videoBookingSess("891901-12"), none)
	if res.NextState != sm.StateEscalateToAgent || !strings.Contains(firstText(t, res), "agente") || len(clinic.created) != 0 {
		t.Fatalf("got %s %v", res.NextState, res.UpdateCtx)
	}
}

// Review Focus 6: si SIESA no tiene la variante con horas, un asesor; no «intenta más tarde».
func TestCreateAppointment_VideoNotStorable_Escalates(t *testing.T) {
	// Como lo devuelve el repo: envuelto, y aquí con un plazo vencido por causa.
	clinic := &videoClinic{createErr: errors.Join(domain.ErrVideoNotStorable, context.DeadlineExceeded)}
	res := clinic.book(context.Background(), t, videoBookingSess("891901-12"), clinic)
	if res.NextState != sm.StateEscalateToAgent || res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonSleepStudy {
		t.Fatalf("got %s %v", res.NextState, res.UpdateCtx)
	}
}

// Un paciente tiene una sola espera de video: la misma duración ya está cubierta y otra reemplaza a la vieja.
func TestWaitingListDedup_Video(t *testing.T) {
	repo := &testutil.MockWaitingListCreator{
		GetActiveByPatientFn: func(context.Context, string) ([]domain.WaitingListEntry, error) {
			return []domain.WaitingListEntry{{ID: "vieja", CupsCode: "891901-12"}, {ID: "eeg", CupsCode: "891402"}}, nil
		},
	}
	if dup, _ := waitingListDedup(context.Background(), repo, "PAT001", map[string]bool{"891901-12": true}); !dup {
		t.Error("la misma duración es duplicada")
	}
	dup, superseded := waitingListDedup(context.Background(), repo, "PAT001", map[string]bool{"891901-6": true})
	if dup || !slices.Equal(superseded, []string{"vieja"}) {
		t.Errorf("otra duración reemplaza: dup=%v %v", dup, superseded)
	}
}
