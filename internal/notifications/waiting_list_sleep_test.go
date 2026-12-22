package notifications

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
	"github.com/neuro-bot/neuro-bot/internal/repository"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/testutil/fakenectar"
)

// sleepLab es la oferta y la espera de las camas del médico 25, con el servicio de cupos real.
type sleepLab struct {
	marked   []string // estudios con la casilla
	catalog  []string // CUPS del médico en el asunto 13
	nights   []sleepNight
	readErr  error
	waiting  []domain.WaitingListEntry // en FIFO
	notified []string
}

// sleepNight es una noche con seis cupos libres y esas camas y equipos de CPAP ya ocupados.
type sleepNight struct{ beds, cpap int }

func (l *sleepLab) date(i int) time.Time { return time.Now().AddDate(0, 0, i+2) }

func (l *sleepLab) FindSleepBookings(context.Context, time.Time, time.Time) ([]domain.SleepBooking, error) {
	var out []domain.SleepBooking
	for i, n := range l.nights {
		for b := range n.beds {
			out = append(out, domain.SleepBooking{AppointmentID: fmt.Sprintf("%d-%d", i, b), Date: l.date(i), CPAP: b < n.cpap})
		}
	}
	return out, l.readErr
}

func (l *sleepLab) FindVideoBookings(context.Context, time.Time, time.Time) ([]domain.VideoBooking, error) {
	return nil, nil
}

// labCatalog y labAgenda son el catálogo y la agenda de SIESA para el servicio de cupos (testutil no se puede usar
// aquí: importa este paquete).
type labCatalog struct {
	repository.ProcedureRepository
	l *sleepLab
}

func (c labCatalog) FindByCode(_ context.Context, code string) (*domain.Procedure, error) {
	return &domain.Procedure{Code: code, IsActive: true, BotSchedules: slices.Contains(c.l.marked, code)}, nil
}

func (labCatalog) FindSubjectTypeForCups(context.Context, string) (int, error) { return 13, nil }

func (labCatalog) FindMedicosForCups(context.Context, string) ([]int, error) { return []int{25}, nil }

type labAgenda struct {
	repository.ScheduleRepository
	l *sleepLab
}

func (a labAgenda) FindAvailableSlots(context.Context, int, string, []int) ([]domain.AvailableSlotRow, error) {
	var rows []domain.AvailableSlotRow
	for i := range a.l.nights {
		d := a.l.date(i)
		for s := range 6 {
			rows = append(rows, domain.AvailableSlotRow{
				SlotTime:       time.Date(d.Year(), d.Month(), d.Day(), 18, 5*s, 0, 0, time.UTC),
				DoctorDocument: "1000000025", DoctorSiesaCode: "25", AgendaID: 7, DurationMin: 5, AgendaSede: 2,
			})
		}
	}
	return rows, nil
}

func (l *sleepLab) manager(client *bird.Client) *NotificationManager {
	slotSvc := services.NewSlotService(labCatalog{l: l}, labAgenda{l: l})
	slotSvc.SetHolidaySource(func() config.BusinessHours {
		return config.DefaultBusinessHours().WithHolidays(map[string]bool{"2020-01-01": true})
	})
	slotSvc.SetSleepBookingSource(l)
	slotSvc.SetVideoBookingSource(l)

	in := func(codes ...string) []domain.WaitingListEntry {
		return slices.DeleteFunc(slices.Clone(l.waiting), func(e domain.WaitingListEntry) bool { return !slices.Contains(codes, e.CupsCode) })
	}
	mgr := NewNotificationManager(client, nil, &config.Config{BirdTemplateWaitingListProjectID: "proj-wl"})
	mgr.SetWaitingListCheckDeps(
		slotSvc, &mockFutureApptChecker{},
		&mockWLChecker{
			getWaitingFn: func(_ context.Context, code string, _ int) ([]domain.WaitingListEntry, error) { return in(code), nil },
			getWaitingInFn: func(_ context.Context, codes []string, _ int) ([]domain.WaitingListEntry, error) {
				return in(codes...), nil
			},
			markNotifiedFn: func(_ context.Context, id string) (bool, error) {
				l.notified = append(l.notified, id)
				return true, nil
			},
		},
		&mockAgendaResolver{fn: func(context.Context, int) ([]int, error) { return []int{13}, nil }},
		&mockCupsResolver{fn: func(context.Context, int, []int) ([]string, error) { return l.catalog, nil }},
	)
	return mgr
}

