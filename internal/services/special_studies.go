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

// cpapBase es la titulación de CPAP; el otro estudio de sueño, 891704, es la polisomnografía.
const cpapBase = "891703"

// SleepStudyCodes son los códigos base de los dos estudios de sueño.
func SleepStudyCodes() []string { return []string{"891704", cpapBase} }

// IsSleepStudy indica si el código es una polisomnografía o una titulación de CPAP.
func IsSleepStudy(code string) bool {
	return sleepBases[SpecialBase(code)]
}

// IsCPAP indica si el código es una titulación de CPAP.
func IsCPAP(code string) bool {
	return SpecialBase(code) == cpapBase
}

// PositivePressureWords son las formas de nombrar la presión positiva en una orden (sin tildes, en mayúsculas).
func PositivePressureWords() []string { return []string{"PRESION POSITIVA", "CPAP", "BPAP"} }

// mentionsCPAP dice si un texto de la orden habla de la titulación de CPAP, también con la sigla separada («C-PAP»).
func mentionsCPAP(text string) bool {
	words := strings.Fields(FoldText(text))
	spaced, joined := strings.Join(words, " "), strings.Join(words, "")
	return slices.ContainsFunc(append(PositivePressureWords(), "TITULACION", "PRESION AEREA", "PRESION CONTINUA"), func(w string) bool {
		return strings.Contains(spaced, w)
	}) || slices.ContainsFunc([]string{"CPAP", "BPAP", "BIPAP"}, func(w string) bool { return strings.Contains(joined, w) })
}

// SleepNameConflict dice si lo leído no va con el código de un estudio de sueño: la polisomnografía y la
// titulación de CPAP difieren en un dígito. En la polisomnografía se miran también las observaciones. Sin nombre ni
// observaciones (lo escribió un asesor) no hay con qué comparar.
func SleepNameConflict(code, readName, observations string) bool {
	switch {
	case !IsSleepStudy(code):
		return false
	case IsCPAP(code):
		return strings.TrimSpace(readName) != "" && !mentionsCPAP(readName)
	}
	return mentionsCPAP(readName) || mentionsCPAP(observations)
}

