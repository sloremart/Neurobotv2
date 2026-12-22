package handlers

import (
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Lo hablado con el asistente sobrevive solo si nadie tomó el caso; entregado a una persona se borra.
func TestEscalate_PriorHandoffKeptOnlyWithoutAgents(t *testing.T) {
	const pass = `{"summary":"Quiere un certificado"}`
	agent := &fakeAIAgent{enterFn: func(_ *session.Session, e sm.AIAgentEntry) (*sm.StateResult, error) {
		return handOffResult(e).WithContext(sm.CtxAIAgentHandoffTalk, pass), nil
	}}
	for _, unavailable := range []bool{true, false} {
		m, nb, _ := aiAgentMachine(t, agent)
		nb.unavailable = unavailable
		sess := stuckSession()
		sess.SetContext(sm.CtxAIAgentPriorHandoff, "anterior")
		res := processOrFail(t, m, sess)
		if _, left := res.UpdateCtx[sm.CtxAIAgentHandoffTalk]; left {
			t.Errorf("unavailable=%v: la marca del turno no se guarda", unavailable)
		}
		got := res.UpdateCtx[sm.CtxAIAgentPriorHandoff]
		if unavailable && got != pass {
			t.Errorf("sin asesores se conserva lo hablado, got %q", got)
		}
		if !unavailable && (got != "" || !hasClear(res, sm.CtxAIAgentPriorHandoff)) {
			t.Errorf("entregado a una persona se borra, got %q", got)
		}
	}
}
