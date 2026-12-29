package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/session"
	"github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// DEVOLUCIÓN DEL ASISTENTE VIRTUAL CON IA (devolver_al_bot; spec
// docs/superpowers/specs/2026-12-15-agente-ia-escalacion-design.md).
//
// El asistente devuelve la conversación con el MISMO comando que un asesor de Néctar (retorno v1:
// opción del menú de retornos y `valores`), y aquí se juzga con la MISMA traducción
// (resolveAgentReturn, ResolveReturnValue, agentCupsInput, agentOrderCups) y se despacha igual
// (destino, dato inyectado como texto o postback, re-pregunta del paso). Lo que handleAgentResume
// hace porque detrás hay una PERSONA no ocurre:
//
//   - ResumeFromEscalation: la sesión no está escalada y no hay fila de escalations que marcar
//     como devuelta; el paso se guarda con SaveState.
//   - clearEscalationCap: el tope se reinicia cuando una persona atiende; el asistente no lo es.
//   - clearNextDayQueueMark: la escalación nunca se encoló (la tomó el asistente).
//   - UnassignFeedItem, notas internas (SendInternalText), despedida y CloseFeedItems: no hay
//     asesor en Néctar a quien desasignar ni avisar, y la conversación sigue siendo del bot.
//   - Acuse «Hemos retomado tu atención» (solo Bird) y los eventos escalation_ended/agent_resumed.
//   - Cerrar, reiniciar, la cola vencida y las acciones de NOTIF_PENDING: decisiones de una
//     persona; el asistente tiene terminar y pasar_a_persona.
//   - reescalateRejectedAgentInput: un dato que no sirve vuelve al ASISTENTE con el motivo
//     (rejectAIAgentReturn), no a una persona; a la segunda, el asistente pasa el caso.
//
// Al aplicarse se borran la estancia (AIAgentFlowKeys: la transcripción es PII) y las claves de la
// escalación que trajo al asistente (EscalationCaseKeys: vivas, un «paciente pidió» viejo sumaría
// al tope en una escalación posterior del bot). El contador de entradas se conserva.

// Motivos de rechazo que lee el asistente (no salen al paciente).
const (
	aiReturnUnknownOptionProblem = "La opción no está en el menú de retorno de este paso; consúltalo con ver_menu_retorno."
	aiReturnPersonOnlyProblem    = "Esa opción solo la puede elegir una persona; usa terminar o pasar_a_persona."
	// Reiniciar es de persona, pero terminar deja al paciente en el menú principal.
	aiReturnResetProblem = "Esa opción solo la puede elegir una persona. Si el paciente quiere volver al menú principal, " +
		"usa terminar; si no, pasar_a_persona."
	aiReturnEmptyOrderProblem = "No se escribió la descripción de la orden."
	aiReturnOrderUnavailable  = "El servicio que lee la orden no está disponible; escribe los códigos CUPS o pasa a una persona."
)

// AIAgentReturnHook es lo que el worker avisa al asistente virtual con IA: su devolución al bot se
// aplicó (la bitácora se cierra como «devuelta al bot» recién entonces, no al pedirla). message es la frase
// del asistente que sale con ella.
type AIAgentReturnHook interface {
	ReturnApplied(ctx context.Context, sess *session.Session, convID, step, message string)
}

// SetAIAgentReturnHook conecta el asistente (nil = sin asistente).
func (p *MessageWorkerPool) SetAIAgentReturnHook(h AIAgentReturnHook) { p.aiAgentReturnHook = h }

