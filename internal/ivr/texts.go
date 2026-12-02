package ivr

import "fmt"

// Textos de la llamada (spec 2026-12-02-ivr-telnyx-design.md). Español neutro, tuteo como el bot.
const (
	NoticeText        = "Esta llamada puede ser grabada."
	MenuText          = "Para confirmar tu cita, oprime 1. Para cancelarla, oprime 2."
	ConfirmCancelText = "Para confirmar la cancelación, oprime 2 otra vez. Si prefieres conservar y confirmar tu cita, oprime 1."
	WaitText          = "Un momento, por favor."
	ConfirmedText     = "¡Gracias! Tu cita quedó confirmada. Si necesitas las preparaciones, escríbenos por WhatsApp a este mismo número. Hasta pronto."
	CancelledText     = "Listo, tu cita fue cancelada. Si quieres agendar de nuevo, escríbenos por WhatsApp. Hasta pronto."
	ErrorText         = "No pudimos registrar tu respuesta en este momento. Te contactaremos por WhatsApp. Hasta pronto."
	NoKeyText         = "No recibimos tu respuesta. Te escribiremos por WhatsApp. Hasta pronto."
)

// greeting arma el recordatorio con los mismos datos y la misma frase que la llamada de Bird.
func greeting(params map[string]string) string {
	if addr := params["clinic_address"]; addr != "" {
		return fmt.Sprintf("Hola %s, te hablamos desde %s para recordarte tu cita el día %s a las %s en la dirección %s.",
			params["patient_name"], params["clinic_name"], params["appointment_date"], params["appointment_time"], addr)
	}
	return fmt.Sprintf("Hola %s, te hablamos desde %s para recordarte tu cita el día %s a las %s.",
		params["patient_name"], params["clinic_name"], params["appointment_date"], params["appointment_time"])
}

// openingText es lo primero que oye el paciente: aviso de grabación, recordatorio y menú.
func openingText(greet string) string {
	return NoticeText + " " + greet + " " + MenuText
}
