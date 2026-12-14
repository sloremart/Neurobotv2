package handlers

import (
	"context"
	"testing"

	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// TestTypedOptionLabels (N11): en los pasos de lista/botones el texto escrito igual al rótulo de
// la opción (sin mayúsculas ni tildes; «Casado/a» también como «casado» o «casada») se toma como
// la opción, igual que «O+» en el grupo sanguíneo.
func TestTypedOptionLabels(t *testing.T) {
	m := sm.NewMachine()
	RegisterRegistrationHandlers(m, nil, nil)
	cases := []struct {
		state, text, want, key string
	}{
		{sm.StateRegMaritalStatus, "Casado/a", "2", "reg_marital_status"},
		{sm.StateRegMaritalStatus, "casada", "2", "reg_marital_status"},
		{sm.StateRegMaritalStatus, "UNION LIBRE", "4", "reg_marital_status"},
		{sm.StateRegEducationLevel, "tecnico", "6", "reg_education_level"},
		{sm.StateRegUserType, "Subsidiado.", "2", "reg_user_type"},
		{sm.StateRegAffiliationType, "sustituto de pension", "3", "reg_affiliation_type"},
	}
	for _, tc := range cases {
		t.Run(tc.state+"/"+tc.text, func(t *testing.T) {
			sess := testSess(tc.state)
			res, err := m.Process(context.Background(), sess, textM(tc.text))
			if err != nil {
				t.Fatal(err)
			}
			if sess.RetryCount != 0 {
				t.Fatalf("se contó como inválido: RetryCount=%d", sess.RetryCount)
			}
			if got := res.UpdateCtx[tc.key]; got != tc.want {
				t.Errorf("%s = %q, quería %q (NextState=%s)", tc.key, got, tc.want, res.NextState)
			}
		})
	}

	t.Run("régimen de la EPS", func(t *testing.T) {
		for text, want := range map[string]string{"Contributivo": "1", "subsidiado": "2"} {
			sess := testSess(sm.StateAskEpsRegimen)
			res, err := askEpsRegimenHandler()(context.Background(), sess, textM(text))
			if err != nil {
				t.Fatal(err)
			}
			if res.UpdateCtx["eps_regimen"] != want || sess.RetryCount != 0 {
				t.Errorf("%q: eps_regimen=%q RetryCount=%d", text, res.UpdateCtx["eps_regimen"], sess.RetryCount)
			}
		}
	})

	t.Run("lo que no es un rótulo sigue siendo inválido", func(t *testing.T) {
		sess := testSess(sm.StateRegMaritalStatus)
		if _, err := m.Process(context.Background(), sess, textM("casad")); err != nil {
			t.Fatal(err)
		}
		if sess.RetryCount != 1 {
			t.Errorf("RetryCount = %d, quería 1", sess.RetryCount)
		}
	})
}
