package worker

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/session"
	"github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// Néctar apagó el asistente virtual (409 assistant_disabled al texto con `author`, Plan 63): ese
// texto NO salió. El Plan 63 pide salir al menú principal y reenviar sin `author`.
//
//   - Si el turno dejaba la sesión con el asistente (su respuesta de siempre), esa respuesta ya no
//     vale —el asistente no va a seguir—: no se reenvía. Se deja la estancia (bitácora «disabled»,
//     sin la transcripción ni la escalación que lo trajo; el contador de entradas se conserva) y,
//     tras guardar, sale sin firma el aviso breve del asistente y el menú, pasando por el horario
//     como «menú».
//   - Si el turno ya salía del asistente (despedida, paso a persona), ese texto sigue valiendo: se
//     reenvía tal cual sin firma y nada más cambia.

// assistantDisabled decide qué hacer con el 409 en el turno de result. leave=true: result se
// reescribe para dejar al asistente (sin mensajes, al horario) y notice es el aviso que sale antes
// del menú.
func (p *MessageWorkerPool) assistantDisabled(ctx context.Context, sess *session.Session, result *statemachine.StateResult) (notice string, leave bool) {
	slog.Warn("nectar: asistente apagado (409 assistant_disabled), el texto firmado no salió",
		"session_id", sess.ID, "phone", utils.MaskPhone(sess.PhoneNumber), "next_state", result.NextState)
	if result.NextState != statemachine.StateAIAgent {
		return "", false
	}
	// El asistente deja su traza «ended» (disabled) y cierra la bitácora.
	if p.aiAgentReturnHook != nil {
		notice = p.aiAgentReturnHook.AssistantDisabled(ctx, sess, sess.GetContext(statemachine.CtxAIAgentConvID))
	}
	clearKeys := slices.Concat(statemachine.AIAgentFlowKeys(), statemachine.EscalationCaseKeys())
	for _, k := range clearKeys {
		delete(result.UpdateCtx, k) // SaveState pone después de borrar: lo puesto ganaría
	}
	result.ClearCtx = append(result.ClearCtx, clearKeys...)
	result.Messages = nil
	result.NextState = statemachine.StateCheckBusinessHours
	return notice, true
}

// sendAssistantDisabledMenu manda, sin firma, el aviso y el menú con el turno sin dato (la sesión ya
// quedó en el horario, que lleva al menú). Devuelve windowClosed del envío.
func (p *MessageWorkerPool) sendAssistantDisabledMenu(ctx context.Context, sess *session.Session, phone, notice string) bool {
	sess.SetContext(statemachine.CtxAgentResumeTurn, "1")
	result, err := p.machine.Process(ctx, sess, bird.InboundMessage{
		ID:          fmt.Sprintf("virtual-ai-off-%s-%d", phone, time.Now().UnixNano()),
		Phone:       phone,
		Text:        "__resume__",
		MessageType: "text",
		ReceivedAt:  time.Now(),
	})
	if err != nil || result == nil {
		slog.Error("asistente apagado: el menú no se pudo armar", "error", err,
			"session_id", sess.ID, "phone", utils.MaskPhone(phone))
		result = statemachine.NewResult(sess.CurrentState)
	}
	if notice != "" {
		result.Messages = append([]statemachine.OutboundMessage{&statemachine.TextMessage{Text: notice}}, result.Messages...)
	}
	return p.sendAndSave(ctx, sess, phone, result)
}
