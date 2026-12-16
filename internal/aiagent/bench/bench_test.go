//go:build aiagent_bench

package bench

import (
	"context"
	"os"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/llm/anthropic"
)

// TestBench corre TODOS los escenarios contra el modelo real y escribe el informe. GASTA la clave de
// Anthropic del dueño: solo con su OK. Lee ANTHROPIC_API_KEY y AI_AGENT_MODEL del entorno (sin ellas
// se salta), AI_AGENT_ORDER_CHAT_MODEL (opcional: el modelo de los escenarios de dudas de la orden,
// como en producción), AI_AGENT_EFFORT (opcional, como en producción), AI_AGENT_BENCH_RUNS (repeticiones, por defecto 1)
// AI_AGENT_BENCH_OUT (carpeta del informe; por defecto una temporal) y AI_AGENT_BENCH_TRANSCRIPTS
// (opcional: carpeta FUERA del repositorio para las transcripciones; vacía = no se escriben) y
// AI_AGENT_BENCH_SCENARIOS (opcional: carpeta FUERA del repositorio con otros escenarios; vacía =
// testdata). Ni el informe ni las transcripciones se commitean.
func TestBench(t *testing.T) {
	key, model := os.Getenv("ANTHROPIC_API_KEY"), os.Getenv("AI_AGENT_MODEL")
	if key == "" || model == "" {
		t.Skip("falta ANTHROPIC_API_KEY o AI_AGENT_MODEL: el banco real no corre")
	}
	scenarios, err := ScenariosDirFromEnv(os.Getenv("AI_AGENT_BENCH_SCENARIOS"))
	if err != nil {
		t.Fatal(err)
	}
	list, err := LoadScenarios(scenarios)
	if err != nil {
		t.Fatal(err)
	}
	runs, err := RunsFromEnv(os.Getenv("AI_AGENT_BENCH_RUNS"))
	if err != nil {
		t.Fatal(err)
	}
	// Se valida antes de gastar la clave: una carpeta dentro del repositorio para todo.
	transcripts, err := TranscriptsDirFromEnv(os.Getenv("AI_AGENT_BENCH_TRANSCRIPTS"))
	if err != nil {
		t.Fatal(err)
	}
	rep := RunAll(context.Background(), anthropic.New(key), Models{Default: model, OrderChat: os.Getenv("AI_AGENT_ORDER_CHAT_MODEL")}, os.Getenv("AI_AGENT_EFFORT"), list, runs)
	dir := os.Getenv("AI_AGENT_BENCH_OUT")
	if dir == "" {
		dir = t.TempDir()
	}
	path, err := rep.Write(dir)
	if err != nil {
		t.Fatal(err)
	}
	if transcripts != "" {
		tpath, err := rep.WriteTranscripts(transcripts)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("transcripciones en %s", tpath)
	}
	t.Logf("acierto %.1f%%, guard atrapó en %.1f%% de las conversaciones; informe en %s",
		rep.Accuracy()*100, rep.GuardCaught()*100, path)
}
