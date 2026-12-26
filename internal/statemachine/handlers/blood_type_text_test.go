package handlers

import (
	"context"
	"testing"

	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

func TestBloodTypeTextToOption(t *testing.T) {
	cases := map[string]string{
		"B+": "B+", "b+": "B+", "B +": "B+", "B+.": "B+", "B (+)": "B+",
		"B positivo": "B+", "B positibo": "B+", "b rh positivo": "B+", "B pos": "B+",
		"O negativo": "O-", "O Rh -": "O-", "o–": "O-", "O neg": "O-",
		"0+": "O+", "cero positivo": "O+",
		"AB positiva": "AB+", "ab-": "AB-", "A +": "A+",
		"Tipo de sangre O+": "O+", "soy A negativo": "A-", "mi grupo sanguíneo es AB +": "AB+",
		"No aplica": "No Aplica",
		// Lo dudoso se vuelve a preguntar: nunca se adivina.
		"Bt": "", "B": "", "O": "", "+": "", "positivo": "", "B+,gs": "", "B+ o O+": "", "A B +": "",
		"no sé": "", "C+": "", "": "", "B+-": "", "B++": "", "no soy O+": "",
	}
	for text, want := range cases {
		if got := bloodTypeTextToOption(text); got != want {
			t.Errorf("bloodTypeTextToOption(%q) = %q, quería %q", text, got, want)
		}
	}
}

// El paso real (no una copia de su config) acepta lo escrito y repite la lista ante lo dudoso.
func TestRegBloodType_TypedText(t *testing.T) {
	m := sm.NewMachine()
	RegisterRegistrationHandlers(m, nil, nil)

	res, err := m.Process(context.Background(), testSess(sm.StateRegBloodType), textM("B positibo"))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateRegMaritalStatus || res.UpdateCtx["reg_blood_type"] != "B+" {
		t.Errorf("escrito: estado %s, grupo %q", res.NextState, res.UpdateCtx["reg_blood_type"])
	}

	res, err = m.Process(context.Background(), testSess(sm.StateRegBloodType), textM("Bt"))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateRegBloodType || res.UpdateCtx["reg_blood_type"] != "" {
		t.Errorf("dudoso: estado %s, grupo %q", res.NextState, res.UpdateCtx["reg_blood_type"])
	}
}
