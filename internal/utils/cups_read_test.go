package utils

import "testing"

// Lo que el OCR devuelve como código: con los puntos con que lo escriben algunas órdenes, o el texto «null».
func TestCleanReadCupCode(t *testing.T) {
	cases := map[string]string{
		"88.3.1.01": "883101", "90.2.2.10": "902210", "89.0.3.74-2": "890374-2", " 883101 ": "883101",
		"8 8 3 1 0 1": "883101", "88.3.1.01.": "883101",
		"null": "", "NULL": "", "N/A": "", "None": "", "-": "", "": "", "sin código": "", "No registra": "",
		// Relleno del modelo cuando la orden no trae código (conv. 590, 29-dic-2026).
		"000000": "", "0": "", "00.0.0.00": "", "0000-0": "", "000000-1": "",
		"001000": "001000",
		// Lo que no es un código con puntos se queda como está.
		"M54.5": "M54.5", "891402PED": "891402PED", "891509-16": "891509-16", "12.5": "12.5", "8903640100": "8903640100",
	}
	for in, want := range cases {
		if got := CleanReadCupCode(in); got != want {
			t.Errorf("CleanReadCupCode(%q) = %q, quiero %q", in, got, want)
		}
	}
}
