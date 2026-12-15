package utils

import (
	"regexp"
	"strings"
)

// diagnosisCodeRe es la forma de un código CIE-10: una letra, dos números y, opcional, un punto y uno o
// dos caracteres más (M518, M51.8, G40.9, S72X, C50.91).
var diagnosisCodeRe = regexp.MustCompile(`^[A-Za-z][0-9]{2}(\.?[0-9A-Za-z]{1,2})?$`)

// IsDiagnosisCode dice si el código tiene forma de diagnóstico CIE-10. Un CUPS son números (a veces con
// sufijo: 891509-16, 891704PED), nunca empieza por letra: un código así que trae la lectura de la orden
// salió de la impresión diagnóstica, no de la tabla de procedimientos.
func IsDiagnosisCode(code string) bool {
	return diagnosisCodeRe.MatchString(strings.TrimSpace(code))
}
