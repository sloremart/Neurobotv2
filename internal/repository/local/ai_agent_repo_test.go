package local

import (
	"strings"
	"testing"
)

func TestTrimRunes(t *testing.T) {
	long := strings.Repeat("é", 60)
	if got := trimRunes(long, 40); len([]rune(got)) != 40 {
		t.Fatalf("largo = %d, want 40", len([]rune(got)))
	}
	if got := trimRunes("corto", 40); got != "corto" {
		t.Fatalf("got %q", got)
	}
}
