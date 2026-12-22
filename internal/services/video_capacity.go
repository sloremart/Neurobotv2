package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

// VideoEquipment son los equipos de videotelemetría de la clínica: nunca más videos conectados a la vez.
const VideoEquipment = 6

// VideosConnected cuenta los videos conectados un día: los que empiezan ese día y los de varios días que
// siguen, incluida la mañana en que terminan (el de 24 h del lunes ocupa su equipo el martes de madrugada,
// cuando llegan los del martes). Se cuenta por día civil: ninguna duración libera un equipo dentro de la
// misma franja de llegada. excludeApptID es la cita que se está moviendo, que no compite consigo misma.
func VideosConnected(bookings []domain.VideoBooking, day time.Time, excludeApptID string) int {
	d := civilDay(day)
	connected := 0
	for _, b := range bookings {
		if excludeApptID != "" && b.AppointmentID == excludeApptID {
			continue
		}
		start := civilDay(b.Date)
		if !d.Before(start) && !d.After(start.AddDate(0, 0, b.Hours/24)) {
			connected++
		}
	}
	return connected
}

// civilDay es la fecha de t sin hora ni zona, para comparar días.
func civilDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// videoLookbackDays son los días hacia atrás que hay que leer para saber quién sigue conectado un día: el
// video más largo dura 72 horas.
const videoLookbackDays = 3

// VideoBookingSource lee las videotelemetrías agendadas entre dos fechas civiles, las dos incluidas (SIESA).
type VideoBookingSource interface {
	FindVideoBookings(ctx context.Context, from, to time.Time) ([]domain.VideoBooking, error)
}

var (
	// errNoVideoSource: no hay quién diga cuántos equipos están ocupados.
	errNoVideoSource = errors.New("sin lectura de los videos agendados")
	// errNoHolidays: un video de 24 horas no puede empezar ni terminar en festivo, y no se sabe cuáles son.
	errNoHolidays = errors.New("sin lista de festivos")
)

// SetVideoBookingSource fija la lectura de los videos agendados. Sin ella no se ofrece ni se graba ninguno.
func (s *SlotService) SetVideoBookingSource(src VideoBookingSource) {
	s.videoSource = src
}

// videoBookingsFor lee los videos que pueden estar conectados entre dos días. Sin caché a propósito: al
// liberarse un cupo, o al chocar con un día lleno, un dato viejo perdería el aviso o repetiría el choque.
func (s *SlotService) videoBookingsFor(ctx context.Context, from, to time.Time) ([]domain.VideoBooking, error) {
	if s == nil || s.videoSource == nil {
		return nil, errNoVideoSource
	}
	return s.videoSource.FindVideoBookings(ctx, from.AddDate(0, 0, -videoLookbackDays), to)
}

// videoFits dice si un video de esas horas puede empezar ese día sin contar excludeApptID (la cita que se mueve):
// tiene que quedar un equipo. El de 24 horas lo ocupa hasta la mañana siguiente, cuando llegan los de ese día, y su
// paciente duerme en una cama: empieza de lunes a viernes, y no sale en festivo. Es la misma regla al buscar, al
// grabar y al repartir la lista de espera.
func (n *occupancy) videoFits(hours int, day time.Time, excludeApptID string) bool {
	if VideosConnected(n.videos, day, excludeApptID) >= VideoEquipment {
		return false
	}
	if hours < 24 {
		return true
	}
	out := day.AddDate(0, 0, 1)
	return day.Weekday() != time.Saturday && day.Weekday() != time.Sunday &&
		n.holidays != nil && !n.holidays.IsHoliday(day) && !n.holidays.IsHoliday(out) &&
		VideosConnected(n.videos, out, excludeApptID) < VideoEquipment &&
		n.placesFree(day, false, excludeApptID) > 0
}

// videoOccupancyFor lee lo que limita a un video de esas horas que empiece entre dos días: los equipos y, si es de
// 24 horas, también las camas y los festivos, hasta la mañana en que termina el último.
func (s *SlotService) videoOccupancyFor(ctx context.Context, hours int, from, to time.Time) (*occupancy, error) {
	if hours < 24 {
		videos, err := s.videoBookingsFor(ctx, from, to)
		return &occupancy{videos: videos}, err
	}
	if s == nil || s.holidaySource == nil {
		return nil, errNoHolidays
	}
	holidays := s.holidaySource()
	if !holidays.HasHolidays() {
		return nil, errNoHolidays
	}
	taken, err := s.sleepNightsFor(ctx, from, to.AddDate(0, 0, 1))
	if err != nil {
		return nil, err
	}
	taken.holidays = &holidays
	return taken, nil
}

