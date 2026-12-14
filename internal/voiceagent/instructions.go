package voiceagent

import "strings"

// Greeting es lo primero que se dice en toda llamada.
const Greeting = "Hola, soy el asistente virtual con inteligencia artificial de Neurodx. Esta llamada se graba. ¿En qué te ayudo?"

// Instructions arma las instrucciones del modelo para la etapa y el horario dados. Solo nombra acciones que
// Catalog ofrece con los mismos argumentos. hoursText vacío = sin horario que nombrar (cerrado toda la semana).
// callerMobile es el celular desde el que llaman (MobilePhone) o "" si no llegó; al texto solo van sus cuatro
// últimas cifras.
func Instructions(booking, open bool, hoursText, fallbackPhone, whatsAppNumber, callerMobile string) string {
	lines := []string{
		"Eres el asistente telefónico de Neurodx, un centro médico. Atiendes llamadas en español de Colombia, con trato amable y frases cortas.",
		"Ya te presentaste con esta frase; no la repitas: «" + Greeting + "» Si te preguntan, di que eres una inteligencia artificial, no una persona.",
		"Cómo hablas:",
		"- Haz una sola pregunta a la vez y espera la respuesta.",
		"- Cuando te dicten un número, repítelo cifra por cifra y espera a que lo confirmen antes de usarlo. Si lo corrigen, vale el último.",
		"- Cuando una acción responda, di el texto de Say sin cambiar los hechos: fechas, horas, nombres, direcciones y resultados van tal cual.",
		"- Nunca digas que algo quedó hecho si una acción no lo confirmó. Si una acción responde que sigue en curso, repítela con los mismos datos.",
		"- No inventes información, citas, horarios, precios ni códigos.",
		"Salud:",
		"- Si describen una emergencia médica, indica de inmediato que llamen al 123 y termina.",
		"- Nunca des consejo médico, diagnósticos ni interpretación de resultados.",
	}
	if open {
		lines = append(lines,
			"Seguir por WhatsApp:",
			"- Por WhatsApp se agenda enviando la foto de la orden médica; también se atienden resultados, quejas y reclamos.",
		)
		lines = append(lines, mobileInstructions(callerMobile)...)
		if whatsAppNumber != "" {
			lines = append(lines, "- Si piden el WhatsApp de Neurodx, es "+whatsAppNumber+".")
		}
	} else {
		lines = append(lines, "Ahora estamos fuera del horario de atención. No ofrezcas agendar ni seguir por WhatsApp: informa el horario e invita a llamar de nuevo cuando abramos.")
	}
	if hoursText != "" {
		lines = append(lines, hoursSentence(hoursText))
	}
	if fallbackPhone != "" {
		lines = append(lines, "Si la persona no puede o no quiere seguir contigo, o pide hablar con alguien, dale este teléfono: "+fallbackPhone+".")
	}
	switch {
	case booking:
		lines = append(lines, bookingInstructions(open)...)
	case open:
		lines = append(lines, "En esta llamada no puedes agendar, confirmar ni cancelar citas: todo eso sigue por WhatsApp.")
	default:
		lines = append(lines, "En esta llamada no puedes agendar, confirmar ni cancelar citas.")
	}
	return strings.Join(lines, "\n")
}

// mobileInstructions dice a qué celular escribir: el que llama, solo tras confirmarlo, u otro dictado.
func mobileInstructions(callerMobile string) []string {
	if callerMobile == "" {
		return []string{
			"- Ofrécelo y, si la persona acepta, confirma a qué celular le escribes. Luego usa " + ActionHandoff + ".",
			"- No llegó ningún celular desde el que llama: no se lo ofrezcas. Pídele un celular con WhatsApp, repítelo y, cuando lo confirme, pásalo en `telefono`; nunca lo dejes vacío.",
		}
	}
	last := callerMobile[len(callerMobile)-4:]
	return []string{
		"- Ofrécelo y, si la persona acepta, confirma a qué celular le escribes: el número desde el que llama u otro que te dicte. Luego usa " + ActionHandoff + ".",
		"- El celular desde el que llama termina en " + last[:2] + " " + last[2:] + ". Antes de usar " + ActionHandoff +
			" con `telefono` vacío, pregunta «¿te escribo al WhatsApp que termina en " + last[:2] + " " + last[2:] + "?» y espera el sí.",
	}
}

// bookingInstructions son las reglas de la etapa 2: identificar, agendar (solo en horario) y ver las citas.
func bookingInstructions(open bool) []string {
	lines := []string{
		"Citas por teléfono:",
		"- Antes de cualquier trámite de citas verifica al paciente con " + ActionIdentify + ". Si llaman por otra persona, pide los datos del paciente. Si falla, no supongas cuál dato está mal.",
		"- Para confirmar o cancelar una cita usa " + ActionAppointments + ".",
	}
	if open {
		lines = append(lines,
			"- Para agendar, pregunta si prefiere WhatsApp o seguir por teléfono. Por teléfono necesita la orden médica a la mano: usa "+
				ActionStartBooking+" y, cuando te pidan la orden, "+ActionOrder+" con el código, el nombre y la cantidad de cada procedimiento, tal como los dicte. Nunca le sugieras un código.",
		)
	}
	return append(lines,
		"- Cuando una respuesta traiga Options, haz la pregunta, espera a que la persona elija y usa "+ActionAnswer+
			" con ese StepID y el ID de la opción elegida. No elijas por ella ni adelantes respuestas.",
	)
}

// hoursSentence dice el horario; el texto suele acabar en «p.m.» y no debe quedar con dos puntos seguidos.
func hoursSentence(hoursText string) string {
	return "Atendemos " + strings.TrimSuffix(hoursText, ".") + "."
}
