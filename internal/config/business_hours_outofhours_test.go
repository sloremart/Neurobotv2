package config

import (
	"testing"
	"time"
)

// OutOfHours es el criterio «pedida fuera de horario» del panel de dirección: sin fecha o con el horario
// cerrado toda la semana no se puede afirmar, así que es false (no infla «sin el bot»).
func TestOutOfHours(t *testing.T) {
	b := DefaultBusinessHours()
	night := time.Date(2026, 10, 6, 23, 0, 0, 0, time.Local) // martes
	noon := time.Date(2026, 10, 6, 11, 0, 0, 0, time.Local)
	if !b.OutOfHours(night) || b.OutOfHours(noon) {
		t.Errorf("horario de siempre: noche=%v mediodía=%v", b.OutOfHours(night), b.OutOfHours(noon))
	}
	if b.OutOfHours(time.Time{}) {
		t.Error("sin fecha no es fuera de horario")
	}
	if (BusinessHours{closed: true}).OutOfHours(night) {
		t.Error("con la semana cerrada no se afirma fuera de horario")
	}
}