// Los dos caminos del aviso: la cama que se libera y la tarea diaria.
var sleepNoticePaths = map[string]func(*NotificationManager) int{
	"cupo liberado": func(m *NotificationManager) int { return m.CheckWaitingListForSlot(context.Background(), 25, 7) },
	"tarea diaria": func(m *NotificationManager) int {
		n, _ := m.CheckWaitingListForCupsInRun(context.Background(), "891703", "891704")
		return n
	},
}

func TestWaitingList_Sleep(t *testing.T) {
	both := []string{"891704", "891703"}
	cpap1, poly2, cpap3, poly4 := waitingFor("cpap1", "891703"), waitingFor("poly2", "891704"), waitingFor("cpap3", "891703"), waitingFor("poly4", "891704")
	threeSpaces := poly2
	threeSpaces.Espacios = 3 // la cita de un asesor que se canceló ocupaba tres cupos
	for name, c := range map[string]struct {
		marked  []string
		nights  []sleepNight
		readErr error
		waiting []domain.WaitingListEntry
		want    []string
	}{
		"una cama, tres esperan":     {marked: both, nights: []sleepNight{{beds: 7}}, waiting: []domain.WaitingListEntry{cpap1, poly2, cpap3}, want: []string{"cpap1"}},
		"dos camas y un CPAP":        {marked: both, nights: []sleepNight{{beds: 6, cpap: 1}}, waiting: []domain.WaitingListEntry{cpap1, cpap3, poly2, poly4}, want: []string{"cpap1", "poly2"}},
		"camas y ningún CPAP":        {marked: both, nights: []sleepNight{{beds: 4, cpap: 2}}, waiting: []domain.WaitingListEntry{cpap1, poly2, cpap3}, want: []string{"poly2"}},
		"tres noches con una cama":   {marked: both, nights: []sleepNight{{beds: 7}, {beds: 7}, {beds: 7}}, waiting: []domain.WaitingListEntry{poly2, cpap1, poly4}, want: []string{"poly2", "cpap1", "poly4"}},
		"noche llena":                {marked: both, nights: []sleepNight{{beds: 8}}, waiting: []domain.WaitingListEntry{poly2}},
		"ocupaba tres cupos":         {marked: both, nights: []sleepNight{{beds: 7}}, waiting: []domain.WaitingListEntry{threeSpaces}, want: []string{"poly2"}},
		"solo la casilla de CPAP":    {marked: []string{"891703"}, nights: []sleepNight{{beds: 7}}, waiting: []domain.WaitingListEntry{poly2, cpap1}, want: []string{"cpap1"}},
		"solo la de polisomnografía": {marked: []string{"891704"}, nights: []sleepNight{{beds: 7}}, waiting: []domain.WaitingListEntry{cpap1, poly2}, want: []string{"poly2"}},
		"ninguna casilla":            {nights: []sleepNight{{}}, waiting: []domain.WaitingListEntry{cpap1, poly2}},
		"no se sabe si hay cama":     {marked: both, nights: []sleepNight{{}}, readErr: errors.New("SIESA caída"), waiting: []domain.WaitingListEntry{cpap1, poly2}},
	} {
		for path, run := range sleepNoticePaths {
			for _, catalog := range [][]string{{"891704", "891703"}, {"891703", "891704"}} {
				t.Run(fmt.Sprintf("%s/%s/%v", name, path, catalog), func(t *testing.T) {
					l := &sleepLab{marked: c.marked, catalog: catalog, nights: c.nights, readErr: c.readErr, waiting: c.waiting}
					if n := run(l.manager(wlTestBird(t))); n != len(c.want) || !slices.Equal(l.notified, c.want) {
						t.Fatalf("avisó a %v (%d), want %v", l.notified, n, c.want)
					}
				})
			}
		}
	}
}

// Un aviso en duda pudo llegar: gasta la cama (y el CPAP) igual que uno entregado.
func TestWaitingList_SleepInDoubtUsesTheBed(t *testing.T) {
	for path, run := range sleepNoticePaths {
		t.Run(path, func(t *testing.T) {
			client := wlTestBird(t)
			client.SetNectar(&fakenectar.Bridge{OpenErr: nectar.ErrOpenInDoubt})
			l := &sleepLab{
				marked: []string{"891704", "891703"}, catalog: []string{"891704", "891703"}, nights: []sleepNight{{beds: 6, cpap: 1}},
				waiting: []domain.WaitingListEntry{waitingFor("cpap1", "891703"), waitingFor("cpap2", "891703"), waitingFor("poly3", "891704"), waitingFor("poly4", "891704")},
			}
			run(l.manager(client))
			if !slices.Equal(l.notified, []string{"cpap1", "poly3"}) {
				t.Fatalf("intentó %v", l.notified)
			}
		})
	}
}
