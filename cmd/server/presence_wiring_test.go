package main

import (
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
)

func TestNewPresenceCapture_NilWithoutSources(t *testing.T) {
	cfg := &config.Config{AgentPresenceEnabled: true, AgentPresenceRetentionDays: 400}
	if c := newPresenceCapture(cfg, nil, nil, nil); c != nil {
		t.Error("sin puente y sin clave de voz debe ser nil")
	}
	// Un puente sin configurar no es fuente.
	if c := newPresenceCapture(cfg, nectar.NewClient("https://nectar.example", "", ""), nil, nil); c != nil {
		t.Error("puente sin configurar debe ser nil")
	}
}

func TestNewPresenceCapture_NilWhenDisabled(t *testing.T) {
	cfg := &config.Config{AgentPresenceEnabled: false, BirdAPIKeyVoice: "k", BirdWorkspaceID: "w"}
	if c := newPresenceCapture(cfg, nectar.NewClient("https://nectar.example", "k", "s"), nil, nil); c != nil {
		t.Error("apagada debe ser nil")
	}
}

func TestNewPresenceCapture_BirdOnly(t *testing.T) {
	cfg := &config.Config{AgentPresenceEnabled: true, AgentPresenceRetentionDays: 400, BirdAPIKeyVoice: "k", BirdWorkspaceID: "w"}
	if c := newPresenceCapture(cfg, nil, nil, func(time.Time) bool { return true }); c == nil {
		t.Error("solo con la clave de voz debe armarse")
	}
	cfg.BirdWorkspaceID = ""
	if c := newPresenceCapture(cfg, nil, nil, nil); c != nil {
		t.Error("sin workspace no hay fuente Bird")
	}
}

func TestNewPresenceCapture_NectarOnly(t *testing.T) {
	cfg := &config.Config{AgentPresenceEnabled: true, AgentPresenceRetentionDays: 400}
	if c := newPresenceCapture(cfg, nectar.NewClient("https://nectar.example", "k", "s"), nil, nil); c == nil {
		t.Error("con el puente configurado debe armarse")
	}
}
