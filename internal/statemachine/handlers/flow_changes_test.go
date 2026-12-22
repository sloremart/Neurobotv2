package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/repository/local"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

func atHour(t *testing.T, hour int) {
	t.Helper()
	old := nowFunc
	nowFunc = func() time.Time { return time.Date(2026, 12, 22, hour, 0, 0, 0, time.Local) } // martes
	t.Cleanup(func() { nowFunc = old })
}

// Una sesión que quedó en el menú fuera de horario y vuelve con el centro abierto sale al saludo y al menú
// completo, en vez de gastar reintentos hasta un asesor (22-dic-2026: «estamos fuera de horario» a las 7:52).
func TestOutOfHoursMenu_TextWhenOpenGoesToGreeting(t *testing.T) {
	atHour(t, 8)
	sess := testSess(sm.StateOutOfHoursMenu)
	sess.RetryCount = 2
	res, err := outOfHoursMenuHandler(&config.Config{}, nil)(context.Background(), sess, textM("quiero una cita"))
	if err != nil || res.NextState != sm.StateCheckBusinessHours {
		t.Fatalf("got %+v %v", res, err)
	}
	if sess.RetryCount != 0 {
		t.Errorf("los reintentos del menú corto no pasan al menú completo: %d", sess.RetryCount)
	}
}

// Cerrado, o eligiendo una opción que ya vio, el menú corto sigue como siempre.
func TestOutOfHoursMenu_ClosedOrOptionUnchanged(t *testing.T) {
	atHour(t, 5)
	res, err := outOfHoursMenuHandler(&config.Config{}, nil)(context.Background(), testSess(sm.StateOutOfHoursMenu), textM("quiero una cita"))
	if err != nil || res.NextState != sm.StateOutOfHoursMenu {
		t.Fatalf("cerrado: %+v %v", res, err)
	}
	atHour(t, 8)
	res, err = outOfHoursMenuHandler(&config.Config{}, nil)(context.Background(), testSess(sm.StateOutOfHoursMenu), postbackM("ooh_ayuda"))
	if err != nil || res.NextState == sm.StateCheckBusinessHours {
		t.Fatalf("opción: %+v %v", res, err)
	}
}

// Al cancelar desde «Mis citas» se ofrece reprogramar: varios pacientes cancelan creyendo que es el primer paso
// para cambiar la fecha.
func TestCancelAppointment_OffersReschedule(t *testing.T) {
	var buttons []sm.Button
	for _, m := range cancelConfirmResult(sm.StateCancelAppointment).Messages {
		if b, ok := m.(*sm.ButtonMessage); ok {
			buttons = b.Buttons
		}
	}
	if len(buttons) != 3 || buttons[2].Payload != "cancel_reschedule" || len([]rune(buttons[2].Text)) > 20 {
		t.Fatalf("botones: %+v", buttons)
	}
}

func TestCancelAppointment_RescheduleRunsTheRescheduleOption(t *testing.T) {
	appts, _ := json.Marshal([]domain.Appointment{{ID: "A1", Procedures: []domain.AppointmentProcedure{{CupCode: "883101", CupName: "RM"}}}})
	sess := testSess(sm.StateCancelAppointment)
	sess.SetContext("appointments_json", string(appts))
	sess.SetContext("selected_appointment_id", "A1")
	var got string
	reschedule := func(_ context.Context, _ *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		got = msg.PostbackPayload
		return sm.NewResult(sm.StateSearchSlots), nil
	}
	res, err := cancelAppointmentHandler(nil, nil, nil, reschedule)(context.Background(), sess, postbackM("cancel_reschedule"))
	if err != nil || res.NextState != sm.StateSearchSlots || got != "appt_reschedule" {
		t.Fatalf("got %+v %v payload %q", res, err, got)
	}
}

type fakeMedications struct {
	rec *local.MedicationPendingRecord
	err error
}

func (f fakeMedications) FindByDocument(context.Context, string) (*local.MedicationPendingRecord, error) {
	return f.rec, f.err
}

