package services

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

// La cascada de mala lectura compara el nombre leído con el del catálogo con las mismas equivalencias que la
// asignación por nombre (órdenes reales del 28-dic).
func TestCompareReadToCatalog(t *testing.T) {
	const (
		brain    = "RESONANCIA NUCLEAR MAGNETICA DE CEREBRO"
		doppler  = "DOPPLER OBSTETRICO CON EVALUACION DE CIRCULACION PLACENTARIA"
		physCtrl = "CONSULTA DE CONTROL O DE SEGUIMIENTO POR ESPECIALISTA EN MEDICINA FÍSICA Y REHABILITACIÓN"
		neuCtrl  = "CONSULTA DE CONTROL O DE SEGUIMIENTO POR ESPECIALISTA EN NEUROLOGÍA"
		neuFirst = "CONSULTA DE PRIMERA VEZ POR ESPECIALISTA EN NEUROLOGÍA"
	)
	cases := []struct {
		read, catalog string
		want          CupsNameMatch
	}{
		{"RM CEREBRO", brain, CupsNamesEqual},
		{"RESONANCIA MAGNETICA DE CEREBRO", brain, CupsNamesEqual},
		{"ECOGRAFIA DOPPLER OBSTETRICA CON EVALUACION DE CIRCULACION PLACENTARIA", doppler, CupsNamesEqual},
		{"CONSULTA DE CONTROL MEDICINA FISICA Y REHABILITACION", physCtrl, CupsNamesEqual},
		{"CONSULTA DE CONTROL CON FISIATRIA", physCtrl, CupsNamesEqual},
		{"CONSULTA DE SEGUIMIENTO POR NEUROLOGIA", neuCtrl, CupsNamesEqual},
		{"CONSULTA EXTERNA DE CONTROL NEUROLOGIA", neuCtrl, CupsNamesEqual},
		{"SEGUIMIENTO POR NEUROLOGIA", neuCtrl, CupsNamesEqual},
		{"CONSULTA SEGUIMIENTO NEUROLOGIA", neuCtrl, CupsNamesEqual},
		{"RM CEREBRO SIMPLE", brain, CupsNamesByPrefix}, // el catálogo no dice «simple»: duda, no descarte
		// Lo que cambia el estudio lo sigue cambiando.
		{"CONSULTA DE CONTROL NEUROLOGIA", neuFirst, CupsNamesDiffer},
		{"CONSULTA DE CONTROL NEUROCIRUGIA", neuCtrl, CupsNamesDiffer},
		{"RM COLUMNA LUMBAR", brain, CupsNamesDiffer},
		{"RM CEREBRO CON CONTRASTE", brain, CupsNamesDiffer},
		{"ECOGRAFIA OBSTETRICA", doppler, CupsNamesDiffer},
		// Un contraste que no se entiende no descarta ni corrige: es duda.
		{"TAC CRANEO CONTRASTE (-)", "TOMOGRAFIA COMPUTADA DE CRANEO CON CONTRASTE", CupsNamesByPrefix},
	}
	for _, c := range cases {
		if got := CompareReadToCatalog(c.read, c.catalog); got != c.want {
			t.Errorf("%q frente a %q = %d, quiero %d", c.read, c.catalog, got, c.want)
		}
	}
}

// Para no negarle al paciente un estudio que sí se presta: el nombre leído habla de lo mismo que el del catálogo.
func TestCupsNamesAlike(t *testing.T) {
	const neuCtrl = "CONSULTA DE CONTROL O DE SEGUIMIENTO POR ESPECIALISTA EN NEUROLOGÍA"
	yes := [][2]string{
		{"CONTROL NEUROLOGIA CLINICA", neuCtrl},
		{"RM CEREBRO DIFUSION", "RESONANCIA NUCLEAR MAGNETICA DE CEREBRO"},
	}
	no := [][2]string{
		{"CONSULTA DE CONTROL NEUROCIRUGIA", neuCtrl},
		{"CONSULTA DE PRIMERA VEZ NEUROLOGIA", neuCtrl},
		{"RM RODILLA", "RESONANCIA NUCLEAR MAGNETICA DE CEREBRO"},
		{"TAC CRANEO", "RESONANCIA NUCLEAR MAGNETICA DE CEREBRO"},
		{"TERAPIA FISICA INTEGRAL", "CONSULTA DE PRIMERA VEZ POR ESPECIALISTA EN MEDICINA FÍSICA Y REHABILITACIÓN"},
		{"", neuCtrl},
	}
	for _, p := range yes {
		if !CupsNamesAlike(p[0], p[1]) {
			t.Errorf("%q y %q hablan de lo mismo", p[0], p[1])
		}
	}
	for _, p := range no {
		if CupsNamesAlike(p[0], p[1]) {
			t.Errorf("%q y %q NO son lo mismo", p[0], p[1])
		}
	}
}

