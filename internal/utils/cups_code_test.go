package utils

import "testing"

func TestStripConcatenatedModifier(t *testing.T) {
	ok := map[string]string{
		"8903640100": "890364", "891402000": "891402", "8914020000": "891402",
		"8902640200": "890264", "871070000": "871070", "890364100": "890364", "8914202000": "891420",
	}
	for in, want := range ok {
		got, isOK := StripConcatenatedModifier(in)
		if !isOK || got != want {
			t.Errorf("%s: got %q,%v want %q,true", in, got, isOK, want)
		}
	}
	for _, in := range []string{"890364", "8903641234", "82935420109", "89036A0100", "891509-16", "123456789012"} {
		if got, isOK := StripConcatenatedModifier(in); isOK {
			t.Errorf("%s: got %q,true want not ok", in, got)
		}
	}
}
