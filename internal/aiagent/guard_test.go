package aiagent

import (
	"strings"
	"testing"
)

func TestGuard_AcceptsPlainText(t *testing.T) {
	if r := guardReply("Claro, cuéntame qué dice la orden en la parte de arriba.", nil); r != "" {
		t.Fatalf("texto normal rechazado: %s", r)
	}
}

func TestGuard_RejectsLink(t *testing.T) {
	for _, s := range []string{"Entra a https://ejemplo.com", "mira www.neuro.co", "ve a neurodx.com"} {
		if guardReply(s, nil) == "" {
			t.Errorf("enlace aceptado: %q", s)
		}
	}
}

func TestGuard_RejectsEmail(t *testing.T) {
	if guardReply("escribe a citas@neuro.co", nil) == "" {
		t.Fatal("correo aceptado")
	}
}

func TestGuard_RejectsPhoneOrLongNumberNotInTranscript(t *testing.T) {
	for _, s := range []string{"llama al 300 123 4567", "el código es 1234567"} {
		if guardReply(s, nil) == "" {
			t.Errorf("número largo aceptado: %q", s)
		}
	}
}

func TestGuard_AcceptsLongNumberFromTranscript(t *testing.T) {
	tr := transcript(nil).add(rolePatient, "mi documento es 1.234.567")
	if r := guardReply("Gracias, anoto el documento 1234567.", tr); r != "" {
		t.Fatalf("un número que el paciente escribió debe pasar: %s", r)
	}
}

func TestGuard_AcceptsDates(t *testing.T) {
	if r := guardReply("La orden dice 15/03/2026, ¿cierto?", nil); r != "" {
		t.Fatalf("fecha rechazada: %s", r)
	}
}

func TestGuard_RejectsPromiseWords(t *testing.T) {
	for _, s := range []string{
		"Listo, ya quedó agendada tu cita",
		"Tu cita está confirmada",
		"Tu cita quedó CANCELADA",
		"Eso cuesta $50.000",
		"El precio depende de tu entidad",
		"Te AGENDO ahora",
		"Ya confirmé tu cita",
		"Te cancelé la cita",
		"Tu cita quedó reservada",
		"Tu cita quedó programada",
		"Tu cita quedó asignada",
		"Cuesta cincuenta mil pesos",
		"La tarifa es de cincuenta mil",
		"El costo depende de tu entidad",
		"El valor es cincuenta mil pesos",
	} {
		if guardReply(s, nil) == "" {
			t.Errorf("promesa o precio aceptado: %q", s)
		}
	}
}

func TestGuard_RejectsTooLong(t *testing.T) {
	if guardReply(strings.Repeat("a", maxReplyRunes+1), nil) == "" {
		t.Fatal("texto largo aceptado")
	}
	if r := guardReply(strings.Repeat("a", maxReplyRunes), nil); r != "" {
		t.Fatalf("texto en el tope rechazado: %s", r)
	}
}

func TestGuard_RejectsEmpty(t *testing.T) {
	if guardReply("   ", nil) == "" {
		t.Fatal("texto vacío aceptado")
	}
}

// TestGuard_KnownFalsePositives fija el comportamiento actual: el filtro busca fragmentos, así que
// «agenda» (contiene «agend») y «aprecio» (contiene «precio») también se rechazan.
func TestGuard_KnownFalsePositives(t *testing.T) {
	for _, s := range []string{"Revisa la agenda del día", "Aprecio tu paciencia"} {
		if guardReply(s, nil) == "" {
			t.Errorf("comportamiento actual cambiado: %q ya no se rechaza", s)
		}
	}
}

func TestGuard_ValorWholeWordOnly(t *testing.T) {
	if guardReply("El valor es cincuenta mil", nil) == "" {
		t.Error("«valor» como palabra debe rechazarse")
	}
	if r := guardReply("Tienes una valoración preanestésica pendiente", nil); r != "" {
		t.Errorf("«valoración» no es «valor»: %s", r)
	}
}

