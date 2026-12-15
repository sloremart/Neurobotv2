package notifications

import (
	"context"
	"log/slog"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/session"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// retryHoldUntilAppointment marca (en RetryCount, que se persiste) un recordatorio de Néctar que nadie
// respondió y queda abierto hasta la hora de la cita. El IVR nunca lo toma (busca 0 o 2).
const retryHoldUntilAppointment = 4

// holdUnknownStart: cuánto espera el recordatorio si no se puede leer la hora de la cita.
const holdUnknownStart = 24 * time.Hour

// holdsUntilAppointment dice si el recordatorio sin respuesta espera la cita en vez de escalar o
// limpiarse (decisión del dueño, 2026-12-14): solo en Néctar —el asesor no puede llamar y, sin
// respuesta, la ventana de 24 h está cerrada— y solo el del día antes (el del mismo día no cambia).
func holdsUntilAppointment(p *PendingNotification) bool {
	return session.IsNectarSession(p.Phone) && !p.SameDay &&
		(p.Type == "confirmation" || p.Type == "reschedule")
}

// holdUntilAppointment deja abierto hasta la hora de la cita el recordatorio de Néctar que nadie
// respondió: un botón tardío todavía cuenta. Al vencer, handleConfirmationTimeout lo cierra en
// silencio. Se llama con el candado del teléfono tomado y el pending fuera del mapa.
func (m *NotificationManager) holdUntilAppointment(p *PendingNotification) {
	now := time.Now()
	until, known := m.appointmentStart(p)
	if !known {
		until = now.Add(holdUnknownStart)
	}
	if !until.After(now) {
		m.finishUnanswered(p) // la cita ya empezó: nada que esperar
		return
	}
	p.RetryCount = retryHoldUntilAppointment
	p.ExpiresAt = until
	p.Timer = time.AfterFunc(until.Sub(now), func() { m.handleTimeout(p.Phone) })
	m.storePending(p.Phone, p)
	if m.persister != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := m.persister.Upsert(ctx, p.Phone, p.Type,
			p.AppointmentID, p.AppointmentSlot, p.WaitingListID, p.BirdMessageID, p.ConversationID, p.ContactPhone,
			p.Unsent, p.RetryCount, p.ExpiresAt); err != nil {
			slog.Error("persist hold until appointment", "phone", utils.MaskPhone(p.Phone), "error", err)
		}
	}
	observability.Emit(observability.TraceNotif(p.AppointmentID), "notif_recordatorio", "held_until_appointment",
		observability.EmitOpts{Phone: p.Phone})
	slog.Info("nectar: recordatorio sin respuesta abierto hasta la cita (sin escalar)",
		"phone", utils.MaskPhone(p.Phone), "appointment_id", p.AppointmentID,
		"until", until.Format(time.RFC3339), "start_known", known)
}

// finishUnanswered cierra en silencio el recordatorio que terminó sin respuesta.
func (m *NotificationManager) finishUnanswered(p *PendingNotification) {
	observability.Emit(observability.TraceNotif(p.AppointmentID), "notif_recordatorio", "no_response_closed",
		observability.EmitOpts{Phone: p.Phone})
	m.closeIdleNectarConversation(p)
}

// appointmentStart lee la hora de inicio de la cita (la recordada o, si no, la de SIESA).
func (m *NotificationManager) appointmentStart(p *PendingNotification) (time.Time, bool) {
	slot := p.AppointmentSlot
	if slot == "" && m.apptSvc != nil && p.AppointmentID != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if appt, _, err := m.apptSvc.FindBlockByAppointmentID(ctx, p.AppointmentID); err == nil && appt != nil {
			slot = appt.TimeSlot
		}
	}
	start, err := time.ParseInLocation("200601021504", slot, time.Local)
	if err != nil {
		return time.Time{}, false
	}
	return start, true
}
