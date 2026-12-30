package services

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// MergeEmgAndDependentCups fusiona los CUPS de la orden EMG (2ª orden) con los dependientes
// guardados de la 1ª orden (emg_dep_cups_json). Devuelve el JSON combinado para ocr_cups_json y
// cuántos renglones quedaron de cada orden. Un depCupsJSON vacío o inválido → solo los EMG.
//
// Lo que traen las dos es la misma solicitud escrita dos veces: queda lo de la orden que pide más unidades, sin
// sumarlas (sumar cobraría dos veces la misma; la menor dejaría sin agendar parte de lo pedido). Dentro de una misma
// orden los renglones repetidos se respetan. Lo que solo trae la primera va marcado (CUPSEntry.FirstOrder).
func MergeEmgAndDependentCups(emgCups []CUPSEntry, depCupsJSON string) (string, int, int) {
	var depCups []CUPSEntry
	if depCupsJSON != "" {
		_ = json.Unmarshal([]byte(depCupsJSON), &depCups)
	}
	emgCups = slices.Clone(emgCups)
	for i := range depCups {
		depCups[i].FirstOrder = true
	}
	for _, key := range mergeKeys(depCups) {
		inEmg, inDep := unitsOf(emgCups, key), unitsOf(depCups, key)
		switch {
		case inEmg == 0:
		case inEmg >= inDep:
			emgCups, depCups = dropRepeated(emgCups, depCups, key)
		default:
			depCups, emgCups = dropRepeated(depCups, emgCups, key)
		}
	}
	mergedJSON, _ := json.Marshal(slices.Concat(emgCups, depCups))
	return string(mergedJSON), len(emgCups), len(depCups)
}

// mergeKey identifica un procedimiento en las dos órdenes: en el bloque de la EMG el sufijo del código es la cantidad;
// en los demás puede ser otro procedimiento.
func mergeKey(c CUPSEntry) string {
	code := strings.TrimSpace(c.Code)
	if base := fisiatriaBlockCode(code); base != "" {
		return base
	}
	return code
}

// mergeKeys son los procedimientos con código de la lista, sin repetir.
func mergeKeys(cups []CUPSEntry) []string {
	var keys []string
	for _, c := range cups {
		if key := mergeKey(c); key != "" && !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	return keys
}

// unitsOf son las unidades que la orden pide de un procedimiento; 0 si no lo trae.
func unitsOf(cups []CUPSEntry, key string) int {
	units := 0
	for _, c := range cups {
		if mergeKey(c) != key {
			continue
		}
		n := max(c.Quantity, 1)
		if fisiatriaBlockCode(key) != "" {
			n *= utils.CupQuantity(strings.TrimSpace(c.Code))
		}
		units += n
	}
	return units
}

// dropRepeated quita de drop el procedimiento, que ya está en keep, y pasa a keep la sedación, el contraste y las
// observaciones que solo dijera el renglón que se quita.
func dropRepeated(keep, drop []CUPSEntry, key string) (kept, rest []CUPSEntry) {
	first := slices.IndexFunc(keep, func(c CUPSEntry) bool { return mergeKey(c) == key })
	for i := range keep {
		if mergeKey(keep[i]) == key {
			keep[i].FirstOrder = false // lo traen las dos
		}
	}
	for _, c := range drop {
		if mergeKey(c) != key {
			rest = append(rest, c)
			continue
		}
		keep[first].IsSedated = keep[first].IsSedated || c.IsSedated
		keep[first].IsContrasted = keep[first].IsContrasted || c.IsContrasted
		if strings.TrimSpace(keep[first].Observations) == "" {
			keep[first].Observations = c.Observations
		}
	}
	return keep, rest
}
