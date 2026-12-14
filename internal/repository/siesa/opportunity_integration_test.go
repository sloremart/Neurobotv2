//go:build integration

package siesa

import (
	"context"
	"testing"
	"time"
)

// TestOpportunityHistogram_Invariants comprueba sobre la copia de SIESA que los dos histogramas cuentan
// las mismas citas, que no hay esperas negativas y que el total coincide con un COUNT directo.
// Requiere SIESA_DSN (ver openTestDB).
func TestOpportunityHistogram_Invariants(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	to := time.Now().AddDate(0, 0, 1).Format("2006-01-02")
	from := time.Now().AddDate(0, 0, -30).Format("2006-01-02")

	data, err := NewAnalyticsRepo(db, time.Minute).OpportunityHistogram(ctx, "1029987853", from, to)
	if err != nil {
		t.Fatalf("OpportunityHistogram: %v", err)
	}
	sumAsunto, sumContract := 0, 0
	for _, a := range data.ByAsunto {
		if a.Days < 0 {
			t.Errorf("espera negativa por asunto: %+v", a)
		}
		sumAsunto += a.Count
	}
	for _, c := range data.ByContract {
		if c.Days < 0 {
			t.Errorf("espera negativa por contrato: %+v", c)
		}
		if c.Name == "" {
			t.Errorf("contrato sin nombre: %+v", c)
		}
		sumContract += c.Count
	}
	var direct int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM citas WITH (NOLOCK)
		WHERE fecha_solicitud >= @p1 AND fecha_solicitud < @p2 AND ISNULL(estado,'') <> 'C' AND fecha IS NOT NULL
		  AND DATEDIFF(DAY, CASE WHEN fecha_usuario_desea_cita > fecha_solicitud AND fecha_usuario_desea_cita <= fecha
		                         THEN fecha_usuario_desea_cita ELSE fecha_solicitud END, fecha) >= 0`, from, to).Scan(&direct); err != nil {
		t.Fatalf("count directo: %v", err)
	}
	if sumAsunto != sumContract || sumAsunto != direct {
		t.Errorf("por asunto=%d por contrato=%d directo=%d, deben coincidir", sumAsunto, sumContract, direct)
	}
	t.Logf("citas medidas en %s..%s: %d (%d celdas por asunto, %d por contrato)", from, to, direct, len(data.ByAsunto), len(data.ByContract))
}
