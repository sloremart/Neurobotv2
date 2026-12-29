package services

import "strings"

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
	externalKeywords := []string{
		"OTORRINOLARING", "OTORRIN",
		"CARDIOLOG",
		"GASTROENTEROLOG", "GASTRO",
		"DERMATOLOG",
		"OFTALMOLOG",
		"UROLOG",
		"GINECOLOG", "OBSTETRIC",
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
	for _, kw := range externalKeywords {
		if strings.Contains(ocr, kw) && !strings.Contains(cat, kw) {
			return true
		}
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