// CatalogCode es el código con el que se busca en el catálogo: el base si es un estudio especial, cuya fila
// base manda siempre (asunto, médicos, nombre, preparación, dirección y casilla) aunque exista una fila con
// sufijo; cualquier otro código queda igual.
func CatalogCode(code string) string {
	if IsSpecialStudy(code) {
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

// BookableVideoHours son las duraciones de video que agenda el bot; las de 48 y 72 horas van con un asesor.
func BookableVideoHours() []int { return []int{4, 6, 12, 24} }

// SpecialStudyBookable indica si el bot puede agendar el código: agenda un especial solo si es un EEG, un estudio de
// sueño o un video de BookableVideoHours, y su fila BASE del catálogo está activa con agenda_bot. Nunca lee la fila con sufijo; error o fila
// ausente = no.
func SpecialStudyBookable(ctx context.Context, repo repository.ProcedureRepository, code string) bool {
	if !IsEEG(code) && !IsSleepStudy(code) && !slices.Contains(BookableVideoHours(), VideoCodeHours(code)) {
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

// procedureFinder lee una fila del catálogo por su código.
type procedureFinder interface {
	FindByCode(ctx context.Context, code string) (*domain.Procedure, error)
}

// PrepRow es la fila del catálogo con la preparación y la dirección de una cita: la base si el bot agenda ese
// estudio especial, y si no la del código tal cual, como antes de que los agendara.
func PrepRow(ctx context.Context, repo procedureFinder, code string) (*domain.Procedure, error) {
	base := CatalogCode(code)
	if base == code {
		return repo.FindByCode(ctx, code)
	}
	if p, err := repo.FindByCode(ctx, base); err == nil && p != nil && p.BotSchedules {
		return p, nil
	}
	return repo.FindByCode(ctx, code)
}

// IsVideo indica si el código es una videotelemetría (891901, con o sin sufijo).
func IsVideo(code string) bool {
	return videoBases[SpecialBase(code)]
}

// videoDurations son las duraciones en horas con código propio en SIESA (891901-4 … 891901-72).
var videoDurations = domain.VideoDurations

var (
	// writtenHours: «12 HORAS», «24H», «12-HORAS», «6-12 HRS», «12 A 24 HORAS». El grupo 1 es el primer número de
	// un rango (vacío si no lo hay) y el 2, el pegado a la unidad. No vale tras otro dígito ni una hora de reloj.
	writtenHours = regexp.MustCompile(`(?:^|[^\d:])(?:(\d{1,2})\s*(?:-|/|\bA\b|\bO\b|\bY\b)\s*)?\b(\d{1,2})\s*-?\s*(?:HORAS|HORA|HRAS|HRS|HR|HS|H)\b`)
	// onlyHours: el trozo dice la duración y nada más («12 HORAS», «POR 12 HRS», «DURACION: 12 HORAS»).
	onlyHours = regexp.MustCompile(`^(?:DURACION|DURANTE|POR|DE|X|:|\s)*(?:\d{1,2}\s*(?:-|/|A|O|Y)\s*)?\d{1,2}\s*-?\s*(?:HORAS|HORA|HRAS|HRS|HR|HS|H)$`)
	// videoWords: el trozo habla del estudio.
	videoWords = regexp.MustCompile(`VIDEO|TELEMETRI|MONITOR|ELECTROENCEF|\bEEG\b|REGISTRO`)
	// otherHours: aunque nombre el estudio, las horas pueden ser de la preparación, de un medicamento, de un plazo
	// o de un límite. En la duda no se cuentan: el caso va al asesor.
	otherHours    = regexp.MustCompile(`AYUN|SUENO|DORMI|DURMI|DESPIERT|PRIVACI|TRASNOCH|DESVEL|VIGILIA|COMER|\bCADA\b|\bC/|\bANTES\b|PREVI|DESPUES|\bHACE\b|ULTIMAS|RESULTADO|CONTROL|\bA LAS\b|LLEGAR|PRESENTARSE|EDAD|HASTA|MAYOR|MENOR|MENOS|MINIMO|MAXIMO|\bDIAS?\b|HORAS?\s*X\s*\d|CRISIS|EVOLUCI|EPISODIO|CEFALEA|CONVULSI|\d\s*M[GL]\b|DIURN|NOCTURN`)
	wordsInParens = regexp.MustCompile(`\([A-Z ]+\)`)
	// decimals: «2,4 HORAS» no son 4 horas; con «:» el número queda como una hora de reloj y no se lee.
	decimals       = regexp.MustCompile(`(\d)[.,](\d)`)
	numberInParens = regexp.MustCompile(`\(\s*(\d{1,2})\s*\)`)
)

// hoursInText devuelve las horas que un texto de la orden dice sobre la duración del estudio. Solo cuentan las
// escritas solas o en el mismo trozo (entre comas, puntos o saltos de línea) que nombra el estudio.
func hoursInText(text string) []int {
	folded := accentFolder.Replace(strings.ToUpper(text))
	folded = numberInParens.ReplaceAllString(wordsInParens.ReplaceAllString(folded, " "), " $1 ")
	folded = decimals.ReplaceAllString(folded, "$1:$2")
	parts := strings.FieldsFunc(folded, func(r rune) bool { return strings.ContainsRune(",.;\r\n", r) })
	// Un «6 HORAS» suelto junto a «EN AYUNAS» puede ser del ayuno.
	alone := !slices.ContainsFunc(parts, otherHours.MatchString)
	var hours []int
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if otherHours.MatchString(part) || !videoWords.MatchString(part) && (!alone || !onlyHours.MatchString(part)) {
			continue
		}
		for _, m := range writtenHours.FindAllStringSubmatch(part, -1) {
			for _, digits := range m[1:] {
				// Un 1 no es una duración: es la forma pediátrica «-1» o la cantidad escrita delante.
				if n, err := strconv.Atoi(digits); err == nil && n > 1 {
					hours = append(hours, n)
				}
			}
		}
	}
	return hours
}

// VideoHours lee la duración de un video tal como venía en la orden: en un 891901 la cantidad son siempre
// horas (el área, 22-dic-2026), igual que el sufijo del código, salvo «-1», que es la forma pediátrica. source
// dice de dónde salió (codigo, cantidad, nombre, observaciones). Nunca la supone: si dos datos no coinciden o la
// duración no existe en SIESA es «conflicto», y si la orden no dice nada, «ninguna»; en las dos hours es 0. Las
// observaciones solo contradicen: ahí van medicamentos y síntomas, así que si son lo único que dice horas, hours
// es 0 («observaciones») y el caso va al asesor.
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
	noted := hoursInText(c.Observations)
	if source == "" && len(noted) > 0 {
		return 0, "observaciones"
	}
	for _, n := range noted {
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
