package handlers

import (
	"context"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// ESCALATION_RETAKE: el paciente elige qué hacer cuando ningún asesor lo atiende (diseño
// docs/superpowers/specs/2026-12-14-escalacion-retoma-design.md). Se llega por dos caminos: no
// había asesores conectados al escalar (escalateHandler) o nadie tomó el caso a tiempo (el worker,
// con la cola vencida de Néctar o el no-show de Bird).

// Payloads de los botones de la pregunta.
const (
	retakeRetry = "retake_retry"
	retakeWait  = "retake_wait"
	retakeMenu  = sm.RetakeMenuPayload
)

// orderRetakePrompt es lo que lee el paciente que elige intentar de nuevo con la orden.
const orderRetakePrompt = "Envía otra foto o PDF de tu orden médica, lo más clara y completa posible. 📄"

// emgOrderRetakePrompt es lo mismo cuando la que falta es la orden de la EMG.
const emgOrderRetakePrompt = "Envía otra foto o PDF de la orden de la *electromiografía*, lo más clara y completa posible. 📄"

// orderRetakeReasons son los motivos de la ORDEN en los que otra foto puede cambiar el resultado.
var orderRetakeReasons = map[string]bool{
	sm.EscalationReasonOCRNoCode:           true,
	sm.EscalationReasonOCRFailedReads:      true,
	sm.EscalationReasonCupsPossibleMisread: true,
	sm.EscalationReasonQuantityOutOfRange:  true,
	sm.EscalationReasonNoValidCups:         true,
	sm.EscalationReasonOCRInvalidJSON:      true,
	sm.EscalationReasonOCRAskedForAgent:    true,
}

// patientRetakeReasons son los ciclos del PACIENTE en los que volver a su paso tiene sentido: pidió
// un asesor o se le agotaron los intentos de una respuesta.
var patientRetakeReasons = map[string]bool{
	sm.EscalationReasonPatientAsked:        true,
	sm.EscalationReasonMaxRetries:          true,
	sm.EscalationReasonAIRecoveryExhausted: true,
	sm.EscalationReasonEmgAskedForAgent:    true,
	sm.EscalationReasonNoCoverage:          true,
}

// retakeTarget es el paso al que lleva «Intentar de nuevo», o "" si reintentar no cambiaría nada.
// La lista es CERRADA: un motivo nuevo o sin clasificar no ofrece el botón.
func retakeTarget(m *sm.Machine, sess *session.Session, preState, reason string, asked bool) string {
	if orderRetakeReasons[reason] {
		if preState == sm.StateUploadEmgOrder || preState == sm.StateValidateOCR && readingEmgOrder(sess) {
			return sm.StateUploadEmgOrder
		}
		return sm.StateUploadMedicalOrder
	}
	if !asked && !patientRetakeReasons[reason] {
		return ""
	}
	switch {
	case preState == "", preState == sm.StateMainMenu, preState == sm.StateEscalationRetake:
		// Desde el menú, «Intentar de nuevo» sería el mismo «Menú principal».
		return ""
	case sm.IsAutomatic(preState), !m.IsRegistered(preState), sm.PlainResumeHidden(sess, preState):
		// Un paso automático, sin handler o donde reanudar no lleva a ninguna parte repetiría la escalación.
		return ""
	case !repromptsWell(m, preState):
		return ""
	}
	return preState
}

// repromptsWell dice si el paso repite BIEN su pregunta con el turno sin dato: los de texto con
// validación declarativa, y los de botones que reconstruyen sus botones (RetryPrompt). Uno de botones
// sin RetryPrompt solo diría «selecciona una de las opciones», sin los botones; uno con handler propio
// no se sabe. En esos no se ofrece «Intentar de nuevo» (lista cerrada).
func repromptsWell(m *sm.Machine, state string) bool {
	cfg, ok := m.Config(state)
	if !ok || cfg.Handler == nil {
		return false
	}
	switch cfg.InputType {
	case sm.InputText:
		return true
	case sm.InputButton:
		return cfg.RetryPrompt != nil
	}
	return false
}

// RetakeOpen dice si el centro está abierto para retomar un caso que nadie tomó: es el mismo
// horario del gate de escalación. Lo cablea main en el worker (SetRetakeOpen).
func RetakeOpen(cfg *config.Config) func() bool {
	return func() bool { return businessHoursOpen(cfg) }
}

// retakeQuestion arma la pregunta con los botones que aplican. ai = el asistente virtual atendería
// al paciente: va primero; si con él no caben los tres botones de WhatsApp, se cae «Menú principal»
// (escribir «menú» sigue valiendo). La elección al pedir asesor tiene su propia pregunta.
func retakeQuestion(sess *session.Session, kind, target string, ai bool, closedText string) *sm.StateResult {
	if kind == sm.RetakeKindAskChoice {
		r := sm.NewResult(sm.StateEscalationRetake)
		r.Messages = append(r.Messages, askChoiceQuestion(nil))
		return r
	}
	text := "En este momento no hay asesores disponibles. 🕐\n\n¿Qué prefieres?"
	if kind == sm.RetakeKindUnattended {
		text = "Ningún asesor alcanzó a tomar tu caso todavía. 😔\n\n¿Qué prefieres?"
	} else if closedText != "" {
		text = closedText
	}
	var buttons []sm.Button
	if ai {
		buttons = append(buttons, sm.Button{Text: aiAgentButtonTitle, Payload: retakeAIAgent})
	}
	if target != "" {
		buttons = append(buttons, sm.Button{Text: "Intentar de nuevo", Payload: retakeRetry})
	}
	if retakeCanWait(sess, kind) {
		buttons = append(buttons, sm.Button{Text: "Seguir esperando", Payload: retakeWait})
	}
	if len(buttons) < maxRetakeButtons {
		buttons = append(buttons, sm.Button{Text: "Menú principal", Payload: retakeMenu})
	}
	return sm.NewResult(sm.StateEscalationRetake).WithButtons(text, buttons...)
}

// retakeCanWait: «Seguir esperando» solo cuando nadie tomó el caso, y una sola vez por sesión.
func retakeCanWait(sess *session.Session, kind string) bool {
	return kind == sm.RetakeKindUnattended && sess.GetContext(sm.CtxRetakeWaited) == ""
}

// noAgentsRetakeResult es el desvío por «no hay asesores» con la pregunta en vez del menú a secas:
// cuando reintentar sirve, o cuando el asistente virtual atendería al paciente (ai). Guarda el paso,
// el motivo y la marca del paciente para entrar al asistente si lo elige.
func noAgentsRetakeResult(sess *session.Session, target string, entry sm.AIAgentEntry, ai, closed bool,
	cfg *config.Config,
) *sm.StateResult {
	closedText := ""
	if closed {
		closedText = retakeClosedText(cfg)
	}
	r := retakeQuestion(sess, sm.RetakeKindNoAgents, target, ai, closedText).
		WithContext(sm.CtxRetakeKind, sm.RetakeKindNoAgents).
		WithContext(sm.CtxRetakeTarget, target).
		WithContext(sm.CtxRetakeOrigin, entry.Step).
		WithContext(sm.CtxRetakeReason, entry.Reason)
	if entry.PatientAsked {
		r.WithContext(sm.CtxRetakeAsked, "1")
	}
	if closed {
		r.WithContext(sm.CtxRetakeClosed, "1")
	}
	return r
}

// retakeClosedText es la pregunta sin asesores fuera del horario: con el horario de atención.
func retakeClosedText(cfg *config.Config) string {
	hours := cfg.Hours().DescribeEmphasized()
	if hours == "" {
		return "En este momento no hay asesores disponibles. 🕐\n\n¿Qué prefieres?"
	}
	return "En este momento no hay asesores disponibles. 🕐\n\nTe atendemos en horario de " + hours +
		"\n\n¿Qué prefieres?"
}

func escalationRetakeHandler(m *sm.Machine, cfg *config.Config) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		kind := sess.GetContext(sm.CtxRetakeKind)
		target := sess.GetContext(sm.CtxRetakeTarget)
		aiOffered := func() bool {
			return sess.GetContext(sm.CtxRetakeNoAIAgent) == "" && aiAgentOffersEntry(ctx, m, sess, retakeAIAgentEntry(sess))
		}
		closedText := ""
		if sess.GetContext(sm.CtxRetakeClosed) != "" {
			closedText = retakeClosedText(cfg)
		}

		if kind == sm.RetakeKindAskChoice {
			// Volver a pedir un asesor (el interceptor lo deja pasar aquí) es elegir esperar.
			if !msg.IsPostback && sm.IsEscalationKeyword(msg.Text) {
				return askPersonResult(sess), nil
			}
			if msg.IsPostback {
				switch msg.PostbackPayload {
				case askAIAgent:
					// Si el asistente ya no lo atiende (cupo del mes, Néctar lo apagó), una persona.
					if aiOffered() {
						return retakeEnterAIAgent(ctx, m, sess, msg), nil
					}
					return askPersonResult(sess), nil
				case askPerson:
					return askPersonResult(sess), nil
				}
			}
			return retakeQuestion(sess, kind, target, false, ""), nil
		}

		if msg.IsPostback {
			switch msg.PostbackPayload {
			case retakeAIAgent:
				if aiOffered() {
					return retakeEnterAIAgent(ctx, m, sess, msg), nil
				}
			case retakeRetry:
				if target != "" {
					return retakeRetryResult(ctx, m, sess, target)
				}
			case retakeWait:
				if retakeCanWait(sess, kind) {
					return retakeWaitResult(sess), nil
				}
			case retakeMenu:
				r := sm.NewResult(sm.StateMainMenu).
					WithClearCtx(sm.RetakeKeys...).
					WithEvent("retake_menu", map[string]interface{}{"kind": kind})
				r.Messages = append(r.Messages, buildMainMenuList(cfg, sess))
				return r, nil
			}
		}
		// Cualquier otra cosa (texto, un botón viejo, el turno con que el worker la abre): repetir la
		// pregunta. No gasta intentos ni escala: las palabras de asesor las atiende el interceptor.
		return retakeQuestion(sess, kind, target, aiOffered(), closedText), nil
	}
}