// La lectura llega limpia: códigos con puntos, «null», y el encabezado que no es un procedimiento.
func TestParseOrderResponse_CleansCodesAndHeadings(t *testing.T) {
	res := parseOrderResponse(`{"cups":[
		{"cups_code":"88.3.1.01","cups_name":"RESONANCIA DE CEREBRO","quantity":1},
		{"cups_code":"null","cups_name":"CONSULTA DE CONTROL NEUROLOGIA","quantity":1},
		{"cups_code":"","cups_name":"Consulta Externa","quantity":1}]}`)
	if len(res.Cups) != 2 || res.Cups[0].Code != "883101" || res.Cups[1].Code != "" {
		t.Fatalf("lectura limpia: %+v", res.Cups)
	}
	// Si es lo único leído se conserva: el asistente pregunta qué examen dice la orden.
	if alone := parseOrderResponse(`{"cups":[{"cups_code":"","cups_name":"CONSULTA EXTERNA"}]}`); len(alone.Cups) != 1 {
		t.Fatalf("solo el encabezado: %+v", alone.Cups)
	}
	// Con código es un procedimiento.
	if coded := parseOrderResponse(`{"cups":[{"cups_code":"883101","cups_name":"RM"},{"cups_code":"890274","cups_name":"CONSULTA EXTERNA"}]}`); len(coded.Cups) != 2 {
		t.Fatalf("con código se conserva: %+v", coded.Cups)
	}
}

// Con el nombre exacto de un procedimiento del catálogo y el código a un dígito de otro, nunca son «el mismo».
func TestCompareReadToCatalog_OneDigitSiblingsNeverEqual(t *testing.T) {
	catalog := catalogFromTSV(t, "testdata/cups_catalog_active.tsv")
	pairs := 0
	for _, a := range catalog {
		for _, b := range catalog {
			if !CupsOneDigitApart(a.Code, b.Code) {
				continue
			}
			pairs++
			if CompareReadToCatalog(a.Name, b.Name) == CupsNamesEqual {
				t.Errorf("%s «%s» se corregiría a %s «%s»", a.Code, a.Name, b.Code, b.Name)
			}
		}
	}
	if pairs == 0 {
		t.Fatal("el barrido no comparó nada")
	}
}

type codeCatalog map[string]bool // código → activo

func (c codeCatalog) FindByCode(_ context.Context, code string) (*domain.Procedure, error) {
	if code == "000000" {
		return nil, errors.New("bd caída")
	}
	active, ok := c[code]
	if !ok {
		return nil, nil
	}
	return &domain.Procedure{Code: code, IsActive: active}, nil
}

// Una errata del asesor se le devuelve a él: no llega al paciente como si fuera su orden.
func TestAgentUnknownCupsProblem(t *testing.T) {
	catalog := codeCatalog{"871121": true, "891509": true, "890202": false}
	ok := []string{"871121", "891509-16", "871121:2", "8711210100", "891402", "000000", "87.1.1.21", "871121,891509", "871121 890202"}
	for _, text := range ok {
		if got := AgentUnknownCupsProblem(context.Background(), catalog, ParseAgentCups(text)); got != "" {
			t.Errorf("%s se acepta: %q", text, got)
		}
	}
	for _, text := range []string{"811121", "871121 811121", "890202"} {
		if got := AgentUnknownCupsProblem(context.Background(), catalog, ParseAgentCups(text)); got == "" {
			t.Errorf("%s se le devuelve al asesor", text)
		}
	}
	if got := AgentUnknownCupsProblem(context.Background(), nil, ParseAgentCups("811121")); got != "" {
		t.Errorf("sin catálogo no se rechaza: %q", got)
	}
}

func TestMayBeSameStudy(t *testing.T) {
	const knee, neuro = "RESONANCIA MAGNETICA DE RODILLA", "CONSULTA DE PRIMERA VEZ POR ESPECIALISTA EN NEUROLOGÍA"
	for _, c := range []struct {
		read, catalog string
		want          bool
	}{
		{"RM RODILLA CONTRASTE (-)", knee, true},
		{"RM CONTRASTE (-)", knee, true}, // sin región: puede ser cualquiera
		{"CONTROL NEUROLOGIA", neuro, true},
		{"RM ARTICULACION SACROILIACA CONTRASTE (-)", knee, false},
		{"RX RODILLA", knee, false},
		{"RM RODILLA", neuro, false},
		{"CONTROL NEUROLOGIA", knee, false},
		{"RX COLUMNA LUMBAR", "RADIOGRAFIA DE COLUMNA CERVICAL", false},
	} {
		if got := MayBeSameStudy(c.read, c.catalog); got != c.want {
			t.Errorf("%q y %q = %v", c.read, c.catalog, got)
		}
	}
}

