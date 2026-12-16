package services

import (
	"context"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/repository"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// Códigos base de los estudios especiales: EEG, sueño y video.
var (
	eegBases   = map[string]bool{"891402": true, "891401": true}
	sleepBases = map[string]bool{"891704": true, "891703": true}
	videoBases = map[string]bool{"891901": true}
)

// SpecialBase devuelve el código base: sin sufijo numérico «-N» y sin letras finales
// (ej: "891402PED" → "891402", "891901-12" → "891901").
func SpecialBase(code string) string {
	base := utils.BaseCupCode(strings.TrimSpace(code))
	return strings.TrimRight(base, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz")
}

// IsSpecialStudy indica si el código es un EEG, un estudio de sueño o un video.
func IsSpecialStudy(code string) bool {
	b := SpecialBase(code)
	return eegBases[b] || sleepBases[b] || videoBases[b]
}

// IsEEG indica si el código es un electroencefalograma (891402 o 891401).
func IsEEG(code string) bool {
	return eegBases[SpecialBase(code)]
}

// eegBaseCode devuelve el código base si es un EEG; cualquier otro código queda igual.
func eegBaseCode(code string) string {
	if IsEEG(code) {
		return SpecialBase(code)
	}
	return code
}

// eegBaseCodes aplica eegBaseCode a cada código, en una copia.
func eegBaseCodes(codes []string) []string {
	out := make([]string, len(codes))
	for i, c := range codes {
		out[i] = eegBaseCode(c)
	}
	return out
}

// SpecialStudyBookable indica si el bot puede agendar el código: agenda un especial solo si es EEG y su fila BASE del catálogo
// está activa con agenda_bot. Nunca lee la fila con sufijo; error o fila ausente = no.
func SpecialStudyBookable(ctx context.Context, repo repository.ProcedureRepository, code string) bool {
	if !IsEEG(code) {
		return false
	}
	p, err := repo.FindByCode(ctx, SpecialBase(code))
	if err != nil || p == nil {
		return false
	}
	return p.IsActive && p.BotSchedules
}

// SpecialStudyBlocked devuelve el primer código especial que el bot no puede agendar.
func SpecialStudyBlocked(ctx context.Context, repo repository.ProcedureRepository, codes []string) (string, bool) {
	for _, c := range codes {
		if IsSpecialStudy(c) && !SpecialStudyBookable(ctx, repo, c) {
			return c, true
		}
	}
	return "", false
}
