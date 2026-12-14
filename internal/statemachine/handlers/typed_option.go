package handlers

import (
	"strings"

	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// rowsTextToOption es el TextToOption de un paso de lista: el texto escrito igual al título de una
// fila (sin mayúsculas, tildes ni puntuación final; «Casado/a» también como «casado» o «casada»)
// se toma como esa fila (N11). Un texto que encaja con dos filas no se traduce.
func rowsTextToOption(rows []sm.ListRow) func(string) string {
	labels := make(map[string]string, len(rows))
	for _, r := range rows {
		labels[r.ID] = r.Title
	}
	return labelTextToOption(labels)
}

// labelTextToOption traduce el texto escrito al id cuyo rótulo es ese texto (ver rowsTextToOption);
// labels va de id a rótulo.
func labelTextToOption(labels map[string]string) func(string) string {
	byText := map[string]string{}
	add := func(text, id string) {
		if prev, ok := byText[text]; ok && prev != id {
			byText[text] = "" // ambiguo: nunca se adivina
			return
		}
		byText[text] = id
	}
	for id, label := range labels {
		norm := normalizeOptionText(label)
		add(norm, id)
		if base, ok := strings.CutSuffix(norm, "/a"); ok && strings.HasSuffix(base, "o") {
			add(base, id)                              // «casado»
			add(strings.TrimSuffix(base, "o")+"a", id) // «casada»
		}
	}
	return func(text string) string {
		return byText[normalizeOptionText(text)]
	}
}

// normalizeOptionText deja un rótulo o lo escrito comparable: minúsculas, sin tildes, espacios
// colapsados y sin la puntuación final.
func normalizeOptionText(s string) string {
	repl := strings.NewReplacer("á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u", "ü", "u")
	s = repl.Replace(strings.ToLower(s))
	s = strings.Join(strings.Fields(s), " ")
	return strings.TrimRight(s, ".,;:!¡?¿ ")
}
