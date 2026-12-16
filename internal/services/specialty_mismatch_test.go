package services

import "testing"

// OCRSpecialtyMismatch es la validación cruzada de especialidad de VALIDATE_OCR, exportada sin
// cambiar su lógica.
func TestOCRSpecialtyMismatch(t *testing.T) {
	cases := []struct {
		read, catalog string
		want          bool
	}{
		{"CONSULTA OTORRINOLARINGOLOGIA", "CONSULTA DE PRIMERA VEZ POR ESPECIALISTA EN FISIATRIA", true},
		{"CONSULTA NEUROLOGIA", "CONSULTA DE PRIMERA VEZ POR ESPECIALISTA EN NEUROLOGIA", false},
		{"ECOGRAFIA OBSTETRICA CON TRASLUCENCIA NUCAL", "ECOGRAFIA OBSTETRICA TRANSABDOMINAL", true},
		{"ECOGRAFIA OBSTETRICA", "ECOGRAFIA OBSTETRICA CON TRASLUCENCIA NUCAL", true},
	}
	for _, c := range cases {
		if got := OCRSpecialtyMismatch(c.read, c.catalog); got != c.want {
			t.Errorf("OCRSpecialtyMismatch(%q, %q) = %v, quiero %v", c.read, c.catalog, got, c.want)
		}
	}
}
