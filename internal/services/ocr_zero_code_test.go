package services

import "testing"

// El modelo rellena con ceros el código que la orden no trae (conv. 590, 29-dic-2026): se lee como vacío y el
// procedimiento va por su nombre.
func TestCleanReadEntries_ZeroCodeIsEmpty(t *testing.T) {
	for in, want := range map[string]string{
		"000000": "", "0": "", "00.0.0.00": "", "000000-1": "", "001000": "001000", "890271": "890271",
	} {
		got := cleanReadEntries([]CUPSEntry{{Code: in, Name: "ELECTROENCEFALOGRAMA"}})
		if len(got) != 1 || got[0].Code != want {
			t.Errorf("%q: %+v, quiero código %q", in, got, want)
		}
	}
}

// Un asesor que escribe ceros junto a un código bueno los ve rechazados: no se pierden en silencio.
func TestParseAgentCups_KeepsZeroCode(t *testing.T) {
	if got := ParseAgentCups("890271 000000"); len(got) != 2 {
		t.Errorf("los ceros se perdieron: %+v", got)
	}
}
