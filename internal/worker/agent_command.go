package worker

import (
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/nectar"
)

// AgentCommand represents a parsed /bot command from a human agent.
type AgentCommand struct {
	// ReturnValue es el token del menú de retornos que el agente eligió en Néctar
	// (conversacion_devuelta.return_value). Vacío = devolución sin decisión.
	ReturnValue string

	// ReturnV1 es el retorno del protocolo v1 (`{opcion, valores?}`), cuando el aviso lo trajo.
	// nil = el dialecto, que es lo que llega hasta que Néctar despliegue v1 — y lo que seguirá
	// llegando después, porque la aceptación dual no se apaga.
	//
	// Va JUNTO a ReturnValue y no en su lugar: un aviso puede traer las dos (manda ésta).
	ReturnV1 *nectar.V1Return

	// Reason es el motivo con que Néctar resolvió la conversación (conversacion_resuelta.motivo,
	// p. ej. "cola_vencida"; CloseReasonResolved si llegó sin motivo). Solo viaja con Action "close";
	// vacío = el cierre lo decidió el agente desde el menú de retornos (o un comando de Bird).
	Reason string

	// ResolvedBy y EscalatedBy son las etiquetas de quién cerró y quién escaló la atención
	// (conversacion_resuelta.actor / escalada_por, Plan 43: "agente:8", "bot", "sistema"; vacío = no
	// consta). Solo viajan con Action "close" de una resuelta.
	ResolvedBy  string
	EscalatedBy string

	// EventID es el event_id del aviso de Néctar que originó el comando (resuelta/devuelta): su
	// fila del WAL la cierra el worker al terminar el comando, como processMessage la de un
	// mensaje. Vacío = comando sin fila (Bird, no_show).
	EventID string
	// OccurredAt es el occurred_at del aviso de Néctar (cero si no vino o era ilegible). Un aviso
	// anterior a la escalación vigente es una copia tardía (replay) de uno ya aplicado y se ignora
	// (ver isStaleNectarNotice).
	OccurredAt time.Time

	Action string // "resume", "close", "info", "reset", "orden", "cups"
	State  string // Target state (optional, for resume)
	Data   string // Corrected data (optional, for resume with data / orden description)
	Phone  string // Patient phone number

	// ClearCtx son las claves de contexto que se borran al retomar: las de la opción del menú que
	// eligió el agente (ReturnOption.Clear) o las del campo cuyo dato se aceptó
	// (ReturnInput.Clear). Las borran handleAgentResume y handleAgentCups. Un comando de Bird no
	// las trae.
	ClearCtx []string
	// DataIsPostback hace que Data entre al flujo como postback además de como texto: es el Data
	// de una OPCIÓN del menú, la respuesta a un botón. Lo escrito por el agente y los comandos de
	// Bird viajan como texto.
	DataIsPostback bool
	// FreshTurn hace que la reanudación SIN dato viaje sin texto en vez de con `__resume__`: es
	// una opción que es una decisión nueva del agente (ReturnOption.FreshTurn), y una escalación
	// que el paso de destino necesite no la debe cortar el anti-bucle. Un comando de Bird no la
	// trae.
	FreshTurn bool

	// Source dice quién devolvió la conversación: vacío = una persona (Néctar o Bird);
	// SourceAIAgent = el asistente virtual con IA (devolver_al_bot), que entra por el mismo camino
	// de validación y despacho pero sin nada de lo que supone una persona (processAIAgentReturn).
	Source string
	// AIAgentTurns es CtxAIAgentTurns de la sesión cuando el asistente pidió la devolución (lo pone
	// el puerto ReturnToBot). Si al aplicarla el asistente ya hizo otro turno, la devolución es
	// vieja y se descarta.
	AIAgentTurns string
	// AIAgentConvID es la estancia (CtxAIAgentConvID) que la pidió. Si la sesión ya va en otra, la
	// devolución sobra: aplicarla sacaría al paciente de una conversación recién empezada.
	AIAgentConvID string
	// aiFirstLockMiss es el primer intento de una devolución del asistente que no consiguió el
	// candado del teléfono: acota sus reencolados (no tiene fila del WAL que la rescate).
	aiFirstLockMiss time.Time
}

// SourceAIAgent marca la devolución que pidió el asistente virtual con IA.
const SourceAIAgent = "ai_agent"

// ChosenOption es el TOKEN que el agente eligió, venga por donde venga: la `opcion` del retorno
// v1 si lo hay, y si no el `return_value` del dialecto. Existe para los sitios que preguntan por
// el token y nada más (hoy, el reconocimiento de la cola vencida en handleAgentResume), que si no
// tendrían que repetir la precedencia y acabarían discrepando.
//
// OJO: en el dialecto el mismo campo transporta también el DATO escrito (`bot_dato:`), así que
// esto no es «el token y solo el token».
func (c AgentCommand) ChosenOption() string {
	if c.ReturnV1 != nil && c.ReturnV1.Option != "" {
		return c.ReturnV1.Option
	}
	return c.ReturnValue
}

// ParseAgentCommand parses agent text into a structured command.
//
//	/bot                               → reset (restart from GREETING)
//	/bot resume                        → resume at pre_escalation_state
//	/bot resume ASK_DOCUMENT           → resume at ASK_DOCUMENT
//	/bot resume ASK_DOCUMENT 1234      → resume at ASK_DOCUMENT with data "1234"
//	/bot orden Resonancia ...          → extract CUPS from text description via AI
//	/bot cups 883141 930810            → inject CUPS codes directly (qty 1 each)
//	/bot cups 883141:2 930810:1        → inject CUPS codes with quantities
//	/bot cerrar                        → close session
//	/bot info                          → show session summary
func ParseAgentCommand(text string) AgentCommand {
	parts := strings.Fields(text)
	if len(parts) < 2 {
		// Just "/bot" → reset
		return AgentCommand{Action: "reset"}
	}

	switch strings.ToLower(parts[1]) {
	case "resume":
		cmd := AgentCommand{Action: "resume"}
		if len(parts) >= 3 {
			cmd.State = strings.ToUpper(parts[2])
		}
		if len(parts) >= 4 {
			// Everything after the state is the data
			cmd.Data = strings.Join(parts[3:], " ")
		}
		return cmd
	case "orden":
		cmd := AgentCommand{Action: "orden"}
		if len(parts) >= 3 {
			cmd.Data = strings.Join(parts[2:], " ")
		}
		return cmd
	case "cups":
		cmd := AgentCommand{Action: "cups"}
		if len(parts) >= 3 {
			cmd.Data = strings.Join(parts[2:], " ")
		}
		return cmd
	case "cerrar":
		return AgentCommand{Action: "close"}
	case "info":
		return AgentCommand{Action: "info"}
	default:
		return AgentCommand{Action: "reset"}
	}
}

// CloseReasonResolved es el motivo CENTINELA con que el manejador de avisos despacha un
// conversacion_resuelta que llegó SIN motivo. Toda resolución de Néctar —con motivo o sin él—
// viaja así con Reason no vacío, y el worker sabe que la conversación ya no es del bot: no se
// despide ni cierra (los dos envíos morirían en 404). Reason vacío queda solo para el «cerrar»
// del menú de retornos, donde la conversación volvió al bot y la despedida sí le toca a él.
const CloseReasonResolved = "resuelta"

// CloseReasonQueueExpired es el motivo de conversacion_resuelta para la cola vencida
// (Plan 43: declarado, hoy no se emite; la cola vencida real llega como devuelta). Si llega, el
// cierre cuenta como «el asesor no contestó» (CompleteAsNoShow).
const CloseReasonQueueExpired = "cola_vencida"
