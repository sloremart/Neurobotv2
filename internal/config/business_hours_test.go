package config

import (
	"testing"
	"time"
)

// OpenDuration suma solo los minutos con el horario abierto (festivos cerrados): el reloj del
// «sin atender» de Bird y de los recordatorios al agente.
func TestBusinessHours_OpenDuration(t *testing.T) {
	bogota := time.FixedZone("America/Bogota", -5*3600)
	// 2026-11-30 es lunes; 2026-12-04 viernes, 2026-12-05 sábado, 2026-12-07 lunes.
	at := func(month time.Month, day, h, m int) time.Time {
		return time.Date(2026, month, day, h, m, 0, 0, bogota)
	}
	h := DefaultBusinessHours()
	for _, tc := range []struct {
		name     string
		hours    BusinessHours
		from, to time.Time
		want     time.Duration
	}{
		{"lunes, cierra a las 18:00", h, at(11, 30, 17, 0), at(11, 30, 18, 30), 60 * time.Minute},
		{"viernes a sábado", h, at(12, 4, 17, 30), at(12, 5, 8, 0), 90 * time.Minute},
		{"sábado a lunes", h, at(12, 5, 11, 0), at(12, 7, 8, 0), 120 * time.Minute},
		{"festivo", h.WithHolidays(map[string]bool{"2026-12-08": true}), at(12, 8, 7, 0), at(12, 8, 18, 0), 0},
		{"to antes de from", h, at(11, 30, 12, 0), at(11, 30, 9, 0), 0},
		{"to igual a from", h, at(11, 30, 12, 0), at(11, 30, 12, 0), 0},
		{"dentro de la jornada", h, at(11, 30, 9, 0), at(11, 30, 14, 0), 5 * time.Hour},
		{"cerrado toda la semana", BusinessHours{closed: true}, at(11, 30, 7, 0), at(12, 7, 7, 0), 0},
		{"ventanas que se pisan cuentan una vez", BusinessHours{windows: []businessWindow{
			{days: []time.Weekday{time.Monday}, start: 7 * 60, end: 12 * 60},
			{days: []time.Weekday{time.Monday}, start: 10 * 60, end: 14 * 60},
		}}, at(11, 30, 0, 0), at(12, 1, 0, 0), 7 * time.Hour},
	} {
		if got := tc.hours.OpenDuration(tc.from, tc.to); got != tc.want {
			t.Errorf("%s: OpenDuration(%v, %v) = %v, want %v", tc.name, tc.from, tc.to, got, tc.want)
		}
	}
}

func TestBusinessHours_HasHolidays(t *testing.T) {
	if (BusinessHours{}).HasHolidays() {
		t.Error("valor cero: want false")
	}
	if DefaultBusinessHours().HasHolidays() {
		t.Error("respaldo: want false")
	}
	if !DefaultBusinessHours().WithHolidays(map[string]bool{"2026-03-23": true}).HasHolidays() {
		t.Error("con un festivo: want true")
	}
	if DefaultBusinessHours().WithHolidays(map[string]bool{"2026-03-23": false}).HasHolidays() {
		t.Error("solo entradas en false: want false")
	}
}
