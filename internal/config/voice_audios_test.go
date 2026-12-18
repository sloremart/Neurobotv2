package config

import (
	"testing"
	"time"
)

// VOICE_AUDIOS_FROM es un día en hora de Bogotá (UTC-5, sin horario de verano): desde su medianoche.
func TestParseVoiceAudiosFrom(t *testing.T) {
	got, err := ParseVoiceAudiosFrom(" 2026-12-18 ")
	if want := time.Date(2026, 12, 18, 5, 0, 0, 0, time.UTC); err != nil || !got.Equal(want) {
		t.Errorf("= %v %v, quiero %v", got, err, want)
	}
	for _, bad := range []string{"", "18/12/2026", "2026-13-01", "mañana"} {
		if got, err := ParseVoiceAudiosFrom(bad); err == nil || !got.IsZero() {
			t.Errorf("%q = %v %v: debía fallar con fecha cero", bad, got, err)
		}
	}
}
