package handlers

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/recovery"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Piezas de la escalación que existen por Néctar: el sobre del escalado (v0 / v1), el equipo
// sugerido por grupo de CUPS, la cola del próximo día hábil y el aviso al paciente. El handler
// (escalation.go) las usa; el camino de Bird no depende de ninguna salvo de escalationExit.

// gateOutOfHours es el gate que corta la escalación por el RELOJ (el horario cerrado, o la
// ventana con la apertura demasiado lejos), frente a "no_agents", que la corta porque no hay
// nadie conectado. Es literal de flow_events.
const gateOutOfHours = "out_of_hours"

// queuedExpiryExtra es cuánto vive la sesión DESPUÉS de la apertura que termina la espera de una
// escalación encolada: el plazo tiene que cubrir el tiempo de ATENCIÓN, no solo la espera.
const queuedExpiryExtra = 8 * time.Hour

// teamCupsCode es el CUPS que decide el equipo sugerido: el de la sesión (`cups_code`, ya
// agrupado) o, ANTES de agrupar, el primero de la orden leída (`ocr_cups_json`). Sin él, una
// escalación en el paso de la orden saldría sin equipo aunque la orden ya diga el grupo. Sobre y
// evento usan esta misma función para no contar equipos distintos.
func teamCupsCode(sess *session.Session) string {
	if code := sess.GetContext("cups_code"); code != "" {
		return code
	}
	var cups []services.CUPSEntry
	if err := json.Unmarshal([]byte(sess.GetContext("ocr_cups_json")), &cups); err != nil {
		return ""
	}
	for _, c := range cups {
		if code := strings.TrimSpace(c.Code); code != "" {
			return code
		}
	}
	return ""
}

// suggestedTeam es el equipo de Néctar que se sugiere al escalar esta sesión (nil = ninguno): con el motivo
// SIAU, la clave `siau` de NECTAR_TEAM_BY_GROUP; en el trámite de medicamentos, la clave `medicamentos` si está
// puesta; en lo demás, el del grupo de su CUPS. Lo usan el sobre y el gate de asesores, para que «no hay asesores» mire el
// mismo equipo al que irá el caso.
func suggestedTeam(cfg *config.Config, sess *session.Session) *int64 {
	if sess.GetContext(sm.CtxEscalationReason) == sm.EscalationReasonSIAU {
		return cfg.SuggestedTeamForSIAU()
	}
	if team := medicationTeam(cfg, sess); team != nil {
		return team
	}
	return cfg.SuggestedTeamForCups(teamCupsCode(sess))
}

// medicationTeam es el equipo de medicamentos si la sesión está en ese trámite, o nil.
func medicationTeam(cfg *config.Config, sess *session.Session) *int64 {
	if sess.GetContext(sm.CtxMedicationCase) != "1" {
		return nil
	}
	return cfg.SuggestedTeamForMedication()
}

// suggestedGroup es el nombre del grupo de suggestedTeam para el evento.
func suggestedGroup(cfg *config.Config, sess *session.Session) string {
	switch {
	case sess.GetContext(sm.CtxEscalationReason) == sm.EscalationReasonSIAU:
		return config.NectarGroupSIAU
	case medicationTeam(cfg, sess) != nil:
		return config.NectarGroupMedication
	}
	return cfg.CupsGroup(teamCupsCode(sess))
}

// agentsAvailable dice si hay asesores para ESTA sesión con la misma pregunta que el gate de la
// escalación (el equipo sugerido o, sin él, el canal): una oferta de asesor que el gate luego
// desviaría con «no hay asesores» no debe salir. Quien llama decide qué hacer sin cliente.
func agentsAvailable(birdClient *bird.Client, cfg *config.Config, sess *session.Session) bool {
	return birdClient.HasAvailableAgentsForTeam(sess.PhoneNumber, sess.ConversationID, suggestedTeam(cfg, sess))
}

