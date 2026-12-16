//go:build integration

package local

import (
	"context"
	"testing"
)

// La casilla agenda_bot del catálogo llega a domain.Procedure.BotSchedules; sin tocar la columna
// (DEFAULT 0) el bot no agenda.
func TestProcedureRepo_ReadsBotSchedules(t *testing.T) {
	db := openLocalTestDB(t)
	ctx := context.Background()

	cleanup := func() {
		_, _ = db.ExecContext(ctx, `DELETE FROM cups_procedimientos WHERE codigo_cups IN ('T99901','T99902')`)
	}
	cleanup()
	t.Cleanup(cleanup)

	if _, err := db.ExecContext(ctx, `INSERT INTO cups_procedimientos
		(codigo_cups, nombre, asunto_id, agenda_bot)
		VALUES ('T99901', 'PRUEBA CON CASILLA', 14, 1)`); err != nil {
		t.Fatalf("insert T99901: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO cups_procedimientos
		(codigo_cups, nombre, asunto_id)
		VALUES ('T99902', 'PRUEBA SIN CASILLA', 14)`); err != nil {
		t.Fatalf("insert T99902: %v", err)
	}

	repo := NewProcedureRepo(db)
	p1, err := repo.FindByCode(ctx, "T99901")
	if err != nil || p1 == nil {
		t.Fatalf("FindByCode T99901: %v %v", p1, err)
	}
	if !p1.BotSchedules {
		t.Error("T99901: BotSchedules = false, quiero true")
	}
	p2, err := repo.FindByCode(ctx, "T99902")
	if err != nil || p2 == nil {
		t.Fatalf("FindByCode T99902: %v %v", p2, err)
	}
	if p2.BotSchedules {
		t.Error("T99902: BotSchedules = true, quiero false")
	}
}
