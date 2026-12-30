package services

import (
	"regexp"
	"slices"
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

// knownOtherStudies son palabras (forma canónica) que dicen de qué es un renglón sin código, además de modalityValues.
var knownOtherStudies = []string{"CONSULTA", "INTERCONSULTA", "DOPPLER", "MAMOGRAFIA", "TERAPIA"}

// cupsCodeText es un código de seis cifras o más; uno de diagnóstico o más corto no identifica un procedimiento.
var cupsCodeText = regexp.MustCompile(`^\d{6}`)

// MayBeEmgBlock dice si un renglón leído es del bloque de la EMG (la EMG, la neuroconducción o lo que va con ellas) o
// puede serlo: sin código, cualquier nombre que no se sepa que es otra cosa. Solo sirve para no separar la orden de la
// primera; no clasifica nada.
func MayBeEmgBlock(code, name string) bool {
	code = strings.TrimSpace(code)
	for _, c := range []string{code, utils.BaseCupCode(code)} {
		if emgCodes[c] || ncCodes[c] || emgDependentCodes[c] {
			return true
		}
	}
	text := foldLine(name)
	rest := notEmgBlockText.ReplaceAllString(text, " ")
	canonical := strings.Fields(canonicalOrderName(rest))
	if emgBlockText.MatchString(rest) || emgBlockText.MatchString(strings.Join(canonical, " ")) {
		return true
	}
	if cupsCodeText.MatchString(code) || rest != text {
		return false
	}
	return !slices.ContainsFunc(canonical, func(w string) bool {
		return modalityValues[w] != "" || slices.Contains(knownOtherStudies, w)
	})
}
