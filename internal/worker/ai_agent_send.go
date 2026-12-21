package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
	"github.com/neuro-bot/neuro-bot/internal/session"
	"github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// Néctar apagó el asistente virtual (409 assistant_disabled al texto con `author`, Plan 63): ese
// texto NO salió.
//
//   - Si el turno dejaba la sesión con el asistente, esa respuesta ya no vale y no se reenvía. El turno
//     se guarda SIN sus mensajes (la estancia, con el id de su bitácora, queda en AI_AGENT) y el
//     asistente recibe en el acto el aviso virtual (statemachine.AIAgentDisabledText, o
//     AIAgentDisabledEntryText si el turno era el de entrada): él decide la salida —en la entrada, la
//     escalación a una persona como sin asistente; a mitad de la estancia, una persona si el paciente
//     la pidió o el menú con un aviso— y cierra la bitácora como «disabled». Lo que decide sale sin firma.
//   - Si el turno ya salía del asistente (despedida, paso a persona), ese texto sigue valiendo: se
//     reenvía tal cual sin firma y nada más cambia.

// assistantDisabled decide qué hacer con el 409 en el turno de result. leave=true: result pierde sus
// mensajes y, tras guardarlo, sale el aviso virtual marker.
func (p *MessageWorkerPool) assistantDisabled(sess *session.Session, result *statemachine.StateResult) (marker string, leave bool) {
	slog.Warn("nectar: asistente apagado (409 assistant_disabled), el texto firmado no salió",
		"session_id", sess.ID, "phone", utils.MaskPhone(sess.PhoneNumber), "next_state", result.NextState)
	// La frase de una devolución solo vale a mitad de la estancia: en el turno de entrada el caso
	// sigue la escalación a una persona, como sin asistente (y no sale la presentación sin firma).
	if result.NextState != statemachine.StateAIAgent ||
		(returnRequested(result) && sess.CurrentState == statemachine.StateAIAgent) {
		return "", false
	}
	result.Messages = nil
	// Antes de guardar, la sesión sigue en el estado previo al turno: si no era AI_AGENT, era la entrada.
	if sess.CurrentState != statemachine.StateAIAgent {
		return statemachine.AIAgentDisabledEntryText, true
	}
	return statemachine.AIAgentDisabledText, true
}

// returnRequested dice si el turno es el de una devolución al bot ya encolada: sigue en AI_AGENT solo
// hasta que el worker la aplica, así que su frase vale como la de un turno que ya sale del asistente
// (se reenvía sin firma). Sacar al paciente al menú perdería el paso donde iba.
func returnRequested(result *statemachine.StateResult) bool {
	for _, e := range result.Events {
		if e.Type == statemachine.EventAIAgentReturnRequested {
			return true
		}
	}
	return false
}

// assistantNotMine: Néctar respondió 404 («ya no es del bot») al texto firmado de un turno que dejaba
// la sesión con el asistente. Una persona tomó la conversación y Néctar ya no le mandará al bot los
// mensajes del paciente: sin este aviso la sesión quedaría en AI_AGENT mientras atiende la persona. El
// turno se guarda SIN sus mensajes (nada más sale) y el asistente recibe AIAgentNotMineText, con el que
// suelta la conversación (toma callada). Si el turno ya salía del asistente, el 404 es un error
// permanente más.
func (p *MessageWorkerPool) assistantNotMine(sess *session.Session, result *statemachine.StateResult, msg statemachine.OutboundMessage, err error) (marker string, leave bool) {
	text, ok := msg.(*statemachine.TextMessage)
	if !ok || text.Author == "" || !errors.Is(err, nectar.ErrNotMine) || result.NextState != statemachine.StateAIAgent {
		return "", false
	}
	slog.Warn("nectar: la conversación ya no es del bot (404) al enviar el texto del asistente",
		"session_id", sess.ID, "phone", utils.MaskPhone(sess.PhoneNumber))
	result.Messages = nil
	return statemachine.AIAgentNotMineText, true
}

// sendAssistantDisabledTurn le entrega al asistente el aviso del 409 o del 404 (la sesión ya quedó
// guardada en AI_AGENT) y manda lo que decide. Devuelve windowClosed del envío.
func (p *MessageWorkerPool) sendAssistantDisabledTurn(ctx context.Context, sess *session.Session, phone, marker string) bool {
	result, err := p.machine.Process(ctx, sess, bird.InboundMessage{
		ID:          fmt.Sprintf(statemachine.AIAgentDisabledIDPrefix+"%s-%d", phone, time.Now().UnixNano()),
		Phone:       phone,
		Text:        marker,
		MessageType: "text",
		ReceivedAt:  time.Now(),
	})
	if err != nil || result == nil {
		// Sin decisión la sesión sigue con el asistente: el siguiente mensaje del paciente lee /state.
		slog.Error("asistente apagado: no se pudo atender el aviso", "error", err,
			"session_id", sess.ID, "phone", utils.MaskPhone(phone))
		return false
	}
	return p.sendAndSave(ctx, sess, phone, result)
}
