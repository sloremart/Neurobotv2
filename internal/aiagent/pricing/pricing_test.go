package pricing

import (
	"math"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/llm"
)

func TestCost(t *testing.T) {
	got, ok := Cost("claude-opus-5-5", llm.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000, CacheWriteTokens: 1_000_000, CacheReadTokens: 1_000_000})
	if !ok || math.Abs(got-(4+20+5+0.20)) > 1e-9 {
		t.Fatalf("Cost opus = %v, %v", got, ok)
	}
	if _, ok := Cost("modelo-sin-precio", llm.Usage{InputTokens: 1}); ok {
		t.Fatal("un modelo sin precio no tiene costo")
	}
}

func TestLookupKeepsNote(t *testing.T) {
	p, ok := Lookup("claude-haiku-5-5")
	if !ok || p.Note == "" {
		t.Fatalf("Lookup haiku = %+v, %v", p, ok)
	}
}
