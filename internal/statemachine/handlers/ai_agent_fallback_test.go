package handlers

import (
	"context"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Una sesión en AI_AGENT sin asistente escala a una persona «como hoy»: la escalación de respaldo
// no le da el caso a la recuperación IA con lo que el paciente escribió al asistente.
func TestAIAgentFallback_RealEscalationSkipsRecovery(t *testing.T) {
	client := bird.NewClientForTest("http://nectar.invalid")
	nb := &fakeNectarBridge{}
	client.SetNectar(nb)
	m := sm.NewMachine()
	sm.RegisterInterceptors(m)
	rec := &spyRecovery{}
	m.SetRecoveryCoordinator(rec)
	RegisterEscalationHandlers(m, client, testEscalationConfig(), nil)

	sess := nectarSession(false)
	sess.CurrentState = sm.StateAIAgent
	sess.SetContext(sm.CtxAIAgentReason, sm.EscalationReasonMaxRetries)
	sess.SetContext(sm.CtxAIAgentStep, sm.StateAskDocument)

	msg := nectarMsg()
	msg.Text = "no entiendo qué número poner"
	res, err := m.Process(context.Background(), sess, msg)
	if err != nil {
		t.Fatal(err)
	}
	if rec.called {
		t.Fatal("la escalación de respaldo del asistente no debe intentar la recuperación IA")
	}
	if res.NextState != sm.StateEscalated || len(nb.escalations) != 1 {
		t.Fatalf("debe escalar a una persona: %s %+v", res.NextState, nb.escalations)
	}
}
