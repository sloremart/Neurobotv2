//go:build integration

package siesa

import (
	"context"
	"testing"
	"time"
)

// TestFindSleepBookings_Runs comprueba sobre la copia de SIESA que la lectura corre, que trae una fila por cita
// no cancelada (también las que no tienen procedimiento) y que las de CPAP cuadran con un conteo directo.
func TestFindSleepBookings_Runs(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	ctx := context.Background()

	var day time.Time
	var want, wantCPAP int
	err := db.QueryRowContext(ctx, `
		SELECT TOP 1 CAST(c.fecha AS DATE), COUNT(DISTINCT c.id),
		       COUNT(DISTINCT CASE WHEN cp.id_procedimiento LIKE '891703%' THEN c.id END)
		FROM citas c LEFT JOIN citas_procedimientos cp ON cp.id_cita = c.id
		WHERE c.cod_medi = 25 AND ISNULL(c.estado, '') <> 'C'
		GROUP BY CAST(c.fecha AS DATE) ORDER BY COUNT(DISTINCT c.id) DESC, 1`).Scan(&day, &want, &wantCPAP)
	if err != nil {
		t.Fatalf("buscar una noche con citas: %v", err)
	}
	got, err := NewScheduleRepo(db).FindSleepBookings(ctx, day, day)
	if err != nil {
		t.Fatalf("FindSleepBookings: %v", err)
	}
	seen := map[string]bool{}
	cpap := 0
	for _, b := range got {
		if seen[b.AppointmentID] || b.Date.Format("2006-01-02") != day.Format("2006-01-02") {
			t.Errorf("cita inválida o repetida: %+v", b)
		}
		seen[b.AppointmentID] = true
		if b.CPAP {
			cpap++
		}
	}
	if len(got) != want || cpap != wantCPAP {
		t.Fatalf("%s: got %d citas y %d CPAP, want %d y %d", day.Format("2006-01-02"), len(got), cpap, want, wantCPAP)
	}
}

// TestFindVideoBookings_Start: con cupo asignado, la hora de inicio es la de ese cupo; siempre trae una.
func TestFindVideoBookings_Start(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	ctx := context.Background()

	var id string
	var day, start time.Time
	err := db.QueryRowContext(ctx, `
		SELECT TOP 1 CAST(c.id AS VARCHAR(20)), CAST(c.fecha AS DATE), MIN(pmd.Fecha)
		FROM citas c
		JOIN citas_procedimientos cp ON cp.id_cita = c.id
		JOIN programacion_medico_detalle pmd ON pmd.IdCita = c.id
		WHERE c.cod_medi = 24 AND cp.id_procedimiento LIKE '891901%' AND ISNULL(c.estado, '') <> 'C'
		GROUP BY c.id, c.fecha ORDER BY c.id DESC`).Scan(&id, &day, &start)
	if err != nil {
		t.Fatalf("buscar un video con cupo: %v", err)
	}
	got, err := NewScheduleRepo(db).FindVideoBookings(ctx, day, day)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, b := range got {
		if b.Start.IsZero() {
			t.Errorf("sin hora de inicio: %+v", b)
		}
		if b.AppointmentID == id {
			found = true
			if b.Start.Format("2006-01-02 15:04") != start.Format("2006-01-02 15:04") {
				t.Errorf("inicio: got %s, want %s", b.Start, start)
			}
		}
	}
	if !found {
		t.Fatalf("falta la cita %s", id)
	}
}
