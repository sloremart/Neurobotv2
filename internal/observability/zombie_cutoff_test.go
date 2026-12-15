package observability

import (
	"testing"
	"time"
)

// Una escalación de Néctar vive a propósito más allá de su expires_at (su cierre por silencio
// cuenta horas hábiles, con tope de 96 h): solo es zombie pasado ese tope más la gracia.
func TestZombieCutoffs(t *testing.T) {
	now := time.Date(2026, 12, 14, 2, 0, 0, 0, time.UTC)
	bird, nectar := zombieCutoffs(now, 6)
	if want := now.Add(-6 * time.Hour); !bird.Equal(want) {
		t.Fatalf("bird = %s, want %s", bird, want)
	}
	if want := now.Add(-(6 + 96) * time.Hour); !nectar.Equal(want) {
		t.Fatalf("nectar = %s, want %s", nectar, want)
	}
}
