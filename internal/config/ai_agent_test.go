package config

import (
	"os"
	"reflect"
	"testing"
)

func TestAIAgentArmed(t *testing.T) {
	cases := []struct {
		name       string
		cfg        Config
		wantArmed  bool
		wantReason string
	}{
		{"apagado", Config{}, false, "disabled"},
		{"sin clave", Config{AIAgentEnabled: true, AIAgentModel: "m"}, false, "missing ANTHROPIC_API_KEY"},
		{"sin modelo", Config{AIAgentEnabled: true, AnthropicAPIKey: "k"}, false, "missing AI_AGENT_MODEL"},
		{"completo", Config{AIAgentEnabled: true, AnthropicAPIKey: "k", AIAgentModel: "m"}, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			armed, reason := tc.cfg.AIAgentArmed()
			if armed != tc.wantArmed || reason != tc.wantReason {
				t.Errorf("got (%v, %q), want (%v, %q)", armed, reason, tc.wantArmed, tc.wantReason)
			}
		})
	}
}

func TestAIAgentReasonsDefault(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("AI_AGENT_REASONS", "")
	if err := os.Unsetenv("AI_AGENT_REASONS"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"paciente_pidio_asesor", "cups_no_validos", "cups_posible_mala_lectura", "ocr_sin_codigo",
		"ocr_lecturas_fallidas", "ocr_pidio_agente", "emg_pidio_agente", "ocr_json_invalido",
		"cantidad_fuera_de_rango", "agrupacion_vacia", "particular_sin_orden", "max_reintentos",
		"ia_recuperacion_agotada", "siau",
	}
	if got := Load().AIAgentReasons; !reflect.DeepEqual(got, want) {
		t.Errorf("por defecto: %v", got)
	}

	t.Setenv("AI_AGENT_REASONS", "")
	if got := Load().AIAgentReasons; len(got) != 0 {
		t.Errorf("definida vacía debía ser ninguno: %v", got)
	}

	t.Setenv("AI_AGENT_REASONS", "siau, max_reintentos")
	if got := Load().AIAgentReasons; !reflect.DeepEqual(got, []string{"siau", "max_reintentos"}) {
		t.Errorf("lista con coma: %v", got)
	}
}

func TestAIAgentNumericDefaults(t *testing.T) {
	setRequiredEnv(t)
	cfg := Load()
	if cfg.AIAgentEnabled || cfg.AIAgentMaxEntries != 6 || cfg.AIAgentMaxTurns != 12 ||
		cfg.AIAgentMaxMinutes != 30 || cfg.AIAgentMonthlyLimit != 0 {
		t.Errorf("valores por defecto: %+v", cfg)
	}
}
