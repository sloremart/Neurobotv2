package voiceagent

import (
	"slices"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// MobilePhone devuelve el celular colombiano de raw como «+573…», o "" si no lo es: un fijo, un número de otra
// longitud, un texto sin dígitos («anonymous») o uno de los números desviados (el propio 324 no es de quien
// llama). A diferencia de utils.ParseColombianPhone no rescata el primer número de una cadena con varios: lo
// que se dicta por teléfono se acepta entero o no se acepta, para no escribirle a otra persona.
func MobilePhone(raw string, forwarded []string) string {
	var digits strings.Builder
	for _, r := range raw {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}
	d := digits.String()
	if len(d) == 12 && strings.HasPrefix(d, "57") {
		d = d[2:]
	}
	if len(d) != 10 || d[0] != '3' {
		return ""
	}
	phone := "+57" + d
	if slices.ContainsFunc(forwarded, func(n string) bool { return utils.SamePhone(n, phone) }) {
		return ""
	}
	return phone
}
