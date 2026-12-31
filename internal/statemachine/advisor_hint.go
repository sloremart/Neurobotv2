package statemachine

import (
	"regexp"
	"strings"
)

// SUGERENCIA PARA EL ASESOR dentro de su nota: lo que el bot sospecha y no puede dar por cierto. El asistente virtual lee
// esa misma nota, así que se le quita (WithoutAdvisorHints): ni decide con ella ni se la dice al paciente.

const advisorHintOpening = " [Sugerencia para el asesor, sin confirmar: "

var advisorHint = regexp.MustCompile(regexp.QuoteMeta(advisorHintOpening) + `[^\]]*\]`)

// AdvisorHint es una sugerencia, con su espacio delante, para sumar a la nota del asesor.
func AdvisorHint(text string) string {
	return advisorHintOpening + strings.ReplaceAll(text, "]", ")") + ". Verifícalo en la orden]"
}

// WithoutAdvisorHints es la nota sin esas sugerencias.
func WithoutAdvisorHints(note string) string { return advisorHint.ReplaceAllString(note, "") }
