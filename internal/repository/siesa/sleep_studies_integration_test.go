//go:build integration

package siesa

import (
	"context"
	"testing"
	"time"
)

// TestSleepStudyCounts_Runs comprueba sobre la copia de SIESA que la consulta corre y que sus celdas son
// válidas (día 0-6, hora 0-23, al menos una cita). Requiere SIESA_DSN (ver openTestDB).
func TestSleepStudyCounts_Runs(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	to := time.Now().AddDate(0, 0, 1).Format("2006-01-02")
	from := time.Now().AddDate(0, 0, -90).Format("2006-01-02")
	rows, err := NewAnalyticsRepo(db, time.Minute).SleepStudyCounts(context.Background(), "1029987853", from, to)
	if err != nil {
		t.Fatalf("SleepStudyCounts: %v", err)
	}
	for _, r := range rows {
		if r.Weekday < 0 || r.Weekday > 6 || r.Hour < 0 || r.Hour > 23 || r.Citas < 1 {
			t.Errorf("celda inválida: %+v", r)
		}
	}
	t.Logf("%d celdas en %s..%s", len(rows), from, to)
}