// emitSuggestedTeam deja `escalacion/equipo_sugerido` DESPUÉS de que Néctar aceptó el escalado:
// emitirlo al armar el sobre contaría equipos sugeridos de casos que Néctar nunca recibió. Solo
// cuando hay algo que sugerir: un evento por cada escalación sin mapeo no diría nada.
func emitSuggestedTeam(cfg *config.Config, sess *session.Session, team *int64) {
	if team == nil || sess == nil {
		return
	}
	observability.Emit(observability.TraceSession(sess.ID), "escalacion", "equipo_sugerido",
		observability.EmitOpts{Phone: sess.PhoneNumber, Attrs: map[string]interface{}{
			"grupo": suggestedGroup(cfg, sess), "team_id": *team,
		}})
}

// sendAgentCommandsNote manda al Inbox de Bird la nota con los comandos para el agente (invisible
// para el paciente). Es variable para que las pruebas cuenten las llamadas.
var sendAgentCommandsNote = func(c *bird.Client, phone, conversationID, commands string) {
	_, _ = c.SendInternalText(phone, conversationID, commands)
}

// escalationEnvelope arma el sobre del escalado con la forma que la BANDERA manda
// (PROTOCOL_ESCALADO_VERSION).
//
// CON LA BANDERA EN 0 el sobre sale como el dialecto de siempre: `protocol` queda en 0 (no
// viaja), `reason_detail` ni se calcula y lo que se le pinta al agente es el menú de retornos.
// Con la bandera en 1 entran las claves de v1: el detalle del motivo, los hechos (`facts`), el
// descriptor de entrada (`input`, que SUSTITUYE al menú) y el rechazo tipado. Las dos formas se
// arman aquí, del mismo paso y la misma sesión, para que la exclusión menú/descriptor sea
// estructural.
//
// El EQUIPO SUGERIDO va en los dos dialectos (el campo existe en Néctar desde antes de v1): sale
// del grupo del CUPS de la sesión (NECTAR_TEAM_BY_GROUP). Sin mapa es nil y no viaja.
//
// cfg puede ser nil en pruebas que no la cablean: ahí el sobre es el del dialecto.
func escalationEnvelope(cfg *config.Config, m *sm.Machine, sess *session.Session,
	step, reason, summary string, facts []*summaryGroup, resolveLock string,
) bird.Escalation {
	esc := bird.Escalation{
		Reason:          reason,
		Summary:         summary,
		ResolveLock:     resolveLock,
		SuggestedTeamID: suggestedTeam(cfg, sess),
	}
	if cfg == nil || !cfg.EmitsProtocolV1() {
		// Menú de retornos: las salidas válidas DESDE ESTE PASO. Si no se puede serializar se
		// escala sin él: quedarse sin menú degrada la vuelta, fallar aquí abandona al paciente.
		if raw, err := json.Marshal(m.ReturnMenu(sess, step)); err != nil {
			slog.Error("escalación: menú de retornos no serializable, se escala sin él",
				"error", err, "session_id", sess.ID, "step", step)
		} else {
			esc.ReturnMenu = raw
		}
		return esc
	}
	esc.Protocol = config.ProtocolEscaladoV1
	// El detalle es el escalation_reason INTERNO del bot. Vacío no viaja (omitempty en el cable).
	esc.ReasonDetail = sess.GetContext(sm.CtxEscalationReason)
	// Los hechos ACOMPAÑAN al resumen, no lo sustituyen. Sin serializar se escala sin ellos.
	if raw, err := json.Marshal(facts); err != nil {
		slog.Error("escalación: los hechos del resumen no se pudieron serializar, se escala sin ellos",
			"error", err, "session_id", sess.ID)
	} else {
		esc.Facts = raw
	}
	// El descriptor de entrada: lo que Néctar le pinta al agente para devolver la conversación.
	if raw, err := json.Marshal(m.InputDescriptor(sess, step)); err != nil {
		slog.Error("escalación: el descriptor de entrada no se pudo serializar, se escala sin él",
			"error", err, "session_id", sess.ID, "step", step)
	} else {
		esc.Input = raw
	}
	// El RECHAZO TIPADO: sale SOLO en la re-escalada que lo escribió el worker (un dato del
	// agente que no sirvió). Es aditivo: la nota del resumen no cambia.
	if rej, ok := sm.DecodeRejection(sess.GetContext(sm.CtxAgentInputRejection)); ok {
		esc.Rejection = &bird.Rejection{
			Detail:  rej.Reason,
			Attempt: rej.Attempt,
			Echo:    rej.Echo,
			Field:   rej.Field,
			Piece:   rej.Piece,
		}
	}
	return esc
}

