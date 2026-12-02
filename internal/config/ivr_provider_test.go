package config

import "testing"

// IVR por Telnyx (2026-12-02): IVR_PROVIDER elige quién hace la llamada del recordatorio. Vacía = Bird
// (como siempre); cualquier valor desconocido tumba el arranque, igual que AGENTS_SOURCE.
func TestParseIVRProvider(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"", IVRProviderBird}, {"bird", IVRProviderBird}, {"telnyx", IVRProviderTelnyx}, {" Telnyx ", IVRProviderTelnyx},
	}
	for _, c := range cases {
		got, err := parseIVRProvider(c.raw)
		if err != nil || got != c.want {
			t.Errorf("parseIVRProvider(%q) = %q, %v; quiero %q", c.raw, got, err, c.want)
		}
	}
	if _, err := parseIVRProvider("twilio"); err == nil {
		t.Error("un proveedor desconocido debe dar error")
	}
}

func TestTelnyxConfigured(t *testing.T) {
	full := Config{TelnyxAPIKey: "k", TelnyxPublicKey: "p", TelnyxConnectionID: "c", TelnyxFromNumber: "+570000000000"}
	if !full.TelnyxConfigured() {
		t.Fatal("con las cuatro variables está configurado")
	}
	for name, mutate := range map[string]func(*Config){
		"sin llave":    func(c *Config) { c.TelnyxAPIKey = "" },
		"sin pública":  func(c *Config) { c.TelnyxPublicKey = "" },
		"sin conexión": func(c *Config) { c.TelnyxConnectionID = "" },
		"sin origen":   func(c *Config) { c.TelnyxFromNumber = "" },
	} {
		c := full
		mutate(&c)
		if c.TelnyxConfigured() {
			t.Errorf("%s: no debe estar configurado", name)
		}
	}
}
