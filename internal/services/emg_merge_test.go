package services

import (
	"encoding/json"
	"testing"
)

// UPLOAD_EMG_ORDER: fusionar los CUPS de la 2ª orden (EMG) con los dependientes de la 1ª.
func TestMergeEmgAndDependentCups(t *testing.T) {
	emg := []CUPSEntry{{Code: "930860", Quantity: 2}}

	// Caso normal: EMG (2ª orden) + Onda F guardada (1ª orden).
	mergedJSON, emgN, depN := MergeEmgAndDependentCups(emg, `[{"cups_code":"891514","quantity":1}]`)
	if emgN != 1 || depN != 1 {
		t.Errorf("conteos: emg=%d dep=%d, esperaba 1 y 1", emgN, depN)
	}
	var got []CUPSEntry
	if err := json.Unmarshal([]byte(mergedJSON), &got); err != nil {
		t.Fatal(err)
	}
	codes := map[string]bool{}
	for _, c := range got {
		codes[c.Code] = true
	}
	if len(got) != 2 || !codes["930860"] || !codes["891514"] {
		t.Errorf("fusión esperaba {930860, 891514}, got %+v", got)
	}

	// dep vacío → solo EMG.
	_, _, depN = MergeEmgAndDependentCups(emg, "")
	if depN != 0 {
		t.Errorf("dep vacío: esperaba depN=0, got %d", depN)
	}
	// dep inválido → depN=0 (no rompe).
	mj, emgN, depN := MergeEmgAndDependentCups(emg, "no-json")
	if depN != 0 || emgN != 1 || mj == "" {
		t.Errorf("dep inválido: esperaba emg=1 dep=0 y json no vacío, got emg=%d dep=%d json=%q", emgN, depN, mj)
	}
}

// Un renglón de la primera orden se quita solo si la foto trae el mismo sin lugar a duda; con cualquier diferencia
// quedan los dos.
func TestMergeEmgAndDependentCups_OnlyIdenticalLines(t *testing.T) {
	photo := CUPSEntry{Code: "891514", Name: "ONDA F  miembros", Quantity: 2, Observations: "Izquierda"}
	first := func(change func(*CUPSEntry)) CUPSEntry {
		c := CUPSEntry{Code: "891514", Name: "Ónda F MIEMBROS", Quantity: 2, Observations: "IZQUIERDA "}
		change(&c)
		return c
	}
	for name, tc := range map[string]struct {
		first []CUPSEntry
		want  int
	}{
		"idéntico":                {[]CUPSEntry{first(func(*CUPSEntry) {})}, 1},
		"otro nombre":             {[]CUPSEntry{first(func(c *CUPSEntry) { c.Name = "ONDA F MIEMBROS SUPERIORES" })}, 2},
		"otra cantidad":           {[]CUPSEntry{first(func(c *CUPSEntry) { c.Quantity = 3 })}, 2},
		"otro sufijo":             {[]CUPSEntry{first(func(c *CUPSEntry) { c.Code = "891514-3" })}, 2},
		"otras observaciones":     {[]CUPSEntry{first(func(c *CUPSEntry) { c.Observations = "DERECHA" })}, 2},
		"otra sedación":           {[]CUPSEntry{first(func(c *CUPSEntry) { c.IsSedated = true })}, 2},
		"otro contraste":          {[]CUPSEntry{first(func(c *CUPSEntry) { c.IsContrasted = true })}, 2},
		"dos veces en la 1.ª":     {[]CUPSEntry{first(func(*CUPSEntry) {}), first(func(*CUPSEntry) {})}, 2},
		"validado, leído igual":   {[]CUPSEntry{first(func(c *CUPSEntry) { c.Name = "ONDA F (POR NERVIO)"; c.ReadAs = photo.ReadKey() })}, 1},
		"validado, leído de otro": {[]CUPSEntry{first(func(c *CUPSEntry) { c.ReadAs = "891514-3|ONDA F MIEMBROS" })}, 2},
	} {
		raw, _ := json.Marshal(tc.first)
		merged, _, _ := MergeEmgAndDependentCups([]CUPSEntry{photo}, string(raw))
		var got []CUPSEntry
		if err := json.Unmarshal([]byte(merged), &got); err != nil || len(got) != tc.want {
			t.Errorf("%s: quedan %d renglones, quiero %d: %s", name, len(got), tc.want, merged)
		}
	}
	// Sin código no se sabe que sean el mismo.
	merged, _, _ := MergeEmgAndDependentCups([]CUPSEntry{{Name: "ONDA F"}}, `[{"cups_name":"ONDA F"}]`)
	var got []CUPSEntry
	if _ = json.Unmarshal([]byte(merged), &got); len(got) != 2 {
		t.Errorf("sin código: %s", merged)
	}
}

