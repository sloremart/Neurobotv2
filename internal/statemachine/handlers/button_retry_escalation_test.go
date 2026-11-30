package handlers

import (
	"context"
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
		{sm.StateConfirmOCRResult, confirmOCRResultHandler(nil, nil), nil},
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
