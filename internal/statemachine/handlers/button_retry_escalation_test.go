package handlers

import (
	"context"
	"strings"
	"testing"

	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// TestButtonSteps_MaxRetriesKeepsEscalationNotice (E3): al agotar los reintentos en estos pasos de
// botones el handler no debe tapar el aviso «Te voy a conectar…» repitiendo su pregunta.
func TestButtonSteps_MaxRetriesKeepsEscalationNotice(t *testing.T) {
	cases := []struct {
		state   string
		handler sm.StateHandler
		ctx     map[string]string
	}{
		{sm.StateAskContrasted, askContrastedHandler(), map[string]string{"cups_code": "883533", "_prompted_contrast": "1"}},
		{sm.StateAskPregnancy, askPregnancyHandler(), map[string]string{"patient_gender": "F", "patient_age": "30", "_prompted_pregnancy": "1"}},
		{sm.StateAskBabyWeight, askBabyWeightHandler(), nil},
		{sm.StateGfrDisease, gfrDiseaseHandler(), nil},
		{sm.StateAskSedation, askSedationHandler(), map[string]string{"cups_code": "883533", "ocr_is_sedated": "", "_prompted_sedation": "1"}},
		{sm.StateConfirmOCRResult, confirmOCRResultHandler(nil, nil, nil), nil},
	}
	for _, tc := range cases {
		t.Run(tc.state, func(t *testing.T) {
			sess := testSess(tc.state)
			for k, v := range tc.ctx {
				sess.Context[k] = v
			}
			sess.RetryCount = 50 // el próximo inválido agota los reintentos
			res, err := tc.handler(context.Background(), sess, textM("xyz"))
			if err != nil {
				t.Fatal(err)
			}
			if res.NextState != sm.StateEscalateToAgent {
				t.Fatalf("NextState = %q, se esperaba %q", res.NextState, sm.StateEscalateToAgent)
			}
			if !hasEscalationNotice(res) {
				t.Errorf("falta el aviso de escalación; mensajes: %v", textsOf(res))
			}
		})
	}
}

func hasEscalationNotice(res *sm.StateResult) bool {
	for _, m := range res.Messages {
		if sm.OutboundText(m) == sm.EscalationNoticeText {
			return true
		}
	}
	return false
}

// TestAskGestationalWeeks_InvalidCountsAndEscalates (N1): el texto que no es un número de semanas
// cuenta como reintento y, agotados, escala con el aviso (antes era un bucle sin fin).
func TestAskGestationalWeeks_InvalidCountsAndEscalates(t *testing.T) {
	h := askGestationalWeeksHandler()
	sess := testSess(sm.StateAskGestationalWeeks)
	sess.Context["cups_code"] = "881436"
	sess.Context["_prompted_weeks"] = "1"

	res, err := h(context.Background(), sess, textM("xyz"))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateAskGestationalWeeks || sess.RetryCount != 1 {
		t.Fatalf("1.er inválido: NextState=%q RetryCount=%d", res.NextState, sess.RetryCount)
	}
	for i := 0; i < 10 && res.NextState != sm.StateEscalateToAgent; i++ {
		if res, err = h(context.Background(), sess, textM("xyz")); err != nil {
			t.Fatal(err)
		}
	}
	if res.NextState != sm.StateEscalateToAgent || !hasEscalationNotice(res) {
		t.Errorf("se esperaba escalar con aviso tras los reintentos; NextState=%q", res.NextState)
	}
}

// TestGfrExamDateAgentHelp_MentionsThe30Days (N16): la ayuda del campo del agente dice que el
// examen vale máximo 30 días.
func TestGfrExamDateAgentHelp_MentionsThe30Days(t *testing.T) {
	m := returnMenuMachine()
	d := m.InputDescriptor(testSess(sm.StateGfrExamDate), sm.StateGfrExamDate)
	if len(d.Fields) != 1 || !strings.Contains(d.Fields[0].Help, "30 días") {
		t.Errorf("ayuda = %+v", d.Fields)
	}
}