// retakeRetryResult lleva al paciente de vuelta al paso. En la orden se le pide otra foto; en los
// demás pasos, el paso repite su pregunta (RePrompt).
func retakeRetryResult(ctx context.Context, m *sm.Machine, sess *session.Session, target string) (*sm.StateResult, error) {
	event := map[string]interface{}{"target": target, "kind": sess.GetContext(sm.CtxRetakeKind)}
	// Sin asesores, la nota guardada (el resumen del asistente que pasó el caso) vuelve: si el paso
	// escala otra vez, la persona la recibe.
	note := ""
	if sess.GetContext(sm.CtxRetakeKind) == sm.RetakeKindNoAgents {
		note = sess.GetContext(sm.CtxRetakeNote)
	}
	if target == sm.StateUploadMedicalOrder || target == sm.StateUploadEmgOrder {
		prompt := orderRetakePrompt
		if target == sm.StateUploadEmgOrder {
			prompt = emgOrderRetakePrompt
		}
		return withRetakeNote(sm.NewResult(target).
			WithText(prompt).
			WithClearCtx(sm.RetakeKeys...).
			WithEvent("retake_retry", event), note), nil
	}
	r, err := m.RePrompt(ctx, sess, target)
	if err != nil {
		return nil, err
	}
	if r == nil {
		r = sm.NewResult(target)
	}
	return withRetakeNote(r.WithClearCtx(sm.RetakeKeys...).WithEvent("retake_retry", event), note), nil
}

