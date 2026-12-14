package config

import (
	"reflect"
	"testing"
)

func TestParseVoiceAgentProvider(t *testing.T) {
	for _, c := range []struct{ raw, want string }{
		{"", ""}, {"  ", ""}, {"telnyx", VoiceAgentTelnyx}, {" Telnyx ", VoiceAgentTelnyx},
	} {
		got, err := parseVoiceAgentProvider(c.raw)
		if err != nil || got != c.want {
			t.Errorf("parseVoiceAgentProvider(%q) = %q, %v; quiero %q", c.raw, got, err, c.want)
		}
	}
	if _, err := parseVoiceAgentProvider("elevenlabs"); err == nil {
		t.Error("un proveedor desconocido debe dar error")
	}
}

func TestVoiceAgentMissing(t *testing.T) {
	if got := (&Config{}).VoiceAgentMissing(); got != nil {
		t.Errorf("sin proveedor no falta nada, salió %v", got)
	}
	// Con el agente apagado, BOOKING no exige nada.
	if got := (&Config{VoiceAgentBooking: true}).VoiceAgentMissing(); got != nil {
		t.Errorf("sin proveedor no falta nada, salió %v", got)
	}

	cfg := &Config{VoiceAgentProvider: VoiceAgentTelnyx}
	want := []string{
		"TELNYX_API_KEY", "TELNYX_PUBLIC_KEY", "TELNYX_AGENT_CONNECTION_ID", "TELNYX_AGENT_ASSISTANT_ID",
		"TELNYX_AGENT_TOOL_SECRET", "TELNYX_AGENT_VOICE", "TELNYX_AGENT_MODEL", "VOICE_AGENT_FALLBACK_PHONE",
		"VOICE_AGENT_WHATSAPP_NUMBER", "VOICE_AGENT_TEMPLATE_PROJECT_ID", "VOICE_AGENT_FORWARDED_NUMBERS",
	}
	if got := cfg.VoiceAgentMissing(); !reflect.DeepEqual(got, want) {
		t.Errorf("faltantes = %v; quiero %v", got, want)
	}

	cfg.VoiceAgentBooking = true
	want = append(want, "RESULTS_HASH_SECRET")
	if got := cfg.VoiceAgentMissing(); !reflect.DeepEqual(got, want) {
		t.Errorf("con agendamiento: %v; quiero %v", got, want)
	}

	full := &Config{
		VoiceAgentProvider: VoiceAgentTelnyx, VoiceAgentBooking: true, ResultsHashSecret: "x",
		TelnyxAPIKey: "x", TelnyxPublicKey: "x", TelnyxAgentConnectionID: "x", TelnyxAgentAssistantID: "x",
		TelnyxAgentToolSecret: "x", TelnyxAgentVoice: "x", TelnyxAgentModel: "x",
		VoiceAgentFallbackPhone: "x", VoiceAgentWhatsAppNumber: "x", VoiceAgentTemplateProjectID: "x",
		VoiceAgentForwardedNumbers: []string{"+570000000000"},
	}
	if got := full.VoiceAgentMissing(); len(got) != 0 {
		t.Errorf("completo no debe faltar nada, salió %v", got)
	}
}
