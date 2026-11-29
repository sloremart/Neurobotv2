package handlers

import (
	"sort"
	"strings"
)

// maxFreeTextWords es el largo máximo (en palabras) de un texto que se traduce a una opción: un
// párrafo largo que de pasada nombra una palabra clave no es una elección.
const maxFreeTextWords = 12

// freeTextEntry es una frase (sin tildes) y la opción a la que apunta. `weak` marca las palabras
// que solo deciden cuando nada más habla («cita», «agenda»): cualquier verbo claro les gana.
type freeTextEntry struct {
	phrase string
	option string
	weak   bool
}

// freeTextTable es una tabla de frases ya ordenada (la más larga primero), armada una sola vez.
type freeTextTable []freeTextEntry

func newFreeTextTable(entries ...freeTextEntry) freeTextTable {
	t := freeTextTable(entries)
	sort.SliceStable(t, func(i, j int) bool {
		wi, wj := len(strings.Fields(t[i].phrase)), len(strings.Fields(t[j].phrase))
		if wi != wj {
			return wi > wj
		}
		return t[i].phrase < t[j].phrase
	})
	return t
}

func ft(phrase, option string) freeTextEntry { return freeTextEntry{phrase: phrase, option: option} }
func ftWeak(phrase, option string) freeTextEntry {
	return freeTextEntry{phrase: phrase, option: option, weak: true}
}

// matchFreeText traduce un texto libre a UNA opción de la tabla. Normaliza (minúsculas, sin tildes
// ni puntuación), busca cada frase como palabras completas —la más larga primero, y lo ya
// reconocido no vuelve a contar, así «mis citas» gana a «cita»— y devuelve la opción solo si todas
// las coincidencias firmes apuntan a la MISMA; las débiles solo deciden si no hay ninguna firme.
// Sin coincidencia, o con dos opciones distintas, devuelve "": el paso sigue como si no existiera la
// traducción. `allowed` (si no es nil) limita las opciones a las que el paciente tiene delante.
// `rejectNo` descarta el texto con la palabra «no» («no quiero agendar»).
func matchFreeText(text string, table freeTextTable, allowed map[string]bool, rejectNo bool) string {
	norm := normalizeEntityInput(text)
	words := strings.Fields(norm)
	if len(words) == 0 || len(words) > maxFreeTextWords {
		return ""
	}
	if rejectNo {
		for _, w := range words {
			if w == "no" {
				return ""
			}
		}
	}

	rest := " " + norm + " "
	strong, weak := "", ""
	for _, e := range table {
		needle := " " + e.phrase + " "
		if !strings.Contains(rest, needle) {
			continue
		}
		rest = strings.ReplaceAll(rest, needle, " ")
		if allowed != nil && !allowed[e.option] {
			continue
		}
		if e.weak {
			if weak != "" && weak != e.option {
				return ""
			}
			weak = e.option
			continue
		}
		if strong != "" && strong != e.option {
			return ""
		}
		strong = e.option
	}
	if strong != "" {
		return strong
	}
	return weak
}

// mainMenuWords: palabras (sin tildes) que el paciente escribe en vez de tocar una fila del menú.
// Los verbos de gestión (cancelar, confirmar…) y «mi cita» son `consultar` y ganan a «cita» suelta.
var mainMenuWords = newFreeTextTable(
	ft("agendar", "agendar"),
	ft("programar", "agendar"),
	ft("cita nueva", "agendar"),
	ft("citas nueva", "agendar"),
	ft("nueva cita", "agendar"),
	ft("sacar una cita", "agendar"),
	ft("pedir una cita", "agendar"),
	ftWeak("agenda", "agendar"),
	ftWeak("cita", "agendar"),
	ft("resultado", "resultados"),
	ft("resultados", "resultados"),
	ft("imagen", "imagenes"),
	ft("imagenes", "imagenes"),
	ft("mis citas", "consultar"),
	ft("mi cita", "consultar"),
	ft("tengo una cita", "consultar"),
	ft("tengo cita", "consultar"),
	ft("citas programadas", "consultar"),
	ft("consultar", "consultar"),
	ft("cancelar", "consultar"),
	ft("confirmar", "consultar"),
	ft("reprogramar", "consultar"),
	ft("ubicacion", "ubicacion"),
	ft("direccion", "ubicacion"),
	ft("donde quedan", "ubicacion"),
	ft("donde estan", "ubicacion"),
	ft("siau", "siau"),
	ft("queja", "siau"),
	ft("reclamo", "siau"),
	ft("sugerencia", "siau"),
	ft("peticion", "siau"),
	ft("felicitacion", "siau"),
	ft("medicamento", "medicamentos"),
	ft("medicamentos", "medicamentos"),
)

// mainMenuTextToOption arma el traductor del menú principal para las filas que ESTE menú ofrece.
func mainMenuTextToOption(offered []string) func(string) string {
	allowed := make(map[string]bool, len(offered))
	for _, o := range offered {
		allowed[o] = true
	}
	return func(text string) string { return matchFreeText(text, mainMenuWords, allowed, true) }
}

// clientTypeWords: el tipo de cliente escrito → el payload de la lista (ct_1..ct_6).
var clientTypeWords = newFreeTextTable(
	ft("particular", "ct_1"),
	ft("eps", "ct_2"),
	ft("prepagada", "ct_3"),
	ft("medicina prepagada", "ct_3"),
	ft("regimen especial", "ct_4"),
	ft("especial", "ct_4"),
	ft("arl", "ct_5"),
	ft("poliza", "ct_6"),
)

func clientTypeFromText(text string) string { return matchFreeText(text, clientTypeWords, nil, true) }

// entityHelpWords: lo que el paciente escribe cuando no encuentra su entidad en la lista.
var entityHelpWords = newFreeTextTable(
	ft("no se", "help"),
	ft("otra", "help"),
	ft("no aparece", "help"),
	ft("ninguna", "help"),
	ft("eps", "help"),
	ft("particular", "help"),
)

func isEntityHelpText(text string) bool {
	return matchFreeText(text, entityHelpWords, nil, false) != ""
}

// entityHelpText es la ayuda guiada del número de entidad (se da una vez por visita al paso).
const entityHelpText = "No encontré esa respuesta en la lista 🙂. Busca el *número* de tu entidad en la lista y escríbelo. " +
	"Si tu entidad no aparece, escribe *asesor*."
