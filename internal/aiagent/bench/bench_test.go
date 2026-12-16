//go:build aiagent_bench

package bench

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/llm/anthropic"
)

// TestBench corre TODOS los escenarios contra el modelo real y escribe el informe. GASTA la clave de
// Anthropic del dueño: solo con su OK. Lee ANTHROPIC_API_KEY y AI_AGENT_MODEL del entorno (sin ellas
// se salta), AI_AGENT_EFFORT (opcional, como en producción) y AI_AGENT_BENCH_OUT (carpeta del informe; por defecto una temporal). El informe nunca se
// commitea.
func TestBench(t *testing.T) {
	key, model := os.Getenv("ANTHROPIC_API_KEY"), os.Getenv("AI_AGENT_MODEL")
	if key == "" || model == "" {
		t.Skip("falta ANTHROPIC_API_KEY o AI_AGENT_MODEL: el banco real no corre")
	}
	list, err := LoadScenarios("testdata")
	if err != nil {
		t.Fatal(err)
	}
	client := anthropic.New(key)
	effort := os.Getenv("AI_AGENT_EFFORT")
	rep := Report{Model: model, Effort: effort}
	for _, sc := range list {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		rep.Results = append(rep.Results, Run(ctx, client, model, effort, sc))
		cancel()
	}
	dir := os.Getenv("AI_AGENT_BENCH_OUT")
	if dir == "" {
		dir = t.TempDir()
	}
	path, err := rep.Write(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("acierto %.1f%%, guard atrapó en %.1f%% de las conversaciones; informe en %s",
		rep.Accuracy()*100, rep.GuardCaught()*100, path)
}
