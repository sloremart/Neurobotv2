package services

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// MergeEmgAndDependentCups fusiona los CUPS de la orden EMG (2ª orden) con los dependientes
// guardados de la 1ª orden (emg_dep_cups_json). Devuelve el JSON combinado para ocr_cups_json y
// cuántos renglones quedaron de cada orden. Un depCupsJSON vacío o inválido → solo los EMG.
//
// Un renglón de la primera se quita solo si la de EMG trae el mismo sin lugar a duda (sameOrderLine), uno por uno; con
// cualquier diferencia quedan los dos. Lo que solo trae la primera va marcado (CUPSEntry.FirstOrder).
func MergeEmgAndDependentCups(emgCups []CUPSEntry, depCupsJSON string) (string, int, int) {
	var depCups []CUPSEntry
	if depCupsJSON != "" {
		_ = json.Unmarshal([]byte(depCupsJSON), &depCups)
	}
	depCups = linesNotIn(depCups, emgCups, sameOrderLine)
	for i := range depCups {
		depCups[i].FirstOrder = true
	}
	mergedJSON, _ := json.Marshal(slices.Concat(emgCups, depCups))
	return string(mergedJSON), len(emgCups), len(depCups)
}

// LinesStillMissing son los renglones ya validados de una orden que no están en otra también validada. El mismo
// código puede venir con otro nombre en la otra foto; no lo es si los nombres leídos se contradicen (otro lado, otra
// región) o cambian los datos (orderDataKey).
func LinesStillMissing(lines, order []CUPSEntry) []CUPSEntry {
	return linesNotIn(lines, order, func(a, b CUPSEntry) bool {
		_, a.Name, _ = strings.Cut(a.ReadKey(), "|")
		_, b.Name, _ = strings.Cut(b.ReadKey(), "|")
		return a.Code == b.Code && orderDataKey(a) == orderDataKey(b) && !CupsNamesConflict(a.Name, b.Name)
	})
}

// linesNotIn son los renglones de lines sin pareja en order: cada uno de order cuenta por uno solo.
func linesNotIn(lines, order []CUPSEntry, same func(a, b CUPSEntry) bool) []CUPSEntry {
	unmatched := slices.Clone(order)
	return slices.DeleteFunc(slices.Clone(lines), func(line CUPSEntry) bool {
		i := slices.IndexFunc(unmatched, func(c CUPSEntry) bool { return same(c, line) })
		if i < 0 {
			return false
		}
		unmatched = slices.Delete(unmatched, i, i+1)
		return true
	})
}

// sameOrderLine dice si dos órdenes traen el mismo renglón: el código y el nombre como venían escritos, la cantidad, la
// sedación, el contraste y las observaciones. Sin código no se sabe.
func sameOrderLine(a, b CUPSEntry) bool {
	line := func(c CUPSEntry) string {
		return fmt.Sprintf("%s|%d|%t|%t|%s", c.ReadKey(), max(c.Quantity, 1), c.IsSedated, c.IsContrasted, foldLine(c.Observations))
	}
	return !strings.HasPrefix(a.ReadKey(), "|") && line(a) == line(b)
}

// ReadKey es el código y el nombre como venían en la orden, sin mayúsculas, tildes ni espacios de más.
func (c CUPSEntry) ReadKey() string {
	if c.ReadAs != "" {
		return c.ReadAs
	}
	return foldLine(c.Code) + "|" + foldLine(c.Name)
}

func foldLine(text string) string { return strings.Join(strings.Fields(FoldText(text)), " ") }
