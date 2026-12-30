package session

import (
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/utils"
)

const (
	StatusActive    = "active"
	StatusCompleted = "completed"
	StatusAbandoned = "abandoned"
	StatusEscalated = "escalated"
)

type Session struct {
	ID             string
	PhoneNumber    string
	CurrentState   string
	Status         string // active, completed, abandoned, escalated
	MenuOption     string
	PatientID      string
	PatientDoc     string
	PatientName    string
	PatientAge     int
	PatientGender  string
	PatientEntity  string
	RetryCount     int
	ConversationID string
	// ContactIdentifier es el contacto de la conversación de Néctar tal como lo da Néctar (E.164
	// sin «+», o el BSUID si el número es oculto). Vacío en Bird. Ver ContactPhoneOf.
	ContactIdentifier string
	EscalatedAt       *time.Time // When escalated to agent
	EscalatedTeam     string     // Bird team ID assigned
	AgentID           string     // Bird agent asignado al escalar (SLA por agente)
	AgentName         string     // Nombre del agente asignado (displayName de Bird)
	ResumedAt         *time.Time // When agent returned to bot
	LastActivity      time.Time
	ExpiresAt         time.Time
	CreatedAt         time.Time

	// NectarLine es la línea de Néctar de la conversación («main» o «legacy»); vacía = principal o Bird.
	NectarLine string

	// Context se carga lazy desde session_context
	Context map[string]string
}

// GetContext obtiene un valor del contexto en memoria
func (s *Session) GetContext(key string) string {
	if s.Context == nil {
		return ""
	}
	return s.Context[key]
}

// SetContext establece un valor en el contexto en memoria
func (s *Session) SetContext(key, value string) {
	if s.Context == nil {
		s.Context = make(map[string]string)
	}
	s.Context[key] = value
}

// InactiveSession is a lightweight struct for inactivity checking.
type InactiveSession struct {
	ID             string
	PhoneNumber    string
	ConversationID string
	CurrentState   string // estado actual — decide si el recordatorio de inactividad vale el envío
	LastActivity   time.Time
	Reminders      int    // number of inactivity reminders already sent
	CupsCode       string // session_context cups_code (CUPS en curso), para el evento de cierre
	OCRCupsJSON    string // session_context ocr_cups_json (orden leída), para el evento de cierre
	AIAgentConvID  string // session_context ai_agent_conv_id (bitácora del asistente abierta), para cerrarla
}

// ExpiredEscalatedSession holds minimal data for closing expired escalated sessions.
type ExpiredEscalatedSession struct {
	ID             string
	PhoneNumber    string
	ConversationID string
}

// EscalatedSession holds the activity timestamps needed to decide, per escalated chat,
// whether to close it (patient went silent) or remind the agent (agent hasn't replied).
type EscalatedSession struct {
	ID             string
	PhoneNumber    string
	ConversationID string
	LastPatientMsg time.Time  // last inbound from the patient
	LastAgentMsg   *time.Time // last reply from the agent (nil = agent never replied)
	RemindersSent  int        // agent reminders already sent in this waiting window
	EscalatedAt    time.Time  // when THIS escalation happened (anchors the no-show clock; zero = legacy row)
	// QueuedForNextDay dice si esta escalación quedó ENCOLADA para que una persona la atienda
	// el próximo día hábil (la marca la pondrá el handler de escalación; aquí llega leída del
	// session_context). Al paciente se le dijo que lo atienden mañana, así que su silencio de
	// esta noche no es abandono.
	QueuedForNextDay bool
}

// EscalationQueuedForNextDayKey es la clave de session_context que marca una escalación
// encolada para el próximo día hábil. El repo la lee por SQL para llenar QueuedForNextDay.
//
// El literal se escribe a mano porque este paquete no puede importar statemachine (crearía
// ciclo); el test TestEscalationQueuedForNextDayKey_MatchStateMachine lo mantiene sincronizado
// con statemachine.CtxEscalationNextDay.
const EscalationQueuedForNextDayKey = "escalacion_proximo_dia"