// «SEGUIMIENTO NEUROLOGIA ADULTO» no puede quedarse sin candidatos: se descartaría en silencio.
func TestResolveCupsByName_FollowUpKeepsCandidates(t *testing.T) {
	catalog := catalogFromTSV(t, "testdata/cups_catalog_active.tsv")
	for _, read := range []string{"SEGUIMIENTO NEUROLOGIA ADULTO", "SEGUIMIENTO POR NEUROLOGIA CLINICA", "SEGUIMIENTO NEUROLOGIA PRESENCIAL"} {
		res := ResolveCupsByName(read, catalog, false, nil)
		if !containsCode(res.Candidates, "890374") {
			t.Errorf("%q: %+v", read, res.Candidates)
		}
	}
}

func TestCleanReadEntries_HeadingWithData(t *testing.T) {
	if got := cleanReadEntries([]CUPSEntry{{Code: "null", Name: "CONSULTA EXTERNA"}}); len(got) != 1 || got[0].Code != "" {
		t.Errorf("solo el encabezado, ya limpio: %+v", got)
	}
	rm := CUPSEntry{Code: "883101", Name: "RM"}
	for _, c := range []CUPSEntry{{Name: "CONSULTA EXTERNA", Observations: "neurología"}, {Name: "CONSULTA EXTERNA", IsInterconsulta: true}} {
		if got := cleanReadEntries([]CUPSEntry{rm, c}); len(got) != 2 {
			t.Errorf("el encabezado con datos se conserva: %+v", got)
		}
	}
}

// Otro estudio de la misma región no resuelve el renglón (segunda revisión de la rama: se perdían en silencio).
func TestSameStudyRead_OtherStudies(t *testing.T) {
	for read, unclear := range map[string][]string{
		"RM CEREBRO":              {"RM CEREBRO FUNCIONAL", "RM CEREBRO DIFUSION", "RM CEREBRO PERFUSION", "RM CEREBRO ESPECTROSCOPIA", "RM CEREBRO CON TRACTOGRAFIA", "ANGIO RM CEREBRO"},
		"TAC CEREBRO SIMPLE":      {"ANGIO TAC CEREBRO"},
		"TAC TORAX":               {"ANGIOTAC TORAX", "TAC TORAX ALTA RESOLUCION"},
		"RM ABDOMEN":              {"RM ABDOMEN COLANGIORESONANCIA"},
		"ECO CUELLO":              {"ECO DOPPLER CUELLO"},
		"RX COLUMNA LUMBAR":       {"RX COLUMNA TOTAL", "RX COLUMNA DINAMICA", "RX COLUMNA LUMBAR DINAMICA", "RX COLUMNA LUMBAR FLEXION EXTENSION"},
		"RX RODILLA DERECHA":      {"RX RODILLA DERECHA E IZQUIERDA", "RX AMBAS RODILLAS", "RX RODILLAS COMPARATIVAS", "RX RODILLA IZQUIERDA"},
		"RX RODILLA AP Y LATERAL": {"RX RODILLA IZQUIERDA", "RX RODILLA DERECHA"},
		"RX TORAX":                {"RX TORAX Y REJA COSTAL"},
		"RM CEREBRO FUNCIONAL":    {"RM CEREBRO"},
	} {
		for _, u := range unclear {
			if SameStudyRead(u+" CONTRASTE (-)", read) {
				t.Errorf("%q no resuelve %q", read, u)
			}
		}
	}
}

// Ningún código del catálogo resuelve el renglón de otro, salvo si se llaman igual quitando el contraste.
func TestSameStudyRead_CatalogSweep(t *testing.T) {
	t.Parallel()
	catalog := catalogFromTSV(t, "testdata/cups_catalog_active.tsv")
	bare := func(name string) []string {
		words := slices.DeleteFunc(withoutContrast(distinctiveWords(canonicalOrderName(name))), func(w string) bool { return clearerMayAdd[w] })
		slices.Sort(words)
		return words
	}
	for _, a := range catalog {
		for _, b := range catalog {
			if a.Code == b.Code || !SameStudyRead(a.Name+" CONTRASTE (-)", b.Name) {
				continue
			}
			if !slices.Equal(bare(a.Name), bare(b.Name)) {
				t.Errorf("%s %q ← %s %q", a.Code, a.Name, b.Code, b.Name)
			}
		}
	}
}

// Lo escrito tras el diagnóstico puede ser otro estudio u otro lado: el renglón no se cierra.
func TestSameStudyRead_StudyAfterDiagnosis(t *testing.T) {
	for unclear, read := range map[string]string{
		"RX TORAX DX TRAUMA RX REJA COSTAL":        "RX TORAX",
		"RM CEREBRO DX ANEURISMA ANGIO RM CEREBRO": "RM CEREBRO",
		"RX RODILLA DX DOLOR RODILLA IZQUIERDA":    "RX RODILLA DERECHA",
	} {
		if SameStudyRead(unclear, read) {
			t.Errorf("%q no resuelve %q", read, unclear)
		}
	}
	if !SameStudyRead("RX RODILLA DX DOLOR", "RX RODILLA DERECHA") {
		t.Error("un diagnóstico sin más no estorba")
	}
}
