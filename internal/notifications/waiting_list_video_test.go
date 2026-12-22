package notifications

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/testutil/fakenectar"
)

// El EEG y el video comparten médico (24) y asunto (14) pero no la franja ni los equipos: un cupo liberado mide
// la capacidad de cada uno por separado, para que el video no deje sin aviso al EEG ni al revés.

// waitingClinic es la oferta y la espera de una agenda del médico 24.
type waitingClinic struct {
	catalog    []string       // CUPS del médico en el asunto 14
	slots      map[string]int // cupos libres por código base
	videoUnits int            // equipos de video libres
	beds       int            // camas libres esa noche
	videoErr   error
	waiting    []domain.WaitingListEntry // en FIFO
	notified   []string
	pools      [][]string // CUPS pedidos en cada corrida
}

// capacity cuenta los equipos y las camas del lunes 2027-03-01 con el servicio real.
func (c *waitingClinic) capacity() *services.SlotService {
	svc := services.NewSlotService(nil, nil)
	svc.SetHolidaySource(func() config.BusinessHours {
		return config.DefaultBusinessHours().WithHolidays(map[string]bool{"2020-01-01": true})
	})
	svc.SetVideoBookingSource(c)
	svc.SetSleepBookingSource(c)
	return svc
}

func (c *waitingClinic) FindVideoBookings(context.Context, time.Time, time.Time) ([]domain.VideoBooking, error) {
	monday := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	return slices.Repeat([]domain.VideoBooking{{Date: monday, Start: monday.Add(5 * time.Hour), Hours: 12}}, services.VideoEquipment-c.videoUnits), c.videoErr
}

func (c *waitingClinic) FindSleepBookings(context.Context, time.Time, time.Time) ([]domain.SleepBooking, error) {
	return slices.Repeat([]domain.SleepBooking{{Date: time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)}}, services.SleepBeds-c.beds), nil
}

func (c *waitingClinic) manager(client *bird.Client) *NotificationManager {
	mgr := NewNotificationManager(client, nil, &config.Config{BirdTemplateWaitingListProjectID: "proj-wl"})
	in := func(codes []string) []domain.WaitingListEntry {
		c.pools = append(c.pools, codes)
		var out []domain.WaitingListEntry
		for _, e := range c.waiting {
			if slices.Contains(codes, e.CupsCode) {
				out = append(out, e)
			}
		}
		return out
	}
	mgr.SetWaitingListCheckDeps(
		&mockSlotSearcher{
			getSlotsFn: func(_ context.Context, q services.SlotQuery) ([]services.AvailableSlot, error) {
				// Como el servicio: un video sin duración, o que el bot no agenda, no tiene cupos.
				if services.IsVideo(q.CupsCode) && !slices.Contains(services.BookableVideoHours(), services.VideoCodeHours(q.CupsCode)) {
					return nil, nil
				}
				var out []services.AvailableSlot
				for i := range c.slots[services.CatalogCode(q.CupsCode)] {
					out = append(out, services.AvailableSlot{
						DoctorSiesaCode: "24", AgendaID: 7, Date: "2027-03-01",
						TimeSlot: fmt.Sprintf("%s-%d", services.CatalogCode(q.CupsCode), i),
					})
				}
				return out, nil
			},
			videos: c.capacity(),
		},
		&mockFutureApptChecker{},
		&mockWLChecker{
			getWaitingFn: func(_ context.Context, code string, _ int) ([]domain.WaitingListEntry, error) {
				return in([]string{code}), nil
			},
			getWaitingInFn: func(_ context.Context, codes []string, _ int) ([]domain.WaitingListEntry, error) {
				return in(codes), nil
			},
			markNotifiedFn: func(_ context.Context, id string) (bool, error) {
				c.notified = append(c.notified, id)
				return true, nil
			},
		},
		&mockAgendaResolver{fn: func(context.Context, int) ([]int, error) { return []int{14}, nil }},
		&mockCupsResolver{fn: func(context.Context, int, []int) ([]string, error) { return c.catalog, nil }},
	)
	return mgr
}

func waitingFor(id, code string) domain.WaitingListEntry {
	return domain.WaitingListEntry{
		ID: id, PatientID: "P-" + id, CupsCode: code, CupsName: "ESTUDIO", Espacios: 1,
		PhoneNumber: "+5730055500" + fmt.Sprintf("%02d", len(id)*10+int(id[len(id)-1]%10)),
	}
}

