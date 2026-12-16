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
func OCRSpecialtyMismatch(ocrName, catalogName string) bool {
	ocr := strings.ToUpper(ocrName)
	cat := strings.ToUpper(catalogName)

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
		"TRASLUCENCIA", "TRANSLUCENCIA", // ecografía obstétrica semana 11-14
		"DETALLE ANATOMICO", // ecografía semana 22-24
	}
	for _, kw := range specificKeywords {
		ocrHas := strings.Contains(ocr, kw)
		catHas := strings.Contains(cat, kw)
		if ocrHas != catHas {
			return true
		}
	}
	return false
}
