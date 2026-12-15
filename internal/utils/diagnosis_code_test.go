package utils

import "testing"

// Un código de diagnóstico CIE-10 (letra + números) nunca es un CUPS (solo números, a veces con
// sufijo): la lectura de la orden 683 tomó «M518» de la impresión diagnóstica como procedimiento.
func TestIsDiagnosisCode(t *testing.T) {
	for code, want := range map[string]bool{
		"M518": true, "M51.8": true, "G40.9": true, "S72X": true, "Z000": true, "m518": true,
		" M518 ": true, "G409": true, "F32": true, "C50.91": true,
		"883230": false, "879990": false, "891704PED": false, "891509-16": false, "8903640100": false,
		"": false, "M5": false, "MM518": false, "M5188888": false, "12M5": false, "M 518": false,
	} {
		if got := IsDiagnosisCode(code); got != want {
			t.Errorf("IsDiagnosisCode(%q) = %v, quería %v", code, got, want)
		}
	}
}
