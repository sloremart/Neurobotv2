package handlers

import (
	"context"
	"log/slog"
	"time"
	"unicode/utf8"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Paso de la llamada a WhatsApp, lado del chat: el agente de voz envía una plantilla con un solo botón y el
// paciente lo toca para seguir aquí. Diseño: «Etapa 1 — paso a WhatsApp» de la spec del agente de voz.

const (
	// VoiceHandoffButton es el título del botón de la plantilla; debe ser EXACTAMENTE el registrado en Meta.
	VoiceHandoffButton = "Seguir con mi cita"
	// VoiceHandoffPayload es el payload de ese botón.
	VoiceHandoffPayload = "voz_seguir"

	// voiceHandoffContinueText sale en mitad de un paso cuando no se puede repetir su pregunta.
	voiceHandoffContinueText = "Sigamos con lo que te pregunté antes. 👆 Respóndeme por aquí para continuar con tu solicitud."

	// voiceHandoffAcceptTimeout acota la marca de aceptado: corre dentro del turno del paciente.
	voiceHandoffAcceptTimeout = 3 * time.Second
)

// IsVoiceHandoff dice si el mensaje es la respuesta a la plantilla de la llamada: el payload, o el título
// pulsado (Néctar manda el título) o escrito, sin distinguir mayúsculas, tildes ni puntuación final.
func IsVoiceHandoff(msg bird.InboundMessage) bool {
	answer := msg.Text
	if msg.IsPostback {
		if msg.PostbackPayload == VoiceHandoffPayload {
			return true
		}
		answer = msg.PostbackPayload
	} else if mediaURLOf(msg) != "" { // el pie de una foto no es el botón
		return false
	}
	return sm.NormalizeButtonTitle(answer) == sm.NormalizeButtonTitle(VoiceHandoffButton)
}

// VoiceHandoffInterceptor atiende ese botón según dónde esté la sesión:
//   - nueva o en un menú → primer paso de agendar, o el menú de siempre si está fuera de horario;
//   - en mitad de otro paso → no lo corta: repite la última pregunta, sin gastar reintento;
//   - escalada, terminada o cortada por el tope → no interviene.
//
// accepted recibe la clave de la sesión cada vez que el toque se atiende. Con el agente de voz apagado no hace
// nada. Se registra después de sm.RegisterInterceptors.
func VoiceHandoffInterceptor(cfg *config.Config, accepted func(ctx context.Context, key string)) sm.Interceptor {
	check := checkBusinessHoursHandler(cfg)
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, bool) {
		if cfg.VoiceAgentProvider == "" || !IsVoiceHandoff(msg) ||
			sess.Status == session.StatusEscalated || sm.IgnoredByEscalationCap(sess, msg) {
			return nil, false
		}

		var result *sm.StateResult
		switch sess.CurrentState {
		case sm.StateEscalateToAgent, sm.StateEscalated, sm.StateTerminated:
			return nil, false
		// GREETING es la sesión recién abierta tras confirmar un recordatorio: aún no ha visto el menú.
		case sm.StateCheckBusinessHours, sm.StateGreeting, sm.StateMainMenu, sm.StatePostActionMenu,
			sm.StateOutOfHoursMenu, sm.StateFallbackMenu:
			base, err := check(ctx, sess, msg)
			if err != nil {
				return nil, false
			}
			result = base // cerrado: OUT_OF_HOURS, que la máquina encadena
			if base.NextState == sm.StateGreeting {
				// El aviso de datos va aquí porque se salta el saludo.
				result = startAgendarFlow(sm.NewResult(sm.StateAskClientType).WithText(welcomeText(cfg)))
			}
			// Sin contexto viejo, como la palabra «menú», salvo la orden ya enviada: el bot dijo que no hacía falta
			// reenviarla. Tras terminar un trámite (POST_ACTION_MENU) sería la orden de ese trámite.
			if pages := sm.StashedOrderURLs(sess); len(pages) > 0 && sess.CurrentState != sm.StatePostActionMenu {
				result.WithContext(sm.StashedOrderURLsKey, sm.EncodeStashedOrderURLs(pages))
			}
			result.WithClearCtx("__all__").
				WithEvent("voice_handoff_resumed", map[string]interface{}{"from_state": sess.CurrentState})
			sess.RetryCount = 0
		default:
			last := sess.GetContext(sm.CtxLastBotMsg)
			if last == "" || utf8.RuneCountInString(last) >= sm.LastBotMsgMaxRunes { // al tope está recortado
				last = voiceHandoffContinueText
			}
			result = sm.NewResult(sess.CurrentState).WithText(last).
				WithEvent("voice_handoff_repeat", map[string]interface{}{"state": sess.CurrentState})
		}

		accepted(ctx, sess.PhoneNumber)
		return result, true
	}
}

// voiceHandoffAcceptor marca el WhatsApp de la llamada como aceptado (lo cumple *local.VoiceAgentRepo).
type voiceHandoffAcceptor interface {
	AcceptHandoff(ctx context.Context, key string, now time.Time) (bool, error)
}

// VoiceHandoffAccepted es el `accepted` de producción: marca el envío y deja voz/handoff_accepted solo si había
// uno por marcar. Un fallo de la BD se registra y no cambia lo que recibe el paciente. Solo claves de Néctar: la
// plantilla nunca sale por Bird, cuya clave es el teléfono.
func VoiceHandoffAccepted(repo voiceHandoffAcceptor) func(ctx context.Context, key string) {
	return func(ctx context.Context, key string) {
		if !session.IsNectarSession(key) {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, voiceHandoffAcceptTimeout)
		defer cancel()
		ok, err := repo.AcceptHandoff(ctx, key, time.Now())
		if err != nil {
			slog.Error("voice agent: marcar aceptado el WhatsApp de la llamada", "key", key, "error", err)
			return
		}
		if ok {
			observability.Emit(observability.TraceSession(key), "voz", "handoff_accepted", observability.EmitOpts{})
		}
	}
}
