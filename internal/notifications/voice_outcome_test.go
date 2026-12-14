package notifications

import (
	"errors"
	"testing"
)

// IVR por Telnyx (2026-12-02): el bot dice el resultado REAL tras aplicarlo en SIESA, así que la
// respuesta del paciente devuelve qué pasó en vez de solo registrarlo.
func TestHandleVoiceGatherResult_ReturnsOutcome(t *testing.T) {
	cases := []struct {
		name     string
		keys     string
		writeErr error
		want     VoiceOutcome
	}{
		{"confirma", "1", nil, VoiceConfirmed},
		{"confirma pero SIESA falla", "1", errors.New("siesa down"), VoiceError},
		{"cancela", "2", nil, VoiceCancelled},
		{"cancela pero SIESA falla", "2", errors.New("siesa down"), VoiceError},
		{"sin tecla", "", nil, VoiceNoKey},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr, _ := ivrDTMFHarness(t, tc.writeErr, nil)
			if got := mgr.HandleVoiceGatherResult("call-1", tc.keys); got != tc.want {
				t.Fatalf("resultado = %q, quiero %q", got, tc.want)
			}
		})
	}

	mgr, _ := ivrDTMFHarness(t, nil, nil)
	if got := mgr.HandleVoiceGatherResult("call-desconocida", "1"); got != VoiceUnknownCall {
		t.Fatalf("llamada desconocida = %q", got)
	}
	mgr.RegisterTestCall("call-prueba")
	if got := mgr.HandleVoiceGatherResult("call-prueba", "1"); got != VoiceTestCall {
		t.Fatalf("llamada de prueba = %q", got)
	}
}
