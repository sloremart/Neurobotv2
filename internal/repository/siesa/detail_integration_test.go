//go:build integration

package siesa

import (
	"context"
	"testing"
	"time"
)

// TestCitaOutcomes_Replica: las citas del período traen su resultado con la definición de NoShowByDay;
// las atendidas coinciden con un COUNT directo y ninguna es a la vez atendida y sin cerrar.
func TestCitaOutcomes_Replica(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	repo := NewAnalyticsRepo(db, time.Minute)

	rows, err := repo.CitaOutcomes(ctx, dirBot, "2026-10-01", "2026-11-01", "2026-11-29")
	if err != nil {
		t.Fatalf("CitaOutcomes: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("sin citas en el rango")
	}
	attended, bot := 0, 0
	for _, c := range rows {
		if c.Attended && c.Unclosed {
			t.Errorf("atendida y sin cerrar a la vez: %+v", c)
		}
		if c.PatientID == "" || c.Date == "" || c.ContractName == "" {
			t.Errorf("cita sin paciente, fecha o entidad: %+v", c)
		}
		if !c.Cancelled && c.Past && c.Attended {
			attended++
		}
		if c.Bot {
			bot++
		}
	}
	var direct int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM citas WITH (NOLOCK)
		WHERE estado = 'A' AND fecha >= '2026-10-01' AND fecha < '2026-11-01'`).Scan(&direct); err != nil {
		t.Fatal(err)
	}
	if attended != direct || bot == 0 {
		t.Errorf("atendidas %d (directo %d), del bot %d", attended, direct, bot)
	}

	none, err := repo.CitaOutcomes(ctx, "", "2026-10-01", "2026-10-08", "2026-11-29")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range none {
		if c.Bot {
			t.Fatalf("sin cédula ninguna cita es del bot: %+v", c)
		}
	}
}

// TestCitaPatientDates_Replica: paciente y fecha de citas sueltas (las de los avisos).
func TestCitaPatientDates_Replica(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	repo := NewAnalyticsRepo(db, time.Minute)

	rows, err := repo.CitaOutcomes(ctx, dirBot, "2026-10-01", "2026-10-03", "2026-11-29")
	if err != nil || len(rows) < 3 {
		t.Fatalf("necesito 3 citas: %d %v", len(rows), err)
	}
	ids := []string{rows[0].CitaID, rows[1].CitaID, rows[2].CitaID, "999999999"}
	got, err := repo.CitaPatientDates(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range rows[:3] {
		if pd := got[c.CitaID]; pd.PatientID != c.PatientID || pd.Date != c.Date {
			t.Errorf("cita %s: got %+v want %s %s", c.CitaID, pd, c.PatientID, c.Date)
		}
	}
	if _, ok := got["999999999"]; ok {
		t.Error("una cita inexistente no aparece")
	}
	if empty, err := repo.CitaPatientDates(ctx, nil); err != nil || len(empty) != 0 {
		t.Errorf("lista vacía: %v %v", empty, err)
	}
}
