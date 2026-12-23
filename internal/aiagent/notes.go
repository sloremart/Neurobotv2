package aiagent

import (
	"fmt"
	"slices"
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
	sm.OrderDoubtful:      "el código de un procedimiento quedó en duda",
	sm.OrderRejected:      "el bot leyó unos procedimientos, pero el paciente dijo que no eran los correctos",
}

// orderInPlay dice si la estancia va de la orden: por el motivo o porque el paciente está en el paso de
// subirla.
func orderInPlay(reason, step string) bool {
	return slices.Contains(orderReasons, reason) || step == sm.StateUploadMedicalOrder || step == sm.StateUploadEmgOrder
}

// sessionNotes son las notas internas que van antes de la conversación, en el mensaje al modelo (nunca
// en el prompt de sistema, que se cachea por motivo y paso): el pase que nadie tomó, la última lectura
// de la orden y si ya pasó por medicamentos.
func sessionNotes(sess *session.Session, reason, step string, now time.Time) string {
	notes := priorHandoffNote(sess, now)
	if o, ok := sm.LastOrderReading(sess); ok && orderInPlay(reason, step) && orderReadingTexts[o.Result] != "" {
		times := "una vez"
		if o.Times > 1 {
			times = fmt.Sprintf("%d veces seguidas con el mismo resultado", o.Times)
		}
		notes += fmt.Sprintf("Última lectura de la orden: ya llegó y el bot la leyó %s: %s.\n\n", times, orderReadingTexts[o.Result])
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
