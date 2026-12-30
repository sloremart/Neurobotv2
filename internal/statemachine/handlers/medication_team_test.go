package handlers

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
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

// Elegir medicamentos no pone la marca: mientras se identifica o se registra, el paciente va al equipo de siempre
// (dueño, 2026-12-30). También la quitan los trámites que ya no son de medicamentos.
func TestMainMenu_MedicationCaseMark(t *testing.T) {
	for option, want := range map[string]string{
		"medicamentos": "", "agendar": "", "consultar": "", "resultados": "", "ubicacion": "1", "ayuda": "1",
	} {
		t.Run(option, func(t *testing.T) {
			m := sm.NewMachine()
			RegisterGreetingHandlers(m, sampleConfig(), nil)
			sess := testSess(sm.StateMainMenu)
			sess.SetContext(sm.CtxMedicationCase, "1")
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

// Con el paciente ya identificado, el desvío de medicamentos pone la marca; pedir una orden corriente la quita.
func TestAskMedicalOrder_MedicationCaseMark(t *testing.T) {
	for flow, want := range map[string]string{"1": "1", "": ""} {
		sess := testSess(sm.StateAskMedicalOrder)
		if flow == "" {
			sess.SetContext(sm.CtxMedicationCase, "1")
		}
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

// Una foto en el menú empieza a agendar otra orden. El paso del contrato no pone la marca por sí solo: también se
// llega a él sin identificar al paciente (entidad sin el servicio).
func TestMedicationCaseMark_PhotoAndCheck(t *testing.T) {
	sess := testSess(sm.StateMainMenu)
	sess.SetContext(sm.CtxMedicationCase, "1")
	res, ok := PhotoIntentInterceptor()(context.Background(), sess, imageMsg("http://x/y.jpg"))
	if !ok || contextAfter(sess.Context, res)[sm.CtxMedicationCase] != "" {
		t.Errorf("la foto en el menú debe borrar la marca (atendida=%v)", ok)
	}

	m := sm.NewMachine()
	RegisterGreetingHandlers(m, sampleConfig(), nil)
	check := testSess(sm.StateMedicationCheckSanitas)
	check.SetContext("patient_contract", "4")
	got, err := m.Process(context.Background(), check, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if contextAfter(check.Context, got)[sm.CtxMedicationCase] != "" {
		t.Error("el paso del contrato no debe poner la marca")
	}
}

// Los resultados borran la marca también con el flujo de resultados encendido y fuera de horario.
func TestMedicationCaseMark_ResultsFlow(t *testing.T) {
	for state, option := range map[string]string{
		sm.StateMainMenu: "resultados", sm.StateOutOfHoursMenu: "ooh_resultados",
	} {
		m := sm.NewMachine()
		RegisterGreetingHandlers(m, resultsCfg(), nil)
		sess := nectarSession(true)
		sess.CurrentState = state
		sess.SetContext(sm.CtxMedicationCase, "1")
		res, err := m.Process(context.Background(), sess, nectarPostback(option))
		if err != nil {
			t.Fatal(err)
		}
		if res.NextState != sm.StateResultsStart {
			t.Fatalf("%s: estado %s, quiero RESULTS_START", option, res.NextState)
		}
		if contextAfter(sess.Context, res)[sm.CtxMedicationCase] != "" {
			t.Errorf("%s: la marca sigue puesta", option)
		}
	}
}

// El evento lleva el grupo que decidió el equipo.
func TestMedicationCase_EventGroup(t *testing.T) {
	cfg := testEscalationConfig()
	cfg.NectarTeamByGroup = map[string]int64{"medicamentos": 15}
	m, _ := nectarMachine(t, cfg, nil)
	sess := nectarSession(true)
	for k, v := range medicationCase() {
		sess.SetContext(k, v)
	}
	sink := &observability.CaptureSink{}
	stop := observability.StartCapture(sink)
	escalateOnce(t, m, sess)
	stop()
	if ev := sink.FindStep("escalacion", "equipo_sugerido"); ev == nil || ev.Attrs["grupo"] != "medicamentos" {
		t.Fatalf("evento = %+v, quiero grupo medicamentos", ev)
	}
}

// Con el equipo de medicamentos sin nadie y el canal con asesores, no se ofrece «Esperar a un asesor»: al
// pulsarlo el gate diría «no hay asesores». Con alguien, la elección sale, sin prometer que está libre (ese
// dato es del canal).
func TestMedicationCase_ChoiceAsksItsTeam(t *testing.T) {
	for _, tc := range []struct {
		name     string
		nobody   bool
		teams    map[string]int64
		choice   bool
		freeText bool
	}{
		{name: "equipo sin nadie", nobody: true, teams: map[string]int64{"medicamentos": 15}},
		{name: "equipo con asesores", teams: map[string]int64{"medicamentos": 15}, choice: true},
		{name: "sin la clave, por canal", nobody: true, choice: true, freeText: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testEscalationConfig()
			cfg.NectarTeamByGroup = tc.teams
			_, db := handoffMachine(t, cfg, nil)
			db.noTeamAgents = tc.nobody
			free := true
			db.freeCapacity = &free
			client := bird.NewClientForTest("http://nectar.invalid")
			client.SetNectar(db)
			sess := nectarSession(true)
			sess.SetContext(sm.CtxMedicationCase, "1")

			choice, noAgents := askChoiceResult(context.Background(), client, cfg, sess, nectarText("asesor"),
				sm.AIAgentEntry{Reason: sm.EscalationReasonPatientAsked, Step: sm.StateAskDocument, PatientAsked: true})
			if (choice != nil) != tc.choice || noAgents == tc.choice {
				t.Fatalf("elección=%v noAgents=%v, quiero elección=%v", choice != nil, noAgents, tc.choice)
			}
			if choice == nil {
				return
			}
			text := choice.Messages[0].(*sm.ButtonMessage).Text
			if strings.Contains(text, askChoiceFreeNotice) != tc.freeText {
				t.Errorf("texto = %q, aviso de asesor libre: quiero %v", text, tc.freeText)
			}
		})
	}
}

// Al buscar cupo decide el código: así una aplicación retomada de la lista de espera o reprogramada va a su equipo,
// y otro procedimiento no.
func TestSearchSlots_MedicationCaseMark(t *testing.T) {
	for code, want := range map[string]string{"992801": "1", "992990": "1", "883101": "", "861411": "", "": ""} {
		sess := testSess(sm.StateSearchSlots)
		sess.SetContext("cups_code", code)
		if want == "" {
			sess.SetContext(sm.CtxMedicationCase, "1")
		}
		before := maps.Clone(sess.Context) // el paso cambia el contexto en memoria: lo guardado sale del resultado
		var seen string
		h := withMedicationCase(func(_ context.Context, s *session.Session, _ bird.InboundMessage) (*sm.StateResult, error) {
			seen = s.GetContext(sm.CtxMedicationCase)
			return sm.NewResult(sm.StateEscalateToAgent), nil
		})
		res, err := h(context.Background(), sess, textM(""))
		if err != nil {
			t.Fatal(err)
		}
		if got := contextAfter(before, res)[sm.CtxMedicationCase]; got != want || seen != want {
			t.Errorf("código %q: marca = %q (durante el paso %q), quiero %q", code, got, seen, want)
		}
	}
}

// Una orden solo de aplicaciones que se queda en duda va al equipo de medicamentos; una de otra cosa quita la marca
// que dejó la orden anterior (se puede subir otra sin pasar por ASK_MEDICAL_ORDER).
func TestValidateOCR_DoubtfulMedicationOrderIsAMedicationCase(t *testing.T) {
	for name, want := range map[string]string{"INYECCION DE OTRA SUSTANCIA TERAPEUTICA": "1", "COLONOSCOPIA TOTAL": ""} {
		res, _ := runNameAssign(t, []services.CUPSEntry{noCode(name)}, nil)
		if res.NextState != sm.StateEscalateToAgent {
			t.Fatalf("%s: estado %s", name, res.NextState)
		}
		if got := contextAfter(map[string]string{sm.CtxMedicationCase: "1"}, res)[sm.CtxMedicationCase]; got != want {
			t.Errorf("%s: marca = %q, quiero %q", name, got, want)
		}
	}
}

// El paso registrado en la máquina lleva la regla: un procedimiento que no es una aplicación quita la marca.
func TestSearchSlots_RegisteredWithTheMedicationRule(t *testing.T) {
	m := sm.NewMachine()
	RegisterSlotHandlers(m, nil, nil, nil, nil, nil, nil, nil, nil)
	sess := testSess(sm.StateSearchSlots)
	before := map[string]string{
		"patient_contract": "5", "cups_code": "053105", "current_procedure_idx": "0", sm.CtxMedicationCase: "1",
		"procedures_json": `[{"service":"general","cups":[{"cups_code":"053105","quantity":1}],"espacios":1}]`,
	}
	for k, v := range before {
		sess.SetContext(k, v)
	}
	res, err := m.Process(context.Background(), sess, textM("")) // bloqueo SANITAS: escala sin tocar servicios
	if err != nil {
		t.Fatal(err)
	}
	if mark := contextAfter(before, res)[sm.CtxMedicationCase]; res.NextState != sm.StateEscalateToAgent || mark != "" {
		t.Errorf("estado %s, marca %q", res.NextState, mark)
	}
}

// Una orden legible de otro procedimiento también quita la marca antes de confirmarla con el paciente.
func TestValidateOCR_OtherOrderDropsTheMedicationCase(t *testing.T) {
	res, _ := runNameAssign(t, []services.CUPSEntry{noCode("RESONANCIA MAGNETICA DE RODILLA")}, nil)
	if res.NextState == sm.StateEscalateToAgent {
		t.Fatalf("estado %s: la orden se lee bien", res.NextState)
	}
	if got := contextAfter(map[string]string{sm.CtxMedicationCase: "1"}, res)[sm.CtxMedicationCase]; got != "" {
		t.Errorf("marca = %q, quiero vacía", got)
	}
}
