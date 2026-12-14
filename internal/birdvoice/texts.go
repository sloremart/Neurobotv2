package birdvoice

import "fmt"

// Textos que oye el paciente. Español neutro, tuteo como el bot. «Neuro de equis»: así pronuncia bien
// la voz de Bird el nombre «Neuro DX».
const (
	GreetingText = "Bienvenido a Neuro de equis. También puedes agendar por WhatsApp en este mismo número. Te comunico con un asesor."
	BusyText     = "Nuestros asesores siguen ocupados. Puedes esperar en línea o escribirnos por WhatsApp a este mismo número."
	ClosedText   = "Gracias por llamar a Neuro de equis. En este momento estamos fuera del horario de atención. Escríbenos por WhatsApp a este mismo número y agenda tu cita a cualquier hora. Hasta pronto."
	FullText     = "Gracias por llamar a Neuro de equis. En este momento tenemos muchas llamadas. Escríbenos por WhatsApp a este mismo número y te atendemos por allí. Hasta pronto."
	NoAgentsText = "En este momento no hay asesores disponibles. Escríbenos por WhatsApp a este mismo número y te atendemos por allí. Hasta pronto."
	MaxWaitText  = "Lamentamos no haber podido atenderte todavía. Escríbenos por WhatsApp a este mismo número y te atendemos por allí. Hasta pronto."
)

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