// escalationExempt dice si una escalación debe sobrevivir al checker (ni cierre por silencio ni
// no-show): quedó encolada para el próximo día hábil y esa espera aún no termina. La exención
// caduca en la próxima apertura del horario (nextOpen aplicado a EscalatedAt); sin horario
// cableado o sin escalated_at no hay con qué calcular el fin y no caduca, que es el lado seguro
// (cerrarle el chat a quien espera a una persona es peor que dejarlo esperando).
func escalationExempt(s EscalatedSession, now time.Time, nextOpen func(time.Time) time.Time) bool {
	return s.QueuedForNextDay && (nextOpen == nil || s.EscalatedAt.IsZero() || now.Before(nextOpen(s.EscalatedAt)))
}

// CtxContactIdentifier es la clave de contexto donde viaja ContactIdentifier (statemachine la
// reexporta como CtxContactIdentifier). Se repite aquí porque este paquete no importa statemachine.
const CtxContactIdentifier = "contact_identifier"

// Claves de contexto del flujo «Resultados de estudios» (datos personales del paciente). Viven aquí
// y no en statemachine/handlers porque el cierre por inactividad también las borra y este paquete
// no puede importar a statemachine (ciclo).
const (
	CtxResultsDocType       = "results_doc_type"
	CtxResultsDoc           = "results_doc"
	CtxResultsDocHash       = "results_doc_hash"
	CtxResultsFirstName     = "results_first_name"
	CtxResultsFirstSurname  = "results_first_surname"
	CtxResultsSecondName    = "results_second_name"
	CtxResultsSecondSurname = "results_second_surname"
	CtxResultsStudies       = "results_studies"
	CtxResultsChoice        = "results_choice"
)

// ResultsFlowKeys son todas las claves del flujo de resultados: se borran al salir de él, al
// escalar y al cerrar la sesión.
var ResultsFlowKeys = []string{
	CtxResultsDocType, CtxResultsDoc, CtxResultsDocHash,
	CtxResultsFirstName, CtxResultsFirstSurname, CtxResultsSecondName, CtxResultsSecondSurname,
	CtxResultsStudies, CtxResultsChoice,
}

// Claves del asistente virtual con IA. Viven aquí porque el cierre por inactividad las borra y
// session no puede importar a statemachine (ciclo); statemachine las re-exporta (ai_agent.go).
const (
	CtxAIAgentEntries    = "ai_agent_entries"
	CtxAIAgentReason     = "ai_agent_reason"
	CtxAIAgentStep       = "ai_agent_step"
	CtxAIAgentTranscript = "ai_agent_transcript"
	CtxAIAgentStartedAt  = "ai_agent_started_at"
	CtxAIAgentTurns      = "ai_agent_turns"
	// CtxAIAgentLastTurnAt es la hora (RFC 3339) de la última respuesta del asistente en la estancia.
	CtxAIAgentLastTurnAt = "ai_agent_last_turn_at"
	CtxAIAgentConvID     = "ai_agent_conv_id"
	CtxAIAgentOrderURL   = "ai_agent_order_url"
	// CtxAIAgentOrderCandidates son los códigos candidatos (JSON, lista de cadenas) de la duda de
	// lectura de la orden que dejó VALIDATE_OCR: leer_orden solo decide uno de ellos.
	CtxAIAgentOrderCandidates = "ai_agent_order_candidates"
	CtxAIAgentHandoff         = "ai_agent_handoff"
	// CtxAIAgentNote es la nota de la duda de la orden (la «escalation_note» de VALIDATE_OCR) que el
	// asistente copia al entrar, solo en los motivos de orden, para seguir viéndola en sus turnos.
	CtxAIAgentNote = "ai_agent_note"
	// CtxAIAgentReturnRejected es el motivo por el que el worker no aceptó la última devolución del
	// asistente (devolver_al_bot); el asistente lo lee como nota del sistema y lo borra.
	CtxAIAgentReturnRejected = "ai_agent_return_rejected"
	// CtxAIAgentReturnRejections cuenta las devoluciones rechazadas en la estancia.
	CtxAIAgentReturnRejections = "ai_agent_return_rejections"
	// CtxAIAgentReturnMessage es la frase para el paciente de la devolución pedida (JSON con su opción): la
	// envía el worker al aplicarla.
	CtxAIAgentReturnMessage = "ai_agent_return_message"
	// CtxAIAgentUnpresented ("1") dice que al paciente aún no le llegó la presentación del asistente: su primer
	// turno fue una devolución al bot, que pudo no aplicarse.
	CtxAIAgentUnpresented = "ai_agent_unpresented"
	// CtxAIAgentHandoffTalk es lo hablado en la estancia que acaba de pasar a una persona (resumen y últimos
	// mensajes, JSON): vive hasta que la escalación decide en ese mismo turno.
	CtxAIAgentHandoffTalk = "ai_agent_handoff_talk"
	// CtxAIAgentPriorHandoff es ese mismo dato cuando no había asesores y nadie tomó el caso: si el paciente
	// vuelve al asistente en la sesión, el modelo sabe qué se habló.
	CtxAIAgentPriorHandoff = "ai_agent_prior_handoff"
	// CtxOrderReading es el resultado de la última lectura de la orden que no sirvió y cuántas seguidas
	// dieron ese resultado con el mismo contenido (statemachine.OrderReading, JSON).
	CtxOrderReading = "order_reading"
	// CtxMedicationResult es por qué el paciente no pudo seguir por la opción de medicamentos.
	CtxMedicationResult = "medication_result"
	// CtxAIAgentPresented ("1") dice que al paciente ya le llegó la presentación del asistente.
	CtxAIAgentPresented = "ai_agent_presented"
	// CtxMenuUnread es lo último que el paciente escribió en un menú y el menú no entendió: el asistente lo ve al
	// entrar desde ese menú (el botón que pulsa después no dice qué necesita).
	CtxMenuUnread = "menu_unread"
	// CtxAIAgentUnattended es la espera por un asesor que no llegó, para la estancia que la sigue (statemachine.UnattendedWait, JSON).
	CtxAIAgentUnattended = "ai_agent_unattended"
)

