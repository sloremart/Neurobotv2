package services

import (
	"context"
	"errors"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

const (
	// SleepBeds son las camas del laboratorio de sueño: nunca más pacientes en una noche.
	SleepBeds = 8
	// SleepCPAP son los equipos de CPAP por noche.
	SleepCPAP = 2

	// sleepDoctorCode es el cod_medi con el que SIESA agenda las camas: solo sus cupos son una cama.
	sleepDoctorCode = "25"
)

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
		if videoSpendsNight(v, day) {
			beds--
		}
	}
	if cpap {
		beds = min(beds, equipment)
	}
	return max(0, beds)
}

// videoSpendsNight dice si el video sigue conectado en algún momento entre las 18:00 de ese día y las 6:00 del
// siguiente.
func videoSpendsNight(v domain.VideoBooking, day time.Time) bool {
	start := v.Start
	if start.IsZero() {
		start = civilDay(v.Date).Add(domain.VideoUnknownStartHour * time.Hour)
	}
	// Hora de pared, como day: SIESA no guarda zona.
	start = civilDay(start).Add(time.Duration(start.Hour())*time.Hour + time.Duration(start.Minute())*time.Minute)
	end := start.Add(time.Duration(v.Hours) * time.Hour)
	return start.Before(day.Add(30*time.Hour)) && end.After(day.Add(18*time.Hour))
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

// sleepNights es lo que ocupa camas en un rango de noches.
type sleepNights struct {
	sleep  []domain.SleepBooking
	videos []domain.VideoBooking
}

func (n *sleepNights) placesFree(night time.Time, cpap bool, excludeApptID string) int {
	return SleepPlacesFree(n.sleep, n.videos, night, cpap, excludeApptID)
}

// sleepNightsFor lee las citas de sueño y los videos que pueden pasar esas noches. Sin caché, como videoBookingsFor.
func (s *SlotService) sleepNightsFor(ctx context.Context, from, to time.Time) (*sleepNights, error) {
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
	return &sleepNights{sleep: sleep, videos: videos}, nil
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
