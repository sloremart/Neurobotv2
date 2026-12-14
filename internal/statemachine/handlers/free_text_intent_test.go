package handlers

import (
	"context"
	"strings"
	"testing"

	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

var allMenuRows = []string{"medicamentos", "agendar", "consultar", "resultados", "imagenes", "siau", "ubicacion"}

func TestMainMenuTextToOption(t *testing.T) {
	tr := mainMenuTextToOption(allMenuRows)
	cases := map[string]string{
		"quiero cancelar mi cita de resonancia": "consultar",
		"confirmar mi cita":                     "consultar",
		"reprogramar mi cita":                   "consultar",
		"tengo una cita y quiero saber la hora": "consultar",
		"tengo cita":                            "consultar",
		"quiero agendar una cita":               "agendar",
		"quiero sacar una cita":                 "agendar",
		"cita":                                  "agendar",
		"nueva cita":                            "agendar",
		"quiero agendar y cancelar":             "",
		"no quiero agendar":                     "",
		"agendar resultados":                    "",
	}
	for in, want := range cases {
		if got := tr(in); got != want {
			t.Errorf("%q -> %q, quiero %q", in, got, want)
		}
	}
	// Tope de 12 palabras: 12 se traducen, 13 no.
	if got := tr("uno dos tres cuatro cinco seis siete ocho nueve diez once agendar"); got != "agendar" {
		t.Errorf("12 palabras debía traducirse, fue %q", got)
	}
	if got := tr("cero uno dos tres cuatro cinco seis siete ocho nueve diez once agendar"); got != "" {
		t.Errorf("13 palabras no debía traducirse, fue %q", got)
	}
}

func TestClientTypeFromText_Single(t *testing.T) {
	for in, want := range map[string]string{"especial": "ct_4", "prepagada": "ct_3", "no soy particular": ""} {
		if got := clientTypeFromText(in); got != want {
			t.Errorf("%q -> %q, quiero %q", in, got, want)
		}
	}
}

func TestFreeTextTranslatedEvent_NoText(t *testing.T) {
	m := sm.NewMachine()
	RegisterGreetingHandlers(m, sampleConfig(), nil)
	res, err := m.Process(context.Background(), testSess(sm.StateMainMenu), textM("quiero cancelar mi cita"))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range res.Events {
		if e.Type != "free_text_translated" {
			continue
		}
		found = true
		if len(e.Data) != 2 || e.Data["state"] != sm.StateMainMenu || e.Data["option"] != "consultar" {
			t.Errorf("payload inesperado: %v", e.Data)
		}
		for _, v := range e.Data {
			if s, ok := v.(string); ok && strings.Contains(s, "cancelar") {
				t.Errorf("el evento lleva texto del paciente: %v", e.Data)
			}
		}
	}
	if !found {
		t.Error("faltó el evento free_text_translated")
	}
}
