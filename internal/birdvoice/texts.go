package birdvoice

import "fmt"

// Textos que oye el paciente. Español neutro, tuteo como el bot. «Neuro de equis»: así pronuncia bien
// la voz de Bird el nombre «Neuro DX».
const (
	// RecordedText es el aviso de grabación: el asesor no puede contestar antes de que se oiga.
	RecordedText = "Esta llamada será grabada."
	GreetingText = welcomeNotice + " También puedes agendar por WhatsApp en este mismo número. Te comunico con un asesor."
	BusyText     = "Nuestros asesores siguen ocupados. Puedes esperar en línea o escribirnos por WhatsApp a este mismo número."
	FullText     = "Gracias por llamar a Neuro de equis. En este momento tenemos muchas llamadas. Escríbenos por WhatsApp a este mismo número y te atendemos por allí. Hasta pronto."
	NoAgentsText = "En este momento no hay asesores disponibles. Escríbenos por WhatsApp a este mismo número y te atendemos por allí. Hasta pronto."
	MaxWaitText  = "Lamentamos no haber podido atenderte todavía. Escríbenos por WhatsApp a este mismo número y te atendemos por allí. Hasta pronto."
)

// welcomeNotice abre el saludo: primero quién llama y luego el aviso de grabación, como el IVR por Telnyx (decisión
// del dueño: quien no sabía quién llamaba colgaba en el aviso).
const welcomeNotice = "Bienvenido a Neuro de equis. " + RecordedText

// message es un texto con sus dos formas: offer ofrece la tecla 1 (hay celular al que escribirle) y plain no. offer
// vacío = nunca se ofrece.
type message struct{ plain, offer string }

// AcceptedText lo dice Bird a quien oprime 1, justo antes de colgar.
const AcceptedText = "Listo. Te escribiremos por WhatsApp a este número. Hasta pronto."

const pressOne = " Oprime uno y te escribimos por WhatsApp para que agendes tu cita por allí."

var (
	greetingText = message{GreetingText, welcomeNotice + " Si prefieres seguir por WhatsApp, oprime uno y te escribimos. Si no, espera en línea y te comunico con un asesor."}
	busyText     = message{BusyText, "Nuestros asesores siguen ocupados. Puedes esperar en línea, u oprimir uno y te escribimos por WhatsApp."}
	fullText     = message{FullText, "Gracias por llamar a Neuro de equis. En este momento tenemos muchas llamadas." + pressOne}
	noAgentsText = message{NoAgentsText, "Gracias por llamar a Neuro de equis. En este momento no hay asesores disponibles." + pressOne}
	maxWaitText  = message{MaxWaitText, "Lamentamos no haber podido atenderte todavía." + pressOne}
)

// closedMessage es la despedida fuera de horario. No ofrece ni nombra WhatsApp: a esa hora tampoco agenda. hours son
// las horas dichas (Schedule.Spoken); vacío = se omiten.
func closedMessage(hours string) string {
	text := "Gracias por llamar a Neuro de equis. En este momento estamos fuera del horario de atención."
	if hours == "" {
		return text + " Por favor, llámanos más tarde. Hasta pronto."
	}
	return text + " Atendemos " + hours + ", excepto festivos. Por favor, llámanos en ese horario. Hasta pronto."
}

// positionText dice cuántas personas van antes; vacío si es el siguiente.
func positionText(ahead int) string {
	switch {
	case ahead <= 0:
		return ""
	case ahead == 1:
		return " Hay una persona antes que tú."
	default:
		return fmt.Sprintf(" Hay %d personas antes que tú.", ahead)
	}
}