// VideoDayFull dice si ese día ya no recibe otro video de la duración de code, sin contar excludeApptID (la cita que
// se mueve). Hoy y los días pasados cuentan como llenos, como en SleepNightFull. Con error no se sabe: quien graba no
// debe seguir.
func (s *SlotService) VideoDayFull(ctx context.Context, code string, day time.Time, excludeApptID string) (bool, error) {
	hours := VideoCodeHours(code)
	taken, err := s.videoOccupancyFor(ctx, hours, day, day)
	if err != nil {
		return false, err
	}
	return !civilDay(day).After(civilDay(time.Now())) || !taken.videoFits(hours, day, excludeApptID), nil
}

// VideoPlaces son los lugares de los días con cupo de video, para repartirlos entre los que esperan sin avisar a
// más de los que caben.
type VideoPlaces struct {
	taken *occupancy
	days  []time.Time // en orden
	slots map[time.Time]int
}

// VideoPlaces reúne los lugares de esos cupos. Sin saber cuántas camas hay, o sin festivos, no cabe ningún video de
// 24 horas, pero los demás siguen.
func (s *SlotService) VideoPlaces(ctx context.Context, slots []AvailableSlot) (*VideoPlaces, error) {
	p := &VideoPlaces{slots: map[time.Time]int{}}
	for _, slot := range slots {
		day, err := time.Parse("2006-01-02", slot.Date)
		if err != nil {
			return nil, fmt.Errorf("fecha del cupo: %w", err)
		}
		if p.slots[day] == 0 {
			p.days = append(p.days, day)
		}
		p.slots[day]++
	}
	if len(p.days) == 0 {
		return p, nil
	}
	slices.SortFunc(p.days, time.Time.Compare)
	first, last := p.days[0], p.days[len(p.days)-1]
	taken, err := s.videoOccupancyFor(ctx, 24, first, last)
	if err != nil {
		slog.Warn("video_day_long_capacity_unknown", "error", err)
		if taken, err = s.videoOccupancyFor(ctx, 0, first, last); err != nil {
			return nil, err
		}
	}
	p.taken = taken
	return p, nil
}

// Units dice cuántos videos cortos caben todavía: por día, lo que haya menos, cupos o equipos libres. Es la cota de
// cualquier duración: donde no cabe uno corto no cabe ninguno.
func (p *VideoPlaces) Units() int {
	units := 0
	for _, day := range p.days {
		units += min(p.slots[day], max(0, VideoEquipment-VideosConnected(p.taken.videos, day, "")))
	}
	return units
}

// firstDay es el primer día con cupo en que cabe un video de esas horas.
func (p *VideoPlaces) firstDay(hours int) (time.Time, bool) {
	for _, day := range p.days {
		if p.slots[day] > 0 && p.taken.videoFits(hours, day, "") {
			return day, true
		}
	}
	return time.Time{}, false
}

// Fits dice si todavía cabe un video de esas horas.
func (p *VideoPlaces) Fits(hours int) bool {
	_, ok := p.firstDay(hours)
	return ok
}

// Take ocupa el primer día en que cabe, como si ya estuviera agendado: su cupo, su equipo y, si es de 24 horas,
// también el del día siguiente y una cama.
func (p *VideoPlaces) Take(hours int) {
	day, ok := p.firstDay(hours)
	if !ok {
		return
	}
	p.slots[day]--
	p.taken.videos = append(p.taken.videos, domain.VideoBooking{Date: day, Start: day.Add(5 * time.Hour), Hours: hours})
}

// WaitingRuns reparte los CUPS en espera en las corridas de la lista de espera: los videos de cualquier duración
// juntos, porque compiten por los mismos equipos; los dos estudios de sueño también, por las mismas camas, y cada uno
// de los demás solo.
func WaitingRuns(codes []string) [][]string {
	var runs [][]string
	video, sleep := -1, -1
	join := func(run *int, code string) {
		if *run < 0 {
			*run = len(runs)
			runs = append(runs, nil)
		}
		runs[*run] = append(runs[*run], code)
	}
	for _, c := range codes {
		switch {
		case IsVideo(c):
			join(&video, c)
		case IsSleepStudy(c):
			join(&sleep, c)
		default:
			runs = append(runs, []string{c})
		}
	}
	return runs
}
