package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/birdvoice"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
	"github.com/neuro-bot/neuro-bot/internal/presence"
)

// newPresenceCapture arma la captura de la presencia de los asesores. Fuente Néctar: el cliente
// PRINCIPAL del puente, solo si está configurado (nunca el de la línea vieja). Fuente Bird: un
// cliente de voz propio, solo con la clave y el workspace (no depende de BIRD_INBOUND_ENABLED).
// birdOpen es el horario de la voz entrante (nil = no se escriben ventanas de llamadas).
// Devuelve nil si está apagada o no hay ninguna fuente.
func newPresenceCapture(cfg *config.Config, bridge *nectar.Client, store presence.Store, birdOpen func(time.Time) bool) *presence.Capture {
	if !cfg.AgentPresenceEnabled {
		return nil
	}
	var n presence.NectarSource
	if bridge != nil && bridge.Configured() {
		n = bridge
	}
	var b presence.BirdSource
	if cfg.BirdAPIKeyVoice != "" && cfg.BirdWorkspaceID != "" {
		b = birdvoice.NewClient("https://api.bird.com", cfg.BirdWorkspaceID, cfg.BirdAPIKeyVoice, "", "")
	}
	if n == nil && b == nil {
		return nil
	}
	retention := cfg.AgentPresenceRetentionDays
	if retention < 1 {
		retention = config.DefaultAgentPresenceRetentionDays
	}
	slog.Info("presencia de asesores: captura activa", "nectar", onOff(n != nil), "bird", onOff(b != nil))
	return presence.New(n, b, store, presence.Config{
		Every:     time.Minute,
		GapAfter:  3 * time.Minute,
		Retention: time.Duration(retention) * 24 * time.Hour,
		Shift: presence.ShiftConfig{
			// Se evalúa en cada llamada: sigue el horario vivo del bot.
			Chats:    func(t time.Time) bool { return cfg.Hours().Open(t) },
			Calls:    birdOpen,
			Disabled: cfg.TestingAlwaysOpen,
		},
	})
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// startPresenceCapture arranca la captura si hay alguna fuente y dice si arrancó.
func startPresenceCapture(ctx context.Context, cfg *config.Config, bridge *nectar.Client, store presence.Store, birdOpen func(time.Time) bool) bool {
	c := newPresenceCapture(cfg, bridge, store, birdOpen)
	if c == nil {
		return false
	}
	safeGo("agent-presence", func() { c.Run(ctx) })
	return true
}
