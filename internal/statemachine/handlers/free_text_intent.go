package handlers

import (
	"sort"
	"strings"
)

// maxFreeTextWords es el largo máximo (en palabras) de un texto que se traduce a una opción: un
// párrafo largo que de pasada nombra una palabra clave no es una elección.
const maxFreeTextWords = 12

// matchFreeText traduce un texto libre a UNA opción de la tabla (frase normalizada → opción).
// Normaliza (minúsculas, sin tildes ni puntuación), busca cada frase como palabras completas —la más
// larga primero, y lo ya reconocido no vuelve a contar, así «mis citas» gana a «cita»— y devuelve la
// opción solo si todas las coincidencias apuntan a la MISMA. Sin coincidencia, o con dos opciones
// distintas, devuelve "": el paso sigue como si no existiera la traducción.
// `allowed` (si no es nil) limita las opciones a las que el paciente tiene delante.
func matchFreeText(text string, table map[string]string, allowed map[string]bool) string {
	norm := normalizeEntityInput(text)
	if norm == "" || len(strings.Fields(norm)) > maxFreeTextWords {
		return ""
	}
	phrases := make([]string, 0, len(table))
	for p := range table {
		phrases = append(phrases, p)
	}
	sort.Slice(phrases, func(i, j int) bool {
		wi, wj := len(strings.Fields(phrases[i])), len(strings.Fields(phrases[j]))
		if wi != wj {
			return wi > wj
		}
		return phrases[i] < phrases[j]
	})

	rest := " " + norm + " "
	found := ""
	for _, p := range phrases {
		needle := " " + p + " "
		if !strings.Contains(rest, needle) {
			continue
		}
		rest = strings.ReplaceAll(rest, needle, " ")
		opt := table[p]
		if allowed != nil && !allowed[opt] {
			continue
		}
		if found != "" && found != opt {
			return ""
		}
		found = opt
	}
	return found
}

// mainMenuWords: palabras (sin tildes) que el paciente escribe en vez de tocar una fila del menú.
var mainMenuWords = map[string]string{
	"agendar":           "agendar",
	"agenda":            "agendar",
	"cita":              "agendar",
	"cita nueva":        "agendar",
	"citas nueva":       "agendar",
	"programar":         "agendar",
	"resultado":         "resultados",
	"resultados":        "resultados",
	"imagen":            "imagenes",
	"imagenes":          "imagenes",
	"mis citas":         "consultar",
	"citas programadas": "consultar",
	"consultar":         "consultar",
	"cancelar":          "consultar",
	"confirmar":         "consultar",
	"reprogramar":       "consultar",
	"ubicacion":         "ubicacion",
	"direccion":         "ubicacion",
	"donde quedan":      "ubicacion",
	"donde estan":       "ubicacion",
	"siau":              "siau",
	"queja":             "siau",
	"reclamo":           "siau",
	"sugerencia":        "siau",
	"peticion":          "siau",
	"felicitacion":      "siau",
	"medicamento":       "medicamentos",
	"medicamentos":      "medicamentos",
}

// mainMenuTextToOption arma el traductor del menú principal para las filas que ESTE menú ofrece.
func mainMenuTextToOption(offered []string) func(string) string {
	allowed := make(map[string]bool, len(offered))
	for _, o := range offered {
		allowed[o] = true
	}
	return func(text string) string { return matchFreeText(text, mainMenuWords, allowed) }
}

// clientTypeWords: el tipo de cliente escrito → el payload de la lista (ct_1..ct_6).
var clientTypeWords = map[string]string{
	"particular":         "ct_1",
	"eps":                "ct_2",
	"prepagada":          "ct_3",
	"medicina prepagada": "ct_3",
	"regimen especial":   "ct_4",
	"especial":           "ct_4",
	"arl":                "ct_5",
	"poliza":             "ct_6",
}

func clientTypeFromText(text string) string { return matchFreeText(text, clientTypeWords, nil) }

// entityHelpWords: lo que el paciente escribe cuando no encuentra su entidad en la lista.
var entityHelpWords = map[string]string{
	"no se":      "help",
	"otra":       "help",
	"no aparece": "help",
	"ninguna":    "help",
	"eps":        "help",
	"particular": "help",
}

func isEntityHelpText(text string) bool { return matchFreeText(text, entityHelpWords, nil) != "" }

// entityHelpText es la ayuda guiada del número de entidad (se da una vez por visita al paso).
const entityHelpText = "No encontré esa respuesta en la lista 🙂. Busca el *número* de tu entidad en la lista y escríbelo. " +
	"Si tu entidad no aparece, escribe *asesor*."