// Tras una duda, ante cualquier seña de EMG la foto no se separa.
func TestMayBeEmgBlock(t *testing.T) {
	for _, c := range []struct {
		code, name string
		want       bool
	}{
		{"930860", "", true},
		{"891509-8", "CUALQUIER COSA", true},
		{"", "ELECTROMIGRAFIA", true},
		{"", "E.M.G. MMSS", true},
		{"", "E M G", true},
		{"", "NCV", true},
		{"", "TEST DE LAMBERT", true},
		{"", "ELECTRODIAGNOSTICO", true},
		{"", "Velocidades de conducción", true},
		{"", "ONDA F", true},
		{"", "REFLEJO H", true},
		{"999999", "ELECTROMIGRAFIA", true},
		{"", "RM COLUMNA Y E.M.G.", true},
		{"", "ONDAS DE CHOQUE Y EMG", true},
		{"", "ELCTRMGRAFIA", false},
		{"", "ESTUDIO NEUROFISIOLOGICO", false},
		{"M545", "ESTUDIO", false},
		{"9308", "ESTUDIO", false},
		{"", "ONDAS DE CHOQUE", false},
		{"930000", "ONDAS DE CHOQUE", false},
		{"", "AUDIOMETRIA POR CONDUCCIÓN AÉREA", false},
		{"954107", "CONDUCCION AEREA Y OSEA", false},
		{"883230", "RM COLUMNA", false},
		{"", "RM COLUMNA", false},
		{"", "RX RODILLA DX: ARTROSIS", false},
		{"", "CONSULTA DE CONTROL", false},
		{"903895", "CREATININA", false},
	} {
		if got := MayBeEmgBlock(c.code, c.name); got != c.want {
			t.Errorf("%q %q = %v", c.code, c.name, got)
		}
	}
}

// El mismo código en otra foto es el mismo estudio solo si dice lo mismo, con los mismos datos; cada renglón cuenta por uno.
func TestLinesStillMissing(t *testing.T) {
	const catalog = "RADIOGRAFIA DE RODILLA"
	left := CUPSEntry{Code: "873420", Name: catalog, ReadAs: "873420|RX RODILLA IZQUIERDA", Quantity: 1}
	for name, tc := range map[string]struct {
		order []CUPSEntry
		want  int
	}{
		"el mismo, con otro nombre": {[]CUPSEntry{{Code: "873420", Name: catalog, ReadAs: "873420|RADIOGRAFIA RODILLA IZQ"}}, 0},
		"el otro lado":              {[]CUPSEntry{{Code: "873420", Name: catalog, ReadAs: "873420|RX RODILLA DERECHA"}}, 1},
		"otra cantidad":             {[]CUPSEntry{{Code: "873420", Name: catalog, ReadAs: "873420|RX RODILLA IZQUIERDA", Quantity: 2}}, 1},
		"otro código":               {[]CUPSEntry{{Code: "873431", Name: catalog}}, 1},
	} {
		if got := LinesStillMissing([]CUPSEntry{left}, tc.order); len(got) != tc.want {
			t.Errorf("%s: faltan %d, quiero %d", name, len(got), tc.want)
		}
	}
	for _, pair := range [][2]string{
		{"ONDA F NERVIO MEDIANO", "ONDA F NERVIO PERONEO"},
		{"ONDA F MMSS", "ONDA F"},
		{"RX RODILLA IZQUIERDA", "RX RODILLA"},
		{"RX DEDO INDICE", "RX DEDO PULGAR"},
		{"RX COLUMNA L5", "RX COLUMNA"},
	} {
		a, b := CUPSEntry{Code: "891514", Name: pair[0], Quantity: 2}, CUPSEntry{Code: "891514", Name: pair[1], Quantity: 2}
		if len(LinesStillMissing([]CUPSEntry{a}, []CUPSEntry{b})) != 1 || len(LinesStillMissing([]CUPSEntry{b}, []CUPSEntry{a})) != 1 {
			t.Errorf("%q y %q no son el mismo", pair[0], pair[1])
		}
	}
	same := CUPSEntry{Code: "890202", Name: "CONSULTA ESPECIALISTA", Quantity: 1}
	if got := LinesStillMissing([]CUPSEntry{same}, []CUPSEntry{same}); len(got) != 0 {
		t.Error("el mismo renglón, letra por letra, está")
	}
	// Con la EMG en la orden, la cita lleva la neuroconducción (EMG por cuatro); lo demás no.
	nc, wave := CUPSEntry{Code: "891509", Name: "NC", Quantity: 4}, CUPSEntry{Code: "891514", Name: "ONDA F", Quantity: 2}
	if got := LinesStillMissing([]CUPSEntry{nc, wave}, []CUPSEntry{{Code: "930860", Quantity: 1}}); len(got) != 1 || got[0].Code != "891514" {
		t.Errorf("con la EMG faltan %+v", got)
	}
	if got := LinesStillMissing([]CUPSEntry{nc}, []CUPSEntry{{Code: "883230", Quantity: 1}}); len(got) != 1 {
		t.Errorf("sin la EMG faltan %+v", got)
	}
	if got := LinesStillMissing([]CUPSEntry{left, left}, []CUPSEntry{left}); len(got) != 1 {
		t.Errorf("dos renglones y uno en la otra: faltan %d", len(got))
	}
}
