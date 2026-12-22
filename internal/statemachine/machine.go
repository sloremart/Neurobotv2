package statemachine

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/session"
)

// StateHandler procesa un mensaje en un estado específico
type StateHandler func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*StateResult, error)

// Interceptor evalúa un mensaje antes de que llegue al handler.
// Retorna (result, true) si interceptó; (nil, false) si no.
type Interceptor func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*StateResult, bool)

// RecoveryCoordinator es la capa de recuperación asistida por IA (opcional, inyectable).
// La FSM la invoca en dos puntos (ver docs/RECUPERACION-IA.md §2.1):
//   - TryStart: antes de escalar a humano (primer disparo); retorna (result, true) si toma el
//     control en lugar de escalar, (nil, false) para escalar de verdad.
//   - Active/Handle: mientras el modo recuperación esté activo, procesa cada mensaje del paciente
//     (interceptor); Handle retorna (result, true) si lo atiende.
//
// nil = capa desactivada → comportamiento idéntico al actual.
type RecoveryCoordinator interface {
	Active(sess *session.Session) bool
	Handle(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*StateResult, bool)
	TryStart(ctx context.Context, sess *session.Session, msg bird.InboundMessage, blockedState string) (*StateResult, bool)
}

// Machine es el motor de la máquina de estados
type Machine struct {
	handlers     map[string]StateHandler
	interceptors []Interceptor
	// configs retiene la HandlerConfig declarativa por estado (validador puro, opciones,
	// metadatos de recuperación IA). La capa de recuperación la consulta para validar el
	// input sin re-correr Process. Solo se llena para estados registrados con RegisterWithConfig.
	configs map[string]HandlerConfig
	// recovery es la capa de recuperación asistida por IA (opcional). nil = desactivada.
	recovery RecoveryCoordinator
	// aiAgent es el asistente virtual con IA (ai_agent.go). nil = apagado.
	aiAgent AIAgent
	// preEscalationFlush, si está puesto, recibe los mensajes acumulados JUSTO ANTES de
	// encadenar a ESCALATE_TO_AGENT. Si devuelve true ya los envió y no se vuelven a mandar.
	// Existe por Néctar: tras el escalate la conversación pasa al agente y el bot ya no puede
	// escribirle al paciente, así que el aviso "te conecto con un asesor" tiene que salir
	// ANTES. En Bird no hace falta y el pool declina (false).
	preEscalationFlush PreEscalationFlush
	// businessHoursText es el horario de atención EN PALABRAS, en negrilla de WhatsApp, que nombra
	// el aviso de la orden recibida fuera de horario. Se PREGUNTA en cada aviso (el horario puede
	// cambiar sin redespliegue: Néctar). Sin cablear rige el horario de siempre.
	businessHoursText func() string
	openNow           func() bool
}

// defaultBusinessHoursEmphasized es el horario de siempre en negrilla: el texto que el aviso de
// la orden fuera de horario ha dicho siempre. Es igual a
// config.DefaultBusinessHours().DescribeEmphasized() (lo fija un test).
const defaultBusinessHoursEmphasized = "*Lunes a Viernes de 7:00 a.m. a 6:00 p.m.* y *Sábados de 7:00 a.m. a 12:00 m.*"

// SetBusinessHoursText cablea el horario vigente en palabras (con negrilla). "" = no hay horario
// que nombrar (cerrado toda la semana).
func (m *Machine) SetBusinessHoursText(f func() string) {
	m.businessHoursText = f
}

// SetOpenNow cablea si el centro está abierto en este momento. Sin cablear cuenta como cerrado.
func (m *Machine) SetOpenNow(f func() bool) {
	m.openNow = f
}

func (m *Machine) isOpenNow() bool {
	return m != nil && m.openNow != nil && m.openNow()
}

// businessHoursTextValue es el horario vigente en el instante del aviso.
func (m *Machine) businessHoursTextValue() string {
	if m == nil || m.businessHoursText == nil {
		return defaultBusinessHoursEmphasized
	}
	return m.businessHoursText()
}

// CtxEscalationNoticeFlushed marca, SOLO durante este turno, que los mensajes acumulados
// del caller (entre ellos su aviso al paciente) ya salieron en el pre-envío. Vive en memoria:
// se borra al terminar Process porque describe el turno, no la sesión.
const CtxEscalationNoticeFlushed = "_escalation_notice_flushed"

// CtxAgentResumeTurn marca, SOLO durante este turno, que el mensaje es el retorno sin dato de un
// agente de Néctar (`__resume__`): el paciente no escribió nada, así que el paso re-muestra su
// pregunta sin gastar un reintento ni escalar. Vive en memoria y Process la borra al terminar.
// Bird nunca la pone.
const CtxAgentResumeTurn = "_agent_resume_turn"

// PreEscalationFlush envía los mensajes pendientes antes de escalar. true = enviados.
type PreEscalationFlush func(ctx context.Context, sess *session.Session, messages []OutboundMessage) bool