// processAIAgentReturn aplica (o rechaza) la devolución del asistente. Corre con el candado del
// teléfono tomado. Si la sesión ya no está con el asistente (una persona la tomó, el paciente pidió
// el menú, la sesión terminó), el comando llegó tarde y se descarta.
func (p *MessageWorkerPool) processAIAgentReturn(ctx context.Context, sess *session.Session, cmd AgentCommand) {
	if sess == nil || sess.Status != session.StatusActive || sess.CurrentState != statemachine.StateAIAgent ||
		cmd.Action != "resume" || cmd.ReturnV1 == nil {
		slog.Info("ai agent return dropped: the session is no longer with the assistant",
			"phone", utils.MaskPhone(cmd.Phone), "action", cmd.Action)
		if sess != nil {
			observability.Emit(observability.TraceSession(sess.ID), "asistente", "return_dropped",
				observability.EmitOpts{Phone: sess.PhoneNumber, Reason: sess.CurrentState})
		}
		return
	}
	// Pedida en una estancia anterior: dos mensajes seguidos dejan dos devoluciones; la primera ya se aplicó y
	// el caso volvió al asistente. El número de turnos no basta, porque cada estancia lo cuenta desde cero.
	if cmd.AIAgentConvID != sess.GetContext(statemachine.CtxAIAgentConvID) {
		slog.Info("ai agent return dropped: it belongs to a previous stay",
			"phone", utils.MaskPhone(cmd.Phone), "session_id", sess.ID)
		observability.Emit(observability.TraceSession(sess.ID), "asistente", "return_dropped",
			observability.EmitOpts{Phone: sess.PhoneNumber, Reason: "previous_stay"})
		return
	}
	// Pedida antes del último turno del asistente: el paciente escribió entretanto y el asistente
	// ya le respondió otra cosa. Aplicarla contradiría esa respuesta.
	if cmd.AIAgentTurns != sess.GetContext(statemachine.CtxAIAgentTurns) {
		slog.Info("ai agent return dropped: the assistant took another turn since it was requested",
			"phone", utils.MaskPhone(cmd.Phone), "session_id", sess.ID)
		observability.Emit(observability.TraceSession(sess.ID), "asistente", "return_dropped",
			observability.EmitOpts{Phone: sess.PhoneNumber, Reason: "stale_turn"})
		return
	}
	// El destino y el dato salen SOLO del menú del paso de origen: lo que el comando traiga en esos
	// campos no cuenta.
	cmd.State, cmd.Data, cmd.ClearCtx, cmd.DataIsPostback, cmd.FreshTurn = "", "", nil, false, false
	step := aiAgentReturnStep(sess)
	cmd, update, problem := p.resolveAIAgentReturn(ctx, sess, cmd, step)
	if problem != "" {
		p.rejectAIAgentReturn(ctx, sess, cmd, step, problem)
		return
	}
	p.applyAIAgentReturn(ctx, sess, cmd, step, update)
}

// requeueAIAgentReturnLockMiss reencola en memoria la devolución del asistente que no consiguió el
// candado del teléfono (lo normal: el puerto la encola mientras el turno del asistente lo tiene). No
// tiene fila del WAL que la rescate, así que se reencola hasta maxPhoneLockWait desde el primer
// fallo, el mismo tope que un mensaje; pasado, o con el pool apagándose o lleno, se pierde con un
// Warn y la sesión sigue con el asistente (el siguiente mensaje del paciente le llega a él).
func (p *MessageWorkerPool) requeueAIAgentReturnLockMiss(cmd AgentCommand, attemptStart time.Time) {
	if cmd.aiFirstLockMiss.IsZero() {
		cmd.aiFirstLockMiss = attemptStart
	}
	if waited := time.Since(cmd.aiFirstLockMiss); waited >= maxPhoneLockWait {
		slog.Warn("ai agent return dropped: phone lock not acquired in time",
			"phone", utils.MaskPhone(cmd.Phone), "waited", waited.Round(time.Second))
		return
	}
	if p.EnqueueAgentCommand(cmd) {
		slog.Info("phone lock timeout (ai agent return): requeued", "phone", utils.MaskPhone(cmd.Phone))
	}
}

// aiAgentReturnStep es el paso al que vuelve la devolución: el de origen del asistente; sin uno
// válido, el menú principal (como originStep del asistente).
func aiAgentReturnStep(sess *session.Session) string {
	switch step := sess.GetContext(statemachine.CtxAIAgentStep); step {
	case "", statemachine.StateAIAgent, statemachine.StateEscalateToAgent, statemachine.StateEscalated:
		return statemachine.StateMainMenu
	default:
		return step
	}
}