// escalationExit es LA SALIDA del paso de escalación: todos los `return` del handler pasan por
// ella, y por eso es donde vive lo que hay que dejar resuelto se escale o no.
//
// (1) EL RECHAZO TIPADO se borra en TODAS las salidas: el paso puede terminar sin escalar (tope,
// desvío, fallo de canal) y una clave viva emitiría en la siguiente escalación un rechazo que no
// es el de su caso.
//
// (2) LA MARCA «EL PACIENTE PIDIÓ LA PERSONA» también: describe ESTA escalación. Si el paso
// termina sin escalar, una marca viva haría que la siguiente —una en que el bot se atasca—
// saliera como pedida por el paciente (motivo del sobre y aviso de Néctar equivocados). Si el
// paciente vuelve a pedir un asesor, el interceptor o el menú la escriben de nuevo.
//
// (3) EL MOTIVO INTERNO (CtxEscalationReason) también: describe ESTA escalación. El evento
// `escalated` y el sobre lo leen de la sesión ANTES de que esta salida se aplique; una clave viva
// rotularía la siguiente escalación, que escribe el suyo, con el motivo de la anterior.
//
// (4) LO ÚLTIMO QUE ESCRIBIÓ EL PACIENTE y la lista de espera atada al caso (CtxEscalationLastInput,
// CtxEscalationWaitingListID) igual, y también lo que dejó la lectura de la orden
// (CtxOCRFailureCause, CtxOCRUnreadNames): son datos de ESTA escalación y el resumen los pinta
// tal cual. Regla: toda clave que describe UNA escalación se borra al salir.
//
// (5) LA MARCA DEL CORTE (CtxEscalationCapped) también: describe el corte por el tope, y solo la rama
// del tope la vuelve a escribir (el set del resultado gana sobre el clear al guardar). Viva tras una
// salida exenta del tope, haría callar al bot en un FALLBACK_MENU al que la sesión llegue por otro
// camino (escalado apagado, fallo del canal). El contador no se borra: el tope sigue contando.
//
// (6) LAS CLAVES DE LA ESTANCIA EN EL ASISTENTE (sm.AIAgentFlowKeys), salvo cuando la salida es
// entrar a él: la marca CtxAIAgentHandoff describe ESTA escalación (vino del asistente); viva, una
// escalación posterior de la sesión no podría ofrecerle el caso. El contador de entradas se conserva.
func escalationExit(r *sm.StateResult) *sm.StateResult {
	if r == nil {
		return r
	}
	if r.NextState != sm.StateAIAgent {
		r.WithClearCtx(sm.AIAgentFlowKeys()...)
	}
	return r.WithClearCtx(sm.CtxAgentInputRejection).
		WithClearCtx(sm.EscalationCaseKeys()...).
		WithClearCtx(sm.CtxEscalationCapped, sm.CtxRetakeWaitTurn, sm.CtxAskedPersonTurn, sm.CtxAIAgentEnterHandoff).
		// Datos personales del flujo de resultados: no deben sobrevivir a una escalación.
		WithClearCtx(resultsFlowKeys...)
}

