//go:build integration

package siesa

import (
	"context"
	"strconv"
	"testing"
)

// T1 de las plantillas (2026-11-30): la variable del procedimiento de una cita de imagen o
// procedimiento llevaba el código CUPS («Cita: 883101») porque citas_procedimientos no trae el
// nombre. El nombre sale de sis_proc con el mismo código Y el mismo manual (tipo) de la fila.
func TestFetchProcedures_ImagingNameFromSisProc(t *testing.T) {
	db := openTestDB(t)
	defer db.Close()
	ctx := context.Background()

	var apptID int64
	var code, want string
	err := db.QueryRowContext(ctx, `
	SELECT TOP 1 cp.id_cita, cp.id_procedimiento, sp.nombreve
	FROM citas_procedimientos cp
	JOIN sis_proc sp ON sp.codigo = cp.id_procedimiento AND sp.tipo = cp.tipo
	WHERE ISNULL(sp.nombreve,'') <> ''
	ORDER BY cp.id DESC`).Scan(&apptID, &code, &want)
	if err != nil {
		t.Skipf("sin cita de procedimiento con nombre en sis_proc: %v", err)
	}
	repo := NewAppointmentRepo(db, "", 0)
	appt, err := repo.FindByID(ctx, strconv.FormatInt(apptID, 10))
	if err != nil || appt == nil {
		t.Fatalf("FindByID(%d): %v", apptID, err)
	}
	for _, p := range appt.Procedures {
		if p.CupCode == code {
			if p.CupName != want {
				t.Fatalf("cita %d, CUPS %s: nombre %q, quiero %q", apptID, code, p.CupName, want)
			}
			return
		}
	}
	t.Fatalf("cita %d sin el CUPS %s: %+v", apptID, code, appt.Procedures)
}
