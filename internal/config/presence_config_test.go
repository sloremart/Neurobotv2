package config

import "testing"

func TestPresenceConfig_Defaults(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("AGENT_PRESENCE_ENABLED", "")
	t.Setenv("AGENT_PRESENCE_RETENTION_DAYS", "")
	cfg := Load()
	if !cfg.AgentPresenceEnabled || cfg.AgentPresenceRetentionDays != 400 {
		t.Errorf("defaults = %v %d, quiero true 400", cfg.AgentPresenceEnabled, cfg.AgentPresenceRetentionDays)
	}
}

func TestPresenceConfig_BadRetentionFallsBack(t *testing.T) {
	setRequiredEnv(t)
	for _, v := range []string{"0", "-5"} {
		t.Setenv("AGENT_PRESENCE_RETENTION_DAYS", v)
		if got := Load().AgentPresenceRetentionDays; got != 400 {
			t.Errorf("%q = %d, quiero 400", v, got)
		}
	}
	t.Setenv("AGENT_PRESENCE_RETENTION_DAYS", "30")
	if got := Load().AgentPresenceRetentionDays; got != 30 {
		t.Errorf("30 = %d", got)
	}
}
