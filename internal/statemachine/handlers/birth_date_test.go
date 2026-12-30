package handlers

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// La fecha de nacimiento debe aceptar el formato NATURAL colombiano (DD/MM/AAAA, DD-MM-AAAA) además del
// ISO (AAAA-MM-DD, AAAA/MM/DD), sin ambigüedad entre año-primero y día-primero (§5g).
func TestParseBirthDate(t *testing.T) {
	ok := []struct {
		in    string
		wantY int
		wantM int
		wantD int
	}{
		{"1992-04-17", 1992, 4, 17},
		{"1992/04/17", 1992, 4, 17},
		{"17/04/1992", 1992, 4, 17}, // natural colombiano
		{"17-04-1992", 1992, 4, 17},
		{"05/12/2000", 2000, 12, 5}, // DD/MM: día 05, mes 12 (no MM/DD)
		// Separadores: punto, espacio, guion y mezcla (caso 228); un solo dígito de día o mes.
		{"17.04.1992", 1992, 4, 17},
		{"17 04 1992", 1992, 4, 17},
		{" 17. 04 - 1992. ", 1992, 4, 17},
		{"7/4/1992", 1992, 4, 7},
		{"1992.04.17", 1992, 4, 17},
		// 8 dígitos pegados: día primero; año primero solo si es la única lectura posible.
		{"17041992", 1992, 4, 17},
		{"05122000", 2000, 12, 5},
		{"20122012", 2012, 12, 20},
		{"19920417", 1992, 4, 17},
		// Mes en letras.
		{"17 de abril de 1992", 1992, 4, 17},
		{"17 de Abril del 1992", 1992, 4, 17},
		{"17 abr 1992", 1992, 4, 17},
		{"17-ABR-1992", 1992, 4, 17},
		{"17abril1992", 1992, 4, 17},
		{"abril 17 de 1992", 1992, 4, 17},
		{"3 de sept. de 1960", 1960, 9, 3},
		{"3 setiembre 1960", 1960, 9, 3},
		{"29/02/2000", 2000, 2, 29},
		// Año de dos dígitos: solo el que no puede ser de este siglo.
		{"17/04/92", 1992, 4, 17},
		{"17 de abril del 58", 1958, 4, 17},
	}
	for _, c := range ok {
		d, valid := parseBirthDate(c.in)
		if !valid {
			t.Errorf("parseBirthDate(%q) = inválida; esperaba válida", c.in)
			continue
		}
		if d.Year() != c.wantY || int(d.Month()) != c.wantM || d.Day() != c.wantD {
			t.Errorf("parseBirthDate(%q) = %04d-%02d-%02d; esperaba %04d-%02d-%02d",
				c.in, d.Year(), d.Month(), d.Day(), c.wantY, c.wantM, c.wantD)
		}
	}

	bad := []string{
		"", "hola", "32/13/2000", "abc/def/ghi", "1992",
		"04/17/1992", "04171992", // nunca mes/día
		"31/02/1990", "29/02/1990", "00/04/1992", "17/00/1992",
		"17/04/12", "17/04/992", // el año no es seguro: se vuelve a preguntar
		"17 04", "17 ma 1992", "1029876543", "10298765", "17/04/1992 3001234567", "nací hace 30 años",
	}
	for _, in := range bad {
		if _, valid := parseBirthDate(in); valid {
			t.Errorf("parseBirthDate(%q) = válida; esperaba inválida", in)
		}
	}
}

// Ni futura ni de más de 120 años.
func TestJudgeBirthDate_Limits(t *testing.T) {
	now := time.Now()
	for in, want := range map[string]birthDateVerdict{
		now.AddDate(0, 0, 2).Format("02/01/2006"):    birthDateInFuture,
		now.AddDate(-121, 0, 0).Format("02/01/2006"): birthDateTooOld,
		now.AddDate(-119, 0, 0).Format("02/01/2006"): birthDateOK,
		now.AddDate(-119, 0, 0).Format("02012006"):   birthDateOK,
	} {
		if _, got := judgeBirthDate(in); got != want {
			t.Errorf("judgeBirthDate(%q) = %d, quiero %d", in, got, want)
		}
	}
}

