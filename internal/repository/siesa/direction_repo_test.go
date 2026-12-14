package siesa

import (
	"database/sql"
	"strings"
	"testing"
	"time"
)

func TestWallClock(t *testing.T) {
	if got := wallClock(sql.NullTime{}); !got.IsZero() {
		t.Errorf("NULL debe ser tiempo cero: %v", got)
	}
	got := wallClock(sql.NullTime{Valid: true, Time: time.Date(2026, 10, 6, 22, 15, 0, 0, time.UTC)})
	if got.Location() != time.Local || got.Hour() != 22 || got.Minute() != 15 {
		t.Errorf("hora de pared en local: %v", got)
	}
}

// Las teleconsultas de neurología (sis_asunto 21 y 22) son consultas para la analítica (meta de consulta).
func TestConsultAsuntos(t *testing.T) {
	for _, a := range []string{"1", "7", "8", "9", "10", "11", "21", "22"} {
		found := false
		for _, c := range strings.Split(consultAsuntos, ",") {
			if strings.TrimSpace(c) == a {
				found = true
			}
		}
		if !found {
			t.Errorf("asunto %s debe ser consulta", a)
		}
	}
}
