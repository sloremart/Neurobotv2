package handlers

import (
	"context"
	"log/slog"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// offerAIAgent le ofrece la escalación al asistente virtual con IA (spec
// docs/superpowers/specs/2026-12-15-agente-ia-escalacion-design.md). Devuelve:
//
//   - taken: el asistente tomó la conversación (o la dejó en otro paso en su primer turno); es la
//     salida del handler. El aviso de conexión en espera no sale: no hay escalación. En AI_AGENT
//     las claves que describen la escalación se conservan (aiAgentEntryExit).
//   - handoff: el asistente la pasó a una persona en el acto (o Enter falló). Su contexto ya está
//     aplicado a la sesión (la marca CtxAIAgentHandoff apaga la recuperación IA) y el caller sigue
//     con la escalación de siempre y mezcla este resultado en el suyo (mergeAIAgentHandoff).
//   - (nil, nil): el asistente no entra; la escalación sigue como hoy.
//
// No entra sin asistente, si el caso viene de él (CtxAIAgentHandoff), si lo rompió un dato de un
// agente (CtxAgentInputRejection), si el paciente eligió «Seguir esperando» (CtxRetakeWaitTurn),
// sin un paso real al que volver, o si el asistente no lo admite.
func offerAIAgent(ctx context.Context, m *sm.Machine, sess *session.Session, msg bird.InboundMessage,
	preState, reason string, patientAsked bool,
) (taken, handoff *sm.StateResult) {
	agent := m.AIAgent()
	if agent == nil ||
		sess.GetContext(sm.CtxAIAgentHandoff) != "" ||
		sess.GetContext(sm.CtxAgentInputRejection) != "" ||
		sess.GetContext(sm.CtxRetakeWaitTurn) != "" ||
		!isAIAgentOriginStep(preState) {
		return nil, nil
	}
	entry := sm.AIAgentEntry{Reason: reason, Step: preState, PatientAsked: patientAsked}
	if !agent.Admits(ctx, sess, entry) {
		return nil, nil
	}
	res, err := agent.Enter(ctx, sess, entry, msg)
	if err != nil || res == nil {
		slog.Error("ai agent enter failed, escalating to a person", "session_id", sess.ID, "error", err)
		res = sm.NewResult(sm.StateEscalateToAgent).
			WithContext(sm.CtxAIAgentHandoff, "1").
			WithEvent("ai_agent_unavailable", map[string]interface{}{"cause": "enter_error", "step": preState})
	}
	if res.NextState != sm.StateEscalateToAgent {
		sm.DropPendingPreEscalation(ctx)
		if res.NextState == sm.StateAIAgent {
			return aiAgentEntryExit(res), nil
		}
		// El primer turno ya cerró la escalación (menú, una persona tomó la conversación).
		return escalationExit(res), nil
	}
	// Hand-off en el acto: lo que Enter deja se aplica ya, en el mismo orden que SaveState (primero
	// lo que borra, después lo que pone), para que el resto de la escalación lo vea.
	for _, k := range res.ClearCtx {
		if k != "__all__" {
			delete(sess.Context, k)
		}
	}
	for k, v := range res.UpdateCtx {
		sess.SetContext(k, v)
	}
	sess.SetContext(sm.CtxAIAgentHandoff, "1")
	return nil, res
}

// aiAgentEntryExit es la salida de la escalación cuando el asistente la toma. A diferencia de
// escalationExit, conserva lo que describe ESTA escalación (motivo, marca del paciente, último
// mensaje, lista de espera, causa y nombres de la lectura de la orden, lecturas fallidas): si el
// asistente después la pasa a una persona, el resumen y el sobre los necesitan, y el contador de
// lecturas fallidas no debe reiniciarse por pasar por el asistente. La salida real de la escalación
// (entregada o desviada) los borra como siempre. Se borra lo que no debe sobrevivir a la vuelta:
// el rechazo del dato del agente, «Seguir esperando», la marca del corte del tope y los datos
// personales del flujo de resultados.
func aiAgentEntryExit(r *sm.StateResult) *sm.StateResult {
	return r.WithClearCtx(sm.CtxAgentInputRejection, sm.CtxRetakeWaitTurn, sm.CtxEscalationCapped).
		WithClearCtx(resultsFlowKeys...)
}

// isAIAgentOriginStep dice si el paso de origen sirve para volver a él desde el asistente: nunca el
// propio asistente ni la escalación.
func isAIAgentOriginStep(step string) bool {
	switch step {
	case "", sm.StateAIAgent, sm.StateEscalateToAgent, sm.StateEscalated:
		return false
	}
	return true
}

// mergeAIAgentHandoff mezcla en la salida de la escalación lo que dejó el hand-off en el acto del
// asistente, como la cadena de la máquina mezcla un paso con el siguiente: sus eventos van delante
// y su contexto se guarda salvo lo que la salida pone o borra (la marca CtxAIAgentHandoff, que
// escalationExit borra). Sus mensajes NO: son el aviso de conexión, que la escalación de siempre ya
// da (en espera desde el paso que escaló).
func mergeAIAgentHandoff(handoff, final *sm.StateResult) *sm.StateResult {
	if final == nil {
		return final
	}
	final.Events = append(handoff.Events, final.Events...)
	clears := make(map[string]bool, len(final.ClearCtx))
	for _, k := range final.ClearCtx {
		clears[k] = true
	}
	for k, v := range handoff.UpdateCtx {
		if _, set := final.UpdateCtx[k]; !set && !clears[k] {
			final.WithContext(k, v)
		}
	}
	final.ClearCtx = append(handoff.ClearCtx, final.ClearCtx...)
	return final
}