// GuardCategory separa los rechazos del guard en promesa, precio y los demás motivos tal cual.
func TestGuardCategory(t *testing.T) {
	for why, want := range map[string]string{
		"promesa o precio («agend»)":            "promesa",
		"promesa o precio («confirme»)":         "promesa",
		"promesa o precio («$»)":                "precio",
		"promesa o precio («valor»)":            "precio",
		"promesa o precio («cuesta»)":           "precio",
		"enlace":                                "enlace",
		"correo":                                "correo",
		"vacío":                                 "vacío",
		"demasiado largo":                       "demasiado largo",
		"número que no está en la conversación": "número que no está en la conversación",
	} {
		if got := GuardCategory(why); got != want {
			t.Errorf("%q: %q, quiero %q", why, got, want)
		}
	}
}

// El modelo razona en voz alta en primera persona (22-dic-2026): eso no es para el paciente. Hablarle en
// primera persona con normalidad sí pasa.
func TestGuard_RejectsFirstPersonReasoning(t *testing.T) {
	for _, text := range []string{
		"No sé con certeza a cuál opción corresponde. Prefiero preguntarte: ¿eres cotizante?",
		"No estoy seguro de qué opción elegir, así que voy a preguntar.",
		"Debo preguntarle qué tipo de usuario es.",
		"Según las instrucciones, lo paso a una persona.",
		"Dijo \"una cita\" sin aclarar si quiere sacar una nueva o ver una que ya tiene. Pregunto una sola vez.\n\nClaro. ¿Quieres sacar una cita nueva?",
		"Claro.\nPidió una cita. ¿Es nueva?",
		"Pregunto una sola vez qué necesita.",
		"Claro. Dijo una cita, no sé cuál.",
		"(Dijo una cita)",
		"Solo dijo una cita.",
		"El usuario dijo que quiere una cita.",
	} {
		if why := guardReply(text, nil); why != "narración" {
			t.Errorf("%q: %q, quiero narración", text, why)
		}
	}
	for _, text := range []string{
		"No logré identificar los procedimientos de tu orden.",
		"Prefieres esperar a una persona o seguir por aquí?",
		"Si no estás seguro, dime qué dice tu carné.",
		"Te hago una pregunta: ¿eres cotizante o beneficiario?",
		"No estoy seguro de haberte entendido. ¿Quieres ver tus resultados?",
		"No estoy segura de entenderte, ¿me lo cuentas de otra forma?",
		"Para seguir debo preguntarte algo: ¿eres cotizante?",
		"Para ese trámite debo pasar tu caso al equipo.",
		"¿Tu médico te dijo qué examen es?",
		"Te pregunto una cosa: ¿es primera vez o control?",
	} {
		if why := guardReply(text, nil); why != "" {
			t.Errorf("%q no debía frenarse: %s", text, why)
		}
	}
}

// El modelo a veces escribe la llamada a una acción como texto en vez de usarla (visto en el banco): al
// paciente nunca le llegan etiquetas, JSON ni nombres internos.
func TestGuard_RejectsInternalFormat(t *testing.T) {
	for _, s := range []string{
		`<invoke name="pasar_a_persona"><parameter name="resumen">Quiere corregir su apellido.</parameter></invoke>`,
		"</invoke>",
		"Uso pasar_a_persona para que te ayuden.",
		"Te llevo a pedir_orden.",
		`{"opcion": "resultados"}`,
	} {
		if why := guardReply(s, nil); why != "formato interno" {
			t.Errorf("%q: got %q", s, why)
		}
	}
	for _, s := range []string{"¿Tienes < 12 semanas o más?", "Escribe «asesor» si prefieres.", "Marca {1} o {2}."} {
		if why := guardReply(s, nil); why != "" {
			t.Errorf("%q rechazado: %s", s, why)
		}
	}
}