// Con un formato distinto del pedido, el paso siguiente le muestra la fecha que se entendió.
func TestRegBirthDate_ShowsWhatItUnderstood(t *testing.T) {
	for in, want := range map[string]string{
		"17.04 1992": "Anoté tu fecha de nacimiento: *17 de abril de 1992*.\n\nSelecciona tu *género*:",
		"17/04/1992": "Selecciona tu *género*:",
	} {
		r, err := regBirthDateHandler()(context.Background(), testSess(statemachine.StateRegBirthDate), textM(in))
		if err != nil {
			t.Fatal(err)
		}
		if r.NextState != statemachine.StateRegGender || r.UpdateCtx["reg_birth_date"] != "1992-04-17" {
			t.Fatalf("%q: %s %v", in, r.NextState, r.UpdateCtx)
		}
		if got := r.Messages[0].(*statemachine.ButtonMessage).Text; got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

// Un año de dos dígitos mal escrito en la fecha del examen no se lee como un examen del siglo pasado.
func TestParseExamDate_NotLastCentury(t *testing.T) {
	recent := time.Now().AddDate(0, 0, -10)
	if _, ok := parseExamDate(recent.Format("02.01.2006")); !ok {
		t.Error("una fecha reciente con puntos vale")
	}
	if d, ok := parseExamDate(time.Now().AddDate(1, 0, 0).Format("02/01/06")); ok {
		t.Errorf("no es un examen de %d", d.Year())
	}
}

// La letra O por un cero en la fecha del examen, solo pegada a cifras.
func TestParseExamDate_LetterOAsZero(t *testing.T) {
	for in, want := range map[string]string{
		"O9/12/2025": "2025-12-09", "o9-O2-2025": "2025-02-09", "05/1O/2025": "2025-10-05", "05/12/2O25": "2025-12-05",
		"O5/O9/2O25": "2025-09-05", "11 12 2O25": "2025-12-11", "2025-1O-05": "2025-10-05",
		"O9 de octubre de 2025": "2025-10-09", "O9122025": "2025-12-09", "2025-12-O9": "2025-12-09",
	} {
		if d, ok := parseExamDate(in); !ok || d.Format("2006-01-02") != want {
			t.Errorf("parseExamDate(%q) = %v, %v; quería %s", in, d, ok, want)
		}
	}
	for _, in := range []string{
		"1o de diciembre de 2025", "1O/12/2025", "diciembre 1o de 2025", // «1o» también es «primero»
		"2o de diciembre de 2025", "3o/12/2025", "2O/12/2025", "1o122025", "2O122025", // y «2o», «segundo»
		"11 o9 2025", "11, o9, 2025", "11o92025", "5 1o 2025", "5/1o 2025", "5 1o/2025", "9o1o2025", // «11 o 9»: según se corte
		"9 o 10/12/2025", "9o10/12/2025", "O/12/2025", "OO/12/2025", "32/O1/2025", "31/O2/2025", "O9/12", "no", "O9/12/2O99",
	} {
		if d, ok := parseExamDate(in); ok {
			t.Errorf("parseExamDate(%q) = %v; no se sabe la fecha", in, d)
		}
	}
	if _, ok := parseBirthDate("O9/12/1985"); ok {
		t.Error("la fecha de nacimiento no cambia")
	}
}

// El año de dos cifras de la fecha del examen es 20AA, siempre día/mes y solo si queda en el último año.
func TestParseExamDate_TwoDigitYear(t *testing.T) {
	recent := time.Now().AddDate(0, 0, -10)
	inputs := []string{fmt.Sprintf("%d de %s del %s", recent.Day(), monthNames[recent.Month()-1], recent.Format("06"))}
	for _, layout := range []string{"02/01/06", "02-01-06", "02.01.06", "02 01 06", "2/1/06"} {
		inputs = append(inputs, recent.Format(layout))
	}
	for _, in := range inputs {
		if d, ok := parseExamDate(in); !ok || d.Format("2006-01-02") != recent.Format("2006-01-02") {
			t.Errorf("parseExamDate(%q) = %v, %v", in, d, ok)
		}
	}
	for _, in := range []string{
		"01/02/03", "17/04/85", "31/02/26", "32/01/26", "09/26", "091226",
		time.Now().AddDate(0, 0, 2).Format("02/01/06"),   // futura
		time.Now().AddDate(-1, 0, -2).Format("02/01/06"), // de hace más de un año: que escriba el año completo
	} {
		if d, ok := parseExamDate(in); ok {
			t.Errorf("parseExamDate(%q) = %v; quería volver a preguntar", in, d)
		}
	}
	// Con el año completo, un examen viejo sigue valiendo (el paso avisa que venció); el año primero, igual.
	for _, in := range []string{"01/02/2003", "2003-02-01", "2003-2-01", "-2003-02-01", "del 2003 02 01", "del 2003febrero 01"} {
		if d, ok := parseExamDate(in); !ok || d.Format("2006-01-02") != "2003-02-01" {
			t.Errorf("parseExamDate(%q) = %v, %v", in, d, ok)
		}
	}
	if _, ok := parseBirthDate(recent.Format("02/01/06")); ok {
		t.Error("la fecha de nacimiento no cambia")
	}
}

func fixNow(t *testing.T, now time.Time) {
	t.Helper()
	old := nowFunc
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = old })
}

// La fecha del examen se compara con el día de aquí: a las 20:00 de Bogotá en UTC ya es mañana.
func TestParseExamDate_LocalCalendarDay(t *testing.T) {
	bogota := time.FixedZone("Bogota", -5*3600)
	for _, now := range []time.Time{
		time.Date(2026, 9, 14, 20, 0, 0, 0, bogota),
		time.Date(2026, 9, 14, 0, 30, 0, 0, bogota),
	} {
		fixNow(t, now)
		for in, want := range map[string]bool{
			"14/09/2026": true, "14/09/26": true, "14092026": true, "13/09/26": true,
			"15/09/2026": false, "15/09/26": false, "15092026": false,
			"14/09/25": true, "13/09/25": false, "13/09/2025": true, // el borde del último año, solo con dos cifras
		} {
			if d, ok := parseExamDate(in); ok != want {
				t.Errorf("%s: parseExamDate(%q) = %v, %v", now.Format("15:04"), in, d, ok)
			}
		}
	}
}
