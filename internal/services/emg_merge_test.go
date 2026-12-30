package services

import (
	"encoding/json"
	"slices"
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

// Lo que traen las dos órdenes entra una sola vez, con la cantidad mayor de las dos: ni se suma la misma solicitud
// ni se agenda menos de lo que pide alguna. El orden de las fotos no importa.
func TestMergeEmgAndDependentCups_RepeatedInBothOrders(t *testing.T) {
	type line struct {
		code string
		qty  int
	}
	for name, tc := range map[string]struct {
		photo []CUPSEntry
		first string
		want  []line
	}{
		"la misma cantidad": {
			[]CUPSEntry{{Code: "930860", Quantity: 2}, {Code: "891514", Quantity: 2}},
			`[{"cups_code":"891509","quantity":4},{"cups_code":"891514","quantity":2}]`,
			[]line{{"930860", 2}, {"891514", 2}, {"891509", 4}},
		},
		"más en la primera": {
			[]CUPSEntry{{Code: "930860", Quantity: 1}, {Code: "891514"}},
			`[{"cups_code":"891514","quantity":2}]`,
			[]line{{"930860", 1}, {"891514", 2}},
		},
		"más en la foto": {
			[]CUPSEntry{{Code: "891514", Quantity: 4}},
			`[{"cups_code":"891514","quantity":2}]`,
			[]line{{"891514", 4}},
		},
		"dos renglones de una orden suman entre ellos": {
			[]CUPSEntry{{Code: "891514", Quantity: 3}},
			`[{"cups_code":"891514","quantity":2},{"cups_code":"891514","quantity":2}]`,
			[]line{{"891514", 2}, {"891514", 2}},
		},
		"la cantidad pegada al código": {
			[]CUPSEntry{{Code: "891509-8", Quantity: 1}},
			`[{"cups_code":"891509","quantity":4}]`,
			[]line{{"891509-8", 1}},
		},
		"un sufijo que es otro procedimiento": {
			[]CUPSEntry{{Code: "879523-1", Quantity: 1}},
			`[{"cups_code":"879523","quantity":1}]`,
			[]line{{"879523-1", 1}, {"879523", 1}},
		},
		"sin código no se quita nada": {
			[]CUPSEntry{{Name: "EMG"}},
			`[{"cups_name":"ONDA F"}]`,
			[]line{{"", 0}, {"", 0}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			raw, _, _ := MergeEmgAndDependentCups(tc.photo, tc.first)
			var cups []CUPSEntry
			if err := json.Unmarshal([]byte(raw), &cups); err != nil {
				t.Fatal(err)
			}
			got := make([]line, 0, len(cups))
			for _, c := range cups {
				got = append(got, line{c.Code, c.Quantity})
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("unión = %v, quiero %v", got, tc.want)
			}
		})
	}
	// La sedación que solo pide el renglón que se quita no se pierde.
	raw, _, _ := MergeEmgAndDependentCups([]CUPSEntry{{Code: "891514", Quantity: 2}}, `[{"cups_code":"891514","quantity":1,"is_sedated":true}]`)
	var cups []CUPSEntry
	if err := json.Unmarshal([]byte(raw), &cups); err != nil || len(cups) != 1 || !cups[0].IsSedated {
		t.Errorf("sedación perdida: %s", raw)
	}
}
