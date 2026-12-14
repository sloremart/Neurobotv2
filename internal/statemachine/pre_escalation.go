package statemachine

import (
	"context"

	"github.com/neuro-bot/neuro-bot/internal/session"
)

// Aviso de escalación APLAZADO hasta que la capa de recuperación IA decida (N19, prueba e2e 2026-11-30).
//
// Cuando un paso encadena a ESCALATE_TO_AGENT con mensajes pendientes (el «Te voy a conectar…»), el
// handler de escalación todavía puede darle el caso a la IA (TryStart). Si el aviso salía antes, el
// paciente leía la promesa de agente y enseguida la aclaración de la IA, sin escalación. Con la capa
// de recuperación conectada, la máquina deja los mensajes en espera en el ctx del turno y el handler
// decide: DropPendingPreEscalation si la IA toma el caso, FlushPendingPreEscalation si va a escalar.
// Si el handler no toca la espera (desvíos que salen antes, sin escalar), los mensajes siguen en el
// resultado del turno como siempre.

type preEscalationKey struct{}

type pendingPreEscalation struct {
	msgs     []OutboundMessage
	flush    PreEscalationFlush
	flushed  bool
	dropped  bool
	diverted bool
}

func withPendingPreEscalation(ctx context.Context, p *pendingPreEscalation) context.Context {
	return context.WithValue(ctx, preEscalationKey{}, p)
}

func pendingFrom(ctx context.Context) *pendingPreEscalation {
	p, _ := ctx.Value(preEscalationKey{}).(*pendingPreEscalation)
	return p
}

// DropPendingPreEscalation descarta el aviso de escalación en espera: la IA tomó el caso y no habrá
// escalación en este turno. Sin espera no hace nada.
func DropPendingPreEscalation(ctx context.Context) {
	if p := pendingFrom(ctx); p != nil && !p.flushed {
		p.dropped = true
	}
}

// DivertPendingPreEscalation marca que el handler desvía sin escalar (sin asesores, fuera de
// horario, tope): el aviso genérico de conexión (EscalationNoticeText) sale del turno y lo demás
// en espera (p. ej. el motivo propio del paso) sigue llegando. Prometer un agente y desmentirlo en
// el mismo turno era el detalle de A1 (prueba e2e 2026-11-30). Sin espera, o ya entregada, no hace nada.
func DivertPendingPreEscalation(ctx context.Context) {
	if p := pendingFrom(ctx); p != nil && !p.flushed {
		p.diverted = true
	}
}

// FlushPendingPreEscalation entrega el aviso en espera por el gancho de pre-envío (Néctar), justo
// antes de escalar, y deja la marca CtxEscalationNoticeFlushed si salió. Sin espera, o ya decidida,
// no hace nada. En Bird el gancho declina y el aviso sigue viajando en el resultado del turno.
func FlushPendingPreEscalation(ctx context.Context, sess *session.Session) {
	p := pendingFrom(ctx)
	if p == nil || p.flushed || p.dropped || p.diverted || p.flush == nil || len(p.msgs) == 0 {
		return
	}
	if p.flush(ctx, sess, p.msgs) {
		p.flushed = true
		sess.SetContext(CtxEscalationNoticeFlushed, "1")
	}
}
