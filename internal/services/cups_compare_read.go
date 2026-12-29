package services

import (
	"slices"
	"strings"
)

// CompareReadToCatalog compara el nombre que leyó el OCR junto a un código que no sirve con el de un procedimiento
// del catálogo. Es CompareCupsNames sobre las formas canónicas, las mismas de la asignación por nombre: «RM CEREBRO»
// es «RESONANCIA NUCLEAR MAGNETICA DE CEREBRO». Si solo los separa un contraste que puede ser el mismo
// (contrastsMayMatch) es CupsNamesByPrefix: duda, ni se corrige ni se descarta.
func CompareReadToCatalog(read, catalogName string) CupsNameMatch {
	r, row := newReadSide(canonicalOrderName(read)), rowOf(catalogName)
	pair := r.canon + " " + row.canon
	if match := compareNameWords(r.words, row.words, pair); match != CupsNamesDiffer {
		return match
	}
	rc, cc := contrastOf(r.canon), contrastOf(row.canon)
	// Callar el contraste y decir «simple» puede ser lo mismo.
	silentOrSimple := rc == contrastSimple && cc == contrastSilent || rc == contrastSilent && cc == contrastSimple
	if (silentOrSimple || contrastsMayMatch(rc, cc)) &&
		compareNameWords(withoutContrast(r.words), withoutContrast(row.words), pair) != CupsNamesDiffer {
		return CupsNamesByPrefix
	}
	return CupsNamesDiffer
}

// CupsNamesAlike dice si el nombre leído habla de lo mismo que el del catálogo, sin llegar a ser el mismo
// procedimiento: no se contradicen, comparten la modalidad si los dos la dicen, y comparten la especialidad o la
// región. No sirve para corregir un código, solo para sospechar que se leyó mal: «CONTROL NEUROCIRUGIA» no se
// parece a «CONTROL NEUROLOGIA», que tiene el código a un dígito y es otro servicio.
func CupsNamesAlike(read, catalogName string) bool {
	r, row := newReadSide(canonicalOrderName(read)), rowOf(catalogName)
	if len(r.words) == 0 || CupsNamesConflict(read, catalogName) {
		return false
	}
	rm, cm := modalityGroup.groupValues(r.canon), modalityGroup.groupValues(row.canon)
	if len(rm) > 0 && len(cm) > 0 && disjoint(rm, cm) {
		return false
	}
	for _, g := range []qualifierGroup{spineGroup, regionGroup} {
		if rv, cv := g.groupValues(r.canon), g.groupValues(row.canon); len(rv) > 0 && len(cv) > 0 {
			return !disjoint(rv, cv)
		}
	}
	// Sin región, la especialidad del catálogo tiene que estar entera en lo leído: «TERAPIA FISICA» no es una
	// consulta de «FISICA Y REHABILITACION».
	specialty := contentOf(row.coreWords, catalogNoise)
	return len(specialty) > 0 && allWordsIn(specialty, r.words, pluralWord)
}

var modalityGroup = qualifierGroup{values: modalityValues}

// MayBeSameStudy dice si un renglón que no se entendió puede ser el mismo estudio que otro procedimiento de la orden
// (con otro contraste, otra cantidad u otro lado): la misma modalidad y región, o la misma especialidad. Ante la
// falta de región en un renglón de la misma modalidad, sí.
func MayBeSameStudy(read, catalogName string) bool {
	r, row := newReadSide(canonicalOrderName(read)), rowOf(catalogName)
	rm, cm := modalityGroup.groupValues(r.canon), modalityGroup.groupValues(row.canon)
	if len(rm) > 0 && len(cm) > 0 && disjoint(rm, cm) {
		return false
	}
	hasRegion := false
	// El segmento primero: toda columna comparte la región COLUMNA, y la cervical no es la lumbar.
	for _, g := range []qualifierGroup{spineGroup, regionGroup} {
		rv, cv := g.groupValues(r.canon), g.groupValues(row.canon)
		if len(rv) > 0 && len(cv) > 0 {
			return !disjoint(rv, cv)
		}
		hasRegion = hasRegion || len(rv) > 0
	}
	if len(rm) > 0 && len(cm) > 0 && !hasRegion {
		return true
	}
	specialty := contentOf(row.coreWords, catalogNoise)
	return slices.ContainsFunc(r.content, func(w string) bool {
		return slices.ContainsFunc(specialty, func(c string) bool { return prefixWord(w, c) })
	})
}

// clearerMayAdd es lo que una lectura más clara puede precisar sin ser otro estudio; el lado (sideValues) también.
var clearerMayAdd = map[string]bool{"LATERAL": true, "ARTICULACION": true, "COLUMNA": true}

// SameStudyRead dice si otra lectura más clara es el mismo estudio que un renglón que no se entendió. Todo lo que
// decía el renglón (sin el contraste, si no se entendía, ni el diagnóstico) tiene que estar en la clara, con el lado,
// el doppler, FUNCIONAL, DINAMICA o COMPARATIVAS; y la clara solo puede añadir el lado o las proyecciones. Un renglón
// sin región no se puede reconocer. Ante la duda, no: el renglón se perdería sin que nadie lo viera.
func SameStudyRead(unclear, clearer string) bool {
	head, diagnosis, _ := splitDiagnosis(foldProcedureText(unclear))
	// Tras el diagnóstico puede ir otro estudio u otro lado («RX TORAX DX TRAUMA RX REJA COSTAL»).
	if d := canonicalOrderName(diagnosis); len(modalityGroup.groupValues(d)) > 0 || slices.ContainsFunc(strings.Fields(d), func(w string) bool { return sideValues[w] != "" }) {
		return false
	}
	clearHead, _, _ := splitDiagnosis(foldProcedureText(clearer))
	a, b := canonicalOrderName(head), canonicalOrderName(clearHead)
	if len(regionGroup.groupValues(a))+len(spineGroup.groupValues(a)) == 0 || levelsContradictRegion(a+" "+b) {
		return false
	}
	ac, bc := contrastOf(a), contrastOf(b)
	if ac != contrastUnknown && ac != bc {
		return false
	}
	said, read := withoutContrast(distinctiveWords(a)), withoutContrast(distinctiveWords(b))
	missing := func(words, from []string, mayAdd func(string) bool) bool {
		return slices.ContainsFunc(words, func(w string) bool {
			return !mayAdd(w) && !slices.ContainsFunc(from, func(o string) bool { return pluralWord(w, o) })
		})
	}
	return !missing(said, read, func(w string) bool { return clearerMayAdd[w] && w != "LATERAL" }) &&
		!missing(read, said, func(w string) bool { return clearerMayAdd[w] || sideValues[w] != "" })
}
