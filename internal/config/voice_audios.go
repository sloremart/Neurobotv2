package config

import (
	"errors"
	"strings"
	"time"
)

// voiceAudiosZone es la zona de VOICE_AUDIOS_FROM: Colombia no cambia de hora, así que basta el desfase fijo (no depende de
// tzdata en la imagen).
var voiceAudiosZone = time.FixedZone("-05", -5*60*60)

// ParseVoiceAudiosFrom lee VOICE_AUDIOS_FROM (AAAA-MM-DD) como la medianoche de ese día en Bogotá. Vacía o inválida
// da la fecha cero y un error: quien llama no baja ningún audio (decisión del dueño, 2026-12-18: solo se respaldan
// las grabaciones desde el despliegue, nunca las que ya estaban en Bird).
func ParseVoiceAudiosFrom(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, errors.New("VOICE_AUDIOS_FROM vacía")
	}
	at, err := time.ParseInLocation("2006-01-02", raw, voiceAudiosZone)
	if err != nil {
		return time.Time{}, errors.New("VOICE_AUDIOS_FROM no es AAAA-MM-DD")
	}
	return at, nil
}