// resolveAIAgentReturn es applyAgentReturn para el asistente: la misma traducción, pero cada
// desenlace que con una persona re-escala, cierra o reinicia es aquí un motivo de rechazo. Devuelve
// el comando ajustado (destino y dato), el contexto que el paso necesita (los CUPS escritos) o el
// motivo del rechazo.
func (p *MessageWorkerPool) resolveAIAgentReturn(ctx context.Context, sess *session.Session, cmd AgentCommand,
	step string,
) (AgentCommand, map[string]string, string) {
	if cmd.ChosenOption() == statemachine.ReturnValueQueueExpired {
		return cmd, nil, aiReturnPersonOnlyProblem
	}
	// Con un asesor, `valores` en un paso sin campo se ignora; del modelo es un campo inventado.
	if aiValuesWithoutField(step, cmd.ReturnV1.Values) {
		return cmd, nil, statemachine.ReturnValuesUnsupportedProblem
	}
	written, token := p.resolveAgentReturn(sess, step, cmd)
	opt, ok := statemachine.ResolveReturnValue(sess, step, token)
	if !ok {
		return cmd, nil, aiReturnUnknownOptionProblem
	}
	if opt.Reset {
		return cmd, nil, aiReturnResetProblem
	}
	if opt.Close {
		return cmd, nil, aiReturnPersonOnlyProblem
	}
	// Una opción que no lleva dato manda sobre lo escrito, como con un asesor.
	if opt.NoInput && written.Written {
		written = statemachine.ReturnInputResult{}
	}
	switch {
	case written.Rejected():
		return cmd, nil, written.Problem
	case written.OK():
		cmd.Data = written.Value
		cmd.ClearCtx = written.Clear
		switch written.Command {
		case statemachine.ReturnCommandCups, statemachine.ReturnCommandOrder:
			return p.resolveAIAgentCups(ctx, sess, cmd, step, written.Command)
		}
		if written.Target != "" {
			cmd.State = written.Target
		}
	case !opt.NoInput && statemachine.ReturnInputRequired(step):
		return cmd, nil, statemachine.ReturnInputEmptyProblem
	default:
		if opt.Target != "" {
			cmd.State = opt.Target
		}
		if opt.Data != "" {
			cmd.Data = opt.Data
		}
		cmd.ClearCtx = opt.Clear
		cmd.DataIsPostback = opt.Data != ""
		cmd.FreshTurn = opt.FreshTurn && opt.Data == ""
	}
	if cmd.State == statemachine.StateNotifPending {
		// Confirmar o cancelar una cita en nombre del paciente es de una persona.
		return cmd, nil, aiReturnPersonOnlyProblem
	}
	return cmd, nil, ""
}

// resolveAIAgentCups lee los CUPS o la orden escritos como lo hacen el comando cups y el comando
// orden del asesor, y deja el retorno listo para VALIDATE_OCR (un turno sin texto, como ellos).
func (p *MessageWorkerPool) resolveAIAgentCups(ctx context.Context, sess *session.Session, cmd AgentCommand,
	step, command string,
) (AgentCommand, map[string]string, string) {
	update := map[string]string{}
	if command == statemachine.ReturnCommandCups {
		_, cupsJSON, mergeEmg, _, problem := p.agentCupsInput(ctx, sess, cmd.Data, step)
		if problem != "" {
			return cmd, nil, problem
		}
		update["ocr_cups_json"] = cupsJSON
		if mergeEmg {
			cmd.ClearCtx = append(slices.Clone(cmd.ClearCtx), "emg_dep_cups_json")
		}
	} else {
		switch {
		case strings.TrimSpace(cmd.Data) == "":
			return cmd, nil, aiReturnEmptyOrderProblem
		case p.ocrService == nil:
			return cmd, nil, aiReturnOrderUnavailable
		}
		cups, _, problem := p.agentOrderCups(ctx, cmd.Data)
		if problem != "" {
			return cmd, nil, problem
		}
		raw, _ := json.Marshal(cups)
		update["ocr_cups_json"] = string(raw)
	}
	cmd.State = statemachine.StateValidateOCR
	cmd.Data = ""
	cmd.DataIsPostback = false
	cmd.FreshTurn = true
	return cmd, update, ""
}

