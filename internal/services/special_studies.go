package services

import (
	"context"
	"regexp"
	"strconv"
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

// IsVideo indica si el código es una videotelemetría (891901, con o sin sufijo).
func IsVideo(code string) bool {
	return videoBases[SpecialBase(code)]
}

// videoDurations son las duraciones en horas con código propio en SIESA (891901-4 … 891901-72).
var videoDurations = map[int]bool{4: true, 6: true, 12: true, 24: true, 48: true, 72: true}

var (
	// writtenHours: «12 HORAS», «24H», «6-12 HRS», «12 A 24 HORAS», «12 (DOCE) HORAS». El grupo 1 es el
	// primer número de un rango (vacío si no lo hay) y el 2, el número pegado a la unidad.
	writtenHours = regexp.MustCompile(`(?:\b(\d{1,2})\s*(?:-|/|\bA\b|\bO\b)\s*)?(\d{1,2})\s*(?:\([A-Z ]+\)\s*)?(?:HORAS|HORA|HRS|HR|HS|H)\b`)
	// Horas que hablan de otra cosa: la preparación o la toma de un medicamento, no la duración.
	otherHoursBefore = regexp.MustCompile(`\b(?:AYUNO|SUENO|DORMIR|PRIVACION|TRASNOCHO|VIGILIA|CADA|ANTES|PREVIO|PREVIAS)\W+(?:\w+\W+){0,2}$`)
	otherHoursAfter  = regexp.MustCompile(`^\s*(?:ANTES|PREVIO|PREVIAS|DE\s+(?:AYUNO|SUENO|PRIVACION|VIGILIA))\b`)
)

// hoursInText devuelve los números de horas que un texto de la orden dice sobre la duración del estudio.
func hoursInText(text string) []int {
	folded := accentFolder.Replace(strings.ToUpper(text))
	var hours []int
	for _, m := range writtenHours.FindAllStringSubmatchIndex(folded, -1) {
		if otherHoursBefore.MatchString(folded[:m[0]]) || otherHoursAfter.MatchString(folded[m[1]:]) {
			continue
		}
		for _, g := range [][2]int{{m[2], m[3]}, {m[4], m[5]}} {
			if g[0] < 0 {
				continue
			}
			if n, err := strconv.Atoi(folded[g[0]:g[1]]); err == nil {
				hours = append(hours, n)
			}
		}
	}
	return hours
}

// VideoHours lee la duración de un video tal como venía en la orden: en un 891901 la cantidad son siempre
// horas (el área, 22-dic-2026), igual que el sufijo del código, salvo «-1», que es la forma pediátrica. source
// dice de dónde salió (codigo, cantidad, nombre, observaciones). Nunca la supone: si dos datos no coinciden o la
// duración no existe en SIESA es «conflicto», y si la orden no dice nada, «ninguna»; en las dos hours es 0.
func VideoHours(c CUPSEntry) (hours int, source string) {
	add := func(n int, from string) {
		switch {
		case source == "":
			hours, source = n, from
		case n != hours:
			source = "conflicto"
		}
	}
	if n := utils.CupQuantity(strings.TrimSpace(c.Code)); n > 1 {
		add(n, "codigo")
	}
	if c.Quantity > 1 {
		add(c.Quantity, "cantidad")
	}
	for _, n := range hoursInText(c.Name) {
		add(n, "nombre")
	}
	for _, n := range hoursInText(c.Observations) {
		add(n, "observaciones")
	}
	switch {
	case source == "":
		return 0, "ninguna"
	case source == "conflicto" || !videoDurations[hours]:
		return 0, "conflicto"
	}
	return hours, source
}