// SetPreEscalationFlush inyecta el gancho (ver Machine.preEscalationFlush).
func (m *Machine) SetPreEscalationFlush(f PreEscalationFlush) { m.preEscalationFlush = f }

// SetRecoveryCoordinator inyecta la capa de recuperación IA (opcional). Se llama desde main
// después de construir la máquina. nil mantiene el comportamiento actual.
func (m *Machine) SetRecoveryCoordinator(rc RecoveryCoordinator) {
	m.recovery = rc
}

// Recovery devuelve la capa de recuperación IA (nil si no se configuró).
func (m *Machine) Recovery() RecoveryCoordinator {
	return m.recovery
}

// SetAIAgent inyecta el asistente virtual con IA (opcional). Se llama desde main después de
// construir la máquina. nil = apagado: el bot escala como siempre.
func (m *Machine) SetAIAgent(a AIAgent) { m.aiAgent = a }

// AIAgent devuelve el asistente virtual con IA (nil si está apagado).
func (m *Machine) AIAgent() AIAgent { return m.aiAgent }

// RegisterRecovery adjunta metadatos de recuperación IA a un estado registrado con Register (no con
// RegisterWithConfig). Hace merge sobre la config existente del estado, sin tocar su handler.
func (m *Machine) RegisterRecovery(state string, cfg HandlerConfig) {
	existing := m.configs[state]
	existing.AIRecovery = cfg.AIRecovery
	existing.AIInputHint = cfg.AIInputHint
	existing.AICarryKeys = cfg.AICarryKeys
	existing.AIDomainBlock = cfg.AIDomainBlock
	if cfg.TextValidate != nil {
		existing.TextValidate = cfg.TextValidate
	}
	if cfg.Options != nil {
		existing.Options = cfg.Options
	}
	m.configs[state] = existing
}

// NewMachine crea una nueva máquina de estados
func NewMachine() *Machine {
	return &Machine{
		handlers: make(map[string]StateHandler),
		configs:  make(map[string]HandlerConfig),
	}
}

// Register registra un handler para un estado
func (m *Machine) Register(state string, handler StateHandler) {
	m.handlers[state] = handler
}

// IsRegistered dice si el estado tiene handler. Lo usan las pruebas que cruzan destinos
// declarados (p. ej. el Target de un menú de retornos) contra la máquina real.
func (m *Machine) IsRegistered(state string) bool {
	_, ok := m.handlers[state]
	return ok
}

// Config devuelve la HandlerConfig declarativa de un estado, si fue registrado con
// RegisterWithConfig. ok=false si el estado no tiene config declarativa.
func (m *Machine) Config(state string) (HandlerConfig, bool) {
	cfg, ok := m.configs[state]
	return cfg, ok
}

// AddInterceptor agrega un interceptor global
func (m *Machine) AddInterceptor(interceptor Interceptor) {
	m.interceptors = append(m.interceptors, interceptor)
}

