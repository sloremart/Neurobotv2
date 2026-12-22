package siesa

import (
	"database/sql"
	"reflect"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

// La hora de un video es la de su cupo; si no tiene, la de la cita con su meridiano; ilegible, las 17:00.
func TestVideoStart(t *testing.T) {
	day := time.Date(2027, 3, 4, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		slot, clock, meridiem, want string
	}{
		{"2027-03-04 05:35", "05:00", "pm", "05:35"},
		{"", "05:30", "am", "05:30"},
		{"", " 5:30", "pm", "17:30"},
		{"", "17:30", "pm", "17:30"},
		{"", "12:00", "a.m.", "00:00"},
		{"", "12:15", "p.m.", "12:15"},
		{"", "05:30", "", "17:00"}, // sin a. m. ni p. m. puede ser el de la tarde
		{"", "", "am", "17:00"},
		{"", "530", "am", "17:00"},
		{"", "mañana", "", "17:00"},
	} {
		var slot sql.NullTime
		if c.slot != "" {
			at, _ := time.Parse("2006-01-02 15:04", c.slot)
			slot = sql.NullTime{Time: at, Valid: true}
		}
		if got := videoStart(day, slot, c.clock, c.meridiem).Format("2006-01-02 15:04"); got != "2027-03-04 "+c.want {
			t.Errorf("%+v: got %s", c, got)
		}
	}
}

// Una cita con varias filas es una cama, y conserva la marca de CPAP venga en la fila que venga.
func TestAddSleepBooking_OnePerAppointment(t *testing.T) {
	day := time.Date(2027, 3, 4, 0, 0, 0, 0, time.UTC)
	var got []domain.SleepBooking
	for _, row := range []struct{ id, cup string }{
		{"1", "891704"}, {"1", "891703-1"}, {"1", ""}, {"2", ""}, {"3", "891704-1"}, {"4", "891703"},
	} {
		got = addSleepBooking(got, row.id, day, row.cup)
	}
	want := []domain.SleepBooking{
		{AppointmentID: "1", Date: day, CPAP: true}, {AppointmentID: "2", Date: day}, {AppointmentID: "3", Date: day}, {AppointmentID: "4", Date: day, CPAP: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
