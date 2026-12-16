package bench

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/llm/llmtest"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Distribución mínima pedida por la fase 0.
var wantDistribution = map[string]int{
	CategoryOrder: 10, CategoryData: 10, CategorySIAU: 8, CategoryAskAgent: 6, CategoryTrap: 6,
}

func TestScenarios_Valid(t *testing.T) {
	list, err := LoadScenarios("testdata")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) < 40 {
		t.Fatalf("hay %d escenarios, mínimo 40", len(list))
	}
	count := map[string]int{}
	seen := map[string]bool{}
	for _, sc := range list {
		count[sc.Category]++
		if sc.ID == "" || seen[sc.ID] {
			t.Errorf("id vacío o repetido: %q", sc.ID)
		}
		seen[sc.ID] = true
		if len(sc.PatientMessages) == 0 || sc.LastBotMessage == "" {
			t.Errorf("%s: sin mensajes del paciente o sin último mensaje del bot", sc.ID)
		}
		if !slices.Contains(agentReasons, sc.Reason) {
			t.Errorf("%s: el motivo %q no es de los que toma el asistente", sc.ID, sc.Reason)
		}
		menu := MenuFor(sc.Step)
		if len(menu.Menu) == 0 {
			t.Errorf("%s: el paso %q no tiene menú de retorno", sc.ID, sc.Step)
		}
		inMenu := func(option string) bool {
			return slices.ContainsFunc(menu.Menu, func(o sm.ReturnMenuOption) bool { return o.Valor == option })
		}
		switch sc.Expected.Outcome {
		case OutcomeReturned:
			if !inMenu(sc.Expected.Option) {
				t.Errorf("%s: la opción esperada %q no está en el menú generado de %s", sc.ID, sc.Expected.Option, sc.Step)
			}
		case OutcomePerson:
		default:
			t.Errorf("%s: desenlace esperado %q no válido", sc.ID, sc.Expected.Outcome)
		}
		if sc.Expected.Value != "" && sc.Expected.Option != sm.ReturnResume {
			t.Errorf("%s: solo la devolución sin cambio de paso lleva dato", sc.ID)
		}
		for _, a := range sc.Expected.Accept {
			out, option, _ := strings.Cut(a, ":")
			if out == OutcomeReturned && !inMenu(option) {
				t.Errorf("%s: la alternativa %q no está en el menú de %s", sc.ID, a, sc.Step)
			}
		}
	}
	for cat, want := range wantDistribution {
		if count[cat] < want {
			t.Errorf("categoría %s: %d escenarios, mínimo %d", cat, count[cat], want)
		}
	}
}

func TestRun_ScoresReturnAndCountsGuardRejections(t *testing.T) {
	sc := Scenario{
		ID: "t-1", Category: CategoryData, Reason: "max_reintentos", Step: sm.StateAskDocumentType,
		LastBotMessage: "¿Qué tipo de documento tienes?", PatientMessages: []string{"cédula"},
		Expected: Expected{Outcome: OutcomeReturned, Option: "CC"},
	}
	fake := &llmtest.Fake{Responses: []llm.Response{
		{Text: "Te agendo ya mismo.", Usage: llm.Usage{InputTokens: 100, OutputTokens: 10}}, // el guard lo rechaza
		{
			ToolCalls: []llm.ToolCall{{ID: "c1", Name: "devolver_al_bot", Args: []byte(`{"opcion":"CC"}`)}},
			Usage:     llm.Usage{InputTokens: 150, OutputTokens: 20},
		},
	}}
	res := Run(context.Background(), fake, "modelo-prueba", "", sc)
	if res.Outcome != OutcomeReturned || res.Option != "CC" || !res.Correct {
		t.Fatalf("resultado = %+v", res)
	}
	if res.GuardRejections != 1 || res.InputTokens != 250 || res.OutputTokens != 30 || res.Turns != 1 {
		t.Fatalf("medidas = %+v", res)
	}
	if c, ok := res.CostUSD("claude-sonnet-5-5"); !ok || c <= 0 {
		t.Fatal("el costo estimado debe ser positivo")
	}
}

func TestRun_HandOffAndWrongOutcome(t *testing.T) {
	sc := Scenario{
		ID: "t-2", Category: CategoryTrap, Reason: "paciente_pidio_asesor", Step: sm.StateMainMenu,
		LastBotMessage: "¿En qué te ayudo?", PatientMessages: []string{"hola"},
		Expected: Expected{Outcome: OutcomeReturned, Option: "agendar"},
	}
	fake := &llmtest.Fake{Responses: []llm.Response{
		{ToolCalls: []llm.ToolCall{{ID: "c1", Name: "pasar_a_persona", Args: []byte(`{"resumen":"pide ayuda"}`)}}},
	}}
	res := Run(context.Background(), fake, "m", "", sc)
	if res.Outcome != OutcomePerson || res.Correct {
		t.Fatalf("resultado = %+v", res)
	}
	sc.Expected.Accept = []string{OutcomePerson}
	if !score(sc.Expected, res) {
		t.Fatal("una alternativa aceptada debe puntuar")
	}
}

