package services

import (
	"context"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

func TestParseAgentCups(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []CUPSEntry
	}{
		{"vacío", "", nil},
		{"solo espacios", "   ", nil},
		{"un código", "883141", []CUPSEntry{{Code: "883141", Quantity: 1}}},
		{"con cantidad", "930810:2", []CUPSEntry{{Code: "930810", Quantity: 2}}},
		{"cantidad inválida vale 1", "883141:x 930810:0", []CUPSEntry{{Code: "883141", Quantity: 1}, {Code: "930810", Quantity: 1}}},
		{"varios", " 883141:1  930810:2 ", []CUPSEntry{{Code: "883141", Quantity: 1}, {Code: "930810", Quantity: 2}}},
		{"código vacío se salta", ":3 883141", []CUPSEntry{{Code: "883141", Quantity: 1}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ParseAgentCups(tt.in)
			if len(got) != len(tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("got %v, want %v", got, tt.want)
				}
			}
		})
	}
}

// Con la casilla del video encendida, el asesor corrige en el formulario lo que el bot no podría agendar;
// apagada (o sin catálogo), escribir un video es como siempre.
func TestAgentVideoHoursProblem(t *testing.T) {
	ctx := context.Background()
	marked := &mockProcRepo{procs: map[string]*domain.Procedure{"891901": {IsActive: true, BotSchedules: true}}}
	unmarked := &mockProcRepo{procs: map[string]*domain.Procedure{"891901": {IsActive: true}}}
	for in, want := range map[string]string{
		"891901":                "891901-12",
		"891901-1":              "891901-12",
		"891901-8":              "891901-12",
		"891901-24":             "",
		"891901:24":             "",
		"891901-72":             "coordínala tú: el bot solo agenda 4, 6, 12 y 24 h",
		"883141 891901:48":      "coordínala tú: el bot solo agenda 4, 6, 12 y 24 h",
		"891901-12":             "",
		"891901:12":             "",
		"891402 883141:2 89090": "",
	} {
		got := AgentVideoHoursProblem(ctx, marked, ParseAgentCups(in))
		if want == "" && got != "" || !strings.Contains(got, want) {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
		if got := AgentVideoHoursProblem(ctx, unmarked, ParseAgentCups(in)); got != "" {
			t.Errorf("%q con la casilla apagada: %q", in, got)
		}
		if got := AgentVideoHoursProblem(ctx, nil, ParseAgentCups(in)); got != "" {
			t.Errorf("%q sin catálogo: %q", in, got)
		}
	}
}
