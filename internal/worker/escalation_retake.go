package worker

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/session"
	"github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// RETOMA DE UN CASO QUE NADIE TOMÓ (diseño docs/superpowers/specs/2026-12-14-escalacion-retoma-design.md).
// Néctar devuelve la cola vencida y Bird da el no-show: en vez de cerrar (Néctar) o volver al paso a
// secas (Bird), el bot le pregunta al paciente qué prefiere (ESCALATION_RETAKE): intentar de nuevo,
// seguir esperando (una sola vez) o el menú.

// SetRetakeOpen cablea si el centro está abierto (handlers.RetakeOpen). Sin cablear el bot nunca
// retoma: todo sigue como antes.
func (p *MessageWorkerPool) SetRetakeOpen(f func() bool) {
	p.retakeOpen = f
}

// canRetake: la escalación vigente la hizo el bot (sigue en ESCALATED con la marca; una de
// notificación o la toma manual de un asesor no la tienen), el centro está abierto (alguien podría
// atender «Seguir esperando») y el paciente no esperó ya una vez en la sesión (anti-bucle: la segunda
// vez se cierra o vuelve al paso como siempre).
func (p *MessageWorkerPool) canRetake(sess *session.Session) bool {
	return sess.CurrentState == statemachine.StateEscalated &&
		sess.GetContext(statemachine.CtxRetakeArmed) == "1" &&
		p.retakeOpen != nil && p.retakeOpen() && sess.GetContext(statemachine.CtxRetakeWaited) == ""
}

// retakeUnattended retoma la sesión escalada en ESCALATION_RETAKE y le manda la pregunta. La
// escalación queda en agent_no_show, como antes. false = no pudo retomarla y quien llama sigue su
// camino de siempre. En Néctar, si la ventana de 24 h de WhatsApp ya se cerró, la pregunta no
// llega: sale el aviso de cola vencida (por plantilla) y se cierra, como antes.
func (p *MessageWorkerPool) retakeUnattended(ctx context.Context, sess *session.Session) bool {
	nectarSess := session.IsNectarSession(sess.PhoneNumber)
	if err := p.sessionManager.ResumeFromEscalationNoShow(ctx, sess, statemachine.StateEscalationRetake); err != nil {
		slog.Error("retoma: no se pudo reanudar la sesión", "error", err,
			"session_id", sess.ID, "phone", utils.MaskPhone(sess.PhoneNumber))
		return false
	}
	// La espera de esta escalación se acabó.
	p.clearNextDayQueueMark(ctx, sess)
	if !nectarSess {
		// Bird: liberar el feed item (abierto, sin agente), como el no-show de siempre.
		if err := p.birdClient.UnassignFeedItem(sess.PhoneNumber, sess.ConversationID, false); err != nil {
			slog.Warn("retoma: unassign feed item failed", "error", err, "conversation_id", sess.ConversationID)
		}
	}

	// La pregunta sale con el turno sin dato: el paso la repite tal cual (Process borra la marca).
	sess.SetContext(statemachine.CtxRetakeKind, statemachine.RetakeKindUnattended)
	sess.SetContext(statemachine.CtxAgentResumeTurn, "1")
	result, err := p.machine.Process(ctx, sess, bird.InboundMessage{
		ID:          fmt.Sprintf("retake-%s-%d", sess.PhoneNumber, time.Now().UnixNano()),
		Phone:       sess.PhoneNumber,
		Text:        "__resume__",
		MessageType: "text",
		ReceivedAt:  time.Now(),
	})
	if err != nil || result == nil {
		slog.Error("retoma: la pregunta no se pudo armar", "error", err,
			"session_id", sess.ID, "phone", utils.MaskPhone(sess.PhoneNumber))
		result = statemachine.NewResult(sess.CurrentState)
	}
	result.WithContext(statemachine.CtxRetakeKind, statemachine.RetakeKindUnattended)
	windowClosed := p.sendAndSave(ctx, sess, sess.PhoneNumber, result)

	if p.tracker != nil {
		p.tracker.LogEvent(ctx, sess.ID, sess.PhoneNumber, "escalation_agent_no_show", map[string]interface{}{
			"resumed_at_state": statemachine.StateEscalationRetake,
		})
	}
	if nectarSess {
		observability.Emit(observability.TraceSession(sess.ID), "escalacion", "cola_vencida",
			observability.EmitOpts{Phone: sess.PhoneNumber, Reason: statemachine.ReturnValueQueueExpired})
	} else {
		observability.Emit(observability.TraceSession(sess.ID), "escalacion", "agent_no_show",
			observability.EmitOpts{Phone: sess.PhoneNumber})
	}

	if windowClosed && nectarSess {
		p.closeRetakeWindowClosed(ctx, sess)
		return true
	}
	observability.Emit(observability.TraceSession(sess.ID), "escalacion", "retake_offered",
		observability.EmitOpts{Phone: sess.PhoneNumber})
	slog.Info("caso sin atender: el bot retoma con la pregunta",
		"session_id", sess.ID, "phone", utils.MaskPhone(sess.PhoneNumber), "nectar", nectarSess)
	return true
}

// closeRetakeWindowClosed cierra como la cola vencida de siempre cuando la pregunta no llegó por la
// ventana de 24 h: aviso (plantilla), sesión completada y conversación cerrada en Néctar.
func (p *MessageWorkerPool) closeRetakeWindowClosed(ctx context.Context, sess *session.Session) {
	p.notifyQueueExpired(sess, p.businessHoursTextValue())
	if err := p.sessionManager.Complete(ctx, sess); err != nil {
		slog.Error("retoma: no se pudo completar la sesión", "error", err,
			"session_id", sess.ID, "phone", utils.MaskPhone(sess.PhoneNumber))
	}
	if sess.ConversationID != "" {
		if err := p.birdClient.CloseFeedItems(sess.PhoneNumber, sess.ConversationID); err != nil {
			slog.Warn("retoma: no se pudo cerrar la conversación", "error", err,
				"conversation_id", sess.ConversationID, "session_id", sess.ID)
		}
	}
	if p.tracker != nil {
		p.tracker.LogEvent(ctx, sess.ID, sess.PhoneNumber, "session_completed", nil)
		p.tracker.LogEvent(ctx, sess.ID, sess.PhoneNumber, "escalation_closed", nil)
	}
	slog.Info("caso sin atender: ventana de 24 h cerrada, se cierra como siempre",
		"session_id", sess.ID, "phone", utils.MaskPhone(sess.PhoneNumber))
}
