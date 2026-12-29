package services

import (
	"regexp"
	"slices"
	"strings"
)

// OCRSpecialtyMismatch detecta cuando el nombre leído por el OCR indica una especialidad médica
// claramente distinta a la que tiene el catálogo para el código encontrado. Esto ocurre cuando el
// OCR confunde dígitos similares (ej: 890382 Otorrinolaringología → 890364 Fisiatría). Si hay
// discordancia, el CUPS se descarta para que el flujo escale al agente en lugar de agendar el
// procedimiento equivocado.
//
// Solo detecta especialidades ajenas a la clínica (neurología, fisiatría, imágenes) — no genera
// falsos positivos en procedimientos propios aunque tengan palabras genéricas compartidas.
//
// Se compara sin tildes, signos ni saltos de línea: el catálogo y las órdenes los escriben de las dos formas
// («OBSTÉTRICA», «OBSTETRICA»). Un nombre vacío no dice ninguna especialidad.
func OCRSpecialtyMismatch(ocrName, catalogName string) bool {
	ocr := foldSpecialtyText(ocrName)
	cat := foldSpecialtyText(catalogName)
	if ocr == "" {
		return false
	}

	// Especialidades externas: si el OCR las menciona pero el catálogo NO → error de dígito.
	// Salvo la gineco-obstetricia, solo en una consulta: en un examen «ONCOLÓGICO» o «SEDACIÓN POR ANESTESIÓLOGO» no lo
	// hacen ajeno.
	for _, kw := range []string{"GINECOLOG", "OBSTETRIC", "REFLEJO NEUROLOGICO"} {
		if strings.Contains(ocr, kw) && !strings.Contains(cat, kw) {
			return true
		}
	}
	consultKeywords := []string{
		"NEUROLOG",
		"OTORRINOLARING", "OTORRIN",
		"CARDIOLOG",
		"GASTROENTEROLOG", "GASTRO",
		"DERMATOLOG",
		"OFTALMOLOG",
		"UROLOG",
		"ORTOPED", "TRAUMATOLOG",
		"PSIQUIAT",
		"ENDOCRINOLOG",
		"ONCOLOG",
		"REUMATOLOG",
		"ANESTESIOL",
		"NEUMOLOG",
		"INFECTOLOG",
		"HEMATOLOG",
	}
	if strings.Contains(cat, "CONSULTA") || readsConsultation(ocr, consultKeywords) {
		for _, kw := range consultKeywords {
			if mentionsSpecialty(ocr, kw) && !mentionsSpecialty(cat, kw) {
				return true
			}
		}
	}
	if strings.Contains(cat, "OBSTETRIC") && otherObstetricStudy(ocr, cat) {
		return true
	}

	// Términos de sub-procedimiento críticos: si el OCR los menciona pero el catálogo NO,
	// el código CUPS fue probablemente mal leído (ej: 881436 translucencia → 881431 transabdominal).
	// Se chequea en ambas direcciones para cubrir OCR correcto con código erróneo.
	specificKeywords := []string{
		"TRANSLUCENCIA",     // ecografía obstétrica semana 11-14
		"DETALLE ANATOMICO", // ecografía semana 22-24
	}
	for _, kw := range specificKeywords {
		ocrHas := strings.Contains(ocr, kw)
		catHas := strings.Contains(cat, kw)
		// «CON DETALLE» al final es «CON DETALLE ANATOMICO» cortado: ninguna otra fila lo dice.
		if catHas && !ocrHas && kw == "DETALLE ANATOMICO" {
			ocrHas = strings.HasSuffix(ocr, " CON DETALLE")
		}
		if ocrHas != catHas {
			return true
		}
	}
	return false
}

// foldSpecialtyText es FoldText con un solo espacio entre palabras y una sola grafía de «translucencia».
func foldSpecialtyText(text string) string {
	return strings.ReplaceAll(strings.Join(strings.Fields(FoldText(text)), " "), "TRASLUCENCIA", "TRANSLUCENCIA")
}

// consultationStartRe es como empieza una remisión a un especialista que no dice «consulta».
var consultationStartRe = regexp.MustCompile(`^(?:VALORACION|CONTROL|SEGUIMIENTO|CITA|REMISION)\b`)

// readsConsultation dice si el nombre leído es de una consulta: lo dice, o empieza por la remisión o la especialidad.
func readsConsultation(ocr string, specialties []string) bool {
	return strings.Contains(ocr, "CONSULTA") || strings.Contains(ocr, "ESPECIALISTA") || consultationStartRe.MatchString(ocr) ||
		slices.ContainsFunc(specialties, func(kw string) bool { return strings.HasPrefix(ocr, kw) })
}

// mentionsSpecialty busca la especialidad; UROLOG no cuenta dentro de NEUROLOGÍA.
func mentionsSpecialty(name, kw string) bool {
	if kw == "UROLOG" {
		name = strings.ReplaceAll(name, "NEUROLOG", "")
	}
	return strings.Contains(name, kw)
}

// otherObstetricStudy dice si lo leído nombra otro estudio obstétrico que el del catálogo. «ECOGRAFIA OBSTETRICA» a
// secas no dice ninguno. La vía o el doppler no cuentan si lo leído ya dice lo que distingue a la fila («TRANSABDOMINAL
// CON DETALLE ANATOMICO» es la del detalle).
func otherObstetricStudy(ocr, cat string) bool {
	only := func(kw string) bool { return strings.Contains(ocr, kw) && !strings.Contains(cat, kw) }
	same := func(kws ...string) bool {
		return slices.ContainsFunc(kws, func(kw string) bool { return strings.Contains(ocr, kw) && strings.Contains(cat, kw) })
	}
	switch {
	case only("BIOFISICO"), only("CIRCULACION"):
		return true
	case only("FETAL") && strings.Contains(cat, "DOPPLER"):
		return !strings.Contains(ocr, "DOPPLER")
	case only("DOPPLER") && !same("BIOFISICO", "TRANSLUCENCIA", "DETALLE ANATOMICO", "FETAL"):
		return true
	case only("TRANSABDOMINAL"), only("TRANSVAGINAL"):
		return !same("BIOFISICO", "TRANSLUCENCIA", "DETALLE ANATOMICO", "CIRCULACION")
	}
	return false
}
