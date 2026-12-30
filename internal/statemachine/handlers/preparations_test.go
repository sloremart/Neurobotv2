package handlers

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/testutil"
)

// Los tres mensajes del menú que llevan preparaciones escriben una sola vez la que se repite.
func TestAppointmentMessages_SamePreparationOnce(t *testing.T) {
	repo := &testutil.MockProcedureRepo{FindByCodeFn: func(_ context.Context, code string) (*domain.Procedure, error) {
		return &domain.Procedure{Code: code, Preparation: "Ayuno de 6 horas", VideoURL: "https://v/1"}, nil
	}}
	appt := testutil.SampleAppointment(time.Now().AddDate(0, 0, 3))
	appt.Procedures = []domain.AppointmentProcedure{{CupCode: "883101", CupName: "RM CEREBRO"}, {CupCode: "883210", CupName: "RM CERVICAL"}}
	raw, _ := json.Marshal([]domain.Appointment{appt})
	svc := services.NewAppointmentService(&testutil.MockAppointmentRepo{}, nil)
	ctx := context.Background()

	confirmed := testSess(sm.StateConfirmAppointment)
	confirmed.Context["appointments_json"], confirmed.Context["selected_appointment_id"] = string(raw), appt.ID
	fromMenu, err := executeConfirmAppointment(ctx, confirmed, svc, repo, nil)
	if err != nil {
		t.Fatal(err)
	}
	viewed := testSess(sm.StateAppointmentAction)
	viewed.Context["appointments_json"], viewed.Context["selected_appointment_id"] = string(raw), appt.ID
	view, err := showAppointmentPreparation(ctx, viewed, svc, repo, nil)
	if err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct{ got, want string }{
		"confirmar desde el menú": {sm.OutboundText(fromMenu.Messages[0]), "\n• Para *RM CEREBRO* y *RM CERVICAL*: Ayuno de 6 horas\n  📹 Ver video: https://v/1"},
		"ver la preparación":      {sm.OutboundText(view.Messages[0]), "\n\n*RM CEREBRO y RM CERVICAL:*\nAyuno de 6 horas\n📹 Ver video: https://v/1"},
		"aviso confirmado":        {buildNotifConfirmDetail([]domain.Appointment{appt}, &appt, repo, nil, ctx), "\n- Para *RM CEREBRO* y *RM CERVICAL*: Ayuno de 6 horas\n  📹 Video: https://v/1"},
	} {
		if !strings.Contains(tc.got, tc.want) || strings.Count(tc.got, "Ayuno") != 1 {
			t.Errorf("%s: got\n%q\nwant\n%q", name, tc.got, tc.want)
		}
	}
}
