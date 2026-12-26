package statemachine

import (
	"encoding/json"

	"github.com/neuro-bot/neuro-bot/internal/session"
)

// RESULTADO DE LA ÚLTIMA LECTURA DE LA ORDEN: para que el asistente sepa que la foto sí llegó y qué pasó
// con ella, y no pida otra que daría lo mismo. Solo una categoría y un contador: sin códigos ni nombres.

// OrderReadingResult es por qué la orden leída no sirvió (lista cerrada).
type OrderReadingResult string

const (
	// OrderUnreadable dice que el archivo no se pudo leer (borroso, formato, error o tiempo agotado).
	OrderUnreadable OrderReadingResult = "ilegible"
	// OrderNoProcedures dice que la orden se leyó y no se encontró ningún procedimiento.
	OrderNoProcedures OrderReadingResult = "sin_procedimientos"
	// OrderNoCode dice que la orden trae procedimientos sin un código que el bot identifique con seguridad.
	OrderNoCode OrderReadingResult = "sin_codigo"
	// OrderOnlyDiagnosis dice que sus códigos son de diagnóstico, no de procedimientos.
	OrderOnlyDiagnosis OrderReadingResult = "solo_diagnostico"
	// OrderNotHandled dice que ningún procedimiento de la orden lo puede tramitar el bot.
	OrderNotHandled OrderReadingResult = "no_agendable"
	// OrderCodeMisread dice que sus códigos no están en el catálogo, pero son uno que sí con dos cifras
	// trocadas: pudieron leerse mal.
	OrderCodeMisread OrderReadingResult = "codigo_mal_leido"
	// OrderDoubtful dice que el código de un procedimiento quedó en duda.
	OrderDoubtful OrderReadingResult = "en_duda"
	// OrderRejected dice que el paciente dijo que lo leído no era correcto.
	OrderRejected OrderReadingResult = "rechazada"
)

// OrderReading es la última lectura que no sirvió y cuántas seguidas dieron ese mismo resultado.
type OrderReading struct {
	Result OrderReadingResult `json:"r"`
	Times  int                `json:"n"`
}

// AnotherPhotoIsUseless dice si otra foto de la misma orden daría lo mismo: ya van dos lecturas iguales. Si
// no se pudo leer, no: una más clara o el PDF sí pueden servir. Si el código pudo leerse mal, a la tercera.
func (o OrderReading) AnotherPhotoIsUseless() bool {
	switch o.Result {
	case OrderUnreadable:
		return false
	case OrderCodeMisread:
		return o.Times > 2
	}
	return o.Times > 1
}

// LastOrderReading lee la última lectura fallida de la sesión; ok=false si no hay.
func LastOrderReading(sess *session.Session) (OrderReading, bool) {
	var o OrderReading
	if json.Unmarshal([]byte(sess.GetContext(CtxOrderReading)), &o) != nil || o.Result == "" {
		return OrderReading{}, false
	}
	return o, true
}

// NoteOrderReading anota en el resultado una lectura que no sirvió.
func NoteOrderReading(sess *session.Session, r *StateResult, result OrderReadingResult) *StateResult {
	o := OrderReading{Result: result, Times: 1}
	if prev, ok := LastOrderReading(sess); ok && prev.Result == result {
		o.Times = prev.Times + 1
	}
	data, err := json.Marshal(o)
	if err != nil {
		return r
	}
	return r.WithContext(CtxOrderReading, string(data))
}
