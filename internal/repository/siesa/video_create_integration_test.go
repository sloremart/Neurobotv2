//go:build integration

package siesa

import (
	"context"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

// TestCreateVideoAppointment graba un video de 12 horas en un cupo real de madrugada del médico 24 y comprueba
// lo que ve la clínica: asunto 14, servicio 16, primera_vez_control 1, 891901-12 con cantidad 1 y un solo cupo.
func TestCreateVideoAppointment(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	ctx := context.Background()

	var agenda, sede int
	var at time.Time
	if err := db.QueryRowContext(ctx, `
		SELECT TOP 1 pm.id, pm.id_sede, pmd.Fecha
		FROM programacion_medico_detalle pmd
		JOIN programacion_medico pm ON pm.id = pmd.IdProgramacionMedico AND pm.activo = 1
		WHERE pmd.Medico = 24 AND pmd.IdCita IS NULL AND pmd.Bloqueado = 0 AND pmd.SinProgramacion = 0
		  AND pmd.Fecha > GETDATE() AND DATEPART(HOUR, pmd.Fecha) BETWEEN 5 AND 6
		  AND NOT EXISTS (SELECT 1 FROM citas c WHERE c.cod_medi = 24 AND c.fecha = CAST(pmd.Fecha AS DATE)
		                  AND c.hora = CONVERT(VARCHAR(5), pmd.Fecha, 108) AND c.estado = 'P')
		ORDER BY pmd.Fecha`).Scan(&agenda, &sede, &at); err != nil {
		t.Fatalf("buscar un cupo de madrugada del médico 24: %v", err)
	}
	repo := NewAppointmentRepo(db, "", 0)
	appt, err := repo.Create(ctx, domain.CreateAppointmentInput{
		Date: at, TimeSlot: at.Format("200601021504"), DoctorID: "24", PatientID: "5", Entity: "EPS005", ContractCode: "4",
		AgendaID: agenda, AgendaSede: sede, SubjectType: 14, Espacios: 1, Observations: "TEST VIDEO — borrar",
		Procedures: []domain.CreateProcedureInput{{CupCode: "891901-12", Quantity: 1}},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer func() {
		_, _ = db.ExecContext(ctx, `UPDATE programacion_medico_detalle SET IdCita = NULL WHERE IdCita = @p1`, appt.ID)
		_, _ = db.ExecContext(ctx, `DELETE FROM citas_procedimientos WHERE id_cita = @p1`, appt.ID)
		_, _ = db.ExecContext(ctx, `DELETE FROM log_citas WHERE id_cita_modificada = @p1`, appt.ID)
		_, _ = db.ExecContext(ctx, `DELETE FROM citas WHERE id = @p1`, appt.ID)
	}()

	var subject, firstOrControl, service, qty, slots int
	var code string
	if err := db.QueryRowContext(ctx, `
		SELECT c.asunto, c.primera_vez_control, cp.Servicio, cp.Cantidad, RTRIM(cp.id_procedimiento),
		       (SELECT COUNT(*) FROM programacion_medico_detalle WHERE IdCita = c.id)
		FROM citas c JOIN citas_procedimientos cp ON cp.id_cita = c.id WHERE c.id = @p1`, appt.ID).
		Scan(&subject, &firstOrControl, &service, &qty, &code, &slots); err != nil {
		t.Fatalf("leer la cita: %v", err)
	}
	if subject != 14 || firstOrControl != 1 || service != 16 || qty != 1 || code != "891901-12" || slots != 1 {
		t.Fatalf("asunto=%d primera_vez_control=%d servicio=%d cantidad=%d código=%q cupos=%d", subject, firstOrControl, service, qty, code, slots)
	}

	// Y cuenta como un equipo ocupado ese día.
	bookings, err := NewScheduleRepo(db).FindVideoBookings(ctx, at, at)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, b := range bookings {
		found = found || b.AppointmentID == appt.ID && b.Hours == 12
	}
	if !found {
		t.Errorf("la cita creada no está entre los videos del día: %+v", bookings)
	}

	// Y como cita futura para una espera de otra duración (lista de espera).
	if future, err := repo.HasFutureForCup(ctx, "5", "891901-6"); err != nil || !future {
		t.Errorf("HasFutureForCup(891901-6): %v %v", future, err)
	}
}
