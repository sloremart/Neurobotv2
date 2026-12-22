package services

import (
	"context"
	"errors"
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

// errNoVideoSource: no hay quién diga cuántos equipos están ocupados.
var errNoVideoSource = errors.New("sin lectura de los videos agendados")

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

// VideoDayFull dice si ese día ya tiene todos los equipos ocupados, sin contar excludeApptID (la cita que se
// mueve). Con error no se sabe: quien graba no debe seguir.
func (s *SlotService) VideoDayFull(ctx context.Context, day time.Time, excludeApptID string) (bool, error) {
	bookings, err := s.videoBookingsFor(ctx, day, day)
	if err != nil {
		return false, err
	}
	return VideosConnected(bookings, day, excludeApptID) >= VideoEquipment, nil
}