// AIAgentMemoryKeys es lo que el asistente recuerda entre estancias de la misma sesión. Se borra cuando
// una persona atiende el caso, si el paciente resulta ser otro (documento) y al terminar la sesión: lleva
// texto del paciente.
var AIAgentMemoryKeys = []string{CtxAIAgentPriorHandoff, CtxOrderReading, CtxMedicationResult, CtxAIAgentPresented, CtxMenuUnread}

// AIAgentFlowKeys son las claves de una estancia en el asistente: todas menos CtxAIAgentEntries
// (el contador que limita las entradas). Se borran al salir de AI_AGENT y al cerrar la sesión.
var AIAgentFlowKeys = []string{
	CtxAIAgentReason, CtxAIAgentStep, CtxAIAgentTranscript, CtxAIAgentStartedAt, CtxAIAgentTurns,
	CtxAIAgentConvID, CtxAIAgentOrderURL, CtxAIAgentOrderCandidates, CtxAIAgentHandoff, CtxAIAgentReturnRejected,
	CtxAIAgentReturnRejections, CtxAIAgentNote, CtxAIAgentLastTurnAt, CtxAIAgentHandoffTalk,
	CtxAIAgentReturnMessage, CtxAIAgentUnpresented, CtxAIAgentUnattended,
}

// ContactPhoneOf devuelve el teléfono del paciente de una sesión de Néctar en la forma de
// utils.ParseColombianPhone («+57…»), o "" si el contacto es un BSUID, está oculto o no se conoce.
//
// Solo un identificador de puros dígitos es un teléfono: un BSUID puede llevar dígitos dentro
// («CO.3001112233») y ParseColombianPhone, que limpia todo lo que no es dígito, lo tomaría por uno.
func ContactPhoneOf(s *Session) string {
	if s == nil {
		return ""
	}
	id := s.ContactIdentifier
	if id == "" {
		id = s.GetContext(CtxContactIdentifier)
	}
	digits := strings.TrimPrefix(id, "+")
	if digits == "" || strings.Trim(digits, "0123456789") != "" {
		return ""
	}
	return utils.ParseColombianPhone(digits)
}

// IsNectarSession dice si la sesión viene de Néctar: su clave ocupa el sitio del teléfono y
// lleva el prefijo "nectar:" (un id de conversación numérico pelado no cuenta).
func IsNectarSession(phone string) bool { return strings.HasPrefix(phone, "nectar:") }
