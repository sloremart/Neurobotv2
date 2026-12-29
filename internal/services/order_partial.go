package services

import (
	"slices"
	"strings"
)

// wholeOrderWords son comienzos de palabra (forma canónica) de lo que cambia cómo se agenda el resto de la orden:
// la sedación, los bloqueos, los medicamentos, los estudios especiales y lo que se junta en la cita de la EMG.
var wholeOrderWords = []string{
	"SEDACION", "SEDAD", "ANESTES", "BLOQUEO", "INYECCI", "INFUSI", "INFILTRACI", "TOXINA",
	"POLISOMNO", "CPAP", "TITULACION", "SUENO", "VIDEO", "TELEMETRIA", "ELECTROENCEFALO",
	"ELECTROMIO", "NEUROCOND", "POTENCIAL", "REFLEJO", "ONDA",
	"RECONSTRUCCION", "3D", "ADICIONAL", // van con otro estudio de la misma orden (879910, 873444)
}

// LineHoldsWholeOrder dice si un renglón que no se entendió (lo que dice y los códigos que pudo ser) no se puede dejar
// para después: agendar lo demás sin él lo agendaría mal (una resonancia sin su sedación, una EMG sin sus
// neuroconducciones) o se saltaría una regla de la orden entera.
func LineHoldsWholeOrder(name string, candidates []string) bool {
	for _, w := range strings.Fields(canonicalOrderName(name)) {
		if slices.ContainsFunc(wholeOrderWords, func(p string) bool { return strings.HasPrefix(w, p) }) {
			return true
		}
	}
	return slices.ContainsFunc(candidates, func(code string) bool {
		return IsSpecialStudy(code) || IsBloqueoCups(code) ||
			strings.HasPrefix(code, "9308") || strings.HasPrefix(code, "8915") // EMG, neuroconducción y dependientes
	})
}

// BookedTogether dice si dos estudios de la orden van en UNA cita con sus propios cupos (resonanciaCombinations): la
// resonancia de abdomen con la de pelvis.
func BookedTogether(read, catalogName string) bool {
	a, b := canonicalOrderName(read), canonicalOrderName(catalogName)
	pair := func(x, y string) bool {
		return regionGroup.groupValues(x)["ABDOMEN"] && regionGroup.groupValues(y)["PELVIS"]
	}
	return modalityGroup.groupValues(a)["RM"] && modalityGroup.groupValues(b)["RM"] && (pair(a, b) || pair(b, a))
}
