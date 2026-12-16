package bench

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/llm/llmtest"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// routingScenarios: uno por una duda de la orden y otro por otro motivo, los dos pasan a persona.
func routingScenarios() []Scenario {
	return []Scenario{
		{
			ID: "o-1", Category: CategoryOrder, Reason: "cups_posible_mala_lectura", Step: sm.StateValidateOCR,
			LastBotMessage: "Revisa tu orden.", PatientMessages: []string{"no entiendo"},
			Expected: Expected{Outcome: OutcomePerson},
		},
		{
			ID: "d-1", Category: CategoryData, Reason: "max_reintentos", Step: sm.StateAskDocumentType,
			LastBotMessage: "¿Qué tipo de documento tienes?", PatientMessages: []string{"no sé"},
			Expected: Expected{Outcome: OutcomePerson},
		},
	}
}

func personWithUsage(in int) llm.Response {
	return llm.Response{
		ToolCalls: []llm.ToolCall{{ID: "p", Name: "pasar_a_persona", Args: []byte(`{"resumen":"x"}`)}},
		Usage:     llm.Usage{InputTokens: in},
	}
}

// Con AI_AGENT_ORDER_CHAT_MODEL, el escenario de una duda de la orden conversa con ese modelo y los
// demás con el de siempre; cada resultado anota el modelo que usó.
func TestRun_ModelByReason(t *testing.T) {
	models := Models{Default: "claude-sonnet-5-5", OrderChat: "claude-opus-5-5"}
	want := map[string]string{"o-1": "claude-opus-5-5", "d-1": "claude-sonnet-5-5"}
	for _, sc := range routingScenarios() {
		fake := &llmtest.Fake{Responses: []llm.Response{personWithUsage(1)}}
		res := Run(context.Background(), fake, models, "", sc)
		if len(fake.Requests) != 1 || fake.Requests[0].Model != want[sc.ID] {
			t.Fatalf("%s: peticiones = %+v", sc.ID, fake.Requests)
		}
		if res.Model != want[sc.ID] {
			t.Fatalf("%s: modelo anotado = %q", sc.ID, res.Model)
		}
	}
	// Sin modelo de las dudas de la orden, todos con el de siempre.
	for _, sc := range routingScenarios() {
		fake := &llmtest.Fake{Responses: []llm.Response{personWithUsage(1)}}
		if res := Run(context.Background(), fake, Models{Default: "m"}, "", sc); fake.Requests[0].Model != "m" || res.Model != "m" {
			t.Fatalf("%s: %q / %q", sc.ID, fake.Requests[0].Model, res.Model)
		}
	}
}

// El informe nombra los dos modelos, cobra cada escenario con los precios de SU modelo y el archivo
// lleva los dos; con un solo modelo (o el mismo dos veces) todo queda como antes.
func TestReport_TwoModels(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{personWithUsage(1_000_000), personWithUsage(1_000_000)}}
	rep := RunAll(context.Background(), fake, Models{Default: "claude-sonnet-5-5", OrderChat: "claude-opus-5-5"}, "", routingScenarios(), 1)
	path, err := rep.Write(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := filepath.Base(path); got != "informe-medicion-agente-ia-claude-sonnet-5-5+orden-claude-opus-5-5.md" {
		t.Fatalf("archivo = %s", got)
	}
	raw, _ := os.ReadFile(path)
	text := string(raw)
	for _, w := range []string{
		"Modelo: claude-sonnet-5-5; dudas de la orden: claude-opus-5-5\n",
		// Opus: 1M de entrada a 4; Sonnet: a 2; promedio 3.
		"| o-1 | orden_dudosa | person | person | 1/1 | 1.0 | 1000000 | 0 | 0 | 0 | 4.0000 | 0 |",
		"| d-1 | dato_no_sabe | person | person | 1/1 | 1.0 | 1000000 | 0 | 0 | 0 | 2.0000 | 0 |",
		"costo estimado USD 3.0000",
		"Precios de claude-sonnet-5-5", "Precios de claude-opus-5-5",
	} {
		if !strings.Contains(text, w) {
			t.Errorf("falta %q:\n%s", w, text)
		}
	}

	for _, models := range []Models{{Default: "claude-sonnet-5-5"}, {Default: "claude-sonnet-5-5", OrderChat: "claude-sonnet-5-5"}} {
		fake := &llmtest.Fake{Responses: []llm.Response{personWithUsage(1), personWithUsage(1)}}
		rep := RunAll(context.Background(), fake, models, "", routingScenarios(), 1)
		path, err := rep.Write(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if got := filepath.Base(path); got != "informe-medicion-agente-ia-claude-sonnet-5-5.md" {
			t.Fatalf("%+v: archivo = %s", models, got)
		}
		raw, _ := os.ReadFile(path)
		if !strings.Contains(string(raw), "Modelo: claude-sonnet-5-5\n") || strings.Contains(string(raw), "dudas de la orden:") {
			t.Fatalf("%+v: cabecera:\n%s", models, raw)
		}
	}
}

// Un escenario con un modelo sin precio deja el costo del promedio como desconocido, pero el de los
// escenarios con precio se muestra.
func TestReport_UnpricedOrderModel(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{personWithUsage(1_000_000), personWithUsage(1_000_000)}}
	rep := RunAll(context.Background(), fake, Models{Default: "claude-sonnet-5-5", OrderChat: "modelo-raro"}, "", routingScenarios(), 1)
	path, err := rep.Write(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	text := string(raw)
	for _, w := range []string{"Precio desconocido para modelo-raro", "precio desconocido\n", "| 0 | — | 0 |", "| 2.0000 | 0 |"} {
		if !strings.Contains(text, w) {
			t.Errorf("falta %q:\n%s", w, text)
		}
	}
}
