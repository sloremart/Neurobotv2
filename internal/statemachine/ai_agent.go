package statemachine

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/session"
)

// ASISTENTE VIRTUAL CON IA (spec docs/superpowers/specs/2026-12-15-agente-ia-escalacion-design.md).
//
// Contrato entre la máquina y el asistente: la máquina define la interfaz y el estado AI_AGENT; el
// asistente vive en otro paquete (internal/aiagent) y se inyecta con SetAIAgent, como la capa de
// recuperación IA. nil = apagado: el bot se comporta como siempre.

// AIAgentEntry describe la escalación que el asistente atendería en lugar de un asesor.
type AIAgentEntry struct {
	// Reason es el motivo interno de la escalación (CtxEscalationReason).
	Reason string
	// Step es el paso del bot donde se quedó el paciente (al que vuelve la devolución).
	Step string
	// PatientAsked dice que el paciente pidió la persona (CtxPatientAskedForAgent).
	PatientAsked bool
}

// Payloads de los botones con que el paciente elige al asistente: «Asistente virtual» en la elección
// al pedir asesor y en la pregunta de retoma. Viven aquí porque el asistente los traduce para el
// modelo (el id interno del botón no es texto del paciente).
const (
	AIAgentChoicePayloadAsk    = "ask_ai_agent"
	AIAgentChoicePayloadRetake = "retake_ai_agent"
	// AIAgentAskPersonPayload es «Esperar a un asesor» de la elección al pedir asesor.
	AIAgentAskPersonPayload = "ask_person"
	// RetakeMenuPayload es «Menú principal» de la pregunta de retoma. Un botón viejo de esas preguntas
	// puede llegar ya dentro del asistente: lo reconoce en vez de pasarle el id al modelo.
	RetakeMenuPayload = "retake_menu"
	// EscalateAgentPayload es «Hablar con agente» de los pasos de la orden.
	EscalateAgentPayload = "escalate_agent"
)

// AIAgent es el asistente virtual con IA.
type AIAgent interface {
	// Admits decide sin efectos: activo, Néctar, motivo elegible, < 2 entradas en Step, < máx. por
	// sesión, cupo mensual.
	Admits(ctx context.Context, sess *session.Session, e AIAgentEntry) bool
	// Offerable decide si se le OFRECE el caso (entrada, botón «Asistente virtual», elección al pedir
	// asesor, «Hablar con agente» sin asesores): Admits y, además, el asistente encendido en Néctar para
	// la entidad (`assistant_enabled`, una lectura de GET …/state). Sin eso, el paciente ve lo de hoy.
	Offerable(ctx context.Context, sess *session.Session, e AIAgentEntry) bool
	// Enter toma la conversación en lugar del asesor y hace el primer turno.
	Enter(ctx context.Context, sess *session.Session, e AIAgentEntry, msg bird.InboundMessage) (*StateResult, error)
	// Turn atiende un mensaje del paciente en AI_AGENT.
	Turn(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*StateResult, error)
}

