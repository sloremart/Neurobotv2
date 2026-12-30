package aiagent

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// orderReadingTexts es cada resultado de la lectura en palabras para el modelo.
var orderReadingTexts = map[sm.OrderReadingResult]string{
	sm.OrderUnreadable:    "el archivo no se pudo leer (borroso, incompleto o en un formato que no sirve)",
	sm.OrderNoProcedures:  "no se encontró en ella ningún procedimiento",
	sm.OrderNoCode:        "trae procedimientos sin un código que el bot pueda identificar con seguridad",
	sm.OrderOnlyDiagnosis: "trae solo códigos que no son de procedimientos",
	sm.OrderNotHandled:    "no trae ningún procedimiento que el bot pueda tramitar",
	sm.OrderCodeMisread:   "su código no está en el listado, pero se parece mucho a uno que sí está: el código pudo leerse mal",
	sm.OrderDoubtful:      "el código de un procedimiento quedó en duda",
	sm.OrderRejected:      "el bot leyó unos procedimientos, pero el paciente dijo que no eran los correctos",
}

// quoted deja un texto ajeno listo para ir entre «» en una nota: en una línea y sin «» propias, para que
// nada de lo que trae parezca fuera de la cita.
func quoted(text string) string {
	return strings.NewReplacer("«", "\"", "»", "\"").Replace(oneLine(text))
}

// orderInPlay dice si la estancia va de la orden: por el motivo o porque el paciente está en el paso de
// subirla.
func orderInPlay(reason, step string) bool {
	return slices.Contains(orderReasons, reason) || step == sm.StateUploadMedicalOrder || step == sm.StateUploadEmgOrder
}

// sessionNotes son las notas internas que van antes de la conversación, en el mensaje al modelo (nunca
// en el prompt de sistema, que se cachea por motivo y paso): el pase que nadie tomó, la espera sin respuesta, si hay
// asesores, la última lectura de la orden y si ya pasó por medicamentos.
func sessionNotes(sess *session.Session, reason, step string, now time.Time) string {
	notes := priorHandoffNote(sess, now) + unattendedNote(sess, reason)
	switch sess.GetContext(sm.CtxAIAgentAgentsTurn) {
	case sm.AIAgentAgentsAvailable:
		notes += "Asesores: en este momento hay asesores disponibles.\n\n"
	case sm.AIAgentAgentsNone:
		notes += "Asesores: en este momento no hay asesores disponibles.\n\n"
	case sm.AIAgentAgentsNextDay:
		notes += "Asesores: a esta hora, si pasas el caso, queda registrado y un asesor lo atiende el próximo día hábil.\n\n"
	}
	if o, ok := sm.LastOrderReading(sess); ok && orderInPlay(reason, step) && orderReadingTexts[o.Result] != "" {
		if o.Result == sm.OrderCodeMisread && o.AnotherPhotoIsUseless() {
			o.Result = sm.OrderNotHandled // ya se intentó con otra foto: no era la lectura
		}
		how := "la leyó una vez"
		switch {
		case o.Times > 1:
			how = fmt.Sprintf("la leyó %d veces seguidas con el mismo resultado", o.Times)
		case o.Differs:
			how = "la leyó, y lo de esta última lectura fue distinto de lo anterior"
		}
		notes += fmt.Sprintf("Última lectura de la orden: ya llegó y el bot %s: %s.\n\n", how, orderReadingTexts[o.Result])
	}
	switch sess.GetContext(sm.CtxMedicationResult) {
	case sm.MedicationNotListed:
		notes += "Medicamentos: el paciente ya pasó por la opción de medicamentos y el suyo no está en el listado.\n\n"
	case sm.MedicationNotCovered:
		notes += "Medicamentos: el paciente ya pasó por la opción de medicamentos y su entidad no tiene ese servicio aquí.\n\n"
	case sm.MedicationNotAuthorized:
		notes += "Medicamentos: el paciente ya pasó por la opción de medicamentos y el suyo no tiene autorización vigente.\n\n"
	}
	return notes
}

// unattendedNote es la nota de quien esperó a un asesor que no llegó, o "" si no pasó. En los motivos de la orden lo que
// se le dejó al asesor ya va aparte (conversationPrompt).
func unattendedNote(sess *session.Session, reason string) string {
	w, ok := sm.LastUnattendedWait(sess)
	if !ok {
		return ""
	}
	waited := "esperó"
	switch hours := (w.Minutes + 30) / 60; {
	case hours > 1:
		waited = fmt.Sprintf("esperó unas %d horas", hours)
	case w.Minutes >= 50:
		waited = "esperó cerca de una hora"
	case w.Minutes > 1:
		waited = fmt.Sprintf("esperó unos %d minutos", w.Minutes)
	}
	note := "Espera sin respuesta: el paciente " + waited + " a un asesor y ninguno alcanzó a atenderlo."
	if left := cleanNote(w.Note); left != "" && !slices.Contains(orderReasons, reason) {
		note += " Lo que se le dejó al asesor: «" + quoted(left) + "»."
	}
	return note + "\n\n"
}