// Review Focus 3.
func TestCheckWaitingListForSlot_EEGAndVideoFamilies(t *testing.T) {
	waiting := []domain.WaitingListEntry{waitingFor("video1", "891901-12"), waitingFor("eeg2", "891402")}
	for _, catalog := range [][]string{{"891402", "891901"}, {"891901", "891402"}} {
		for name, c := range map[string]struct {
			clinic waitingClinic
			want   []string
		}{
			"cupo de EEG":              {waitingClinic{slots: map[string]int{"891402": 1}, videoUnits: 6}, []string{"eeg2"}},
			"cupo de video":            {waitingClinic{slots: map[string]int{"891901": 1}, videoUnits: 1}, []string{"video1"}},
			"los dos":                  {waitingClinic{slots: map[string]int{"891402": 1, "891901": 1}, videoUnits: 1}, []string{"eeg2", "video1"}},
			"sin equipos":              {waitingClinic{slots: map[string]int{"891402": 1, "891901": 6}}, []string{"eeg2"}},
			"no se sabe si hay equipo": {waitingClinic{slots: map[string]int{"891402": 1, "891901": 6}, videoUnits: 6, videoErr: errors.New("SIESA caída")}, []string{"eeg2"}},
		} {
			t.Run(fmt.Sprintf("%s/%v", name, catalog), func(t *testing.T) {
				clinic := c.clinic
				clinic.catalog, clinic.waiting = catalog, waiting
				n := clinic.manager(wlTestBird(t)).CheckWaitingListForSlot(context.Background(), 24, 7)
				slices.Sort(clinic.notified)
				if n != len(c.want) || !slices.Equal(clinic.notified, c.want) {
					t.Fatalf("avisó a %v (%d), want %v", clinic.notified, n, c.want)
				}
			})
		}
	}
}

// Un equipo libre y seis cupos no son seis avisos: uno, al más antiguo de cualquier duración.
func TestWaitingList_OneFreeEquipmentOneNotice(t *testing.T) {
	newClinic := func() *waitingClinic {
		c := &waitingClinic{catalog: []string{"891402", "891901"}, slots: map[string]int{"891901": 6}, videoUnits: 1}
		for i, code := range []string{"891901-6", "891901-12", "891901-6", "891901-12", "891901-12", "891901-6"} {
			c.waiting = append(c.waiting, waitingFor(fmt.Sprintf("v%d", i+1), code))
		}
		return c
	}
	t.Run("cupo liberado", func(t *testing.T) {
		c := newClinic()
		if n := c.manager(wlTestBird(t)).CheckWaitingListForSlot(context.Background(), 24, 7); n != 1 || !slices.Equal(c.notified, []string{"v1"}) {
			t.Fatalf("avisó a %v (%d)", c.notified, n)
		}
	})
	t.Run("tarea diaria", func(t *testing.T) {
		c := newClinic()
		n, err := c.manager(wlTestBird(t)).CheckWaitingListForCupsInRun(context.Background(), "891901-12", "891901-6")
		if err != nil || n != 1 || !slices.Equal(c.notified, []string{"v1"}) {
			t.Fatalf("avisó a %v (%d, %v)", c.notified, n, err)
		}
		if want := [][]string{{"891901-12", "891901-6"}}; fmt.Sprint(c.pools) != fmt.Sprint(want) {
			t.Fatalf("una sola fila FIFO: %v", c.pools)
		}
	})
}

// Los de 24 h esperan en la misma fila, pero solo reciben aviso mientras quede cama; quien no cabe no gasta nada.
func TestWaitingList_DayLongVideo(t *testing.T) {
	long1, short2, long3, short4 := waitingFor("long1", "891901-24"), waitingFor("short2", "891901-12"), waitingFor("long3", "891901-24"), waitingFor("short4", "891901-6")
	long1.Espacios = 3 // la cita de un asesor que se canceló ocupaba tres cupos
	for name, c := range map[string]struct {
		slots, equipment, beds int
		want                   []string
	}{
		"una cama":              {6, 6, 1, []string{"long1", "short2", "short4"}},
		"noche llena":           {6, 6, 0, []string{"short2", "short4"}},
		"camas de sobra":        {6, 6, 8, []string{"long1", "short2", "long3", "short4"}},
		"un equipo":             {6, 1, 8, []string{"long1"}},
		"un equipo y sin camas": {6, 1, 0, []string{"short2"}},
		"dos cupos":             {2, 6, 8, []string{"long1", "short2"}},
	} {
		for path, run := range map[string]func(*NotificationManager) int{
			"cupo liberado": func(m *NotificationManager) int { return m.CheckWaitingListForSlot(context.Background(), 24, 7) },
			"tarea diaria": func(m *NotificationManager) int {
				n, _ := m.CheckWaitingListForCupsInRun(context.Background(), "891901-24", "891901-12", "891901-6")
				return n
			},
		} {
			clinic := &waitingClinic{
				catalog: []string{"891901"}, slots: map[string]int{"891901": c.slots}, videoUnits: c.equipment, beds: c.beds,
				waiting: []domain.WaitingListEntry{long1, short2, long3, short4},
			}
			if n := run(clinic.manager(wlTestBird(t))); n != len(c.want) || !slices.Equal(clinic.notified, c.want) {
				t.Errorf("%s/%s: avisó a %v (%d), want %v", name, path, clinic.notified, n, c.want)
			}
		}
	}
}