// escalationDiverted es escalationExit para las salidas en que la escalación NO llegó a un agente
// (anti-bucle, tope, gate de horario o de asesores, escalado apagado, fallo del canal): el paciente
// vuelve a un menú. La NOTA para el agente (escalation_note) se borra aquí y en la salida entregada,
// no en escalationExit: la recuperación IA sale por escalationExit y su escalación posterior, cuando
// se agota, tiene que seguir llevándola. Nadie reintenta una escalación desviada con la nota guardada:
// quien la escribe (VALIDATE_OCR, el retorno rechazado del agente, el kill switch) lo hace en el mismo
// paso que escala. Si se escalaba «Reprogramar» sin horarios (NOTIF_RESCHEDULE_FALLBACK), el
// trámite de reprogramación se suelta: si después agenda otra cosa, la cita original no se toca
// (también el de un especial frenado al buscar o al grabar, dropsRescheduleOnDivert). reason es el
// motivo de la escalación (CtxEscalationReason).
func escalationDiverted(preState, reason string, r *sm.StateResult) *sm.StateResult {
	r = escalationExit(r)
	if r != nil {
		// También la recuperación IA (N21): al volver al menú, el siguiente mensaje del paciente no es
		// otro intento sobre el paso bloqueado; seguir «en recuperación» escalaba al primer mensaje.
		r.WithClearCtx("escalation_note", recovery.CtxRecoveryActive, recovery.CtxRecoveryAttempts)
		// Y las marcas «ya le pregunté» de los pasos de botones (A1): de vuelta al menú, si el paciente
		// regresa al paso, empieza de cero; con la marca viva su primera entrada contaba como intento.
		r.WithClearCtx(promptedFlags...)
	}
	if r != nil && dropsRescheduleOnDivert(preState, reason) {
		r.WithClearCtx(rescheduleTramiteKeys...)
	}
	return r
}

// dropsRescheduleOnDivert dice si una escalación desviada suelta el trámite de reprogramación: la de
// «Reprogramar» sin horarios y la de un estudio especial frenado al buscar o al grabar (la guarda de
// especiales, que corre también en reprogramaciones y lista de espera), también por no tener convenio.
func dropsRescheduleOnDivert(preState, reason string) bool {
	if preState == sm.StateNotifRescheduleFallback {
		return true
	}
	return (reason == sm.EscalationReasonSleepStudy || reason == sm.EscalationReasonNoCoverage) &&
		(preState == sm.StateSearchSlots || preState == sm.StateCreateAppointment)
}

// promptedFlags son las marcas «ya se le hizo la pregunta» de los pasos de botones con primera visita
// (el paso muestra la pregunta y solo después valida). Las suelta una escalación DESVIADA; la entregada
// y la de la IA las conservan, porque el dato del asesor o de la IA se inyecta en ese mismo paso.
var promptedFlags = []string{
	"_prompted_contrast", "_prompted_sedation", "_prompted_pregnancy", "_prompted_weeks", "_prompted_has_order",
}

// rescheduleTramiteKeys son las claves del trámite de reprogramación que suelta una escalación
// desviada desde NOTIF_RESCHEDULE_FALLBACK: TODAS las que fija RescheduleContext (derivadas de la
// propia función, para no mantener otra lista) y las que añaden sus callers (canal y mensaje de la
// notificación). Sin ellas, la cita original se cancelaría al agendar otra cosa
// (reschedule_appt_id) y la búsqueda de una orden nueva heredaría su CUPS, sus espacios, su
// médico preferido o su edad "0".
//
// Se conservan patient_id y patient_name: dicen quién es el paciente de ESTA conversación, no el
// trámite, y el resumen de una escalación que pida desde el menú los muestra. Los flujos del menú
// (agendar, citas, medicamentos) vuelven a identificarlo y los reescriben.
var rescheduleTramiteKeys = slices.DeleteFunc(
	append(services.RescheduleContextKeys(), "reschedule_conversation_id", "reschedule_bird_msg_id"),
	func(k string) bool { return k == "patient_id" || k == "patient_name" },
)

// reasonNotifiesPatient dice si el motivo interno obliga a avisarle al paciente de Néctar aunque
// no lo haya pedido: son las escalaciones cuyo caller no trae texto para él (la entidad «particular
// liga» y el kill switch), y sin aviso el paciente se quedaría en silencio esperando.
func reasonNotifiesPatient(reason string) bool {
	return reason == sm.EscalationReasonParticularLiga || reason == sm.EscalationReasonBotDisabled
}

// queuedWaitStillOpen dice si la escalación ENCOLADA de esta sesión sigue DENTRO de su espera:
// desde que se encoló hasta la apertura que la termina. Es el espejo, del lado del handler, de
// la exención del checker de sesiones (session.escalationExempt con InactivityDeps.NextOpen).
//
// La exención caduca: una marca que no expira dejaría el cortacircuito anti-bucle apagado para
// el resto de la sesión. Sin sello de escalación se comporta como exenta (el lado seguro).
func queuedWaitStillOpen(cfg *config.Config, sess *session.Session) bool {
	if sess.GetContext(sm.CtxEscalationNextDay) != "1" {
		return false
	}
	if sess.EscalatedAt == nil {
		return true
	}
	return nowFunc().Before(QueuedWaitEnd(cfg, sess.EscalatedAt.In(nowFunc().Location())))
}

