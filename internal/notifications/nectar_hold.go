package notifications

import (
	"context"
	"hash/fnv"
	"log/slog"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/session"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// retryHoldUntilEvening marca (en RetryCount, que se persiste) un recordatorio de Néctar que nadie
// respondió y queda abierto hasta el fin de la ventana de avisos. El IVR nunca lo toma (busca 0 o 2).
const retryHoldUntilEvening = 4

// nowFn es el reloj de la espera (las pruebas lo fijan).
var nowFn = time.Now

// holdsUntilEvening dice si el recordatorio sin respuesta espera la tarde en vez de escalar
// (decisión del dueño, 2026-12-14): solo en Néctar —el asesor no puede llamar y, sin respuesta, la
// ventana de 24 h está cerrada— y no el del mismo día (de un solo disparo).
func holdsUntilEvening(p *PendingNotification) bool {
	return session.IsNectarSession(p.Phone) && !p.SameDay &&
		(p.Type == "confirmation" || p.Type == "reschedule")
}

// holdSpread reparte el final de las esperas: sin él vencen todas a las 19:59:00 y cada una cierra su
// conversación en Néctar en ese mismo segundo (29 el 2026-12-21).
const holdSpread = 3 * time.Minute

// holdEnd es hasta cuándo espera un recordatorio sin respuesta: entre las 19:56 y las 19:59 del día de now
// (fin de config.PatientNoticeWindow), siempre a la misma hora para la misma clave. Cero si ya
// pasó. No hasta la cita: un pending vivo bloquea los demás recordatorios e IVR del paciente
// (HasPendingForContact) y atrapa su texto libre.
func holdEnd(now time.Time, key string) time.Time {
	end := time.Date(now.Year(), now.Month(), now.Day(), config.PatientNoticeWindow.EndHour, 0, 0, 0, now.Location()).
		Add(-time.Minute - spreadFor(key))
	if !end.After(now) {
		return time.Time{}
	}
	return end
}

func spreadFor(key string) time.Duration {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return time.Duration(h.Sum32()) * time.Millisecond % holdSpread
}

// holdUntilEvening deja abierto hasta holdEnd el recordatorio de Néctar que nadie respondió: un
// botón tardío todavía cuenta. Al vencer, handleConfirmationTimeout lo cierra en silencio. Se llama
// con el candado del teléfono tomado y el pending fuera del mapa.
func (m *NotificationManager) holdUntilEvening(p *PendingNotification) {
	now := nowFn()
	until := holdEnd(now, p.Phone)
	if until.IsZero() {
		m.finishUnanswered(p) // ya es de noche: nada que esperar
		return
	}
	p.RetryCount = retryHoldUntilEvening
	p.ExpiresAt = until
	p.Timer = time.AfterFunc(until.Sub(now), func() { m.handleTimeout(p.Phone) })
	m.storePending(p.Phone, p)
	if m.persister != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := m.persister.Upsert(ctx, p.Phone, p.Type,
			p.AppointmentID, p.AppointmentSlot, p.WaitingListID, p.BirdMessageID, p.ConversationID, p.ContactPhone,
			p.Unsent, p.RetryCount, p.ExpiresAt); err != nil {
			slog.Error("persist hold until evening", "phone", utils.MaskPhone(p.Phone), "error", err)
		}
	}
	observability.Emit(observability.TraceNotif(p.AppointmentID), "notif_recordatorio", "held_until_evening",
		observability.EmitOpts{Phone: p.Phone})
	slog.Info("nectar: recordatorio sin respuesta abierto hasta la tarde (sin escalar)",
		"phone", utils.MaskPhone(p.Phone), "appointment_id", p.AppointmentID, "until", until.Format(time.RFC3339))
}

// finishUnanswered cierra en silencio el recordatorio que terminó sin respuesta: sin escalar ni
// escribir al paciente (en Néctar cierra la conversación si nadie la usa).
func (m *NotificationManager) finishUnanswered(p *PendingNotification) {
	observability.Emit(observability.TraceNotif(p.AppointmentID), "notif_recordatorio", "no_response_closed",
		observability.EmitOpts{Phone: p.Phone})
	m.closeIdleNectarConversation(p)
}