// Claves de contexto del asistente (definidas en session: el cierre por inactividad las borra).
const (
	// CtxAIAgentEntries cuenta las entradas al asistente en la sesión, por paso y en total:
	// JSON {"<paso>":n,...,"_total":n}. NO se borra al salir: es lo que limita las entradas.
	CtxAIAgentEntries = session.CtxAIAgentEntries
	// CtxAIAgentReason es el motivo de la escalación que el asistente atiende.
	CtxAIAgentReason = session.CtxAIAgentReason
	// CtxAIAgentStep es el paso del bot donde se quedó el paciente al entrar.
	CtxAIAgentStep = session.CtxAIAgentStep
	// EventAIAgentReturnRequested marca el turno en que el asistente pidió devolver al bot: la sesión
	// sigue en AI_AGENT hasta que el worker aplica la devolución.
	EventAIAgentReturnRequested = "ai_agent_return_requested"
	// CtxAIAgentTranscript es la transcripción de la conversación con el asistente (JSON).
	CtxAIAgentTranscript = session.CtxAIAgentTranscript
	// CtxAIAgentStartedAt es la hora de entrada (RFC 3339), para el tope de minutos.
	CtxAIAgentStartedAt = session.CtxAIAgentStartedAt
	// CtxAIAgentTurns cuenta los turnos del asistente, para su tope.
	CtxAIAgentTurns = session.CtxAIAgentTurns
	// CtxAIAgentLastTurnAt es la hora de la última respuesta del asistente: tras un silencio más
	// largo que el tope de minutos, el reloj del tope arranca de nuevo.
	CtxAIAgentLastTurnAt = session.CtxAIAgentLastTurnAt
	// CtxAIAgentConvID es el id de la fila de ai_agent_conversations de esta entrada.
	CtxAIAgentConvID = session.CtxAIAgentConvID
	// CtxAIAgentOrderURL es la orden que el asistente puede releer en los motivos de orden.
	CtxAIAgentOrderURL = session.CtxAIAgentOrderURL
	// CtxAIAgentOrderURLTurn lleva, SOLO en memoria y solo en el turno, la foto de la orden de
	// VALIDATE_OCR cuando escala por posible mala lectura: la cadena borra ocr_order_url antes de la
	// escalación, que la copia a CtxAIAgentOrderURL únicamente si el asistente toma el caso. Nunca
	// va en UpdateCtx.
	CtxAIAgentOrderURLTurn = "_ai_agent_order_url_turn"
	// CtxAIAgentOrderCandidates son los códigos candidatos de la duda de lectura (JSON, lista de
	// cadenas), entre los que leer_orden puede decidir. CtxAIAgentOrderCandidatesTurn los lleva SOLO en
	// memoria y en el turno, como CtxAIAgentOrderURLTurn: la escalación los copia únicamente si el
	// asistente toma el caso. Nunca va en UpdateCtx.
	CtxAIAgentOrderCandidates     = session.CtxAIAgentOrderCandidates
	CtxAIAgentOrderCandidatesTurn = "_ai_agent_order_candidates_turn"
	// CtxAIAgentHandoff ("1") marca que el asistente pasó el caso a una persona: la escalación que
	// sigue no vuelve a ofrecerle el caso al asistente. La escalación la borra en su salida.
	CtxAIAgentHandoff = session.CtxAIAgentHandoff
	// CtxAIAgentNote es la nota de la duda de la orden que el asistente ve (solo motivos de orden).
	CtxAIAgentNote = session.CtxAIAgentNote
	// CtxAIAgentReturnRejected es el motivo por el que el worker no aceptó la última devolución del
	// asistente; CtxAIAgentReturnRejections, cuántas rechazó en la estancia.
	CtxAIAgentReturnRejected   = session.CtxAIAgentReturnRejected
	CtxAIAgentReturnRejections = session.CtxAIAgentReturnRejections
	// CtxAIAgentReturnMessage es la frase para el paciente de la devolución pedida (WithAIAgentReturnMessage).
	CtxAIAgentReturnMessage = session.CtxAIAgentReturnMessage
	// CtxAIAgentUnpresented dice que al paciente aún no le llegó la presentación del asistente.
	CtxAIAgentUnpresented = session.CtxAIAgentUnpresented
	// CtxAIAgentHandoffTalk lleva lo hablado en la estancia hasta que la escalación decide; CtxAIAgentPriorHandoff
	// lo conserva cuando no había asesores, para la estancia siguiente.
	CtxAIAgentHandoffTalk  = session.CtxAIAgentHandoffTalk
	CtxAIAgentPriorHandoff = session.CtxAIAgentPriorHandoff
	CtxAIAgentUnattended   = session.CtxAIAgentUnattended // unattended_wait.go
	// CtxAIAgentAgentsTurn dice, SOLO en memoria y en el turno de entrada, si hay asesores (uno de
	// los AIAgentAgents*; vacía = no se sabe). Nunca va en UpdateCtx.
	CtxAIAgentAgentsTurn = "_ai_agent_agents_turn"
	// CtxMedicationResult es por qué el paciente no pudo seguir por la opción de medicamentos en esta
	// sesión (uno de los Medication*).
	CtxMedicationResult = session.CtxMedicationResult
	// CtxMedicationCase ("1") dice que el paciente, ya identificado, está en el trámite de medicamentos (lo eligió en
	// el menú, su orden es de una aplicación o busca cupo para una): si hay que pasarlo a una persona, va siempre al
	// equipo de medicamentos. Mientras se identifica o se registra no está puesta. A diferencia de medication_flow,
	// sigue al volver al menú sin medicamento.
	CtxMedicationCase       = "medication_case"
	CtxAIAgentPresented     = session.CtxAIAgentPresented // el paciente ya leyó la presentación
	CtxMenuUnread           = session.CtxMenuUnread       // lo que un menú no entendió
	MedicationNotListed     = "no_en_listado"
	MedicationNotAuthorized = "sin_autorizacion"
	MedicationNotCovered    = "entidad_sin_servicio"
	// CtxOrderReading es la última lectura de la orden que no sirvió (order_reading.go).
	CtxOrderReading = session.CtxOrderReading
)

