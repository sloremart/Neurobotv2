package ivr

import "fmt"

// Textos de la llamada (spec 2026-12-02-ivr-telnyx-design.md). Español neutro, tuteo como el bot.
const (
	MenuText          = "Para confirmar tu cita, oprime 1. Para cancelarla, oprime 2."
	ConfirmCancelText = "Para confirmar la cancelación, oprime 2 otra vez. Si prefieres conservar y confirmar tu cita, oprime 1."
	WaitText          = "Un momento, por favor."
	ConfirmedText     = "¡Gracias! Tu cita quedó confirmada. Hasta pronto."
	CancelledText     = "Listo, tu cita fue cancelada. Para agendar de nuevo, escríbenos por WhatsApp."
	ErrorText         = "No pudimos registrar tu respuesta en este momento. Te contactaremos por WhatsApp. Hasta pronto."
	NoKeyText         = "No recibimos tu respuesta. Puedes confirmar o cancelar tu cita escribiéndonos por WhatsApp. Hasta pronto."
)

// noticeText es lo primero que se oye, tras la pausa: presenta la llamada y a Neuro antes del aviso de
// grabación (decisión del dueño, 2026-12-16: quien no sabía quién llamaba colgaba en el aviso). Sin
// datos del paciente: también lo puede oír un buzón.
func noticeText(params map[string]string) string {
	return fmt.Sprintf("Esta llamada es importante. Te hablamos de %s. Esta llamada puede ser grabada.", params["clinic_name"])
}

// greeting arma el recordatorio; el centro ya se nombró en el aviso.
func greeting(params map[string]string) string {
	if addr := params["clinic_address"]; addr != "" {
		return fmt.Sprintf("Hola %s, te recordamos tu cita el día %s a las %s en la dirección %s.",
			params["patient_name"], params["appointment_date"], params["appointment_time"], addr)
	}
	return fmt.Sprintf("Hola %s, te recordamos tu cita el día %s a las %s.",
		params["patient_name"], params["appointment_date"], params["appointment_time"])
}

// voicemailText es el mensaje para el buzón: sin el nombre, la hora ni la dirección, que podría oír otra persona.
func voicemailText(params map[string]string) string {
	return fmt.Sprintf("Hola, te hablamos desde %s para recordarte tu cita del día %s. Por favor confírmala por WhatsApp. Gracias.",
		params["clinic_name"], params["appointment_date"])
}

// openingText es lo primero que oye el paciente sin detección de buzón: aviso, recordatorio y menú.
func openingText(notice, greet string) string {
	return notice + " " + greet + " " + MenuText
}
