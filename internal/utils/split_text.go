package utils

import (
	"slices"
	"strings"
	"unicode"
)

// WhatsAppTextMax es el largo máximo de un mensaje de texto de WhatsApp (Meta rechaza el resto con el
// código 100). Se cuenta en unidades UTF-16, como en bird: un emoji fuera del BMP vale por dos.
const WhatsAppTextMax = 4096

// SplitText parte text en trozos de a lo sumo limit unidades UTF-16, en orden y sin perder palabras.
// Corta donde menos se note: entre estudios, párrafos, líneas, frases o palabras y, solo si no hay dónde, a la
// mitad. Un texto que cabe vuelve tal cual.
func SplitText(text string, limit int) []string {
	var parts []string
	rest := []rune(text)
	for {
		fits := runesWithin(rest, limit)
		if fits == len(rest) {
			return append(parts, string(rest))
		}
		cut := cutPoint(rest, fits)
		if part := strings.TrimRightFunc(string(rest[:cut]), unicode.IsSpace); part != "" {
			parts = append(parts, part)
		}
		rest = []rune(strings.TrimLeftFunc(string(rest[cut:]), unicode.IsSpace))
		if len(rest) == 0 {
			return parts
		}
	}
}

// runesWithin es cuántas runas de r caben en limit unidades UTF-16 (al menos una).
func runesWithin(r []rune, limit int) int {
	used := 0
	for i, c := range r {
		size := 1
		if c > 0xFFFF {
			size = 2
		}
		if used+size > limit {
			return max(i, 1)
		}
		used += size
	}
	return len(r)
}

// cutPoint elige dónde cortar r, que sigue más allá de fits. Un corte entre estudios, párrafos, líneas o frases que
// deje una parte de menos de un cuarto no se usa: saldrían más mensajes de los necesarios.
func cutPoint(r []rune, fits int) int {
	boundaries := []func(i int) bool{
		func(i int) bool { return startsStudy(r, i) },
		func(i int) bool { return i > 1 && r[i-1] == '\n' && r[i-2] == '\n' },
		// Una línea con sangría (el video de un estudio) sigue a la anterior.
		func(i int) bool { return r[i-1] == '\n' && r[i] != ' ' },
		func(i int) bool { return startsSentence(r, i) },
	}
	for _, isBoundary := range boundaries {
		for i := fits; i > fits/4 && i > 0; i-- {
			if isBoundary(i) {
				return i
			}
		}
	}
	for i := fits; i > 0; i-- {
		if unicode.IsSpace(r[i]) || unicode.IsSpace(r[i-1]) {
			return i
		}
	}
	return fits
}

// startsStudy dice si en i empieza la preparación de un estudio, como las escriben los mensajes de la cita:
// «- Para *X*: …», «• Para *X*: …» o, tras una línea en blanco, «*X:*».
func startsStudy(r []rune, i int) bool {
	if i < 2 || r[i-1] != '\n' {
		return false
	}
	line := string(r[i:min(i+8, len(r))])
	return line == "- Para *" || line == "• Para *" || (r[i-2] == '\n' && r[i] == '*')
}

// abbreviations son las palabras cuyo punto no cierra una frase.
var abbreviations = []string{"Dr", "Dra", "Sr", "Sra", "Ud", "Uds", "No"}

// startsSentence dice si en i empieza una frase: espacio detrás, punto antes (no el de un número ni el de una
// abreviatura) y mayúscula o signo de apertura.
func startsSentence(r []rune, i int) bool {
	if i < 2 || !unicode.IsSpace(r[i-1]) || !strings.ContainsRune(".!?", r[i-2]) {
		return false
	}
	word := i - 2
	for word > 0 && !unicode.IsSpace(r[word-1]) {
		word--
	}
	if unicode.IsDigit(r[max(i-3, 0)]) || slices.Contains(abbreviations, string(r[word:i-2])) {
		return false
	}
	return unicode.IsUpper(r[i]) || strings.ContainsRune("¿¡*", r[i])
}
