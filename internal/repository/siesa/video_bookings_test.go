package siesa

import (
	"reflect"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

func TestVideoBookedHours(t *testing.T) {
	for _, c := range []struct {
		code string
		qty  int
		want int
	}{
		{"891901-12", 1, 12},
		{"891901-72", 1, 72},
		{"891901", 6, 6},
		{"891901-1", 12, 12},
		// Sin duración legible se cuenta 24 h: puede sobrar un cupo, nunca faltar un equipo.
		{"891901", 1, 24},
		{"891901PED", 1, 24},
		{"891901-8", 1, 24},
		{"891901", 0, 24},
	} {
		if got := videoBookedHours(c.code, c.qty); got != c.want {
			t.Errorf("%s×%d: got %d, want %d", c.code, c.qty, got, c.want)
		}
	}
}

// Una cita con dos filas de video ocupa un solo equipo, el tiempo de la más larga.
func TestAddVideoBooking_OnePerAppointment(t *testing.T) {
	day := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	var got []domain.VideoBooking
	for _, b := range []domain.VideoBooking{
		{AppointmentID: "1", Date: day, Hours: 6},
		{AppointmentID: "1", Date: day, Hours: 24},
		{AppointmentID: "1", Date: day, Hours: 12},
		{AppointmentID: "2", Date: day, Hours: 4},
	} {
		got = addVideoBooking(got, b)
	}
	want := []domain.VideoBooking{{AppointmentID: "1", Date: day, Hours: 24}, {AppointmentID: "2", Date: day, Hours: 4}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
