//go:build integration

package siesa

import (
	"context"
	"testing"
	"time"
)

// TestFindVideoBookings_Runs comprueba sobre la copia de SIESA que la lectura corre, que trae una fila por
// cita y no canceladas, que incluye los dos extremos del rango y que cuadra con un conteo directo.
func TestFindVideoBookings_Runs(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	ctx := context.Background()

	// El día con más videos de la copia, y ese mismo día como rango de un solo día.
	var day time.Time
	var want int
	err := db.QueryRowContext(ctx, `
		SELECT TOP 1 CAST(c.fecha AS DATE), COUNT(DISTINCT c.id)
		FROM citas c JOIN citas_procedimientos cp ON cp.id_cita = c.id
		WHERE c.cod_medi = 24 AND cp.id_procedimiento LIKE '891901%' AND ISNULL(c.estado, '') <> 'C'
		GROUP BY CAST(c.fecha AS DATE) ORDER BY COUNT(DISTINCT c.id) DESC, 1`).Scan(&day, &want)
	if err != nil {
		t.Fatalf("buscar un día con videos: %v", err)
	}
	repo := NewScheduleRepo(db)
	got, err := repo.FindVideoBookings(ctx, day, day)
	if err != nil {
		t.Fatalf("FindVideoBookings: %v", err)
	}
	if len(got) != want {
		t.Fatalf("%s: got %d citas, want %d", day.Format("2006-01-02"), len(got), want)
	}
	seen := map[string]bool{}
	for _, b := range got {
		if seen[b.AppointmentID] || b.Hours < 4 || b.Hours > 72 || b.Date.Format("2006-01-02") != day.Format("2006-01-02") {
			t.Errorf("cita inválida o repetida: %+v", b)
		}
		seen[b.AppointmentID] = true
	}

	// El rango incluye el último día completo aunque llegue con hora.
	wide, err := repo.FindVideoBookings(ctx, day.AddDate(0, 0, -3), day.Add(3*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(wide) < want {
		t.Errorf("rango de 4 días: got %d, want al menos %d", len(wide), want)
	}
}
