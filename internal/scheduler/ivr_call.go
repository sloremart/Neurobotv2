package scheduler

import (
	"context"
	"errors"
	"log/slog"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/notifications"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// Motivos por los que CallAppointment no llama.
var (
	ErrNoValidPhone = errors.New("ivr: el paciente no tiene un teléfono válido")
	ErrOtherPending = errors.New("ivr: el teléfono tiene pendiente el aviso de otra cita")
)

// placeReminderCall hace la llamada del recordatorio de appt con el texto y la dirección de siempre.
func (t *Tasks) placeReminderCall(ctx context.Context, dialPhone string, appt domain.Appointment) (string, error) {
	// Resolve address from first procedure in the appointment (via center_location_id → center_locations)
	clinicAddress := ""
	if t.ProcedureRepo != nil {
		for _, proc := range appt.Procedures {
			if proc.CupCode == "" {
				continue
			}
			if p, err := t.ProcedureRepo.FindByCode(ctx, utils.BaseCupCode(proc.CupCode)); err == nil && p != nil && p.Address != "" {
				clinicAddress = p.Address
				break
			}
		}
	}
	return t.voiceCaller().PlaceCall(dialPhone, map[string]string{
		"patient_name":     appt.PatientName,
		"appointment_date": utils.FormatFriendlyDate(appt.Date),
		"appointment_time": services.FormatTimeSlot(appt.TimeSlot),
		"clinic_name":      t.Cfg.CenterName,
		"clinic_address":   clinicAddress,
		// Para la traza de la llamada (Telnyx); Bird no lo usa.
		"appointment_id": appt.ID,
	})
}

// trackReminderCall ata la llamada al pending de clave key (su DTMF confirma o cancela la cita), abre
// la espera post-IVR y deja la traza.
func (t *Tasks) trackReminderCall(ctx context.Context, callID, key, apptID string) {
	// Register callId → clave del pending (no el teléfono marcado) para correlacionar el DTMF
	if callID != "" {
		t.NotifyManager.RegisterCallID(callID, key) //nolint:contextcheck // sin ctx por diseño (plazo propio)
	}
	// Mark IVR sent: stops old safety-net timer, sets retry=3, new post-IVR timer
	t.NotifyManager.MarkIVRSent(key) //nolint:contextcheck // sin ctx por diseño (plazo propio)

	if t.Tracker != nil {
		t.Tracker.LogEvent(ctx, "", key, "notification_ivr_sent",
			map[string]interface{}{"appointment_id": apptID})
	}
	observability.Emit(observability.TraceNotif(apptID), "notif_recordatorio", "ivr_placed",
		observability.EmitOpts{Phone: key, RefID: callID})
	slog.Info("ivr call initiated", "phone", utils.MaskPhone(key), "appointment_id", apptID)
}

// CallAppointment hace YA la llamada real del IVR para una sola cita, igual que la tarea de las 13:00:
// la tecla confirma o cancela en SIESA, se graba y queda en el registro de llamadas. Si el teléfono no
// tiene el recordatorio de esta cita, deja uno después de llamar (antes, una llamada que no sale lo
// dejaría listo para que la tarea llamara sola). No pisa el aviso pendiente de otra cita. El llamador
// comprueba que la cita siga vigente y resuelve nombre y teléfono.
func (t *Tasks) CallAppointment(ctx context.Context, appt domain.Appointment) (string, error) {
	phone := utils.ParseColombianPhone(appt.PatientPhone)
	if phone == "" {
		return "", ErrNoValidPhone
	}
	key := phone
	pending, found := t.NotifyManager.PendingForContact(phone) //nolint:contextcheck // sin ctx por diseño (plazo propio)
	if found {
		if pending.AppointmentID != appt.ID || (pending.Type != "confirmation" && pending.Type != "reschedule") {
			return "", ErrOtherPending
		}
		key = pending.Phone
	}

	callID, err := t.placeReminderCall(ctx, phone, appt)
	if err != nil {
		return "", err
	}
	if !found {
		//nolint:contextcheck // RegisterPending no toma ctx por diseño (plazo propio)
		if !t.NotifyManager.RegisterPending(notifications.PendingNotification{
			Type: "confirmation", Phone: phone, AppointmentID: appt.ID, AppointmentSlot: appt.TimeSlot,
			Unsent: true, // no salió por WhatsApp: un mensaje del paciente sigue el flujo normal
		}) {
			slog.Error("llamada del IVR sin pending: su tecla no encontrará la cita", "appointment_id", appt.ID)
		}
	}
	t.trackReminderCall(ctx, callID, key, appt.ID)
	return callID, nil
}
