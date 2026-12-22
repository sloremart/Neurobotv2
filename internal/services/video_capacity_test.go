package services

import (
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

// videoDay es una fecha de la semana del lunes 2027-03-01, con una hora que nunca debe importar.
func videoDay(offset, hour int) time.Time {
	return time.Date(2027, 3, 1+offset, hour, 30, 0, 0, time.UTC)
}

func TestVideosConnected(t *testing.T) {
	const mon, tue, wed, thu, fri = 0, 1, 2, 3, 4
	for _, c := range []struct {
		hours int
		want  []int // conectados de lunes a viernes si empieza el lunes
	}{
		{4, []int{1, 0, 0, 0, 0}},
		{12, []int{1, 0, 0, 0, 0}},
		{24, []int{1, 1, 0, 0, 0}},
		{48, []int{1, 1, 1, 0, 0}},
		{72, []int{1, 1, 1, 1, 0}},
	} {
		bookings := []domain.VideoBooking{{AppointmentID: "1", Date: videoDay(mon, 5), Hours: c.hours}}
		for _, day := range []int{mon, tue, wed, thu, fri} {
			for _, hour := range []int{0, 5, 23} {
				if got := VideosConnected(bookings, videoDay(day, hour), ""); got != c.want[day] {
					t.Errorf("%d h, día %d a las %d: got %d, want %d", c.hours, day, hour, got, c.want[day])
				}
			}
		}
		if got := VideosConnected(bookings, videoDay(-1, 5), ""); got != 0 {
			t.Errorf("%d h, el día antes: got %d", c.hours, got)
		}
	}
}

// Review Focus 2: el de 24 h del lunes sigue conectado la madrugada del martes y cuenta con los 5 que empiezan.
func TestVideosConnected_MultiDayPlusSameDay(t *testing.T) {
	bookings := []domain.VideoBooking{{AppointmentID: "0", Date: videoDay(0, 5), Hours: 24}}
	for _, id := range []string{"1", "2", "3", "4", "5"} {
		bookings = append(bookings, domain.VideoBooking{AppointmentID: id, Date: videoDay(1, 5), Hours: 12})
	}
	if got := VideosConnected(bookings, videoDay(1, 0), ""); got != VideoEquipment {
		t.Errorf("martes: got %d, want %d", got, VideoEquipment)
	}
	if got := VideosConnected(bookings, videoDay(1, 0), "3"); got != VideoEquipment-1 {
		t.Errorf("sin contar la cita que se mueve: got %d", got)
	}
}
