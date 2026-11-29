package siesa

import (
	"database/sql"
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
