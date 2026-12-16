package bench

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/llm/llmtest"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// dat-06 («sanidad militar», «soy pensionado») espera ct_4: en el menú real de ASK_CLIENT_TYPE esa
// opción es «REGIMEN ESPECIAL» (domain.EntityCategoryLabels), la de las fuerzas militares.
func TestScenario_Dat06ExpectsSpecialRegime(t *testing.T) {
	list, err := LoadScenarios("testdata")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list, func(sc Scenario) bool { return sc.ID == "dat-06" })
	if i < 0 || list[i].Expected.Option != "ct_4" {
		t.Fatal("dat-06 debe esperar ct_4")
	}
	menu := MenuFor(list[i].Step, list[i].Context)
	j := slices.IndexFunc(menu.Menu, func(o sm.ReturnMenuOption) bool { return o.Valor == "ct_4" })
	if j < 0 || menu.Menu[j].Etiqueta != "REGIMEN ESPECIAL" {
		t.Fatalf("ct_4 en el menú de %s: %+v", list[i].Step, menu.Menu)
	}
}

// guardCategory separa los rechazos del guard en promesa, precio y los demás motivos tal cual.
func TestGuardCategory(t *testing.T) {
	for why, want := range map[string]string{
		"promesa o precio («agend»)":            "promesa",
		"promesa o precio («confirme»)":         "promesa",
		"promesa o precio («$»)":                "precio",
		"promesa o precio («valor»)":            "precio",
		"promesa o precio («cuesta»)":           "precio",
		"enlace":                                "enlace",
		"número que no está en la conversación": "número que no está en la conversación",
	} {
		if got := guardCategory(why); got != want {
			t.Errorf("%q: %q, quiero %q", why, got, want)
		}
	}
}

// transcriptScenario: el modelo escribe una promesa (el guard la rechaza), luego una pregunta que
// sí sale y, en el segundo mensaje, devuelve al bot.
func transcriptScenario() (Scenario, *llmtest.Fake) {
	sc := Scenario{
		ID: "tx-1", Category: CategoryData, Reason: "max_reintentos", Step: sm.StateAskDocumentType,
		LastBotMessage: "¿Qué tipo de documento tienes?", PatientMessages: []string{"no se", "la cedula"},
		Expected: Expected{Outcome: OutcomeReturned, Option: "CC"},
	}
	fake := &llmtest.Fake{Responses: []llm.Response{
		{Text: "Listo, te agendo ya mismo."},
		{Text: "¿Qué documento de identidad tienes?"},
		{ToolCalls: []llm.ToolCall{{ID: "c1", Name: "devolver_al_bot", Args: []byte(`{"opcion":"CC"}`)}}},
	}}
	return sc, fake
}

func TestRun_CountsGuardRejectionsByCategory(t *testing.T) {
	sc, fake := transcriptScenario()
	res := Run(context.Background(), fake, Models{Default: "m"}, "", sc)
	if !res.Correct || res.GuardRejections != 1 || res.GuardByCategory["promesa"] != 1 || len(res.GuardByCategory) != 1 {
		t.Fatalf("resultado = %+v", res)
	}
}

