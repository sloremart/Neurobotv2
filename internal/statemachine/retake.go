package statemachine

import (
	"context"
	"fmt"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/session"
)

// RETOMA CUANDO NINGÚN ASESOR ATIENDE (diseño docs/superpowers/specs/2026-12-14-escalacion-retoma-design.md).
//
// Las claves viven aquí y no en handlers porque las escriben dos sitios: el handler de escalación
// (al desviar o al entregar) y el worker (cuando Néctar devuelve la cola vencida o Bird da el
// no-show).
const (
	// CtxRetakeTarget es el paso al que lleva «Intentar de nuevo». Vacío = reintentar no cambiaría
	// nada (una regla del negocio, un fallo del sistema) y el botón no se ofrece.
	CtxRetakeTarget = "retake_target"
	// CtxRetakeKind dice por qué se pregunta: RetakeKindNoAgents o RetakeKindUnattended.
	CtxRetakeKind = "retake_kind"
	// CtxRetakeReason y CtxRetakeNote guardan el motivo y la nota para el asesor de la escalación
	// entregada: «Seguir esperando» vuelve a escalar con los mismos.
	CtxRetakeReason = "retake_reason"
	CtxRetakeNote   = "retake_note"
	// CtxRetakeArmed marca que la escalación VIGENTE la hizo el bot (escalateHandler) y dejó estas
	// claves: solo entonces el worker la retoma. Una escalación de notificación o la toma manual de un
	// asesor no la ponen, y lo que quede de otra escalación no se usa.
	CtxRetakeArmed = "retake_armed"
	// CtxRetakeAsked guarda que el PACIENTE pidió el asesor en la escalación entregada.
	CtxRetakeAsked = "retake_asked"
	// CtxRetakeWaited marca que el paciente ya eligió «Seguir esperando» una vez en la sesión: la
	// segunda vez que nadie lo toma, el caso se cierra como siempre (anti-bucle).
	CtxRetakeWaited = "retake_waited"
	// CtxRetakeWaitTurn marca, solo en el turno de «Seguir esperando», que la escalación la pidió el
	// paciente para seguir en la cola: la recuperación con IA no debe quedarse con el caso.
	CtxRetakeWaitTurn = "_retake_wait_turn"
	// CtxRetakeOrigin es el paso del bot donde se quedó el paciente cuando se le hizo la pregunta: al
	// que vuelve el asistente virtual si lo elige y desde el que escala «Esperar a un asesor».
	CtxRetakeOrigin = "retake_origin"
	// CtxAskedPersonTurn marca, solo en el turno de «Esperar a un asesor», que el paciente eligió una
	// persona en lugar del asistente: la escalación no se le ofrece al asistente ni a la recuperación IA.
	CtxAskedPersonTurn = "_asked_person_turn"
	// CtxAIAgentEnterHandoff marca, solo en el turno, que Enter pasó el caso a una persona en el acto
	// (Néctar apagó el asistente, cupo del mes lleno, fallo): el desvío sin asesores no vuelve a
	// ofrecer el asistente, que lo pasaría otra vez sin fin.
	CtxAIAgentEnterHandoff = "_ai_agent_enter_handoff"
	// CtxRetakeNoAIAgent ("1") dice que la pregunta salió de ese hand-off en el acto: no ofrece el asistente.
	CtxRetakeNoAIAgent = "retake_no_ai_agent"
	// CtxRetakeClosed ("1") dice que la pregunta salió fuera del horario: su texto lleva el horario.
	CtxRetakeClosed = "retake_closed"
)

// Por qué se le pregunta al paciente.
const (
	// RetakeKindNoAgents: al escalar no había asesores conectados (no se escaló).
	RetakeKindNoAgents = "no_agents"
	// RetakeKindUnattended: se escaló y ningún asesor tomó el caso a tiempo.
	RetakeKindUnattended = "unattended"
	// RetakeKindAskChoice: el paciente pidió un asesor con el asistente virtual activo y hay asesores;
	// elige entre el asistente (ahora mismo) y esperar a una persona. No se escaló.
	RetakeKindAskChoice = "ask_choice"
)

// RetakeKeys son las claves que se sueltan al salir de la pregunta. CtxRetakeWaited NO está: dura
// toda la sesión.
var RetakeKeys = []string{
	CtxRetakeArmed, CtxRetakeTarget, CtxRetakeKind, CtxRetakeReason, CtxRetakeNote, CtxRetakeAsked, CtxRetakeOrigin,
	CtxRetakeNoAIAgent, CtxRetakeClosed,
}

// PlainResumeHidden dice si en ese paso «devolver al bot en el mismo paso» está oculto
// (HidePlainResume): ahí reanudar tal cual no lleva a ninguna parte.
func PlainResumeHidden(sess *session.Session, step string) bool {
	returnMenusMu.RLock()
	hide := hiddenPlainResume[step]
	returnMenusMu.RUnlock()
	return hide != nil && hide(sess)
}

// RePrompt ejecuta el paso `state` con el turno sin dato (`__resume__`, la misma marca que la
// devolución del asesor) para que repita su pregunta sin gastar un intento. Lo usa un handler que
// lleva al paciente de vuelta a un paso: devuelve el resultado de ese paso, que Process aplica
// como el de cualquier handler.
func (m *Machine) RePrompt(ctx context.Context, sess *session.Session, state string) (*StateResult, error) {
	h, ok := m.handlers[state]
	if !ok {
		return nil, fmt.Errorf("no handler registered for state: %s", state)
	}
	sess.CurrentState = state
	// Process borra la marca al terminar el turno.
	sess.SetContext(CtxAgentResumeTurn, "1")
	return h(ctx, sess, bird.InboundMessage{
		ID:          fmt.Sprintf("retake-%s-%d", sess.PhoneNumber, time.Now().UnixNano()),
		Phone:       sess.PhoneNumber,
		Text:        "__resume__",
		MessageType: "text",
		ReceivedAt:  time.Now(),
	})
}