// Lo demás del médico sigue en una sola corrida FIFO con la capacidad de todos.
func TestCheckWaitingListForSlot_RestIsOneRun(t *testing.T) {
	c := &waitingClinic{
		catalog: []string{"883101", "883221", "883141"}, slots: map[string]int{"883101": 1},
		waiting: []domain.WaitingListEntry{waitingFor("rm1", "883221"), waitingFor("rm2", "883101")},
	}
	c.slots["883221"] = 1
	c.manager(wlTestBird(t)).CheckWaitingListForSlot(context.Background(), 24, 7)
	if want := [][]string{{"883101", "883221", "883141"}}; fmt.Sprint(c.pools) != fmt.Sprint(want) || !slices.Equal(c.notified, []string{"rm1"}) {
		t.Fatalf("corridas %v, avisó a %v", c.pools, c.notified)
	}
}

// Un error de configuración de Néctar fallaría igual en la familia siguiente: no se intenta.
func TestCheckWaitingListForSlot_ConfigErrorStopsFamilies(t *testing.T) {
	bridge := &fakenectar.Bridge{OpenErr: nectar.ErrUnauthorized}
	client := wlTestBird(t)
	client.SetNectar(bridge)
	c := &waitingClinic{
		catalog: []string{"891402", "891901"}, slots: map[string]int{"891402": 1, "891901": 1}, videoUnits: 1,
		waiting: []domain.WaitingListEntry{waitingFor("video1", "891901-12"), waitingFor("eeg2", "891402")},
	}
	c.manager(client).CheckWaitingListForSlot(context.Background(), 24, 7)
	if got := bridge.Opens(); len(got) != 1 || len(c.pools) != 1 {
		t.Fatalf("aperturas %v, corridas %v", got, c.pools)
	}
}

// El KPI de cupos recuperados cuenta liberaciones: un evento por cupo, con la suma de las familias.
func TestCheckWaitingListForSlot_OneSlotReleasedEvent(t *testing.T) {
	sink := &observability.CaptureSink{}
	stop := observability.StartCapture(sink)
	c := &waitingClinic{
		catalog: []string{"891402", "891901"}, slots: map[string]int{"891402": 1, "891901": 1}, videoUnits: 1,
		waiting: []domain.WaitingListEntry{waitingFor("video1", "891901-12"), waitingFor("eeg2", "891402")},
	}
	n := c.manager(wlTestBird(t)).CheckWaitingListForSlot(context.Background(), 24, 7)
	stop()
	if released := sink.CountStep("lista_espera", "slot_released"); n != 2 || released != 1 {
		t.Fatalf("avisos %d, eventos slot_released %d; want 2 y 1", n, released)
	}
}

// La dirección y la preparación de una cita de video confirmada salen de la fila base del catálogo.
func TestBuildConfirmationMessage_VideoUsesBaseRow(t *testing.T) {
	m := &NotificationManager{procRepo: prepFinder{
		"891901": {Address: "Calle 1 # 2-3", Preparation: "Venir con el cabello limpio", BotSchedules: true},
	}}
	appt := domain.Appointment{
		ID: "A1", Date: time.Date(2027, 3, 1, 0, 0, 0, 0, time.Local), TimeSlot: "202703010530",
		Procedures: []domain.AppointmentProcedure{{CupCode: "891901-12", CupName: "VIDEO 12 HORAS"}},
	}
	got := m.buildConfirmationMessage(context.Background(), &appt, []domain.Appointment{appt})
	for _, want := range []string{"Calle 1 # 2-3", "Venir con el cabello limpio", "30 minutos antes"} {
		if !strings.Contains(got, want) {
			t.Errorf("falta %q en:\n%s", want, got)
		}
	}
}