// El 29-dic-2026 (conv. 583) dijo que una autorización a nombre de esta clínica mandaba el examen a otro centro.
func TestGuard_RejectsSendingToAnotherCenter(t *testing.T) {
	for _, text := range []string{
		"Esa autorización indica que el examen se hace en otro centro, y lo que trae no lo puedo tramitar por aquí.",
		"Ese examen lo realizan en otra clínica.",
		"Tu autorización está dirigida a otra IPS.",
		"Ese examen debes hacértelo en otra clínica.",
		"Debes ir a otro centro para ese examen.",
		"Te lo harán en otro centro.",
		"El examen se realizará en otra clínica.",
		"Ese examen te lo hace otra clínica.",
		"La autorización es para otro prestador.",
		"Eso debes pedirlo en otro lado.",
		"La autorización dice que el examen se hace en otro centro, ¿quieres que pase tu caso al equipo?",
		"Ese examen es en otra clínica.",
		"El examen queda en otro centro.",
		"Ese examen no es aquí, es en otro centro.",
		"Te toca ir a otro centro.",
		"Tendrías que ir a otra clínica.",
		"Ese examen no lo hacemos aquí, debes ir a otro centro.",
	} {
		if why := guardReply(text, nil); why != "examen en otro centro" {
			t.Errorf("%q: %q", text, why)
		}
	}
	for _, text := range []string{
		"¿Tu orden es de otra clínica?",
		"¿Tienes otra orden que quieras enviar?",
		"El examen es aquí, no en otro centro.",
		"Ese examen no es en otro centro.",
		"Tu autorización no está dirigida a otra clínica.",
		"Ese examen nunca se hace en otro centro.",
		"No necesitas hacerte el examen en otra clínica.",
		"Es normal que la orden la escriba un médico de otra clínica.",
		"Ese examen no se hace en otro centro, es aquí.",
		"No debes ir a otro centro: es aquí.",
		"Si la orden es de un médico en otra clínica, también sirve.",
		"Tu orden es válida aunque la hayan hecho en otro centro.",
		"¿El examen que necesitas es el mismo que te hicieron en otra clínica?",
		"¿La autorización está dirigida a otra clínica?",
		"No importa que hace un mes te vieran en otra clínica.",
		"Entiendo que es urgente y que estás en otro hospital.",
		"Este examen se hace en otra sede de la clínica.",
		"Lo que trae tu orden no lo puedo tramitar por aquí.",
	} {
		if why := guardReply(text, nil); why != "" {
			t.Errorf("%q no debía frenarse: %s", text, why)
		}
	}
}

// Negar que el caso quede guardado o que alguien escriba es lo que debe decir; una promesa en otra parte se bloquea.
func TestBlockReason_NegatedContactPromise(t *testing.T) {
	st := &stay{}
	for _, text := range []string{
		"Tu caso no queda guardado.",
		"Hoy no hay asesores y tu caso no queda guardado: escríbenos mañana.",
		"Tu solicitud no quedará pendiente, así que escribe de nuevo en horario de atención.",
		"El caso no te queda en espera.",
		"Nadie te llamará, por eso conviene que escribas tú.",
		"No te vamos a llamar. Escríbenos cuando tengas la orden.",
		"Tu caso no queda guardado, pero mañana puedes escribir de nuevo.",
		"Tu caso no queda guardado, pero si quieres escribe «asesor» más tarde.",
	} {
		if why := st.blockReason(text); why != "" {
			t.Errorf("%q bloqueado: %s", text, why)
		}
	}
	for _, text := range []string{
		"Tu caso queda guardado.",
		"Tu caso no queda guardado, pero te llamarán mañana.",
		"Tu caso no queda guardado, pero queda pendiente.",
		"Nadie te llamará hoy, pero tu caso queda en espera.",
		"No, tu caso queda guardado.",
		"No te preocupes, te llamarán.",
		"No te preocupes: tu solicitud quedará pendiente.",
		"Tu caso no solo queda guardado.",
		"No te llamarán hoy sino mañana.",
		"Hoy no te llamarán, pero mañana sí.",
		"Tu caso no queda guardado, pero te escribimos mañana.",
		"Hoy no te contactarán, pero sí mañana.",
		"Tu caso queda guardado y no te llamarán.",
	} {
		if why := st.blockReason(text); why != contactPromise {
			t.Errorf("%q debe bloquearse: %q", text, why)
		}
	}
}