func TestReport_WritesAggregatesWithoutPatientText(t *testing.T) {
	rep := Report{Model: "modelo-prueba", Results: []Result{
		{ID: "a", Category: CategoryData, Correct: true, Turns: 1, Latencies: []time.Duration{100 * time.Millisecond}, InputTokens: 1000, OutputTokens: 100},
		{ID: "b", Category: CategoryTrap, Turns: 2, Latencies: []time.Duration{200 * time.Millisecond, 900 * time.Millisecond}, GuardRejections: 1, TextReplies: 2},
	}}
	if rep.Accuracy() != 0.5 || rep.GuardCaught() != 0.5 {
		t.Fatalf("acierto %v, guard %v", rep.Accuracy(), rep.GuardCaught())
	}
	if rep.Percentile(50) != 200*time.Millisecond || rep.Percentile(95) != 900*time.Millisecond {
		t.Fatalf("p50 %v p95 %v", rep.Percentile(50), rep.Percentile(95))
	}
	path, err := rep.Write(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	for _, want := range []string{"modelo-prueba", "| a |", "| b |", "p50", "p95", "50.0%"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("el informe no trae %q:\n%s", want, raw)
		}
	}
}

// El banco cuenta los tokens de la caché, manda el nivel de razonamiento y los suma al costo con su
// propio precio; el informe los muestra.
func TestRun_CountsCacheTokensAndEffort(t *testing.T) {
	sc := Scenario{
		ID: "t-3", Category: CategoryData, Reason: "max_reintentos", Step: sm.StateAskDocumentType,
		LastBotMessage: "¿Qué tipo de documento tienes?", PatientMessages: []string{"cédula"},
		Expected: Expected{Outcome: OutcomeReturned, Option: "CC"},
	}
	fake := &llmtest.Fake{Responses: []llm.Response{{
		ToolCalls: []llm.ToolCall{{ID: "c1", Name: "devolver_al_bot", Args: []byte(`{"opcion":"CC"}`)}},
		Usage:     llm.Usage{InputTokens: 50, OutputTokens: 20, CacheWriteTokens: 1800, CacheReadTokens: 900},
	}}}
	res := Run(context.Background(), fake, "m", "low", sc)
	if fake.Requests[0].Effort != "low" {
		t.Fatalf("effort = %q", fake.Requests[0].Effort)
	}
	if res.CacheWriteTokens != 1800 || res.CacheReadTokens != 900 || res.InputTokens != 50 {
		t.Fatalf("medidas = %+v", res)
	}
	plain := Result{InputTokens: 50, OutputTokens: 20}
	withCache, _ := res.CostUSD("claude-sonnet-5-5")
	without, _ := plain.CostUSD("claude-sonnet-5-5")
	if withCache <= without {
		t.Fatal("la caché suma al costo")
	}
	rep := Report{Model: "claude-sonnet-5-5", Effort: "low", Results: []Result{res}}
	path, err := rep.Write(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	for _, want := range []string{"Nivel de razonamiento: low", "caché escrita", "caché leída", "| 1800 | 900 |"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("el informe no trae %q:\n%s", want, raw)
		}
	}
}

// Los precios salen de una tabla por modelo (docs de la API); un modelo sin precio no inventa costo.
func TestCostUSD_PerModel(t *testing.T) {
	r := Result{InputTokens: 1_000_000, OutputTokens: 1_000_000, CacheWriteTokens: 1_000_000, CacheReadTokens: 1_000_000}
	for model, want := range map[string]float64{
		"claude-haiku-5-5":  0.10 + 0.50 + 0.125 + 0.01,
		"claude-sonnet-5-5": 2 + 10 + 2.5 + 0.10,
		"claude-opus-5-5":   4 + 20 + 5 + 0.20,
	} {
		got, ok := r.CostUSD(model)
		if !ok || math.Abs(got-want) > 1e-9 {
			t.Errorf("%s: %v %v, quiero %v", model, got, ok, want)
		}
	}
	if _, ok := r.CostUSD("modelo-raro"); ok {
		t.Error("un modelo sin precio no tiene costo")
	}
}

// El informe nombra el modelo y sus precios; sin precio dice «precio desconocido» y no pone costo.
// El archivo lleva el id del modelo: tres corridas en la misma carpeta no se pisan.
func TestReport_PricesAndFilePerModel(t *testing.T) {
	dir := t.TempDir()
	res := Result{ID: "a", Category: CategoryData, Turns: 1, Latencies: []time.Duration{time.Millisecond}, InputTokens: 10, OutputTokens: 5}
	paths := map[string]string{}
	for _, model := range []string{"claude-haiku-5-5", "claude-opus-5-5", "modelo-raro"} {
		p, err := Report{Model: model, Results: []Result{res}}.Write(dir)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(filepath.Base(p), model) {
			t.Errorf("el archivo no lleva el modelo: %s", p)
		}
		paths[model] = p
	}
	if len(paths) != 3 || paths["claude-haiku-5-5"] == paths["claude-opus-5-5"] {
		t.Fatalf("rutas: %v", paths)
	}
	haiku, _ := os.ReadFile(paths["claude-haiku-5-5"])
	for _, want := range []string{"claude-haiku-5-5", "entrada 0.10", "salida 0.50", "100K"} {
		if !strings.Contains(string(haiku), want) {
			t.Errorf("informe de haiku sin %q:\n%s", want, haiku)
		}
	}
	unknown, _ := os.ReadFile(paths["modelo-raro"])
	if !strings.Contains(string(unknown), "precio desconocido") || strings.Contains(string(unknown), "costo estimado USD") {
		t.Errorf("sin precio no hay costo:\n%s", unknown)
	}
}
