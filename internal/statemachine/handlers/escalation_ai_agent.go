package handlers

import (
	"context"
	"log/slog"
	"strconv"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// offerAIAgent le ofrece la escalación al asistente virtual con IA (spec
// docs/superpowers/specs/2026-12-15-agente-ia-escalacion-design.md). Devuelve:
//
//   - taken: el asistente tomó la conversación (o la dejó en otro paso en su primer turno), o el
//     paciente que pidió un asesor con asesores disponibles debe elegir entre el asistente y esperar
//     (askChoiceResult); es la salida del handler. El aviso de conexión en espera no sale: no hay
//     escalación. En AI_AGENT las claves que describen la escalación se conservan (aiAgentEntryExit).
//   - handoff: el asistente la pasó a una persona en el acto (o Enter falló). Su contexto ya está
//     aplicado a la sesión (la marca CtxAIAgentHandoff apaga la recuperación IA) y el caller sigue
//     con la escalación de siempre y mezcla este resultado en el suyo (mergeAIAgentHandoff).
//   - (nil, nil): el asistente no entra; la escalación sigue como hoy.
//
// No entra sin asistente, si el caso viene de él (CtxAIAgentHandoff), si lo rompió un dato de un
// agente (CtxAgentInputRejection), si el paciente eligió «Seguir esperando» (CtxRetakeWaitTurn) o
// «Esperar a un asesor» (CtxAskedPersonTurn), sin un paso real al que volver, o si el asistente no
// lo admite.
func offerAIAgent(ctx context.Context, m *sm.Machine, cfg *config.Config, birdClient *bird.Client, sess *session.Session,
	msg bird.InboundMessage, preState, reason string, patientAsked bool,
) (taken, handoff *sm.StateResult) {
	// La foto de la orden y los candidatos de la duda que VALIDATE_OCR dejó para este turno (solo en
	// memoria): se sacan aquí para que no sobrevivan a la escalación, tome o no el caso el asistente.
	orderURL := sess.GetContext(sm.CtxAIAgentOrderURLTurn)
	candidates := sess.GetContext(sm.CtxAIAgentOrderCandidatesTurn)
	delete(sess.Context, sm.CtxAIAgentOrderURLTurn)
	delete(sess.Context, sm.CtxAIAgentOrderCandidatesTurn)
	if reason != sm.EscalationReasonCupsPossibleMisread {
		orderURL, candidates = "", ""
	}
	orderCtx := map[string]string{sm.CtxAIAgentOrderURL: orderURL, sm.CtxAIAgentOrderCandidates: candidates}
	agent := m.AIAgent()
	if agent == nil ||
		sess.GetContext(sm.CtxAIAgentHandoff) != "" ||
		sess.GetContext(sm.CtxAgentInputRejection) != "" ||
		sess.GetContext(sm.CtxRetakeWaitTurn) != "" ||
		sess.GetContext(sm.CtxAskedPersonTurn) != "" ||
		!isAIAgentOriginStep(preState) {
		return nil, nil
	}
	entry := sm.AIAgentEntry{Reason: reason, Step: preState, PatientAsked: patientAsked}
	if !agent.Offerable(ctx, sess, entry) {
		return nil, nil
	}
	choice, noAgents := askChoiceResult(ctx, birdClient, cfg, sess, msg, entry)
	if choice != nil {
		sm.DropPendingPreEscalation(ctx)
		return choice, nil
	}
	// Antes de Enter: su primer turno ya puede pedir leer_orden. Si el caso no se queda con el
	// asistente, las salidas borran las claves con las demás de la estancia (AIAgentFlowKeys).
	for k, v := range orderCtx {
		if v != "" {
			sess.SetContext(k, v)
		}
	}
	// Si hay asesores, para que el asistente no ofrezca lo que no hay (solo en este turno).
	switch {
	case aiAgentCaseQueued(ctx, birdClient, cfg, msg.Phone):
		sess.SetContext(sm.CtxAIAgentAgentsTurn, sm.AIAgentAgentsNextDay)
	case noAgents:
		sess.SetContext(sm.CtxAIAgentAgentsTurn, sm.AIAgentAgentsNone)
	case reason == sm.EscalationReasonSIAU && birdClient != nil:
		// La pregunta que hará el gate si el asistente lo pasa.
		available := agentsAvailable(birdClient, cfg, sess) && businessHoursOpen(cfg) //nolint:contextcheck // el cliente de mensajería no toma ctx (patrón existente: HasAvailableAgents)
		sess.SetContext(sm.CtxAIAgentAgentsTurn, map[bool]string{true: sm.AIAgentAgentsAvailable, false: sm.AIAgentAgentsNone}[available])
	}
	res := enterAIAgent(ctx, agent, sess, entry, msg)
	delete(sess.Context, sm.CtxAIAgentAgentsTurn)
	if res.NextState != sm.StateEscalateToAgent {
		sm.DropPendingPreEscalation(ctx)
		if res.NextState == sm.StateAIAgent {
			for k, v := range orderCtx {
				if v != "" {
					res.WithContext(k, v)
				}
			}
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
	sess.SetContext(sm.CtxAIAgentEnterHandoff, "1")
	return nil, res
}

// aiAgentCaseQueued dice si lo que el asistente pase AHORA a una persona queda en Néctar para el próximo día
// hábil: el horario lo encola y la apertura cabe en la ventana de 24 h de la conversación (si no, nadie podría
// contestarle; sin dato de la ventana, no). La usan el gate y la nota que recibe el asistente.
func aiAgentCaseQueued(ctx context.Context, birdClient *bird.Client, cfg *config.Config, phone string) bool {
	return nextBusinessDayQueue(cfg).queue &&
		openWithinWindow(ctx, birdClient, phone, queuedWaitEnd(cfg.Hours(), nowFunc()))
}

// enterAIAgent hace la entrada al asistente. Un fallo de Enter (o un resultado vacío) es un hand-off
// a una persona: nunca se queda el paciente sin respuesta.
func enterAIAgent(ctx context.Context, agent sm.AIAgent, sess *session.Session, entry sm.AIAgentEntry,
	msg bird.InboundMessage,
) *sm.StateResult {
	res, err := agent.Enter(ctx, sess, entry, msg)
	if err != nil || res == nil {
		slog.Error("ai agent enter failed, escalating to a person", "session_id", sess.ID, "error", err)
		res = sm.NewResult(sm.StateEscalateToAgent).
			WithContext(sm.CtxAIAgentHandoff, "1").
			WithEvent("ai_agent_unavailable", map[string]interface{}{"cause": "enter_error", "step": entry.Step})
	}
	return res
}

// ELECCIÓN AL PEDIR ASESOR (spec, «Pasar a una persona»): el paciente que pide una persona en
// Néctar, con el asistente activo y asesores disponibles, elige entre el asistente (ahora mismo) y
// esperar a una persona. Sin asesores entra directo al asistente. La pregunta vive en
// ESCALATION_RETAKE (RetakeKindAskChoice) y no es una escalación: no suma al tope.

// Payloads de la elección y de la opción del asistente en la retoma.
const (
	askAIAgent    = sm.AIAgentChoicePayloadAsk
	askPerson     = sm.AIAgentAskPersonPayload
	retakeAIAgent = sm.AIAgentChoicePayloadRetake
)

// Títulos de los botones (WhatsApp: máx. 20 caracteres). «Esperar a una persona» del spec tiene 21.
const (
	aiAgentButtonTitle  = "Asistente virtual"
	askPersonTitle      = "Esperar a un asesor"
	maxRetakeButtons    = 3
	askChoiceSlowNotice = "Un asesor puede tardar en responderte."
	askChoiceFreeNotice = "En este momento hay un asesor libre."
)

// patientChoiceReasons son los motivos en que el PACIENTE pidió una persona: la palabra «asesor»
// (o «agente» del menú posterior) y el botón «Hablar con agente» de la orden y de la orden de la EMG.
var patientChoiceReasons = map[string]bool{
	sm.EscalationReasonPatientAsked:     true,
	sm.EscalationReasonOCRAskedForAgent: true,
	sm.EscalationReasonEmgAskedForAgent: true,
}

// askChoiceResult es la elección del paciente que pidió una persona, o nil si debe entrar directo al
// asistente (sin asesores) o no aplica (no lo pidió el paciente, sesión de Bird). Si Néctar no
// contesta la disponibilidad se ofrece la elección: el paciente pidió una persona y la escalación de
// siempre vuelve a mirar el gate. noAgents = Néctar contestó que no hay asesores.
func askChoiceResult(ctx context.Context, birdClient *bird.Client, cfg *config.Config, sess *session.Session,
	msg bird.InboundMessage, entry sm.AIAgentEntry,
) (choice *sm.StateResult, noAgents bool) {
	if !entry.PatientAsked || !patientChoiceReasons[entry.Reason] || !session.IsNectarSession(msg.Phone) ||
		birdClient == nil {
		return nil, false
	}
	avail, err := birdClient.NectarAvailability(ctx, msg.Phone)
	if err != nil {
		slog.Warn("ai agent: no se pudo leer la disponibilidad; se ofrece la elección",
			"session_id", sess.ID, "error", err)
	} else if !avail.Available {
		return nil, true
	}
	// Availability contesta por el canal; el caso de medicamentos irá a su equipo, y el gate preguntará por él.
	if team := medicationTeam(cfg, sess); team != nil {
		if !birdClient.HasAvailableAgentsForTeam(msg.Phone, sess.ConversationID, team) { //nolint:contextcheck // el cliente de mensajería no toma ctx (patrón existente)
			return nil, true
		}
		avail.HasFreeCapacity = nil // «hay un asesor libre» sería de otro equipo
	}
	free := ""
	if avail.HasFreeCapacity != nil {
		free = strconv.FormatBool(*avail.HasFreeCapacity)
	}
	r := sm.NewResult(sm.StateEscalationRetake)
	r.Messages = append(r.Messages, askChoiceQuestion(avail.HasFreeCapacity))
	r.WithClearCtx(sm.RetakeKeys...).
		WithContext(sm.CtxRetakeKind, sm.RetakeKindAskChoice).
		WithContext(sm.CtxRetakeOrigin, entry.Step).
		WithContext(sm.CtxRetakeReason, entry.Reason).
		WithContext(sm.CtxRetakeAsked, "1").
		WithEvent("ai_agent_choice_offered", map[string]interface{}{"step": entry.Step, "free_capacity": free})
	return aiAgentEntryExit(r), false
}

// askChoiceQuestion arma la pregunta. has_free_capacity (Plan 63 de Néctar) solo cambia el aviso:
// sin el dato o en false, que un asesor puede tardar.
func askChoiceQuestion(freeCapacity *bool) *sm.ButtonMessage {
	notice := askChoiceSlowNotice
	if freeCapacity != nil && *freeCapacity {
		notice = askChoiceFreeNotice
	}
	return &sm.ButtonMessage{
		Text: "Nuestro asistente virtual puede ayudarte ahora mismo, o puedes esperar a un asesor. " +
			notice + "\n\n¿Qué prefieres?",
		Buttons: []sm.Button{
			{Text: aiAgentButtonTitle, Payload: askAIAgent},
			{Text: askPersonTitle, Payload: askPerson},
		},
	}
}

// retakeAIAgentEntry es la entrada al asistente desde la pregunta de retoma: el paso real donde se
// quedó el paciente (la retoma lo guarda; la cola vencida lo tiene en pre_escalation_state), el motivo
// y la marca del paciente de la escalación que nadie atendió.
func retakeAIAgentEntry(sess *session.Session) sm.AIAgentEntry {
	step := sess.GetContext(sm.CtxRetakeOrigin)
	if step == "" {
		step = sess.GetContext("pre_escalation_state")
	}
	return sm.AIAgentEntry{
		Reason:       sess.GetContext(sm.CtxRetakeReason),
		Step:         step,
		PatientAsked: sess.GetContext(sm.CtxRetakeAsked) == "1",
	}
}

// aiAgentOffersEntry dice si se le ofrece al paciente el asistente para esta entrada (retoma,
// «Hablar con agente»): lo admite y Néctar lo tiene encendido.
func aiAgentOffersEntry(ctx context.Context, m *sm.Machine, sess *session.Session, entry sm.AIAgentEntry) bool {
	agent := m.AIAgent()
	return agent != nil && isAIAgentOriginStep(entry.Step) && agent.Offerable(ctx, sess, entry)
}

// retakeEnterAIAgent lleva al asistente al paciente que lo eligió en la pregunta (retoma o elección).
// El motivo y la marca del paciente vuelven a la sesión: si el asistente después lo pasa a una
// persona, la escalación los necesita. Si Enter lo pasa a una persona en el acto, la escalación sigue
// en este mismo turno desde el paso real (la cadena de la máquina corre ESCALATE_TO_AGENT).
func retakeEnterAIAgent(ctx context.Context, m *sm.Machine, sess *session.Session, msg bird.InboundMessage) *sm.StateResult {
	entry := retakeAIAgentEntry(sess)
	kind := sess.GetContext(sm.CtxRetakeKind)
	caseCtx := map[string]string{}
	if entry.Reason != "" {
		caseCtx[sm.CtxEscalationReason] = entry.Reason
	}
	if entry.PatientAsked {
		caseCtx[sm.CtxPatientAskedForAgent] = "1"
	}
	// Esperó y nadie lo atendió: el asistente lo sabe, y la nota que tenía el asesor no se pierde.
	if kind == sm.RetakeKindUnattended {
		note := sess.GetContext(sm.CtxRetakeNote)
		caseCtx[sm.CtxAIAgentUnattended] = sm.UnattendedWaitOf(sess, note).Encode()
		if note != "" {
			caseCtx["escalation_note"] = note
		}
	}
	for k, v := range caseCtx {
		sess.SetContext(k, v)
	}
	res := enterAIAgent(ctx, m.AIAgent(), sess, entry, msg)
	switch res.NextState {
	case sm.StateAIAgent:
		res = aiAgentEntryExit(res).WithClearCtx(sm.RetakeKeys...)
	case sm.StateEscalateToAgent:
		delete(caseCtx, sm.CtxAIAgentUnattended) // era para el asistente
		res.WithClearCtx(sm.RetakeKeys...).
			WithContext(sm.CtxPreAutoState, entry.Step).
			WithContext(sm.CtxAIAgentHandoff, "1").
			WithContext(sm.CtxAIAgentEnterHandoff, "1")
	default:
		// El primer turno ya cerró (menú, una persona tomó la conversación): no queda escalación.
		return escalationExit(res).WithClearCtx(sm.RetakeKeys...).
			WithEvent("retake_ai_agent", map[string]interface{}{"kind": kind})
	}
	for k, v := range caseCtx {
		if _, set := res.UpdateCtx[k]; !set {
			res.WithContext(k, v)
		}
	}
	return res.WithEvent("retake_ai_agent", map[string]interface{}{"kind": kind})
}

// askPersonResult es «Esperar a un asesor»: la escalación de siempre desde el paso real, sin volver a
// ofrecerle el caso al asistente ni a la recuperación IA.
func askPersonResult(sess *session.Session) *sm.StateResult {
	entry := retakeAIAgentEntry(sess)
	step := entry.Step
	if step == "" {
		step = sm.StateMainMenu
	}
	r := sm.NewResult(sm.StateEscalateToAgent).
		WithText(sm.EscalationNoticeText).
		WithClearCtx(sm.RetakeKeys...).
		WithContext(sm.CtxPreAutoState, step).
		WithContext(sm.CtxAskedPersonTurn, "1").
		WithContext(sm.CtxPatientAskedForAgent, "1").
		WithEvent("ai_agent_choice_person", map[string]interface{}{"step": step})
	if entry.Reason != "" {
		r.WithContext(sm.CtxEscalationReason, entry.Reason)
	}
	return r
}

// aiAgentTakesAskedEscalation dice si la escalación que el paciente pide con un botón («Hablar con
// agente») la atendería el asistente: entonces no hace falta que haya asesores para escalar, porque
// sin ellos entra el asistente.
func aiAgentTakesAskedEscalation(ctx context.Context, m *sm.Machine, sess *session.Session, reason string) bool {
	return m != nil && session.IsNectarSession(sess.PhoneNumber) &&
		aiAgentOffersEntry(ctx, m, sess, sm.AIAgentEntry{Reason: reason, Step: sess.CurrentState, PatientAsked: true})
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
// propio asistente, la escalación ni la pregunta de retoma (volver a ella no lleva a ninguna parte).
func isAIAgentOriginStep(step string) bool {
	switch step {
	case "", sm.StateAIAgent, sm.StateEscalateToAgent, sm.StateEscalated, sm.StateEscalationRetake:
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
