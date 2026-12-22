package services

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/domain"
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

// CatalogCode es el código con el que se busca en el catálogo: el base si es un EEG o un video, cuya fila
// base manda siempre (asunto, médicos, nombre, preparación, dirección y casilla) aunque exista una fila con
// sufijo; cualquier otro código queda igual.
func CatalogCode(code string) string {
	if IsEEG(code) || IsVideo(code) {
		return SpecialBase(code)
	}
	return code
}

// catalogCodes aplica CatalogCode a cada código, en una copia.
func catalogCodes(codes []string) []string {
	out := make([]string, len(codes))
	for i, c := range codes {
		out[i] = CatalogCode(c)
	}
	return out
}

// BookableVideoHours son las duraciones de video que agenda el bot; las de varios días van con un asesor.
func BookableVideoHours() []int { return []int{4, 6, 12} }

// SpecialStudyBookable indica si el bot puede agendar el código: agenda un especial solo si es un EEG, o un video de
// BookableVideoHours, y su fila BASE del catálogo está activa con agenda_bot. Nunca lee la fila con sufijo; error o fila
// ausente = no.
func SpecialStudyBookable(ctx context.Context, repo repository.ProcedureRepository, code string) bool {
	if !IsEEG(code) && !slices.Contains(BookableVideoHours(), VideoCodeHours(code)) {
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
var videoDurations = domain.VideoDurations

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

// VideoCode es el código con el que viaja y se graba un video de esas horas («891901-12»).
func VideoCode(hours int) string {
	return "891901-" + strconv.Itoa(hours)
}

// VideoCodeHours son las horas que lleva el código de un video («891901-12» → 12), o 0 si no es un video con
// una duración que exista en SIESA.
func VideoCodeHours(code string) int {
	if n := utils.CupQuantity(strings.TrimSpace(code)); IsVideo(code) && videoDurations[n] {
		return n
	}
	return 0
}

// NormalizeVideoEntries deja cada video con duración como 891901-N y cantidad 1, y junta los que quedan
// iguales (la misma orden en dos fotos). Lo demás sale intacto y en el mismo orden. Un video cuyos datos no
// coinciden vuelve al código base marcado (VideoHoursUnclear): su sufijo no puede pasar por la duración, ni
// lo que queda de él al revalidar, cuando el nombre leído ya es el del catálogo.
func NormalizeVideoEntries(cups []CUPSEntry) []CUPSEntry {
	out := make([]CUPSEntry, 0, len(cups))
	at := map[string]int{}
	for _, c := range cups {
		if !IsVideo(c.Code) || c.VideoHoursUnclear {
			out = append(out, c)
			continue
		}
		hours, source := VideoHours(c)
		if hours == 0 {
			if source == "conflicto" {
				c.Code, c.VideoHoursUnclear = SpecialBase(c.Code), true
			}
			out = append(out, c)
			continue
		}
		c.Code, c.Quantity = VideoCode(hours), 1
		if i, ok := at[c.Code]; ok {
			out[i].IsSedated = out[i].IsSedated || c.IsSedated
			continue
		}
		at[c.Code] = len(out)
		out = append(out, c)
	}
	return out
}

// nameHours: las horas que un nombre ya dice («12 HORAS», «(12 horas)»).
var nameHours = regexp.MustCompile(`(?i)\s*\(?\b\d{1,2}\s*(?:\([a-z]+\)\s*)?(?:horas?|hrs?|hs|h)\b\)?`)

// VideoName es el nombre del video que ve el paciente: el del catálogo con las horas de SU orden. Las que
// traiga el catálogo se quitan siempre (con hours 0 no queda ninguna): al revalidar se leerían como las de la orden.
func VideoName(name string, hours int) string {
	name = strings.TrimSpace(nameHours.ReplaceAllString(name, ""))
	if hours == 0 {
		return name
	}
	return fmt.Sprintf("%s (%d horas)", name, hours)
}
