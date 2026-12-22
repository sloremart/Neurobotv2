package services

import (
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
