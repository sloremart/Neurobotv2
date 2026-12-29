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

// Entre las obstétricas y ginecológicas, el nombre de una con el código de otra choca; con el suyo, nunca.
func TestOCRSpecialtyMismatch_ObstetricPairs(t *testing.T) {
	obstetric := map[string]bool{
		"881401": true, "881402": true, "881431": true, "881432": true, "881434": true, "881435": true, "881436": true, "881437": true, "882298": true,
	}
	var rows []CupsCandidate
	for _, c := range catalogFromTSV(t, "testdata/cups_catalog_active.tsv") {
		if obstetric[c.Code] {
			rows = append(rows, c)
		}
	}
	if len(rows) != len(obstetric) {
		t.Fatalf("solo %d filas", len(rows))
	}
	for _, read := range rows {
		for _, row := range rows {
			// 881401 y 881402 solo se distinguen por la vía, que la mira CupsNamesConflict.
			gynecologic := strings.Contains(read.Name, "GINECOLOGICA") && strings.Contains(row.Name, "GINECOLOGICA")
			if gynecologic && read.Code != row.Code {
				if !CupsNamesConflict(read.Name, row.Name) {
					t.Errorf("%q con %s debe contradecirse", read.Name, row.Code)
				}
				continue
			}
			for _, name := range []string{read.Name, plainName(read.Name)} {
				if got, want := OCRSpecialtyMismatch(name, row.Name), read.Code != row.Code; got != want {
					t.Errorf("%q con %s = %v, quiero %v", name, row.Code, got, want)
				}
			}
		}
	}
	for read, name := range map[string]string{
		"ECOGRAFIA OBSTETRICA": name881435,
		"ECOGRAFIA OBSTETRICA TRANSABDOMINAL CON DETALLE ANATOMICO":                      name881437,
		"ECOGRAFIA OBSTETRICA CON PERFIL BIOFISICO Y DOPPLER":                            name881434,
		"ECOGRAFIA OBSTETRICA DOPPLER CON EVALUACION DE CIRCULACION PLACENTARIA Y FETAL": name881435,
	} {
		if OCRSpecialtyMismatch(read, name) {
			t.Errorf("%q no choca con %q", read, name)
		}
	}
}

// Las especialidades se miran en una consulta: en un examen, el adjetivo o quien lo acompaña no lo hace ajeno.
func TestOCRSpecialtyMismatch_SpecialtiesOnlyInConsultations(t *testing.T) {
	names := map[string]string{}
	for _, c := range catalogFromTSV(t, "testdata/cups_catalog_active.tsv") {
		names[c.Code] = c.Name
	}
	for _, c := range []struct {
		read, code string
		want       bool
	}{
		{"PET CT ONCOLÓGICO", "921402", false},
		{"RESONANCIA MAGNETICA DE CEREBRO CON SEDACIÓN POR ANESTESIÓLOGO", "883101", false},
		{"RM CEREBRO PARA VALORACIÓN NEUROLÓGICA", "883101", false},
		{"RM CEREBRO SOLICITADA POR NEURÓLOGO", "883101", false},
		{"RM DE COLUMNA ORTOPÉDICA", "883101", false},
		{"RM CEREBRO PACIENTE PSIQUIÁTRICO", "883101", false},
		{"CONSULTA CONTROL NEUROLOGÍA", "890374", false},
		{"CONSULTA CON NEURÓLOGO", "890274", false},

		{"CONSULTA DE CONTROL POR NEUROLOGÍA", "890364", true},
		{"CONSULTA DE CONTROL POR UROLOGÍA", "890374", true},
		{"UROLOGÍA", "890274", true},
		{"VALORACION POR UROLOGIA", "883101", true},
		{"ORTOPEDIA Y TRAUMATOLOGIA", "883101", true},
		{"CONSULTA DE PRIMERA VEZ POR OFTALMOLOGÍA", "883101", true},
	} {
		if names[c.code] == "" {
			t.Fatalf("sin fila %s", c.code)
		}
		if got := OCRSpecialtyMismatch(c.read, names[c.code]); got != c.want {
			t.Errorf("%q con %s = %v, quiero %v", c.read, c.code, got, c.want)
		}
	}
	for _, specialty := range []string{
		"OTORRINOLARINGOLOGÍA", "ORTOPEDIA", "PSIQUIATRÍA", "OFTALMOLOGÍA", "GASTROENTEROLOGÍA", "ENDOCRINOLOGÍA", "UROLOGÍA", "CARDIOLOGÍA",
	} {
		for code, name := range names {
			if !OCRSpecialtyMismatch("CONSULTA DE CONTROL POR ESPECIALISTA EN "+specialty, name) {
				t.Errorf("consulta de %s con %s debe chocar", specialty, code)
			}
		}
	}
}

// Todo lo que la comparación literal anterior frenaba entre dos filas del catálogo (tildes incluidas) sigue frenado.
func TestOCRSpecialtyMismatch_CatalogCrossKeepsEveryStop(t *testing.T) {
	catalog := catalogFromTSV(t, "testdata/cups_catalog_active.tsv")
	stopped := 0
	for _, read := range catalog {
		for _, row := range catalog {
			if read.Code == row.Code {
				continue
			}
			for _, name := range []string{read.Name, plainName(read.Name)} {
				if !literalSpecialtyMismatch(name, row.Name) {
					continue
				}
				stopped++
				if !OCRSpecialtyMismatch(name, row.Name) {
					t.Errorf("%q (%s) con %s %q ya no se frena", name, read.Code, row.Code, row.Name)
				}
			}
		}
	}
	t.Logf("%d pares frenados antes", stopped)
	if stopped < 1000 {
		t.Errorf("el cruce solo frenaba %d pares", stopped)
	}
}

// literalSpecialtyMismatch es la comparación de antes de plegar las tildes.
func literalSpecialtyMismatch(read, catalog string) bool {
	read, catalog = strings.ToUpper(read), strings.ToUpper(catalog)
	for _, kw := range []string{
		"OTORRIN", "CARDIOLOG", "GASTRO", "DERMATOLOG", "OFTALMOLOG", "UROLOG", "GINECOLOG", "OBSTETRIC", "ORTOPED", "TRAUMATOLOG",
		"PSIQUIAT", "ENDOCRINOLOG", "ONCOLOG", "REUMATOLOG", "ANESTESIOL", "NEUMOLOG", "INFECTOLOG", "HEMATOLOG",
	} {
		if strings.Contains(read, kw) && !strings.Contains(catalog, kw) {
			return true
		}
	}
	for _, kw := range []string{"TRASLUCENCIA", "TRANSLUCENCIA", "DETALLE ANATOMICO"} {
		if strings.Contains(read, kw) != strings.Contains(catalog, kw) {
			return true
		}
	}
	return false
}

func plainName(name string) string {
	return strings.Join(strings.Fields(accentFolder.Replace(strings.ToUpper(name))), " ")
}
