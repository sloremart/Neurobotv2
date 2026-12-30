package handlers

import (
	"context"
	"testing"

	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// medicationCase es una sesión de Néctar que entró por «Aplicar medicamentos», con un CUPS de imágenes que no
// debe decidir el equipo.
func medicationCase() map[string]string {
	return map[string]string{sm.CtxMedicationCase: "1", "cups_code": "883101"}
}

// Quien eligió «Aplicar medicamentos» se escala al equipo de medicamentos, y la disponibilidad se pregunta por
// ese mismo equipo. SIAU sigue ganando y, sin la clave en el mapa, queda el equipo de siempre.
func TestMedicationCase_EscalatesToItsTeam(t *testing.T) {
	cases := []struct {
		name   string
		teams  map[string]int64
		reason string
		want   int64
	}{
		{name: "equipo propio", teams: map[string]int64{"medicamentos": 15, "imagenes": 7}, want: 15},
		{name: "sin la clave, el de siempre", teams: map[string]int64{"imagenes": 7}, want: 7},
		{
			name: "SIAU gana", teams: map[string]int64{"medicamentos": 15, "siau": 12},
			reason: sm.EscalationReasonSIAU, want: 12,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testEscalationConfig()
			cfg.NectarTeamByGroup = tc.teams
			m, nb := nectarMachine(t, cfg, nil)
			sess := nectarSession(true)
			for k, v := range medicationCase() {
				sess.SetContext(k, v)
			}
			if tc.reason != "" {
				sess.SetContext(sm.CtxEscalationReason, tc.reason)
			}

			escalateOnce(t, m, sess)

			if len(nb.escalations) != 1 || nb.escalations[0].SuggestedTeamID == nil ||
				*nb.escalations[0].SuggestedTeamID != tc.want {
				t.Fatalf("escalaciones = %+v, quiero una al equipo %d", nb.escalations, tc.want)
			}
			if len(nb.availableTeams) == 0 {
				t.Fatal("no se preguntó la disponibilidad")
			}
			for _, got := range nb.availableTeams {
				if got == nil || *got != tc.want {
					t.Errorf("disponibilidad preguntada por %v, quiero %d", got, tc.want)
				}
			}
		})
	}
}

// El evento nombra el grupo que decidió el equipo, no el del CUPS.
func TestSuggestedGroup(t *testing.T) {
	cfg := testEscalationConfig()
	cfg.NectarTeamByGroup = map[string]int64{"medicamentos": 15}
	sess := nectarSession(true)
	for k, v := range medicationCase() {
		sess.SetContext(k, v)
	}
	if got := suggestedGroup(cfg, sess); got != "medicamentos" {
		t.Errorf("grupo = %q, quiero medicamentos", got)
	}
	sess.SetContext(sm.CtxEscalationReason, sm.EscalationReasonSIAU)
	if got := suggestedGroup(cfg, sess); got != "siau" {
		t.Errorf("grupo = %q, quiero siau", got)
	}
}

// La marca la pone la opción del menú y la quitan los trámites que ya no son de medicamentos.
func TestMainMenu_MedicationCaseMark(t *testing.T) {
	for option, want := range map[string]string{
		"medicamentos": "1", "agendar": "", "consultar": "", "resultados": "", "ubicacion": "1", "ayuda": "1",
	} {
		t.Run(option, func(t *testing.T) {
			m := sm.NewMachine()
			RegisterGreetingHandlers(m, sampleConfig(), nil)
			sess := testSess(sm.StateMainMenu)
			if option != "medicamentos" {
				sess.SetContext(sm.CtxMedicationCase, "1")
			}
			res, err := m.Process(context.Background(), sess, postbackM(option))
			if err != nil {
				t.Fatal(err)
			}
			if got := contextAfter(sess.Context, res)[sm.CtxMedicationCase]; got != want {
				t.Errorf("marca = %q, quiero %q", got, want)
			}
		})
	}
}

// contextAfter aplica un resultado al contexto como SaveState: primero lo que borra, después lo que pone.
func contextAfter(before map[string]string, res *sm.StateResult) map[string]string {
	after := map[string]string{}
	for k, v := range before {
		after[k] = v
	}
	for _, k := range res.ClearCtx {
		delete(after, k)
	}
	for k, v := range res.UpdateCtx {
		after[k] = v
	}
	return after
}

// Una orden de aplicación de medicamento enviada por «Agendar» también es un caso de medicamentos.
func TestMedicationRedirect_MarksTheCase(t *testing.T) {
	if got := medicationRedirectResult().UpdateCtx[sm.CtxMedicationCase]; got != "1" {
		t.Errorf("marca = %q, quiero 1", got)
	}
}

// Al pedir una orden médica corriente el caso deja de ser de medicamentos; en el desvío de medicamentos, no.
func TestAskMedicalOrder_MedicationCaseMark(t *testing.T) {
	for flow, want := range map[string]string{"1": "1", "": ""} {
		sess := testSess(sm.StateAskMedicalOrder)
		sess.SetContext(sm.CtxMedicationCase, "1")
		sess.SetContext("medication_flow", flow)
		res, err := askMedicalOrderHandler(nil, nil, nil, sampleConfig())(context.Background(), sess, textM(""))
		if err != nil {
			t.Fatal(err)
		}
		if got := contextAfter(sess.Context, res)[sm.CtxMedicationCase]; got != want {
			t.Errorf("medication_flow=%q: marca = %q, quiero %q", flow, got, want)
		}
	}
}
