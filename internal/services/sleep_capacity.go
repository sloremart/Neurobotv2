package services

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
)

const (
	// SleepBeds son las camas del laboratorio de sueño: nunca más pacientes en una noche.
	SleepBeds = 8
	// SleepCPAP son los equipos de CPAP por noche.
	SleepCPAP = 2

	// sleepDoctorCode es el cod_medi con el que SIESA agenda las camas: solo sus cupos son una cama.
	sleepDoctorCode = "25"

	// SleepWaitingDays es lo que dura una espera de sueño (la agenda está casi llena dos meses) y, por ser la más
	// larga, la cota dura de cualquier entrada de la lista.
	SleepWaitingDays   = 90
	defaultWaitingDays = 30
)

// WaitingListDays son los días que vale una inscripción en la lista de espera de ese CUPS.
func WaitingListDays(code string) int {
	if IsSleepStudy(code) {
		return SleepWaitingDays
	}
	return defaultWaitingDays
}

// SleepPlacesFree dice cuántos pacientes más caben una noche: las camas menos las citas de sueño y los videos que
// siguen conectados esa noche, porque su paciente duerme en una de ellas. Para un CPAP, además, sin pasar de los
// equipos libres. excludeApptID es la cita que se está moviendo, que no compite consigo misma.
func SleepPlacesFree(sleep []domain.SleepBooking, videos []domain.VideoBooking, night time.Time, cpap bool, excludeApptID string) int {
	day := civilDay(night)
	beds, equipment := SleepBeds, SleepCPAP
	for _, b := range sleep {
		if excludeApptID != "" && b.AppointmentID == excludeApptID || !civilDay(b.Date).Equal(day) {
			continue
		}
		beds--
		if b.CPAP {
			equipment--
		}
	}
	for _, v := range videos {
		if (excludeApptID == "" || v.AppointmentID != excludeApptID) && videoSpendsNight(v, day) {
			beds--
		}
	}
	if cpap {
		beds = min(beds, equipment)
	}
	return max(0, beds)
}

// videoSpendsNight dice si el video empezó ese día o antes y sigue conectado después de las 18:00. El que llega a la
// mañana siguiente no ocupa la cama de esta noche.
func videoSpendsNight(v domain.VideoBooking, day time.Time) bool {
	start := v.Start
	if start.IsZero() {
		start = civilDay(v.Date).Add(domain.VideoUnknownStartHour * time.Hour)
	}
	// Hora de pared, como day: SIESA no guarda zona.
	start = civilDay(start).Add(time.Duration(start.Hour())*time.Hour + time.Duration(start.Minute())*time.Minute)
	end := start.Add(time.Duration(v.Hours) * time.Hour)
	return start.Before(day.AddDate(0, 0, 1)) && end.After(day.Add(18*time.Hour))
}

// SleepBookingSource lee las citas de sueño entre dos fechas civiles, las dos incluidas (SIESA).
type SleepBookingSource interface {
	FindSleepBookings(ctx context.Context, from, to time.Time) ([]domain.SleepBooking, error)
}

// errNoSleepSource: no hay quién diga cuántas camas están ocupadas.
var errNoSleepSource = errors.New("sin lectura de las citas de sueño")

// SetSleepBookingSource fija la lectura de las citas de sueño. Sin ella, o sin la de los videos, no se ofrece ni se
// graba ninguna noche.
func (s *SlotService) SetSleepBookingSource(src SleepBookingSource) {
	s.sleepSource = src
}

// occupancy es lo que ocupa camas y equipos de video en un rango de días.
type occupancy struct {
	sleep    []domain.SleepBooking
	videos   []domain.VideoBooking
	holidays *config.BusinessHours // solo para los videos de 24 horas: sin ella no cabe ninguno
}

func (n *occupancy) placesFree(night time.Time, cpap bool, excludeApptID string) int {
	return SleepPlacesFree(n.sleep, n.videos, night, cpap, excludeApptID)
}

// sleepNightsFor lee las citas de sueño y los videos que pueden pasar esas noches. Sin caché, como videoBookingsFor.
func (s *SlotService) sleepNightsFor(ctx context.Context, from, to time.Time) (*occupancy, error) {
	if s == nil || s.sleepSource == nil {
		return nil, errNoSleepSource
	}
	videos, err := s.videoBookingsFor(ctx, from, to)
	if err != nil {
		return nil, err
	}
	sleep, err := s.sleepSource.FindSleepBookings(ctx, from, to)
	if err != nil {
		return nil, err
	}
	return &occupancy{sleep: sleep, videos: videos}, nil
}

// SleepNightFull dice si esa noche ya no recibe a otro paciente de ese estudio, sin contar excludeApptID (la cita que
// se mueve). Hoy y los días pasados cuentan como llenos: la lista pudo mostrarse antes de la medianoche. Con error no
// se sabe: quien graba no debe seguir.
func (s *SlotService) SleepNightFull(ctx context.Context, code string, night time.Time, excludeApptID string) (bool, error) {
	nights, err := s.sleepNightsFor(ctx, night, night)
	if err != nil {
		return false, err
	}
	return !civilDay(night).After(civilDay(time.Now())) || nights.placesFree(night, IsCPAP(code), excludeApptID) == 0, nil
}

// SleepFreeUnits dice cuántos pacientes de la lista de espera caben en las noches con cupo: camas y, de ellas, cuántas
// con equipo de CPAP. Por noche, lo que haya menos entre cupos y lugares libres. Un estudio sin su casilla no tiene
// cupos y no suma: con solo la de CPAP cuentan las noches que lo tienen libre.
func (s *SlotService) SleepFreeUnits(ctx context.Context) (beds, cpap int, err error) {
	type nightSlots struct {
		beds map[string]bool // cupos de cualquiera de los dos estudios, por SlotKey
		cpap int
	}
	free := map[time.Time]*nightSlots{}
	var first, last time.Time
	for _, code := range SleepStudyCodes() {
		slots, err := s.GetAvailableSlots(ctx, SlotQuery{CupsCode: code, AllSlots: true, MaxSlots: math.MaxInt})
		if err != nil {
			return 0, 0, err
		}
		for i := range slots {
			night, err := time.Parse("2006-01-02", slots[i].Date)
			if err != nil {
				return 0, 0, fmt.Errorf("fecha del cupo: %w", err)
			}
			if first.IsZero() || night.Before(first) {
				first = night
			}
			if night.After(last) {
				last = night
			}
			if free[night] == nil {
				free[night] = &nightSlots{beds: map[string]bool{}}
			}
			free[night].beds[SlotKey(&slots[i])] = true
			if IsCPAP(code) {
				free[night].cpap++
			}
		}
	}
	if len(free) == 0 {
		return 0, 0, nil
	}
	nights, err := s.sleepNightsFor(ctx, first, last)
	if err != nil {
		return 0, 0, err
	}
	for night, slots := range free {
		beds += min(len(slots.beds), nights.placesFree(night, false, ""))
		cpap += min(slots.cpap, nights.placesFree(night, true, ""))
	}
	return beds, cpap, nil
}
