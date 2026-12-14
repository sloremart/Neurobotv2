//go:build integration

package siesa

import (
	"context"
	"sort"
	"testing"
	"time"
)

// Rango de la réplica con citas atendidas (la copia llega hasta finales de noviembre de 2026).
const dirFrom, dirTo, dirBot = "2026-10-01", "2026-11-01", "1029987853"

// TestCitaValues_Replica comprueba sobre la copia de SIESA que hay citas atendidas con asunto, que las
// consultas con tarifa tienen valor y que las pendientes no son de días pasados.
func TestCitaValues_Replica(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	today := time.Now().Format("2006-01-02")

	vals, err := NewAnalyticsRepo(db, time.Minute).CitaValues(ctx, dirBot, dirFrom, dirTo, today)
	if err != nil {
		t.Fatalf("CitaValues: %v", err)
	}
	if len(vals) == 0 {
		t.Fatal("sin citas atendidas en el rango de la réplica")
	}
	attended, priced, bot := 0, 0, 0
	for _, v := range vals {
		if !v.Attended {
			t.Errorf("rango pasado no debe traer pendientes: %+v", v)
		}
		if v.Asunto <= 0 {
			t.Errorf("cita sin asunto: %+v", v)
		}
		if v.Priced && v.Value <= 0 {
			t.Errorf("con tarifa pero valor 0: %+v", v)
		}
		if v.CitaID == "" || v.RequestedAt.IsZero() {
			t.Errorf("cita sin id o sin fecha de solicitud: %+v", v)
		}
		attended++
		if v.Priced {
			priced++
		}
		if v.Bot {
			bot++
		}
	}
	var direct int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM citas WITH (NOLOCK)
		WHERE estado = 'A' AND fecha >= @p1 AND fecha < @p2`, dirFrom, dirTo).Scan(&direct); err != nil {
		t.Fatal(err)
	}
	if attended != direct {
		t.Errorf("atendidas: CitaValues=%d, COUNT directo=%d", attended, direct)
	}
	if priced == 0 || bot == 0 {
		t.Errorf("se esperaban citas con tarifa (%d) y del bot (%d)", priced, bot)
	}
}

// TestCitaValues_ConsultZeroValueFallsBackToTariff: una consulta atendida guardada con Valor 0 toma la
// tarifa de su contrato si la tiene.
func TestCitaValues_ConsultZeroValueFallsBackToTariff(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	var id, from string
	err := db.QueryRowContext(ctx, `
		SELECT TOP 1 CAST(c.id AS VARCHAR(20)), CONVERT(VARCHAR(10), c.fecha, 23)
		FROM citas c WITH (NOLOCK)
		JOIN citas_procedimientos_asuntos cpa WITH (NOLOCK) ON cpa.IdCita = c.id
		JOIN contratos ct WITH (NOLOCK) ON ct.codigo = TRY_CAST(c.contrato AS BIGINT)
		JOIN AsuntoPctos ap WITH (NOLOCK) ON ap.Asunto = c.asunto
		JOIN sis_proc_precios spp WITH (NOLOCK)
		  ON spp.Cod_manual = ct.manual AND spp.Codigo_proc = ap.CodProcedimiento AND spp.Tipo_proc = '256'
		WHERE c.estado = 'A' AND c.asunto IN (1,7,8,9,10,11) AND ISNULL(cpa.Valor, 0) = 0 AND spp.Precio > 0
		ORDER BY c.fecha DESC`).Scan(&id, &from)
	if err != nil {
		t.Skipf("la réplica no tiene una consulta atendida con Valor 0 y tarifa: %v", err)
	}
	d, _ := time.Parse("2006-01-02", from)
	to := d.AddDate(0, 0, 1).Format("2006-01-02")

	vals, err := NewAnalyticsRepo(db, time.Minute).CitaValues(ctx, "", from, to, "2000-01-01")
	if err != nil {
		t.Fatalf("CitaValues: %v", err)
	}
	for _, v := range vals {
		if v.CitaID == id {
			if !v.Priced || v.Value <= 0 {
				t.Errorf("consulta con Valor 0 debía tomar la tarifa: %+v", v)
			}
			return
		}
	}
	t.Fatalf("la cita %s no salió en CitaValues", id)
}

// TestPeriodOccupancy_Replica: ocupados ≥ ocupados del bot; sin cédula nada es del bot; asuntos ordenados.
func TestPeriodOccupancy_Replica(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	repo := NewAnalyticsRepo(db, time.Minute)

	occ, err := repo.PeriodOccupancy(ctx, dirBot, dirFrom, dirTo)
	if err != nil {
		t.Fatalf("PeriodOccupancy: %v", err)
	}
	total, totalBot, free := 0, 0, 0
	for _, o := range occ.Occupied {
		if o.OccupiedBot > o.Occupied {
			t.Errorf("más ocupados del bot que ocupados: %+v", o)
		}
		total += o.Occupied
		totalBot += o.OccupiedBot
	}
	for _, f := range occ.Free {
		if !sort.IntsAreSorted(f.Asuntos) {
			t.Errorf("asuntos sin ordenar: %+v", f)
		}
		free += f.Free
	}
	if total == 0 || totalBot == 0 || free == 0 {
		t.Errorf("se esperaban ocupados (%d), del bot (%d) y libres (%d)", total, totalBot, free)
	}

	none, err := repo.PeriodOccupancy(ctx, "", dirFrom, dirTo)
	if err != nil {
		t.Fatalf("PeriodOccupancy sin cédula: %v", err)
	}
	for _, o := range none.Occupied {
		if o.OccupiedBot != 0 {
			t.Errorf("sin cédula nada es del bot: %+v", o)
		}
	}
}

// TestDirection_QuarterWithinBudget: lo que el endpoint del panel lee de SIESA para 92 días (sin caché)
// cabe en el plazo de las consultas analíticas, y las pendientes que trae CitaValues son solo del bot.
func TestDirection_QuarterWithinBudget(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	repo := NewAnalyticsRepo(db, time.Nanosecond) // sin caché
	from, to, today := "2026-09-01", "2026-12-02", "2026-11-01"

	start := time.Now()
	vals, err := repo.CitaValues(ctx, dirBot, from, to, today)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.PeriodOccupancy(ctx, dirBot, from, to); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.SlotRecovery(ctx, from, to); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	t.Logf("92 días: %d citas en %s", len(vals), elapsed)
	if elapsed > 8*time.Second {
		t.Errorf("92 días tardó %s; el endpoint tiene 10 s para todo", elapsed)
	}
	for _, v := range vals {
		if !v.Attended && !v.Bot {
			t.Fatalf("pendiente de un asesor no debía traerse: %+v", v)
		}
	}
}