// aiValuesWithoutField dice si `valores` trae algún campo en un paso que no ofrece ninguno.
func aiValuesWithoutField(step string, values json.RawMessage) bool {
	if statemachine.ReturnInputOffered(step) {
		return false
	}
	raw := strings.TrimSpace(string(values))
	if raw == "" || raw == "null" {
		return false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return true
	}
	return len(fields) > 0
}

// applyAIAgentReturn deja la sesión en el paso de destino sin la estancia del asistente ni la
// escalación que lo trajo, cierra la bitácora como devuelta y corre el turno del paso, que es lo
// único que ve el paciente.
func (p *MessageWorkerPool) applyAIAgentReturn(ctx context.Context, sess *session.Session, cmd AgentCommand,
	step string, update map[string]string,
) {
	target := cmd.State
	if target == "" {
		target = step
	}
	// Un destino sin handler rompería la sesión en el siguiente turno: al saludo, sin el dato.
	if !p.machine.IsRegistered(target) {
		slog.Warn("ai agent return to a state without handler, resuming at the greeting",
			"phone", utils.MaskPhone(cmd.Phone), "session_id", sess.ID, "target_state", target)
		target = statemachine.StateCheckBusinessHours
		cmd.Data = ""
		cmd.DataIsPostback = false
		cmd.FreshTurn = false
	}
	convID := sess.GetContext(statemachine.CtxAIAgentConvID)
	message := statemachine.AIAgentReturnMessage(sess, cmd.ReturnV1.Option)
	clearKeys := slices.Concat(cmd.ClearCtx, statemachine.AIAgentFlowKeys(), statemachine.EscalationCaseKeys(), []string{"escalation_note"})
	if err := p.sessionManager.SaveState(ctx, sess, target, update, clearKeys); err != nil {
		// La sesión sigue con el asistente: el siguiente mensaje del paciente le llega a él.
		slog.Error("ai agent return: could not save the target step", "error", err,
			"phone", utils.MaskPhone(cmd.Phone), "session_id", sess.ID)
		return
	}
	// La bitácora se cierra cuando el paso ya corrió: solo entonces se sabe si la frase sale.
	applied := func(said string) {
		if p.aiAgentReturnHook != nil {
			markCtx, cancel := utils.MarkContext(ctx) // el paso pudo gastar el plazo del turno
			defer cancel()
			p.aiAgentReturnHook.ReturnApplied(markCtx, sess, convID, target, said)
		}
	}

	virtualMsg := bird.InboundMessage{
		ID:          fmt.Sprintf("agent-resume-%s-%d", cmd.Phone, time.Now().UnixNano()),
		Phone:       sess.PhoneNumber,
		Text:        "__resume__",
		MessageType: "text",
		ReceivedAt:  time.Now(),
	}
	switch {
	case cmd.Data != "":
		virtualMsg.ID = fmt.Sprintf("%s%s-%d", statemachine.AgentDataIDPrefix, cmd.Phone, time.Now().UnixNano())
		virtualMsg.Text = cmd.Data
		if cmd.DataIsPostback {
			virtualMsg.MessageType = "postback"
			virtualMsg.IsPostback = true
			virtualMsg.PostbackPayload = cmd.Data
		}
	case cmd.FreshTurn:
		virtualMsg.Text = ""
	}
	if cmd.Data == "" && update == nil && session.IsNectarSession(sess.PhoneNumber) {
		// El paciente no escribió nada: el paso re-pregunta sin gastarle un reintento. Los CUPS
		// escritos (update) van a VALIDATE_OCR sin la marca, como los comandos cups y orden.
		sess.SetContext(statemachine.CtxAgentResumeTurn, "1")
	}
	result, err := p.machine.Process(ctx, sess, virtualMsg)
	if err != nil {
		slog.Error("ai agent return: process failed", "error", err,
			"phone", utils.MaskPhone(cmd.Phone), "session_id", sess.ID)
		applied("")
		_, _ = p.birdClient.SendText(sess.PhoneNumber, sess.ConversationID, stepErrorText)
		return
	}
	if result != nil && message != nil {
		// La frase del asistente sale aquí y no al pedir la devolución: descartada, prometería algo que no pasa.
		result.Messages = append([]statemachine.OutboundMessage{message}, result.Messages...)
		applied(message.Text)
	} else {
		applied("")
	}
	if result != nil && p.sendAndSave(ctx, sess, sess.PhoneNumber, result) {
		slog.Warn("ai agent return: 24 h window closed, the step did not reach the patient",
			"session_id", sess.ID, "phone", utils.MaskPhone(sess.PhoneNumber), "state", sess.CurrentState)
	}
	if p.tracker != nil {
		p.tracker.LogEvent(ctx, sess.ID, cmd.Phone, "ai_agent_return_applied", map[string]interface{}{
			"resumed_at_state": target,
			"with_data":        cmd.Data != "",
		})
	}
	slog.Info("ai agent return applied", "session_id", sess.ID, "phone", utils.MaskPhone(cmd.Phone),
		"step", step, "target_state", target)
}

