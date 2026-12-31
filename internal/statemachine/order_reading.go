package statemachine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/session"
)

// RESULTADO DE LA ÚLTIMA LECTURA DE LA ORDEN: para que el asistente sepa que la foto sí llegó y qué pasó
// con ella, y no pida otra que daría lo mismo. Una categoría, un contador y una huella de lo leído: sin códigos
// ni nombres.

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

// OrderReading es la última lectura que no sirvió y cuántas seguidas dieron ese mismo resultado con el mismo
// contenido. Print es la huella de lo leído, vacía si no había nada que leer.
type OrderReading struct {
	Result OrderReadingResult `json:"r"`
	Times  int                `json:"n"`
	Print  string             `json:"h,omitempty"`
	// Differs dice que lo leído fue distinto de lo de la lectura anterior (las dos con contenido).
	Differs bool `json:"d,omitempty"`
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

// orderPrint es la huella corta de lo leído, sin importar el orden ni los renglones repetidos; "" si no se leyó nada.
func orderPrint(read []string) string {
	if len(read) == 0 {
		return ""
	}
	lines := slices.Compact(slices.Sorted(slices.Values(read)))
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:6])
}

// NoteOrderReading anota en el resultado una lectura que no sirvió. read son los renglones leídos, ya normalizados;
// sin ellos (ilegible, sin procedimientos) solo se compara el resultado. Lo guardado antes de que hubiera huella no
// se sabe qué decía: la siguiente lectura con contenido cuenta como la primera.
func NoteOrderReading(sess *session.Session, r *StateResult, result OrderReadingResult, read ...string) *StateResult {
	o := OrderReading{Result: result, Times: 1, Print: orderPrint(read)}
	if prev, ok := LastOrderReading(sess); ok {
		if prev.Result == result && prev.Print == o.Print {
			o.Times = prev.Times + 1
		}
		o.Differs = prev.Print != "" && o.Print != "" && prev.Print != o.Print
	}
	data, err := json.Marshal(o)
	if err != nil {
		return r
	}
	return r.WithContext(CtxOrderReading, string(data))
}