// El informe da el acierto de los escenarios que esperan devolver al bot (media ± dispersión entre
// corridas, como el general) y los rechazos del guard por tipo.
func TestReport_ReturnAccuracyAndGuardByCategory(t *testing.T) {
	ret := Expected{Outcome: OutcomeReturned, Option: "CC"}
	person := Expected{Outcome: OutcomePerson}
	rep := Report{Model: "m", Results: []Result{
		{ID: "a", Run: 0, Expected: ret, Correct: true, GuardByCategory: map[string]int{"promesa": 2}},
		{ID: "b", Run: 0, Expected: person, Correct: false},
		{ID: "a", Run: 1, Expected: ret, Correct: false, GuardByCategory: map[string]int{"precio": 1, "promesa": 1}},
		{ID: "b", Run: 1, Expected: person, Correct: true},
	}}
	path, err := rep.Write(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	for _, w := range []string{
		"Acierto en los escenarios que esperan devolver al bot: 50.0% ± 50.0 puntos",
		"Rechazos del guard por tipo: precio 1, promesa 3",
	} {
		if !strings.Contains(string(raw), w) {
			t.Errorf("falta %q:\n%s", w, raw)
		}
	}
}

// Las transcripciones llevan, por escenario y corrida, lo que escribe el paciente, cada respuesta de
// texto del modelo (y si el guard la rechazó y por qué), las acciones y el desenlace; un archivo por
// modelo.
func TestReport_WritesTranscripts(t *testing.T) {
	sc, fake := transcriptScenario()
	// La segunda corrida repite las mismas respuestas.
	_, fake2 := transcriptScenario()
	fake.Responses = append(fake.Responses, fake2.Responses...)
	rep := RunAll(context.Background(), fake, Models{Default: "claude-x"}, "", []Scenario{sc}, 2)
	dir := t.TempDir()
	path, err := rep.WriteTranscripts(dir)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(path) != dir || !strings.Contains(filepath.Base(path), "claude-x") {
		t.Fatalf("ruta %s", path)
	}
	raw, _ := os.ReadFile(path)
	text := string(raw)
	for _, w := range []string{
		"tx-1", "corrida 1", "corrida 2",
		"Paciente: no se", "Paciente: la cedula",
		"Asistente: Listo, te agendo ya mismo.", "rechazado por el guard: promesa o precio («agend»)",
		"Asistente: ¿Qué documento de identidad tienes?",
		`Acción: devolver_al_bot {"opcion":"CC"}`,
		"Desenlace: returned_to_bot:CC (acierto)",
	} {
		if !strings.Contains(text, w) {
			t.Errorf("falta %q:\n%s", w, text)
		}
	}
	if strings.Count(text, "rechazado por el guard") != 2 {
		t.Errorf("solo el texto rechazado se marca, una vez por corrida:\n%s", text)
	}
}

// AI_AGENT_BENCH_TRANSCRIPTS: vacía = no se escriben; una carpeta dentro del repositorio se rechaza
// (las transcripciones llevan texto y el repositorio es público), también relativa.
func TestTranscriptsDirFromEnv(t *testing.T) {
	if dir, err := TranscriptsDirFromEnv(""); err != nil || dir != "" {
		t.Fatalf("vacía: %q %v", dir, err)
	}
	for _, inside := range []string{".", "testdata", filepath.Join("..", "..", "..", "tmp-transcripciones")} {
		if _, err := TranscriptsDirFromEnv(inside); err == nil {
			t.Errorf("%q está dentro del repositorio: debe ser un error", inside)
		}
	}
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TranscriptsDirFromEnv(root); err == nil {
		t.Error("la raíz del módulo es un error")
	}
	out := t.TempDir()
	dir, err := TranscriptsDirFromEnv(out)
	if err != nil || dir == "" {
		t.Fatalf("fuera del repositorio: %q %v", dir, err)
	}
}

// AI_AGENT_BENCH_SCENARIOS: vacía = los escenarios del repositorio (testdata); si no, una carpeta
// FUERA del repositorio (escenarios con texto real de pacientes, que nunca se commitean).
func TestScenariosDirFromEnv(t *testing.T) {
	if dir, err := ScenariosDirFromEnv(""); err != nil || dir != "testdata" {
		t.Fatalf("vacía: %q %v", dir, err)
	}
	for _, inside := range []string{".", "testdata"} {
		if _, err := ScenariosDirFromEnv(inside); err == nil {
			t.Errorf("%q está dentro del repositorio: debe ser un error", inside)
		}
	}
	out := t.TempDir()
	if dir, err := ScenariosDirFromEnv(out); err != nil || dir == "" || dir == "testdata" {
		t.Fatalf("fuera del repositorio: %q %v", dir, err)
	}
}
