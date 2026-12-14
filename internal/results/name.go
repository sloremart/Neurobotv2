package results

import (
	"strings"
	"unicode"
)

// PatientName es el nombre del paciente en SIESA. El documento y la fecha de nacimiento ya se
// verificaron; el nombre confirma que el estudio es SUYO, porque el servicio busca solo por número y
// el mismo número con otro tipo de documento es otra persona.
type PatientName struct {
	First, Second, FirstSurname, SecondSurname string
}

// Motivos por los que ningún estudio coincidió (van a los registros: nunca llevan el nombre).
const (
	MismatchServiceNoName  = "servicio_sin_nombre"
	MismatchSIESANoSurname = "siesa_sin_apellido"
	MismatchOnlyGivenName  = "solo_un_nombre"
	MismatchNothing        = "nada_coincide"
)

// minFuzzyRunes es el largo desde el que una palabra admite una letra de diferencia: en las cortas
// (LUZ, EVA, ROA) una letra ya es otra palabra.
const minFuzzyRunes = 4

// nameParticles son palabras de apellidos compuestos que no identifican a nadie por sí solas.
var nameParticles = map[string]bool{
	"de": true, "del": true, "la": true, "las": true, "los": true, "el": true, "y": true,
}

// mojibakeReplacer repara la Ñ guardada en dos caracteres (UTF-8 leído como Latin-1 o Windows-1252).
var mojibakeReplacer = strings.NewReplacer("ã‘", "n", "ã\u0091", "n", "ã±", "n")

var accentReplacer = strings.NewReplacer(
	"á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u", "ü", "u", "ñ", "n",
)

// nameWords son las palabras de un nombre sin tildes, mayúsculas, signos ni partículas. «?» y el
// carácter de reemplazo se quedan: son una letra dañada y cuentan como una letra distinta.
func nameWords(s string) []string {
	s = accentReplacer.Replace(mojibakeReplacer.Replace(strings.ToLower(s)))
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.Is(unicode.Mn, r):
			return -1
		case unicode.IsLetter(r), unicode.IsDigit(r), r == '?', r == unicode.ReplacementChar:
			return r
		}
		return ' '
	}, s)
	var out []string
	for _, w := range strings.Fields(s) {
		if !nameParticles[w] && strings.IndexFunc(w, unicode.IsLetter) >= 0 {
			out = append(out, w)
		}
	}
	return out
}

// Matches indica si el nombre que da el servicio es el de este paciente. Basta una de las dos:
//   - está alguno de sus apellidos, o
//   - están sus dos (o más) nombres, por si el apellido cambió.
//
// No importan el orden ni los signos, y cada palabra de 4 letras o más admite una letra de diferencia.
func (p PatientName) Matches(apiName string) bool {
	have := nameWords(apiName)
	first, second := nameWords(p.FirstSurname), nameWords(p.SecondSurname)
	if containsAll(have, first) || containsAll(have, second) {
		return true
	}
	// Los dos apellidos escritos en un solo campo: vale cualquiera de ellos.
	if len(first) == 0 || len(second) == 0 {
		for _, w := range append(first, second...) {
			if len([]rune(w)) >= minFuzzyRunes && containsAll(have, []string{w}) {
				return true
			}
		}
	}
	given := p.givenNames()
	return len(given) >= 2 && containsAll(have, given)
}

func (p PatientName) givenNames() []string {
	return append(nameWords(p.First), nameWords(p.Second)...)
}

// MismatchReason resume por qué ninguno de los nombres del servicio coincidió.
func (p PatientName) MismatchReason(apiNames []string) string {
	named, given := false, false
	for _, api := range apiNames {
		have := nameWords(api)
		named = named || len(have) > 0
		for _, g := range p.givenNames() {
			given = given || containsAll(have, []string{g})
		}
	}
	switch {
	case !named:
		return MismatchServiceNoName
	case len(nameWords(p.FirstSurname))+len(nameWords(p.SecondSurname)) == 0:
		return MismatchSIESANoSurname
	case given:
		return MismatchOnlyGivenName
	}
	return MismatchNothing
}

// containsAll indica si todas las palabras de want están en have, cada una en una palabra distinta.
// Sin palabras que buscar es false: un campo vacío no prueba nada.
func containsAll(have, want []string) bool {
	if len(want) == 0 {
		return false
	}
	used := make([]bool, len(have))
	for _, w := range want {
		found := -1
		for i, h := range have {
			if used[i] || !sameWord(w, h) {
				continue
			}
			if found < 0 || h == w {
				found = i
			}
			if h == w {
				break
			}
		}
		if found < 0 {
			return false
		}
		used[found] = true
	}
	return true
}

// sameWord: iguales o, con 4 letras o más las dos, a una letra cambiada, de más, de menos o
// intercambiada con la siguiente.
func sameWord(a, b string) bool {
	if a == b {
		return true
	}
	x, y := []rune(a), []rune(b)
	if len(x) < minFuzzyRunes || len(y) < minFuzzyRunes {
		return false
	}
	if len(x) > len(y) {
		x, y = y, x
	}
	if len(y)-len(x) > 1 {
		return false
	}
	i := 0
	for i < len(x) && x[i] == y[i] {
		i++
	}
	if len(x) < len(y) {
		return string(x[i:]) == string(y[i+1:])
	}
	if string(x[i+1:]) == string(y[i+1:]) {
		return true
	}
	return i+1 < len(x) && x[i] == y[i+1] && x[i+1] == y[i] && string(x[i+2:]) == string(y[i+2:])
}
