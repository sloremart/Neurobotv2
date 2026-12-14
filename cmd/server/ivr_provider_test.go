// Pruebas de la elección del proveedor del IVR (Bird o Telnyx).
package main

import (
	"errors"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/ivr"
)

// IVR por Telnyx: quién hace la llamada sale de IVR_PROVIDER. Telnyx a medias = IVR apagado (nunca
// cae a Bird en silencio: el dueño sacó el IVR de Bird a propósito).
func TestVoiceCallerFor(t *testing.T) {
	birdClient := bird.NewClientForTest("http://127.0.0.1:1")
	engine := ivr.NewEngine(nil, birdClient, ivr.Config{})

	cfg := &config.Config{IVRProvider: config.IVRProviderBird}
	if vc, provider := voiceCallerFor(cfg, birdClient, engine); vc != birdClient || provider != "bird" {
		t.Fatalf("bird: %T %s", vc, provider)
	}

	cfg = &config.Config{IVRProvider: config.IVRProviderTelnyx, TelnyxAPIKey: "k", TelnyxPublicKey: "p", TelnyxConnectionID: "c", TelnyxFromNumber: "+570000000000"}
	if vc, provider := voiceCallerFor(cfg, birdClient, engine); vc != engine || provider != "telnyx" {
		t.Fatalf("telnyx: %T %s", vc, provider)
	}

	cfg.TelnyxPublicKey = ""
	vc, provider := voiceCallerFor(cfg, birdClient, nil)
	if provider != "off" {
		t.Fatalf("a medias: %s", provider)
	}
	if _, err := vc.PlaceCall("+573000000000", nil); !errors.Is(err, bird.ErrIVRNotificationsDisabled) {
		t.Fatalf("a medias no llama: %v", err)
	}
}
