package services

import (
	"regexp"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// emgBlockText son las formas de escribir los estudios del bloque de la EMG, también con los errores y siglas de las
// órdenes. notEmgBlockText son las que las comparten y no lo son.
var (
	emgBlockText = regexp.MustCompile(`ELECTROMI|MIOGRAF|ELECTRONEURO|ELECTRODIAGN|NEUROCOND|NEUROGRAF|CONDUCCI|LAMBERT|REFLEJO|` +
		`\bONDAS?\b|\bE[. ]*M[. ]*G\b|\bN[. ]*C[. ]*[VS]\b|\bV[. ]*C[. ]*N\b`)
	notEmgBlockText = regexp.MustCompile(`\bONDAS? DE CHOQUE\b|\bCONDUCCION (POR )?(VIA )?(AEREA|OSEA)\b`)
)

// MayBeEmgBlock dice si un renglón leído es del bloque de la EMG (la EMG, la neuroconducción o lo que va con ellas), por
// su código o por cómo lo nombra. Solo sirve para no separar la orden de la primera; no clasifica nada.
func MayBeEmgBlock(code, name string) bool {
	code = strings.TrimSpace(code)
	for _, c := range []string{code, utils.BaseCupCode(code)} {
		if emgCodes[c] || ncCodes[c] || emgDependentCodes[c] {
			return true
		}
	}
	text := notEmgBlockText.ReplaceAllString(foldLine(name), " ")
	return emgBlockText.MatchString(text) || emgBlockText.MatchString(canonicalOrderName(text))
}