// Valores de CtxAIAgentAgentsTurn.
const (
	AIAgentAgentsAvailable = "1"
	AIAgentAgentsNone      = "0"
	// AIAgentAgentsNextDay: no hay quien lo atienda ahora, pero la escalación lo encola para el próximo día hábil.
	AIAgentAgentsNextDay = "next_day"
)

// AIAgentReturnRejectedText es el texto del mensaje virtual con que el worker le entrega al
// asistente una devolución rechazada (el motivo va en CtxAIAgentReturnRejected): el asistente
// responde en el acto, porque el paciente no escribió nada y nadie más movería la conversación.
const AIAgentReturnRejectedText = "__ai_return_rejected__"

// AIAgentReturnRejectedIDPrefix y AIAgentDisabledIDPrefix son los prefijos del id de esos mensajes
// virtuales: el asistente solo los atiende como avisos con el id del worker (un paciente que escribe
// el texto literal es un mensaje más).
const (
	AIAgentReturnRejectedIDPrefix = "ai-return-rejected-"
	AIAgentDisabledIDPrefix       = "virtual-ai-off-"
)

// AIAgentDisabledText y AIAgentDisabledEntryText son los textos del mensaje virtual con que el worker
// le avisa al asistente que Néctar rechazó su texto firmado (409 assistant_disabled: no salió), a
// mitad de la estancia o en el turno de entrada. El asistente decide la salida en el acto.
const (
	AIAgentDisabledText      = "__ai_disabled__"
	AIAgentDisabledEntryText = "__ai_disabled_entry__"
)

// AIAgentNotMineText es el aviso virtual (mismo prefijo AIAgentDisabledIDPrefix) con que el worker le
// dice al asistente que Néctar respondió 404 a su texto firmado: la conversación ya no es del bot
// (una persona la tomó) y el asistente la suelta en el acto.
const AIAgentNotMineText = "__ai_not_mine__"

// aiAgentEntriesTotal es la clave del total dentro de CtxAIAgentEntries.
const aiAgentEntriesTotal = "_total"

// aiAgentReturnMessage es la frase de una devolución con la opción a la que pertenece.
type aiAgentReturnMessage struct {
	Option string `json:"option"`
	Intro  string `json:"intro,omitempty"`
	Text   string `json:"text"`
}

// WithAIAgentReturnMessage deja en el resultado la frase para el paciente de una devolución al bot. No sale
// en este turno: el worker la envía al aplicar la devolución, así una que se descarta (el paciente escribió
// entretanto) o que el paso rechaza no deja una promesa sin cumplir. Vacía = sin frase. intro es la presentación, si
// el paciente aún no la leyó.
func (r *StateResult) WithAIAgentReturnMessage(option, intro, text string) *StateResult {
	if text == "" {
		return r.WithClearCtx(CtxAIAgentReturnMessage)
	}
	data, err := json.Marshal(aiAgentReturnMessage{Option: option, Intro: intro, Text: text})
	if err != nil {
		return r
	}
	return r.WithContext(CtxAIAgentReturnMessage, string(data))
}

