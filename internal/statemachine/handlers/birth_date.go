package handlers

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// FECHAS ESCRITAS POR EL PACIENTE. Siempre día/mes/año (Colombia), nunca mes/día; el año primero solo si trae
// sus 4 dígitos. Lo que se pueda leer de dos maneras no se adivina: el paso vuelve a preguntar.

// maxPatientAge es la edad máxima que se acepta en una fecha de nacimiento.
const maxPatientAge = 120

var (
	// dateSeparatorsRe es cualquier mezcla de separadores entre las partes: «25.03 - 1985».
	dateSeparatorsRe = regexp.MustCompile(`[\s./,\-–—_]+`)
	// glueRe despega el mes en letras de los números: «17abril1992».
	glueRe = regexp.MustCompile(`(\d)([a-z])|([a-z])(\d)`)
)

// monthNames son los meses por sus letras; vale cualquier abreviatura de 3 o más («sept», «dic»).
var monthNames = []string{
	"enero", "febrero", "marzo", "abril", "mayo", "junio",
	"julio", "agosto", "septiembre", "octubre", "noviembre", "diciembre",
}

// parseBirthDate lee una fecha escrita por el paciente: DD/MM/AAAA o AAAA-MM-DD con cualquier separador (o
// mezcla), 8 dígitos pegados, el mes en letras (completo o abreviado, con o sin «de»/«del») y el año de dos
// dígitos si solo cabe en un siglo para un paciente vivo.
func parseBirthDate(input string) (time.Time, bool) {
	text := sm.NormalizeButtonTitle(input)
	text = glueRe.ReplaceAllString(text, "$1$3 $2$4")
	parts := make([]string, 0, 3)
	for _, p := range dateSeparatorsRe.Split(text, -1) {
		if p != "" && p != "de" && p != "del" {
			parts = append(parts, p)
		}
	}
	if len(parts) == 1 && len(parts[0]) == 8 {
		return parseJoinedDate(parts[0])
	}
	if len(parts) != 3 {
		return time.Time{}, false
	}
	day, month, year := parts[0], parts[1], parts[2]
	switch {
	case len(day) == 4 && isDigits(day): // año primero
		day, year = year, day
	case !isDigits(day): // «abril 17 de 1992»: con letras no hay duda de cuál es el mes
		day, month = month, day
	}
	if len(day) > 2 {
		return time.Time{}, false
	}
	if m, ok := monthNumber(month); ok {
		return buildDate(day, m, year)
	}
	return time.Time{}, false
}

// parseJoinedDate lee 8 dígitos pegados: DDMMAAAA o AAAAMMDD. No se confunden: la lectura equivocada da un
// año o un mes imposible para un paciente vivo.
func parseJoinedDate(s string) (time.Time, bool) {
	if d, ok := joinedDate(s[:2], s[2:4], s[4:]); ok {
		return d, true
	}
	return joinedDate(s[6:], s[4:6], s[:4])
}

// joinedDate es la fecha si además su año cabe en un paciente vivo (así «19920417» no se lee como 1992-04-17
// y también como el año 417).
func joinedDate(day, month, year string) (time.Time, bool) {
	m, ok := monthNumber(month)
	if !ok {
		return time.Time{}, false
	}
	d, ok := buildDate(day, m, year)
	return d, ok && !d.After(time.Now()) && !olderThanMaxAge(d)
}

func isDigits(s string) bool {
	_, err := strconv.Atoi(s)
	return err == nil
}

// monthNumber lee el mes en número (1-12) o en letras.
func monthNumber(s string) (int, bool) {
	if n, err := strconv.Atoi(s); err == nil {
		return n, len(s) <= 2 && n >= 1 && n <= 12
	}
	if s == "setiembre" || s == "set" {
		return 9, true
	}
	if len(s) < 3 {
		return 0, false
	}
	for i, name := range monthNames {
		if strings.HasPrefix(name, s) {
			return i + 1, true
		}
	}
	return 0, false
}

// buildDate arma la fecha si existe en el calendario (31 de febrero, no).
func buildDate(day string, month int, year string) (time.Time, bool) {
	d, errDay := strconv.Atoi(day)
	y, ok := fullYear(year)
	if errDay != nil || !ok {
		return time.Time{}, false
	}
	date := time.Date(y, time.Month(month), d, 0, 0, 0, 0, time.UTC)
	return date, date.Day() == d && int(date.Month()) == month
}

// fullYear completa el año. El de dos dígitos vale solo si no puede ser de este siglo: «85» es 1985; «12»
// puede ser 2012 o 1912, y se vuelve a preguntar.
func fullYear(s string) (int, bool) {
	y, err := strconv.Atoi(s)
	switch {
	case err != nil:
		return 0, false
	case len(s) == 4:
		return y, true
	case len(s) == 2 && 2000+y > time.Now().Year():
		return 1900 + y, true
	}
	return 0, false
}

// olderThanMaxAge dice si quien nació ese día tendría más de maxPatientAge años.
func olderThanMaxAge(d time.Time) bool {
	return d.Before(time.Now().AddDate(-maxPatientAge, 0, 0))
}

// askedDateRe es el formato que pide birthDateHelp.
var askedDateRe = regexp.MustCompile(`^\d{2}/\d{2}/\d{4}$`)

// understoodDate es la fecha leída, en palabras, para que el paciente la vea si la escribió en un formato
// distinto del pedido; "" si usó el pedido.
func understoodDate(input string, d time.Time) string {
	if askedDateRe.MatchString(strings.TrimSpace(input)) {
		return ""
	}
	return fmt.Sprintf("Anoté tu fecha de nacimiento: *%d de %s de %d*.\n\n", d.Day(), monthNames[d.Month()-1], d.Year())
}
