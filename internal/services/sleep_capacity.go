package services

import (
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

const (
	// SleepBeds son las camas del laboratorio de sueño: nunca más pacientes en una noche.
	SleepBeds = 8
	// SleepCPAP son los equipos de CPAP por noche.
	SleepCPAP = 2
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
