package utils

import (
	"regexp"
	"strconv"
	"strings"
)

// BaseCupCode extrae el código CUPS base quitando el sufijo numérico SIESA.
// SIESA almacena los procedimientos con la cantidad embebida en el código
// (ej: "891509-16" = neuroconducción × 16 nervios). Antares solo tiene "891509".
func BaseCupCode(code string) string {
	if idx := strings.LastIndex(code, "-"); idx > 0 {
		if _, err := strconv.Atoi(code[idx+1:]); err == nil {
			return code[:idx]
		}
	}
	return code
}

// CupQuantity devuelve la cantidad embebida en el código CUPS: el sufijo numérico si existe
// (ej: "891509-8" → 8), o 1 si no hay sufijo (ej: "891509", "891704PED" → 1). Espeja a
// BaseCupCode: lo que BaseCupCode quita como sufijo, CupQuantity lo interpreta como la cantidad
// de unidades del procedimiento. Validado contra la BD (2026-06-24): el precio en sis_proc_precios
// es plano entre base y variantes (precio UNITARIO) y al facturar la clínica expande "891509-8" en
// 8 filas del CUP base — el sufijo ES la cantidad, no un multiplicador de la columna Cantidad.
func CupQuantity(code string) int {
	if idx := strings.LastIndex(code, "-"); idx > 0 {
		if n, err := strconv.Atoi(code[idx+1:]); err == nil && n > 0 {
			return n
		}
	}
	return 1
}

var concatenatedModifierRest = regexp.MustCompile(`^0*[1-9]?0*$`)

// StripConcatenatedModifier quita de un código CUPS el modificador que el OCR pega al final
// (ej: "8903640100" → "890364"). Solo aplica si el código es solo dígitos, mide de 7 a 11 y lo que
// sigue a los 6 primeros dígitos son ceros con a lo sumo un dígito distinto de cero. No consulta el
// catálogo: eso lo decide quien llama.
func StripConcatenatedModifier(code string) (string, bool) {
	if len(code) < 7 || len(code) > 11 {
		return "", false
	}
	for _, r := range code {
		if r < '0' || r > '9' {
			return "", false
		}
	}
	if !concatenatedModifierRest.MatchString(code[6:]) {
		return "", false
	}
	return code[:6], true
}

// noCupCodeTexts es lo que el modelo escribe cuando la orden no trae código, en vez de dejarlo vacío.
var noCupCodeTexts = map[string]bool{
	"NULL": true, "NIL": true, "N/A": true, "NA": true, "NONE": true, "-": true,
	"SIN CÓDIGO": true, "SIN CODIGO": true, "NO REGISTRA": true, "NO APLICA": true,
}

// spacedCupCode es un CUPS de seis cifras escrito con puntos o espacios («88.3.1.01»), con su cantidad o sin ella.
var spacedCupCode = regexp.MustCompile(`^((?:\d[. ]*){5}\d)[. ]*(-\d+)?$`)

// zerosCupCode es un código de solo ceros, con su cantidad o sin ella.
var zerosCupCode = regexp.MustCompile(`^0+(-\d+)?$`)

// CleanReadCupCode deja el código que leyó el OCR (o escribió un asesor) como lo trae el catálogo: sin los puntos
// con que lo escriben algunas órdenes, y vacío si es un «null» o solo ceros (relleno del modelo cuando la orden no
// trae código). Lo que no tiene esa forma no cambia.
func CleanReadCupCode(code string) string {
	code = strings.TrimSpace(code)
	if noCupCodeTexts[strings.ToUpper(code)] {
		return ""
	}
	if m := spacedCupCode.FindStringSubmatch(code); m != nil {
		code = strings.NewReplacer(".", "", " ", "").Replace(m[1]) + m[2]
	}
	if zerosCupCode.MatchString(code) {
		return ""
	}
	return code
}
