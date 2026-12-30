package utils

import (
	"strings"
	"testing"
	"unicode/utf16"
)

func units(s string) int { return len(utf16.Encode([]rune(s))) }

// words deja solo las palabras: partir no puede perder ni cambiar ninguna.
func words(s string) string { return strings.Join(strings.Fields(s), " ") }

func TestSplitText_FitsStaysWhole(t *testing.T) {
	text := strings.Repeat("a", 4096)
	if got := SplitText(text, WhatsAppTextMax); len(got) != 1 || got[0] != text {
		t.Fatalf("un texto que cabe salió en %d partes", len(got))
	}
}

func TestSplitText_CutsBetweenLines(t *testing.T) {
	a, b, c := "- Para A: "+strings.Repeat("a", 1500), "- Para B: "+strings.Repeat("b", 1500), "- Para C: "+strings.Repeat("c", 1500)
	got := SplitText(a+"\n"+b+"\n"+c, WhatsAppTextMax)
	if len(got) != 2 || got[0] != a+"\n"+b || got[1] != c {
		t.Fatalf("partes = %d, la primera de %d", len(got), units(got[0]))
	}
}

func TestSplitText_LongLineCutsBetweenSentences(t *testing.T) {
	sentence := "Asistir con 6 horas de ayuno, aprox. según la cita No. 5 del día. "
	text := strings.TrimSpace(strings.Repeat(sentence, 200))
	got := SplitText(text, WhatsAppTextMax)
	if len(got) != 4 {
		t.Fatalf("partes = %d, want 4", len(got))
	}
	for i, p := range got {
		if units(p) > WhatsAppTextMax || !strings.HasPrefix(p, "Asistir") || !strings.HasSuffix(p, "del día.") {
			t.Fatalf("parte %d mal cortada (%d): %q … %q", i, units(p), p[:20], p[len(p)-20:])
		}
	}
	if words(strings.Join(got, " ")) != words(text) {
		t.Fatal("se perdió texto al partir")
	}
}

// WhatsApp cuenta doble un emoji; y sin espacios donde cortar, se corta igual sin romperlo.
func TestSplitText_CountsEmojiTwiceAndNeverBreaksIt(t *testing.T) {
	text := strings.Repeat("📹", 4096)
	got := SplitText(text, WhatsAppTextMax)
	if len(got) != 2 || strings.Join(got, "") != text {
		t.Fatalf("partes = %d", len(got))
	}
}

func TestSplitText_ThreeParts(t *testing.T) {
	text := strings.TrimSpace(strings.Repeat("palabra ", 1200)) // 9.599
	got := SplitText(text, WhatsAppTextMax)
	if len(got) != 3 || words(strings.Join(got, " ")) != text {
		t.Fatalf("partes = %d", len(got))
	}
	for _, p := range got {
		if units(p) > WhatsAppTextMax || strings.HasPrefix(p, " ") || !strings.HasSuffix(p, "palabra") {
			t.Fatalf("parte mal cortada: %d", units(p))
		}
	}
}

// Un estudio no se parte si se puede cortar antes de él, aunque su preparación tenga sus propias líneas,
// párrafos y video debajo.
func TestSplitText_KeepsAStudyTogether(t *testing.T) {
	steps := func(n string) string {
		return "- Para *" + n + "*: Pasos\n" + strings.Repeat("1. Asistir con ropa cómoda.\n", 25) + "\n" +
			strings.Repeat("2. Traer exámenes previos.\n", 25) + "  📹 Video: https://v/" + n
	}
	a, b, c := steps("A"), steps("B"), steps("C")
	got := SplitText(a+"\n"+b+"\n"+c+"\n\nTe esperamos!", WhatsAppTextMax)
	if len(got) != 2 || got[0] != a+"\n"+b || got[1] != c+"\n\nTe esperamos!" {
		t.Fatalf("partes = %d; la última empieza en %q", len(got), got[len(got)-1][:30])
	}
}

// El video no se separa de su preparación.
func TestSplitText_KeepsTheVideoWithItsLine(t *testing.T) {
	line := strings.Repeat("a", 2500)
	video := "\n  📹 Video: https://v/1"
	got := SplitText(line+"\n"+strings.Repeat("b", 1580)+video, WhatsAppTextMax)
	if len(got) != 2 || !strings.HasSuffix(got[1], video) || got[0] != line {
		t.Fatalf("partes = %d, la primera de %d", len(got), units(got[0]))
	}
}

func TestSplitText_NoCutAfterAbbreviationOrNumber(t *testing.T) {
	for _, tail := range []string{"con el Dr. García", "a las 8. Traer"} {
		text := "Frase uno completa. X" + strings.Repeat("x", 30) + " " + tail
		if got := SplitText(text, units(text)-1); strings.HasSuffix(got[0], "Dr.") || strings.HasSuffix(got[0], "8.") {
			t.Fatalf("cortó en %q", got[0])
		}
	}
}

func TestSplitText_NoEmptyParts(t *testing.T) {
	for _, text := range []string{"\n\n" + strings.Repeat("a", 5000), strings.Repeat("a", 4096) + strings.Repeat(" ", 900), strings.Repeat(" ", 5000)} {
		for _, p := range SplitText(text, WhatsAppTextMax) {
			if strings.TrimSpace(p) == "" {
				t.Fatal("salió una parte vacía")
			}
		}
	}
}
