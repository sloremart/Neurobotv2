package handlers

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// TestReconfirmNo_RescheduleFromMyAppointmentsShowsTheAppointment (E2): «No, volver» en una
// reprogramación desde «Citas programadas» mostraba Fecha/Hora/Procedimiento vacíos, porque solo
// la notificación fija notif_appt_*. Ahora salen de la cita que se reprogramaba y quedan en la
// sesión para los pasos siguientes (cancelar desde ese aviso).
func TestReconfirmNo_RescheduleFromMyAppointmentsShowsTheAppointment(t *testing.T) {
	b, _ := json.Marshal(sampleAppointments())
	sess := testSess(sm.StateReconfirmBooking)
	sess.Context["appointments_json"] = string(b)
	sess.Context["reschedule_appt_id"] = "90012"

	res, err := reconfirmBookingHandler(nil)(context.Background(), sess, postbackM("reconfirm_no"))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateNotifPending {
		t.Fatalf("NextState = %q", res.NextState)
	}
	text := sm.OutboundText(res.Messages[0])
	if strings.Contains(text, "*Fecha:* \n") || !strings.Contains(text, "RM CEREBRO") || !strings.Contains(text, "2:00") {
		t.Errorf("el aviso no trae la cita: %q", text)
	}
	for _, k := range []string{"notif_appt_date", "notif_appt_time", "notif_cups_name"} {
		if res.UpdateCtx[k] == "" {
			t.Errorf("%s no quedó en la sesión", k)
		}
	}

	// En la notificación se conserva lo que ella fijó.
	sess = testSess(sm.StateReconfirmBooking)
	sess.Context["reschedule_appt_id"] = "90012"
	sess.Context["notif_appt_date"] = "lunes 3 de noviembre"
	sess.Context["notif_appt_time"] = "9:30 AM"
	sess.Context["notif_cups_name"] = "CONSULTA NEUROLOGIA"
	res, err = reconfirmBookingHandler(nil)(context.Background(), sess, postbackM("reconfirm_no"))
	if err != nil {
		t.Fatal(err)
	}
	if text := sm.OutboundText(res.Messages[0]); !strings.Contains(text, "lunes 3 de noviembre") {
		t.Errorf("con notificación debe seguir su cita: %q", text)
	}
}

// TestReconfirmBookingReturnMenu_LabelSaysWhereItGoes (N5): «No, volver a los horarios» no lleva a
// los horarios: en una reprogramación deja la cita actual y en una cita nueva vuelve al resumen.
func TestReconfirmBookingReturnMenu_LabelSaysWhereItGoes(t *testing.T) {
	returnMenuMachine()
	label := func(rescheduling bool) string {
		sess := testSess(sm.StateReconfirmBooking)
		if rescheduling {
			sess.Context["reschedule_appt_id"] = "90012"
		}
		for _, o := range sm.ReturnOptionsFor(sess, sm.StateReconfirmBooking) {
			if o.Data == "reconfirm_no" {
				return o.Label
			}
		}
		return ""
	}
	if got := label(true); got != "No, mantener la cita actual" {
		t.Errorf("reprogramación: rótulo = %q", got)
	}
	if got := label(false); got != "No, volver al resumen de la cita" {
		t.Errorf("cita nueva: rótulo = %q", got)
	}
}

// N20: si SIESA solo guarda el código del procedimiento, el aviso usa el nombre que la reprogramación
// ya resolvió del catálogo (cups_name), no el código.
func TestReconfirmNo_UsesTheResolvedProcedureName(t *testing.T) {
	appts := sampleAppointments()
	for i := range appts {
		if appts[i].ID == "90012" {
			for j := range appts[i].Procedures {
				appts[i].Procedures[j].CupName = ""
				appts[i].Procedures[j].CupCode = "883101"
			}
		}
	}
	b, _ := json.Marshal(appts)
	sess := testSess(sm.StateReconfirmBooking)
	sess.Context["appointments_json"] = string(b)
	sess.Context["reschedule_appt_id"] = "90012"
	sess.Context["cups_name"] = "RESONANCIA MAGNETICA DE CEREBRO"
	res, err := reconfirmBookingHandler(nil)(context.Background(), sess, postbackM("reconfirm_no"))
	if err != nil {
		t.Fatal(err)
	}
	if text := sm.OutboundText(res.Messages[0]); !strings.Contains(text, "RESONANCIA MAGNETICA DE CEREBRO") || strings.Contains(text, "883101") {
		t.Errorf("debe mostrar el nombre, no el código: %q", text)
	}
}