// Process ejecuta la máquina de estados para un mensaje entrante
func (m *Machine) Process(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*StateResult, error) {
	var result *StateResult

	// La marca del retorno del agente es del turno: no debe sobrevivir en la sesión en memoria
	// (tampoco si un handler falla).
	defer delete(sess.Context, CtxAgentResumeTurn)

	// 0. El título de un botón o de una fila de lista escrito vale como elegirlo (typed_reply.go).
	msg = typedReplyAsPostback(sess, msg)

	// 1. Ejecutar interceptores globales
	intercepted := false
	for _, interceptor := range m.interceptors {
		if r, ok := interceptor(ctx, sess, msg); ok {
			result = r
			intercepted = true
			break
		}
	}

	if !intercepted {
		// 2. Buscar handler para el estado actual
		handler, ok := m.handlers[sess.CurrentState]
		if !ok {
			return nil, fmt.Errorf("no handler registered for state: %s", sess.CurrentState)
		}

		// 3. Ejecutar handler
		prevState := sess.CurrentState
		var err error
		result, err = handler(ctx, sess, msg)
		if err != nil {
			return nil, fmt.Errorf("handler %s: %w", sess.CurrentState, err)
		}

		// Reset RetryCount when transitioning to a different state
		if result.NextState != prevState {
			sess.RetryCount = 0
		}
	}

	// La marca del pre-envío es del turno: no debe sobrevivir en la sesión en memoria.
	defer delete(sess.Context, CtxEscalationNoticeFlushed)

	// 4. Si el resultado lleva a un estado automático, ejecutarlo encadenado
	// Cycle guard: maxAutoChain pasos por vuelta (cada grupo de la orden, WithChainReset reinicia la
	// cuenta) y maxAutoChainTotal en el turno, contra un bucle de reinicios (M1 de la revisión final).
	const maxAutoChain = 20
	const maxAutoChainTotal = 200
	visited := make(map[string]bool)
	total := 0
	for i := 0; IsAutomatic(result.NextState) && result.NextState != sess.CurrentState; i++ {
		total++
		if i >= maxAutoChain || total > maxAutoChainTotal {
			slog.Error("auto-chain cycle guard triggered",
				"iterations", i, "total", total,
				"current_state", sess.CurrentState,
				"next_state", result.NextState,
			)
			break
		}
		if visited[result.NextState] {
			slog.Error("auto-chain cycle detected",
				"state", result.NextState,
				"visited", visited,
			)
			break
		}
		visited[result.NextState] = true

		slog.Debug("auto-chaining state",
			"from", sess.CurrentState,
			"to", result.NextState,
		)

		// Save previous state for auto-chained handlers (e.g., escalation needs origin state)
		sess.SetContext(CtxPreAutoState, sess.CurrentState)

		// Actualizar estado en session (para que el handler automático lo vea)
		sess.CurrentState = result.NextState

		autoHandler, ok := m.handlers[result.NextState]
		if !ok {
			break // No hay handler para ese estado, parar
		}

		// Preservar mensajes y eventos acumulados
		prevMessages := result.Messages
		handlerCtx := ctx
		var pending *pendingPreEscalation
		if result.NextState == StateEscalateToAgent && len(prevMessages) > 0 {
			switch {
			case m.recovery != nil || m.preEscalationFlush != nil:
				// El aviso espera a que el handler decida (pre_escalation.go, N19): sale por el
				// pre-envío solo DESPUÉS del gate de asesores, haya o no capa de IA (M2 de la
				// revisión final: sin IA salía antes y contradecía el «no hay asesores»).
				pending = &pendingPreEscalation{msgs: prevMessages, flush: m.preEscalationFlush}
				handlerCtx = withPendingPreEscalation(ctx, pending)
			default:
				// Sin gancho de pre-envío (Bird) el aviso viaja en el resultado; la espera solo sirve
				// para que un desvío lo quite (DivertPendingPreEscalation).
				pending = &pendingPreEscalation{msgs: prevMessages}
				handlerCtx = withPendingPreEscalation(ctx, pending)
			}
		}
		prevEvents := result.Events
		prevCtx := result.UpdateCtx
		prevClear := result.ClearCtx
		prevExpiry := result.ExtendExpiryUntil

		// Aplicar en memoria lo pendiente, en el MISMO orden que SaveState: primero el borrado (evita
		// que contexto del grupo anterior se filtre al siguiente grupo) y después lo que se pone, para
		// que una clave puesta y borrada a la vez quede puesta (revisión final I1: el grupo nuevo no
		// veía ocr_is_contrasted y se saltaba la TFG).
		for _, k := range prevClear {
			if k != "__all__" {
				delete(sess.Context, k)
			}
		}
		for k, v := range prevCtx {
			sess.SetContext(k, v)
		}

		autoResult, err := autoHandler(handlerCtx, sess, msg)
		if err != nil {
			return nil, fmt.Errorf("auto handler %s: %w", result.NextState, err)
		}
		// El aviso que la IA descartó o que ya salió por el pre-envío no se repite en el resultado.
		switch {
		case pending != nil && (pending.dropped || pending.flushed):
			prevMessages = nil
		case pending != nil && pending.diverted:
			prevMessages = WithoutConnectionNotice(prevMessages)
		}

		// Combinar resultados: mensajes previos + nuevos
		autoResult.Messages = append(prevMessages, autoResult.Messages...)
		autoResult.Events = append(prevEvents, autoResult.Events...)

		// Merge contexto (prev no sobreescribe auto). Tampoco vuelve una clave que el paso
		// automático BORRA: SaveState borra primero y escribe después, así que copiarla de prev
		// la dejaría viva — el borrado de auto es su decisión sobre esa clave, igual que su set.
		autoClears := make(map[string]bool, len(autoResult.ClearCtx))
		for _, k := range autoResult.ClearCtx {
			autoClears[k] = true
		}
		if len(prevCtx) > 0 {
			if autoResult.UpdateCtx == nil {
				autoResult.UpdateCtx = make(map[string]string, len(prevCtx))
			}
			for k, v := range prevCtx {
				if _, exists := autoResult.UpdateCtx[k]; !exists && !autoClears[k] {
					autoResult.UpdateCtx[k] = v
				}
			}
		}
		autoResult.ClearCtx = append(prevClear, autoResult.ClearCtx...)

		// El plazo de vencimiento SOBREVIVE al encadenado, y entre dos gana el MÁS LARGO. Lo
		// pide el paso que sabe por qué esta sesión tiene que durar más de lo normal (la
		// escalación encolada para el próximo día hábil); el paso automático siguiente —el
		// terminal ESCALATED, que no hace nada— lo perdería si aquí no se conservara.
		if prevExpiry.After(autoResult.ExtendExpiryUntil) {
			autoResult.ExtendExpiryUntil = prevExpiry
		}

		// Otra vuelta legítima (siguiente grupo de la orden): los mismos pasos se pueden repetir.
		if autoResult.ResetChainGuard {
			visited = make(map[string]bool)
			i = -1 // el for la deja en 0: la vuelta nueva tiene sus maxAutoChain pasos
			autoResult.ResetChainGuard = false
		}
		result = autoResult
	}

	rememberShownReplies(sess, result)
	return result, nil
}
