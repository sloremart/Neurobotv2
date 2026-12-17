package siesa

import (
	"strings"
	"testing"
)

// La hora de cada cita sale del cupo que ocupa (programacion_medico_detalle.Fecha, 24 h): las citas
// creadas desde SIESA guardan c.hora en 12 h, a veces sin meridiano. El cupo se toma con TOP 1 (una cita
// puede ocupar varios) para no multiplicar filas; sin cupo, c.hora con su meridiano pasada a 24 h.
func TestSleepStudyCountsQuery_HourFromSlot(t *testing.T) {
	q := sleepStudyCountsQuery
	for _, want := range []string{
		"OUTER APPLY",
		"SELECT TOP 1 pmd.Fecha",
		"FROM programacion_medico_detalle pmd WITH (NOLOCK)",
		"WHERE pmd.IdCita = c.id ORDER BY pmd.Fecha",
		"DATEPART(HOUR, slot.Fecha)",
		"c.meridiano",
		"COUNT(DISTINCT id)",
		"OPTION (MAXDOP 1)",
	} {
		if !strings.Contains(q, want) {
			t.Errorf("la consulta no tiene %q:\n%s", want, q)
		}
	}
	if strings.Contains(q, "COALESCE(TRY_CAST(LEFT(LTRIM(c.hora), 2) AS INT)") {
		t.Errorf("la hora no puede salir de c.hora sin meridiano:\n%s", q)
	}
	if strings.Contains(q, "JOIN programacion_medico_detalle") {
		t.Errorf("un JOIN al detalle multiplica las filas de una cita con varios cupos:\n%s", q)
	}
}
