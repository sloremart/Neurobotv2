package birdvoice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Textos de referencia: lo que oye el paciente solo cambia a propósito.
func TestTexts_Golden(t *testing.T) {
	for name, tc := range map[string]struct{ got, want string }{
		"saludo fijo":         {GreetingText, "Bienvenido a Neuro de equis. Esta llamada será grabada. También puedes agendar por WhatsApp en este mismo número. Te comunico con un asesor."},
		"saludo celular":      {greetingText.offer, "Bienvenido a Neuro de equis. Esta llamada será grabada. Si prefieres seguir por WhatsApp, oprime uno y te escribimos. Si no, espera en línea y te comunico con un asesor."},
		"cerrado sin horario": {closedMessage(""), "Gracias por llamar a Neuro de equis. En este momento estamos fuera del horario de atención. Por favor, llámanos más tarde. Hasta pronto."},
		"cerrado": {
			closedMessage("de lunes a viernes, de 7 de la mañana a 6 de la tarde, y los sábados, de 7 de la mañana a 12 del día"),
			"Gracias por llamar a Neuro de equis. En este momento estamos fuera del horario de atención. Atendemos de lunes a viernes, de 7 de la mañana a 6 de la tarde, y los sábados, de 7 de la mañana a 12 del día, excepto festivos. Por favor, llámanos en ese horario. Hasta pronto.",
		},
	} {
		if tc.got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", name, tc.got, tc.want)
		}
	}
	if strings.Contains(closedMessage("x"), "WhatsApp") {
		t.Error("fuera de horario no se nombra WhatsApp")
	}
}

type fixedHours struct {
	h   Hours
	err error
}

func (f fixedHours) BusinessHours(context.Context) (Hours, error) { return f.h, f.err }

func TestSchedule_Spoken(t *testing.T) {
	day := func(name string, from, to [2]int) string {
		return fmt.Sprintf(`"%s":{"from":{"hour":%d,"minute":%d},"to":{"hour":%d,"minute":%d}}`, name, from[0], from[1], to[0], to[1])
	}
	week := func(from, to [2]int) []string {
		var out []string
		for _, d := range []string{"monday", "tuesday", "wednesday", "thursday", "friday"} {
			out = append(out, day(d, from, to))
		}
		return out
	}
	for name, tc := range map[string]struct {
		days []string
		want string
	}{
		"el de hoy":        {append(week([2]int{7, 0}, [2]int{18, 0}), day("saturday", [2]int{7, 0}, [2]int{12, 0})), "de lunes a viernes, de 7 de la mañana a 6 de la tarde, y los sábados, de 7 de la mañana a 12 del día"},
		"un solo grupo":    {week([2]int{8, 30}, [2]int{13, 0}), "de lunes a viernes, de 8 y 30 de la mañana a una de la tarde"},
		"dos días iguales": {[]string{day("saturday", [2]int{19, 0}, [2]int{24, 0}), day("sunday", [2]int{19, 0}, [2]int{24, 0})}, "los sábados y domingos, de 7 de la noche a 12 de la noche"},
		"lunes distinto": {
			[]string{day("monday", [2]int{2, 0}, [2]int{12, 15}), day("tuesday", [2]int{7, 0}, [2]int{18, 0}), day("wednesday", [2]int{7, 0}, [2]int{18, 0}), day("friday", [2]int{7, 0}, [2]int{18, 0})},
			"los lunes, de 2 de la mañana a 12 y 15 del día, los martes y miércoles, de 7 de la mañana a 6 de la tarde, y los viernes, de 7 de la mañana a 6 de la tarde",
		},
	} {
		t.Run(name, func(t *testing.T) {
			var h Hours
			raw := `{"timezone":"America/Bogota","weeklySchedule":{` + strings.Join(tc.days, ",") + `}}`
			if err := json.Unmarshal([]byte(raw), &h); err != nil {
				t.Fatal(err, raw)
			}
			s := NewSchedule(fixedHours{h: h}, 0, func(time.Time) bool { return true })
			if got := s.Spoken(); got != "" {
				t.Errorf("sin leer dice %q", got)
			}
			if err := s.Refresh(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := s.Spoken(); got != tc.want {
				t.Errorf("\n got %q\nwant %q", got, tc.want)
			}
		})
	}
	s := NewSchedule(fixedHours{err: errors.New("x")}, 0, func(time.Time) bool { return true })
	if _ = s.Refresh(context.Background()); s.Spoken() != "" {
		t.Error("sin horario no se inventan horas")
	}
}
