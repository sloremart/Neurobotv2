package statemachine

import "testing"

func TestWithoutAdvisorHints(t *testing.T) {
	for note, want := range map[string]string{
		"Sin nada.": "Sin nada.",
		"Uno." + AdvisorHint("A") + " Dos." + AdvisorHint("B") + " Tres.": "Uno. Dos. Tres.",
		"Uno." + AdvisorHint("890375 «CONTROL [X] Y»") + " Dos.":          "Uno. Dos.",
	} {
		if got := WithoutAdvisorHints(note); got != want {
			t.Errorf("WithoutAdvisorHints(%q) = %q, quiero %q", note, got, want)
		}
	}
}