// withRetakeNote devuelve la nota para el asesor al contexto (vacía = nada).
func withRetakeNote(r *sm.StateResult, note string) *sm.StateResult {
	if note != "" {
		r.WithContext("escalation_note", note)
	}
	return r
}

// retakeWaitResult vuelve a escalar con el motivo y la nota de la escalación que nadie tomó. El
// paso que ve el asesor es el original (pre_escalation_state), no esta pregunta.
func retakeWaitResult(sess *session.Session) *sm.StateResult {
	r := sm.NewResult(sm.StateEscalateToAgent).
		WithEscalationText("", "Listo, sigues en espera. Un asesor te escribirá apenas pueda. 🙏").
		// La única espera la gasta la escalación ENTREGADA (escalateHandler), no el botón: si no hay
		// asesores y se desvía, el paciente no la pierde.
		WithContext(sm.CtxRetakeWaitTurn, "1").
		WithClearCtx(sm.RetakeKeys...).
		WithEvent("retake_wait", nil)
	if pre := sess.GetContext("pre_escalation_state"); pre != "" {
		r.WithContext(sm.CtxPreAutoState, pre)
	}
	if reason := sess.GetContext(sm.CtxRetakeReason); reason != "" {
		r.WithContext(sm.CtxEscalationReason, reason)
	}
	if note := sess.GetContext(sm.CtxRetakeNote); note != "" {
		r.WithContext("escalation_note", note)
	}
	if sess.GetContext(sm.CtxRetakeAsked) == "1" {
		r.WithContext(sm.CtxPatientAskedForAgent, "1")
	}
	return r
}
