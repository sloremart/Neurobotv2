package main

import (
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/config"
)

func TestBirdInboundFromConfig(t *testing.T) {
	full := config.Config{
		BirdInboundEnabled: true, BirdWorkspaceID: "w", BirdAPIKeyVoice: "k", BirdInboundChannelIDs: []string{"c"},
		BirdInboundQueueID: "q", BirdInboundHoursID: "h", BirdInboundWebhookSecret: "s",
	}
	if e, s, v := birdInboundFromConfig(&full, nil, nil); e == nil || s == nil || v == nil || !e.Handles("c") || e.Handles("otro") {
		t.Error("completa debe armarse solo para su canal")
	}
	off := full
	off.BirdInboundEnabled = false
	noSecret := full
	noSecret.BirdInboundWebhookSecret = ""
	noChannel := full
	noChannel.BirdInboundChannelIDs = nil
	for name, c := range map[string]config.Config{"apagada": off, "sin secreto": noSecret, "sin canal": noChannel} {
		if e, _, v := birdInboundFromConfig(&c, nil, nil); e != nil || v != nil {
			t.Errorf("%s: no debe armarse", name)
		}
	}
}