// rejectAIAgentReturn deja la sesión con el asistente y le entrega el motivo en el acto (mensaje
// virtual AIAgentReturnRejectedText): el paciente no escribió nada y nadie más movería la
// conversación. El asistente lo lee como nota del sistema y, en el segundo rechazo de la estancia,
// pasa el caso a una persona. El motivo puede repetir lo escrito: no se traza.
func (p *MessageWorkerPool) rejectAIAgentReturn(ctx context.Context, sess *session.Session, cmd AgentCommand,
	step, problem string,
) {
	n := 1
	if prev, err := strconv.Atoi(sess.GetContext(statemachine.CtxAIAgentReturnRejections)); err == nil {
		n = prev + 1
	}
	update := map[string]string{
		statemachine.CtxAIAgentReturnRejected:   problem,
		statemachine.CtxAIAgentReturnRejections: strconv.Itoa(n),
	}
	if err := p.sessionManager.SaveState(ctx, sess, statemachine.StateAIAgent, update, nil); err != nil {
		slog.Error("ai agent return rejected: could not save the reason", "error", err,
			"phone", utils.MaskPhone(cmd.Phone), "session_id", sess.ID)
		for k, v := range update {
			sess.SetContext(k, v)
		}
	}
	slog.Warn("ai agent return rejected", "phone", utils.MaskPhone(cmd.Phone), "session_id", sess.ID,
		"step", step, "attempt", n)
	observability.Emit(observability.TraceSession(sess.ID), "asistente", "return_rejected",
		observability.EmitOpts{Phone: sess.PhoneNumber, Reason: step})
	if p.tracker != nil {
		p.tracker.LogEvent(ctx, sess.ID, cmd.Phone, "ai_agent_return_rejected", map[string]interface{}{
			"step": step, "attempt": n,
		})
	}

	virtualMsg := bird.InboundMessage{
		ID:          fmt.Sprintf(statemachine.AIAgentReturnRejectedIDPrefix+"%s-%d", cmd.Phone, time.Now().UnixNano()),
		Phone:       sess.PhoneNumber,
		Text:        statemachine.AIAgentReturnRejectedText,
		MessageType: "text",
		ReceivedAt:  time.Now(),
	}
	result, err := p.machine.Process(ctx, sess, virtualMsg)
	if err != nil {
		slog.Error("ai agent return rejected: process failed", "error", err,
			"phone", utils.MaskPhone(cmd.Phone), "session_id", sess.ID)
		// Nadie atendió el motivo: no queda guardado como pendiente (el contador sí cuenta).
		if err := p.sessionManager.SaveState(ctx, sess, statemachine.StateAIAgent, nil,
			[]string{statemachine.CtxAIAgentReturnRejected}); err != nil {
			slog.Error("ai agent return rejected: could not clear the reason", "error", err,
				"phone", utils.MaskPhone(cmd.Phone), "session_id", sess.ID)
		}
		delete(sess.Context, statemachine.CtxAIAgentReturnRejected)
		return
	}
	if result != nil {
		p.sendAndSave(ctx, sess, sess.PhoneNumber, result)
	}
}
