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

// AI_AGENT_EFFORT: vacío = el del modelo; uno de los cinco niveles vale; otro valor deja el
// asistente apagado con un error que nombra la variable (sin el valor).
func TestAIAgentEffort(t *testing.T) {
	base := Config{AIAgentEnabled: true, AnthropicAPIKey: "k", AIAgentModel: "m"}
	for _, effort := range []string{"", "low", "medium", "high", "xhigh", "max"} {
		cfg := base
		cfg.AIAgentEffort = effort
		if armed, reason := cfg.AIAgentArmed(); !armed || reason != "" {
			t.Errorf("%q: got (%v, %q)", effort, armed, reason)
		}
	}
	for _, effort := range []string{"bajo", "LOW ", "minimal", "none"} {
		cfg := base
		cfg.AIAgentEffort = effort
		if armed, reason := cfg.AIAgentArmed(); armed || reason != "invalid AI_AGENT_EFFORT" {
			t.Errorf("%q: got (%v, %q)", effort, armed, reason)
		}
	}

	setRequiredEnv(t)
	t.Setenv("AI_AGENT_EFFORT", "low")
	if got := Load().AIAgentEffort; got != "low" {
		t.Errorf("Load: %q", got)
	}
	t.Setenv("AI_AGENT_EFFORT", "")
	if got := Load().AIAgentEffort; got != "" {
		t.Errorf("Load vacío: %q", got)
	}
}

// AI_AGENT_ORDER_CHAT_MODEL: vacío = el de AI_AGENT_MODEL (válido); un id de modelo vale; un valor con
// espacios (un id nunca los lleva) deja el asistente apagado con un error que nombra la variable.
func TestAIAgentOrderChatModel(t *testing.T) {
	base := Config{AIAgentEnabled: true, AnthropicAPIKey: "k", AIAgentModel: "m"}
	for _, model := range []string{"", "claude-opus-5-5"} {
		cfg := base
		cfg.AIAgentOrderChatModel = model
		if armed, reason := cfg.AIAgentArmed(); !armed || reason != "" {
			t.Errorf("%q: got (%v, %q)", model, armed, reason)
		}
	}
	for _, model := range []string{" ", "claude opus", "claude-opus-5-5 "} {
		cfg := base
		cfg.AIAgentOrderChatModel = model
		if armed, reason := cfg.AIAgentArmed(); armed || reason != "invalid AI_AGENT_ORDER_CHAT_MODEL" {
			t.Errorf("%q: got (%v, %q)", model, armed, reason)
		}
	}
	// Sin AI_AGENT_MODEL sigue faltando ese, aunque esté el de las dudas de la orden.
	cfg := Config{AIAgentEnabled: true, AnthropicAPIKey: "k", AIAgentOrderChatModel: "o"}
	if armed, reason := cfg.AIAgentArmed(); armed || reason != "missing AI_AGENT_MODEL" {
		t.Errorf("sin AI_AGENT_MODEL: got (%v, %q)", armed, reason)
	}

	setRequiredEnv(t)
	t.Setenv("AI_AGENT_ORDER_CHAT_MODEL", "claude-opus-5-5")
	if got := Load().AIAgentOrderChatModel; got != "claude-opus-5-5" {
		t.Errorf("Load: %q", got)
	}
	t.Setenv("AI_AGENT_ORDER_CHAT_MODEL", "")
	if got := Load().AIAgentOrderChatModel; got != "" {
		t.Errorf("Load vacío: %q", got)
	}
}

func TestConfig_AIAgentTranscriptDays(t *testing.T) {
	setRequiredEnv(t)
	for _, c := range []struct {
		env  string
		want int
	}{{"", 30}, {"45", 45}, {"0", 30}, {"-3", 30}} {
		t.Setenv("AI_AGENT_TRANSCRIPT_DAYS", c.env)
		if got := Load().AIAgentTranscriptDays; got != c.want {
			t.Errorf("%q: %d, esperado %d", c.env, got, c.want)
		}
	}
}