// queuedExpiryUntil es hasta cuándo tiene que vivir la sesión de una escalación encolada en
// `now`: la apertura que termina la espera más queuedExpiryExtra.
func queuedExpiryUntil(cfg *config.Config, now time.Time) time.Time {
	return QueuedWaitEnd(cfg, now).Add(queuedExpiryExtra)
}

// escalationNoticeText es lo que el paciente de Néctar lee cuando su caso SÍ se escala. Hay dos:
// el de siempre, cuando un asesor puede tomarlo ahora, y el del PRÓXIMO DÍA HÁBIL, cuando el
// caso entra en la ventana de cierre o con el horario cerrado — prometer «un momento por favor»
// a las 18:30 sería mentirle a quien va a esperar hasta mañana. «y te escribirá por aquí» dice
// que no tiene que volver a escribir para que lo atiendan.
func escalationNoticeText(cfg *config.Config, nextDay bool) string {
	if !nextDay {
		return sm.EscalationNoticeText
	}
	h := cfg.Hours()
	text := "Tu solicitud quedó registrada ✅. Un asesor te atenderá " + queuedWhen(h, nowFunc()) +
		" y te escribirá por aquí."
	if hours := h.Describe(); hours != "" {
		text += " Te atendemos " + hours
	}
	return text
}

// queuedWhen dice CUÁNDO atienden lo que se encola en `now`. En una jornada PARTIDA (07-12 y
// 14-17 publicados en Néctar) lo encolado en el margen de las 11:50 o en la pausa se atiende HOY,
// al reabrir: «el próximo día hábil» sería falso. Solo aplica si hoy ya se abrió: la madrugada
// antes de abrir conserva «el próximo día hábil» de siempre, y con el horario de siempre (una
// ventana al día) la espera nunca termina el mismo día después de abrir — el texto no cambia.
func queuedWhen(h config.BusinessHours, now time.Time) string {
	end := queuedWaitEnd(h, now)
	y1, m1, d1 := now.Date()
	y2, m2, d2 := end.Date()
	if !end.After(now) || y1 != y2 || m1 != m2 || d1 != d2 || !h.OpenedEarlierToday(now) {
		return "el próximo día hábil"
	}
	clock := config.ClockText(end)
	article := "las "
	if strings.HasPrefix(clock, "1:") {
		article = "la " // «a partir de la 1:00 p.m.»
	}
	return "hoy a partir de " + article + clock
}

// NextDayQueueApplies devuelve el predicado que el pre-envío del pool consulta antes del escalate:
// true si la escalación de ESA sesión se va a encolar para el próximo día hábil, con el mismo
// criterio que el handler (solo Néctar, nextBusinessDayQueue). Así el aviso genérico de conexión
// («te voy a conectar… un momento») no sale antes del aviso del próximo día; el resto del turno sí.
func NextDayQueueApplies(cfg *config.Config) func(*session.Session) bool {
	return func(sess *session.Session) bool {
		return sess != nil && session.IsNectarSession(sess.PhoneNumber) && nextBusinessDayQueue(cfg).queue
	}
}

// withMedicationCase pone la marca del trámite de medicamentos si el procedimiento en curso es una aplicación, y la
// quita si no: vale también para lo que llega de la lista de espera, de una reprogramación o de un asesor.
func withMedicationCase(h sm.StateHandler) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		medication := config.IsMedicationCups(sess.GetContext("cups_code"))
		if medication {
			sess.SetContext(sm.CtxMedicationCase, "1") // el propio paso puede preguntar si hay asesores
		} else {
			delete(sess.Context, sm.CtxMedicationCase)
		}
		res, err := h(ctx, sess, msg)
		if res != nil {
			if medication {
				res.WithContext(sm.CtxMedicationCase, "1")
			} else {
				res.WithClearCtx(sm.CtxMedicationCase)
			}
		}
		return res, err
	}
}
