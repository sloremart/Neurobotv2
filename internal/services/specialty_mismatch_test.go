package services

import (
	"strings"
	"testing"
)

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

const (
	name881434 = "ULTRASONOGRAFÍA OBSTETRICA CON PERFIL BIOFISICO"
	name881435 = "ECOGRAFÍA OBSTÉTRICA CON EVALUACION DE CIRCULACION\nPLACENTARIA Y FETAL"
	name881436 = "ECOGRAFIA OBSTETRICA CON TRANSLUCENCIA NUCAL"
	name881437 = "ECOGRAFIA OBSTETRICA CON DETALLE ANATOMICO"
	name890364 = "CONSULTA DE CONTROL O DE SEGUIMIENTO POR ESPECIALISTA EN MEDICINA FISICA Y REHABILITACION"
)

// Las tildes, los saltos de línea y la grafía de «translucencia» no hacen otra especialidad.
func TestOCRSpecialtyMismatch_IgnoresSpelling(t *testing.T) {
	cases := []struct {
		read, catalog string
		want          bool
	}{
		{"ECOGRAFIA OBSTETRICA CON EVALUACION DE CIRCULACION PLACENTARIA Y FETAL", name881435, false},
		{"ECOGRAFÍA OBSTÉTRICA CON DETALLE ANATÓMICO [20-24 SEMANAS]//", name881437, false},
		{"Ecografía obstétrica con detalle\nanatómico", name881437, false},
		{"ECOGRAFÍA OBSTÉTRICA CON PERFIL BIOFÍSICO", name881434, false},
		{"ECOGRAFIA OBSTETRICA CON TRASLUCENCIA NUCAL", name881436, false},
		// El nombre cortado y el vacío no dicen otra cosa que el catálogo.
		{"ECOGRAFIA OBSTETRICA CON DETALLE", name881437, false},
		{"", name881437, false},
		{" // ", name881436, false},

		{"ECOGRAFIA OBSTETRICA CON TRANSLUCENCIA NUCAL", name881434, true},
		{"ECOGRAFÍA OBSTÉTRICA CON DETALLE ANATÓMICO", name881436, true},
		{"ECOGRAFIA OBSTETRICA CON DETALLE", name881436, true},
		{"ECOGRAFIA OBSTETRICA", name881437, true},
		{"CONSULTA DE CONTROL POR ESPECIALISTA EN OTORRINOLARINGOLOGÍA", name890364, true},
		{"CONSULTA DE CONTROL POR ESPECIALISTA EN PSIQUIATRÍA", name890364, true},
		{"CONSULTA DE CONTROL POR ESPECIALISTA EN ORTOPEDIA Y TRAUMATOLOGÍA", name890364, true},
		{"CONSULTA DE CONTROL POR ESPECIALISTA EN NEUROLOGÍA", name890364, true},
		{"CONSULTA POR GINECOLOGÍA Y OBSTETRICIA", name890364, true},
	}
	for _, c := range cases {
		if got := OCRSpecialtyMismatch(c.read, c.catalog); got != c.want {
			t.Errorf("OCRSpecialtyMismatch(%q, %q) = %v, quiero %v", c.read, c.catalog, got, c.want)
		}
	}
}

// Ningún nombre del catálogo activo choca consigo mismo, con tildes o sin ellas, en una línea o en dos.
func TestOCRSpecialtyMismatch_CatalogNeverConflictsWithItself(t *testing.T) {
	catalog := catalogFromTSV(t, "testdata/cups_catalog_active.tsv")
	if len(catalog) < 200 {
		t.Fatalf("solo %d filas", len(catalog))
	}
	for _, c := range catalog {
		plain := strings.Join(strings.Fields(accentFolder.Replace(strings.ToUpper(c.Name))), " ")
		for _, pair := range [][2]string{{c.Name, c.Name}, {plain, c.Name}, {c.Name, plain}} {
			if OCRSpecialtyMismatch(pair[0], pair[1]) {
				t.Errorf("%s: choque de especialidad de %q con %q", c.Code, pair[0], pair[1])
			}
			if CupsNamesConflict(pair[0], pair[1]) {
				t.Errorf("%s: se contradicen %q y %q", c.Code, pair[0], pair[1])
			}
			if CompareReadToCatalog(pair[0], pair[1]) != CupsNamesEqual {
				t.Errorf("%s: %q no es igual a %q", c.Code, pair[0], pair[1])
			}
		}
	}
}

// «Traslucencia» y «translucencia» son la misma palabra.
func TestCompareReadToCatalog_Translucency(t *testing.T) {
	if got := CompareReadToCatalog("ECOGRAFÍA OBSTÉTRICA CON TRASLUCENCIA NUCAL", name881436); got != CupsNamesEqual {
		t.Errorf("= %v", got)
	}
}