// AIAgentReturnMessage es la frase firmada pendiente de la devolución con esa opción, o nil.
func AIAgentReturnMessage(sess *session.Session, option string) *TextMessage {
	var m aiAgentReturnMessage
	if json.Unmarshal([]byte(sess.GetContext(CtxAIAgentReturnMessage)), &m) != nil || m.Option != option || m.Text == "" {
		return nil
	}
	msg := &TextMessage{Text: m.Text, Author: AuthorAssistant}
	if m.Intro != "" {
		msg.Text, msg.UnsignedText, msg.Presents = m.Intro+"\n\n"+m.Text, m.Text, true
	}
	return msg
}

// AIAgentFlowKeys son las claves de una estancia en el asistente: todas menos CtxAIAgentEntries.
// Se borran al salir de AI_AGENT.
func AIAgentFlowKeys() []string {
	return slices.Clone(session.AIAgentFlowKeys)
}

// AIAgentEntryCount devuelve las entradas al asistente en `step` y en total. Sin registro o con un
// JSON roto, (0, 0).
func AIAgentEntryCount(sess *session.Session, step string) (inStep, total int) {
	raw := sess.GetContext(CtxAIAgentEntries)
	if raw == "" {
		return 0, 0
	}
	var counts map[string]int
	if err := json.Unmarshal([]byte(raw), &counts); err != nil {
		return 0, 0
	}
	return counts[step], counts[aiAgentEntriesTotal]
}

// AIAgentInterceptor entrega al asistente cada mensaje de una sesión en AI_AGENT y corta la cadena:
// ni las palabras de escalación, ni «ayuda», ni «menú», ni la recuperación IA lo ven (el asistente
// las atiende). Va después de EscalationCapInterceptor y de UnsupportedMessageInterceptor (un audio
// recibe un aviso sin gastar turno) y antes del de imágenes fuera de contexto (la foto llega al asistente).
//
// Si el asistente no está (apagado tras un reinicio) o su turno falla, la sesión no se queda
// atascada: escala a una persona como se habría escalado sin el asistente.
func AIAgentInterceptor(m *Machine) Interceptor {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*StateResult, bool) {
		if sess.CurrentState != StateAIAgent {
			return nil, false
		}
		cause := "agent_off"
		if agent := m.AIAgent(); agent != nil {
			result, err := agent.Turn(ctx, sess, msg)
			if err == nil && result != nil {
				return result, true
			}
			cause = "turn_error"
			slog.Error("ai agent turn failed, escalating to a person",
				"session_id", sess.ID, "error", err)
		}
		return aiAgentFallbackEscalation(sess, cause), true
	}
}

// aiAgentFallbackEscalation escala a una persona una sesión que estaba en AI_AGENT sin asistente
// que la atienda, con el motivo guardado al entrar.
func aiAgentFallbackEscalation(sess *session.Session, cause string) *StateResult {
	reason := sess.GetContext(CtxAIAgentReason)
	step := sess.GetContext(CtxAIAgentStep)
	if step == "" || step == StateAIAgent {
		// Sin paso de origen el retorno del asesor no tiene adónde volver: el menú principal.
		step = StateMainMenu
	}
	// El encadenado guarda sess.CurrentState como paso de origen (CtxPreAutoState) y la escalación lo
	// copia a pre_escalation_state: con el paso real, el retorno del asesor vuelve ahí y no a AI_AGENT.
	// Solo dura en memoria: el encadenado pone enseguida ESCALATE_TO_AGENT.
	sess.CurrentState = step
	sess.RetryCount = 0

	observability.Emit(observability.TraceSession(sess.ID), "asistente", "handed_to_person",
		observability.EmitOpts{Phone: sess.PhoneNumber, Reason: cause})

	result := NewResult(StateEscalateToAgent).
		WithText(EscalationNoticeText).
		WithClearCtx(AIAgentFlowKeys()...).
		// Puesta y borrada a la vez queda puesta (SaveState borra primero): la escalación que sigue
		// sabe que viene del asistente y no se lo vuelve a ofrecer ni intenta la recuperación IA.
		WithContext(CtxAIAgentHandoff, "1").
		WithEvent("ai_agent_unavailable", map[string]interface{}{
			"cause": cause,
			"step":  step,
		})
	if reason != "" {
		result.WithContext(CtxEscalationReason, reason)
	}
	if reason == EscalationReasonPatientAsked {
		result.WithContext(CtxPatientAskedForAgent, "1")
	}
	return result
}