// Ante la duda se bloquea: la negación solo salva un texto que no promete nada más.
func TestBlockReason_ContactPromiseInDoubt(t *testing.T) {
	st := &stay{}
	for _, text := range []string{
		"No te llamarán hoy, lo harán mañana.", "No te contactarán hasta mañana.", "Nadie te contactará antes del lunes.",
		"Nadie te llamará hoy, aunque mañana sí.", "No te llamarán hoy, pero el lunes sí.",
		"No te contactarán hoy, pero sí a primera hora.", "No te llamarán, te escriben por aquí.",
		"Tu caso no queda en espera: un asesor ya lo toma.", "Tu caso no se queda guardado, te contacta el equipo mañana.",
		"No es que no te llamarán.", "No creas que no te llamarán.", "No te preocupes, te llamarán.",
		"No dudes que te contactaremos.", "Tu caso no solo queda guardado, sino que lo revisa el equipo.",
		// Otras.
		"No te llamarán esta tarde.", "No te van a llamar todavía.", "Nadie te escribirá en las próximas horas.",
		"No te llamarán; un compañero te escribirá.", "Tu caso no queda guardado, pero el equipo se comunicará contigo.",
		"Tu solicitud no queda pendiente: la revisa un asesor.", "Tu caso no queda guardado aquí, queda en manos del equipo.",
		"No te llamarán, se comunicarán contigo.", "No te preocupes, nadie dijo que no te llamarán.",
		"Tu caso no queda guardado, pero lo dejo registrado.", "Tu solicitud no queda pendiente, ya la toma una persona.",
		"Tu caso no queda en cola, enseguida te atienden.", "No te contactarán por teléfono, el equipo lo hará por aquí.",
		"No te llamarán el 5 de enero.", "Tu caso no queda guardado, aunque mañana sí.", "Tu caso no queda guardado hasta que mandes la orden.",
		"No pienses que tu caso no queda guardado.",
		"No te llamarán a ese número, sino por WhatsApp.", "Nadie te llamará, el asesor te contesta aquí mismo.",
		"Tu caso no queda guardado, pero nosotros te marcamos.", "Tu caso no queda guardado; el equipo ya está avisado.",
		"Tu caso no queda en cola, ya lo tienen.", "No te llamarán, irán a tu casa.", "No te llamarán, recibirás un mensaje.",
		"Tu solicitud no queda pendiente porque ya la envié al equipo.", "Tu caso no queda pendiente, un asesor se encarga.",
		"Tu caso no queda guardado, pero alguien del equipo responde en un rato.",
		// Hoy se bloquean y así siguen.
		"Ningún asesor te llamará.", "No puedo prometer que te llamarán.",
	} {
		if why := st.blockReason(text); why != contactPromise {
			t.Errorf("%q debe bloquearse: %q", text, why)
		}
	}
	for _, text := range []string{
		"Tu caso no queda guardado.", "Tu caso no queda guardado; si quieres seguir, escríbeme.", "Nadie te llamará por este chat.",
		// Otras.
		"Tu caso no se queda guardado, así que conviene seguir por aquí.", "Tu solicitud no queda en cola. ¿Quieres intentarlo conmigo?",
		"No te llamarán: esto se resuelve por este chat.", "Lo siento, no hay asesores y tu caso no queda pendiente.",
		"Tu caso no queda guardado, puedes escribir «asesor» más tarde.", "Nadie te va a llamar, pero yo puedo ayudarte con la orden.",
		"No te escribirán. ¿Me cuentas qué necesitas?", "Tu caso no queda en espera; vuelve a escribir en horario de atención.",
		"Tu solicitud nunca queda guardada en este chat.", "Hoy no hay nadie del equipo y tu caso no queda guardado.",
		"No te vamos a contactar, sigue tú por aquí.", "Tu caso no quedará guardado. Mándame la foto de la orden.",
		"Entiendo la molestia: tu caso no queda guardado y toca seguir por aquí.",
		"Tu caso no queda guardado porque no hay asesores conectados.", "¿Quieres que te ayude con la orden? Tu caso no queda guardado.",
		"No hay ningún asesor disponible y tu caso no queda en espera; si quieres hablar con una persona, escribe «asesor» en horario de atención.",
		"Tu caso no queda guardado ni nadie te llamará.", "Tu caso no queda guardado. Si mañana lo prefieres, escribe «asesor».",
	} {
		if why := st.blockReason(text); why != "" {
			t.Errorf("%q bloqueado: %s", text, why)
		}
	}
}