// Una orden de medicamento sin código agendable va al flujo de medicamentos si el paciente está en el listado y
// la orden nombra SU medicamento; si no, al asesor como siempre.
func TestValidateOCR_MedicationWithoutCode(t *testing.T) {
	toxin := &local.MedicationPendingRecord{Medicamento: "TOXINA BOTULINICA TIPO A", NombreComercial: "BOTOX", FormaFarmaceutica: "POLVO"}
	uncoded := []services.CUPSEntry{{Name: "TOXINA BOTULÍNICA 100 UI AMPOLLA", Quantity: 1}}
	cases := map[string]struct {
		med  fakeMedications
		cups []services.CUPSEntry
		want bool
	}{
		"sin código, es el suyo":      {fakeMedications{rec: toxin}, uncoded, true},
		"código que no existe":        {fakeMedications{rec: toxin}, []services.CUPSEntry{{Code: "330201", Name: "Aplicación de Botox", Quantity: 1}}, true},
		"sin código, no está":         {fakeMedications{}, uncoded, false},
		"falla la lectura":            {fakeMedications{err: errors.New("bd")}, uncoded, false},
		"está, pero la orden es otra": {fakeMedications{rec: toxin}, []services.CUPSEntry{{Name: "RESONANCIA TIPO ESPECIAL", Quantity: 1}}, false},
		"con una resonancia en duda": {fakeMedications{rec: toxin}, append([]services.CUPSEntry{
			{Code: "883232", Name: "RM SACROILIACAS CON CONTRASTE", Quantity: 1},
		}, uncoded...), false},
		"con otro código omitido":   {fakeMedications{rec: toxin}, append([]services.CUPSEntry{{Code: "999999", Name: "OTRO EXAMEN", Quantity: 1}}, uncoded...), false},
		"con su diagnóstico":        {fakeMedications{rec: toxin}, append([]services.CUPSEntry{{Code: "G243", Name: "TORTICOLIS ESPASMODICA", Quantity: 1}}, uncoded...), true},
		"solo una palabra genérica": {fakeMedications{rec: toxin}, []services.CUPSEntry{{Name: "ANTICUERPOS ANTI TOXINA TETANICA", Quantity: 1}}, false},
		"con otro estudio agendable": {fakeMedications{rec: toxin}, append([]services.CUPSEntry{
			{Code: "883232", Name: "RESONANCIA MAGNETICA DE ARTICULACIONES SACROILIACAS SIMPLE", Quantity: 1},
		}, uncoded...), false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			repo := &mockProcedureRepo{findByCodeFn: func(_ context.Context, code string) (*domain.Procedure, error) {
				if n, ok := redirectCatalog[code]; ok {
					return &domain.Procedure{ID: 1, Code: code, Name: n, IsActive: true}, nil
				}
				return nil, nil
			}}
			raw, _ := json.Marshal(c.cups)
			sess := testSess(sm.StateValidateOCR)
			sess.SetContext("patient_doc", "1000000001")
			sess.SetContext("ocr_cups_json", string(raw))
			res, err := validateOCRHandler(repo, nil, c.med)(context.Background(), sess, textM(""))
			if err != nil {
				t.Fatal(err)
			}
			if got := res.NextState == sm.StateMedicationCheckExcel; got != c.want {
				t.Fatalf("got %s %v", res.NextState, res.UpdateCtx)
			}
		})
	}
}

// La espera de un estudio especial guarda un cupo aunque la cita que se movía ocupara varios.
func TestWaitingCups_SpecialStudiesTakeOneSlot(t *testing.T) {
	for code, want := range map[string]int{"891901-12": 1, "891704-1": 1, "883101": 3} {
		sess := testSess(sm.StateOfferWaitingList)
		sess.SetContext("cups_code", code)
		sess.SetContext("espacios", "3")
		if _, got := waitingCups(sess); got != want {
			t.Errorf("%s: %d cupos, quiero %d", code, got, want)
		}
	}
}
