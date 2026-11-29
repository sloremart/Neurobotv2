// Package session gestiona las sesiones del chat; aquí, los CUPS del cierre por inactividad (vista Fricción).
package session

import (
	"encoding/json"
	"regexp"
)

// maxInactivityCups acota los CUPS que viajan en session_closed_inactivity.
const maxInactivityCups = 20

var inactivityCupsPattern = regexp.MustCompile(`^[0-9A-Za-z-]{1,20}$`)

// inactivityCupsCodes junta los CUPS de una sesión que se cierra por inactividad, para la vista
// Fricción del dashboard: primero el que estaba en curso (cups_code), luego los de la orden leída
// (ocr_cups_json), sin duplicados, solo códigos con forma de CUPS y como mucho maxInactivityCups.
// Un JSON roto no impide nada: se usa lo que haya.
func inactivityCupsCodes(cupsCode, ocrJSON string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(code string) {
		if len(out) >= maxInactivityCups || seen[code] || !inactivityCupsPattern.MatchString(code) {
			return
		}
		seen[code] = true
		out = append(out, code)
	}
	add(cupsCode)
	if ocrJSON != "" {
		var entries []struct {
			Code string `json:"cups_code"`
		}
		if json.Unmarshal([]byte(ocrJSON), &entries) == nil {
			for _, e := range entries {
				add(e.Code)
			}
		}
	}
	return out
}
