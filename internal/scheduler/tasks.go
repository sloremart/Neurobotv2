package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/monitor"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
	"github.com/neuro-bot/neuro-bot/internal/notifications"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/repository"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// WaitingListRepo interface for waiting list operations in scheduler.
type WaitingListRepo interface {
	ExpireOld(ctx context.Context, days int) (int64, error)
	ExpireStaleNotified(ctx context.Context, hours int) (int64, error)
	GetDistinctWaitingCups(ctx context.Context) ([]string, error)
	GetWaitingByCups(ctx context.Context, cupsCode string, limit int) ([]domain.WaitingListEntry, error)
	UpdateStatus(ctx context.Context, id, status string) error
	MarkNotified(ctx context.Context, id string) (bool, error)
}

// EventLogger logs events for auditing (matches tracking.EventTracker).
type EventLogger interface {
	LogEvent(ctx context.Context, sessionID, phone, eventType string, data map[string]interface{})
}

// InboxCleaner cleans up processed inbox messages.
type InboxCleaner interface {
	DeleteOlderThan(ctx context.Context, hours int) (int64, error)
}

// NotificationHistory consulta si una cita ya recibió un recordatorio (evento notification_sent en
// chat_events). Lo usa el recordatorio de corta antelación para NO duplicar el de las 07:00: quien ya
// fue notificado ayer no recibe un segundo mensaje.
type NotificationHistory interface {
	WasAppointmentNotified(ctx context.Context, appointmentID string) (bool, error)
	// RemindersSentSince devuelve las citas a las que ya salió la plantilla del recordatorio de día
	// antes (notification_sent, type confirmation) desde since. Idempotencia de las re-corridas.
	RemindersSentSince(ctx context.Context, since time.Time) (map[string]bool, error)
}

// ReengageSource entrega los telefonos candidatos al re-enganche matutino (par.8.1 #9).
type ReengageSource interface {
	PhonesForMorningReengage(ctx context.Context) ([]string, error)
}

// FlowMaintainer hace el rollup diario y la purga de la traza de flujos (Fase 3 observabilidad).
type FlowMaintainer interface {
	RollupDay(ctx context.Context, day time.Time) (int64, error)
	PurgeOlderThan(ctx context.Context, days int) (int64, error)
}

// ChatEventsPIIMasker enmascara la PII de chat_events que pasó la retención (C-04), por lotes en
// orden de id desde una marca persistida (local.EventRepo).
type ChatEventsPIIMasker interface {
	PIIMaskStart(ctx context.Context) (int64, error)
	MaskPIIBatch(ctx context.Context, afterID int64, cutoff time.Time, limit int) (lastID, masked int64, err error)
}

// AIAgentTranscriptPurger borra el texto de las conversaciones del asistente que pasó la
// retención (local.AIAgentRepo).
type AIAgentTranscriptPurger interface {
	PurgeTranscripts(ctx context.Context, cutoff time.Time) (int64, error)
}

// UrgentReporter es el aviso urgente de Néctar (monitor.UrgentAlerter): las corridas de
// recordatorios lo disparan cuando se detienen por configuración o dejan demasiados sin enviar.
type UrgentReporter interface {
	Fire(ctx context.Context, trigger monitor.UrgentTrigger, detail string)
}

// Tasks holds dependencies for all scheduler tasks.
type Tasks struct {
	AppointmentRepo repository.AppointmentRepository
	AppointmentSvc  *services.AppointmentService // SOAT month filter for WL check
	BirdClient      *bird.Client
	// VoiceCaller hace la llamada IVR (Telnyx con IVR_PROVIDER=telnyx); nil = BirdClient.
	VoiceCaller     notifications.VoiceCaller
	NotifyManager   *notifications.NotificationManager
	WaitingListRepo WaitingListRepo
	SlotService     *services.SlotService
	ProcedureRepo   repository.ProcedureRepository // for IVR address lookup
	Cfg             *config.Config
	Tracker         EventLogger
	InboxRepo       InboxCleaner              // WAL cleanup (optional)
	Reconciler      *observability.Reconciler // reconciliación de invariantes (Fase 2, optional)
	FlowMaint       FlowMaintainer            // rollup + purga de flow_events (Fase 3, optional)
	ReengageSource  ReengageSource            // re-enganche matutino (optional; nil = tarea muda)
	NotifHistory    NotificationHistory       // dedup del recordatorio de corta antelación (optional; sin él la tarea NO envía — fail-closed)
	Urgent          UrgentReporter            // aviso urgente de Néctar (optional; nil = sin aviso)
	ChatEventsPII   ChatEventsPIIMasker       // retención de PII de chat_events (C-04, optional)
	// AIAgentTranscripts purga el texto del asistente con IA tras AI_AGENT_TRANSCRIPT_DAYS (optional; nil = tarea muda).
	AIAgentTranscripts AIAgentTranscriptPurger

	// piiPassTimeout acota la pasada de la retención de PII (0 = chatEventsPIIPassTimeout) y
	// piiBatchPause es la pausa entre sus lotes (0 = chatEventsPIIBatchPause); para las pruebas.
	piiPassTimeout time.Duration
	piiBatchPause  time.Duration

	// remindersRunning: hay una corrida de recordatorios en curso, del cron o manual (single-flight).
	remindersRunning atomic.Bool
	// voiceRunning: la tarea del IVR está llamando. El reenvío manual no reclama pendientes mientras
	// tanto (el IVR podría estar marcando a ese paciente).
	voiceRunning atomic.Bool
}

// RegisterAll registers the scheduled tasks: the 4 originales (cleanup, recordatorios 07:00, lista de
// espera 06:00, IVR 13:00) + las corridas horarias del recordatorio de corta antelación (06–16h).
func (t *Tasks) RegisterAll(s *Scheduler) {
	// 02:00 — Data cleanup
	s.AddTask(ScheduledTask{
		Name: "data_cleanup",
		Hour: 2, Minute: 0,
		Fn: t.cleanup,
	})

	// 02:30 — Retención de PII de chat_events (C-04): lo que pasó 30 días queda enmascarado.
	// CatchupNighttime: un arranque de día no la recupera (UPDATEs en horario de atención); espera
	// a las 02:30.
	s.AddTask(ScheduledTask{
		Name: "chat_events_pii_retention",
		Hour: 2, Minute: 30,
		Fn:      t.maskOldChatEventsPII,
		Catchup: CatchupNighttime,
	})

	// 02:40 — Retención del texto del asistente con IA (AI_AGENT_TRANSCRIPT_DAYS, 30 por defecto).
	// CatchupNighttime: igual que la de PII, un arranque de día espera a la noche.
	s.AddTask(ScheduledTask{
		Name: "ai_agent_transcript_retention",
		Hour: 2, Minute: 40,
		Fn:      t.purgeAIAgentTranscripts,
		Catchup: CatchupNighttime,
	})

	// 07:00 — WhatsApp reminders for tomorrow's appointments
	// Sunday included: Monday appointments need reminders sent on Sunday
	s.AddTask(ScheduledTask{
		Name: "whatsapp_reminders",
		Hour: 7, Minute: 0,
		Weekdays: []time.Weekday{
			time.Sunday, time.Monday, time.Tuesday, time.Wednesday,
			time.Thursday, time.Friday, time.Saturday,
		},
		Fn:      t.sendWhatsAppReminders,
		Catchup: CatchupDaytime, // L14: WA solo se recupera en horario diurno
	})

	// 07:05 - re-enganche matutino (par.8.1 #9): quienes rebotaron fuera de horario ayer >=17h
	// (picos 18-19h) reciben un "ya estamos disponibles" dentro de su ventana de 24h de WhatsApp.
	s.AddTask(ScheduledTask{
		Name: "morning_reengage",
		Hour: 7, Minute: 5,
		Weekdays: []time.Weekday{
			time.Monday, time.Tuesday, time.Wednesday,
			time.Thursday, time.Friday, time.Saturday,
		},
		Fn:      t.sendMorningReengagement,
		Catchup: CatchupNever,
	})

	// 06:00 — Waiting list check
	s.AddTask(ScheduledTask{
		Name:   "waiting_list_check_06",
		Hour:   6,
		Minute: 0,
		Weekdays: []time.Weekday{
			time.Monday, time.Tuesday, time.Wednesday,
			time.Thursday, time.Friday,
		},
		Fn:      t.checkWaitingList,
		Catchup: CatchupDaytime, // L14: WA solo se recupera en horario diurno
	})

	// 13:00 — IVR calls for non-responders
	// Sunday included: follows up WA reminders sent earlier that day
	s.AddTask(ScheduledTask{
		Name: "voice_reminders",
		Hour: 13, Minute: 0,
		Weekdays: []time.Weekday{
			time.Sunday, time.Monday, time.Tuesday, time.Wednesday,
			time.Thursday, time.Friday, time.Saturday,
		},
		Fn:      t.sendVoiceReminders,
		Timeout: voiceRemindersTimeout,
		Catchup: CatchupNever, // L14: el IVR NO se recupera — solo corre a su hora tras el WA matutino
	})

	// 06:00–16:00 cada hora — recordatorio de CORTA ANTELACIÓN (§8.1 #2): citas de HOY agendadas
	// después de la corrida de las 07:00 de ayer, que por diseño nunca reciben el recordatorio del
	// día antes (25,6% de no-show medido en ese bucket). ADITIVO: no toca whatsapp_reminders.
	// Cada corrida capta las citas cuya hora cae en [ahora+1h, ahora+2h) — una sola vez por cita; su
	// reintento (D-03) cuenta «ahora» desde la hora de la corrida (taskNow).
	// CatchupNever: una corrida perdida no se recupera (su ventana ya pasó); la siguiente cubre la suya.
	// Lun–Sáb (la clínica no opera domingo).
	for h := 6; h <= 16; h++ {
		s.AddTask(ScheduledTask{
			Name: fmt.Sprintf("same_day_reminders_%02d", h),
			Hour: h, Minute: 0,
			Weekdays: []time.Weekday{
				time.Monday, time.Tuesday, time.Wednesday,
				time.Thursday, time.Friday, time.Saturday,
			},
			Fn:      t.sendSameDayReminders,
			Catchup: CatchupNever,
		})
	}
}

// === Task 07:00: WhatsApp Reminders ===

// SendWhatsAppReminders is the public entry point for manual/test triggers.
func (t *Tasks) SendWhatsAppReminders(ctx context.Context) error {
	return t.sendWhatsAppReminders(ctx)
}

func (t *Tasks) sendWhatsAppReminders(ctx context.Context) error {
	return t.runWhatsAppReminders(ctx, false)
}

// ErrVoiceRunning es el reenvío manual pedido con el IVR llamando: no se reenvía nada.
var ErrVoiceRunning = errors.New("reenvío de recordatorios: el IVR está llamando")

// ResendUnsentReminders es el reenvío MANUAL (lo dispara una persona, nunca el cron): la corrida de
// siempre para mañana, que además vuelve a mandar por WhatsApp los recordatorios que quedaron sin
// enviar (pending Unsent intacto, ClaimUnsentForResend). Incidente 2026-12-15: 197 se quedaron sin
// WhatsApp por un dato de un solo paciente.
func (t *Tasks) ResendUnsentReminders(ctx context.Context) error {
	if t.voiceRunning.Load() {
		return nothingSent(ErrVoiceRunning)
	}
	return t.runWhatsAppReminders(ctx, true)
}

func (t *Tasks) runWhatsAppReminders(ctx context.Context, resendUnsent bool) error {
	if t.Cfg != nil && !t.Cfg.WhatsAppNotificationsEnabled {
		slog.Info("whatsapp reminders skipped — notifications disabled (WHATSAPP_NOTIFICATIONS_ENABLED=false)")
		return nil
	}

	// Single-flight: la idempotencia (HasPendingForContact) se mira antes de enviar, así que dos
	// recorridos a la vez pasarían los dos el chequeo y la plantilla saldría (y se cobraría) dos veces.
	// El segundo disparo no envía nada y falla como reintentable: si es el cron, su reintento a los 5 min
	// completa la lista si la corrida en curso murió a medias, y no duplica (HasPendingForContact).
	if !t.remindersRunning.CompareAndSwap(false, true) {
		return nothingSent(ErrRemindersRunning)
	}
	defer t.remindersRunning.Store(false)

	tomorrow := time.Now().AddDate(0, 0, 1).Format("2006-01-02")

	appointments, err := t.AppointmentRepo.FindPendingByDate(ctx, tomorrow)
	if err != nil {
		return nothingSent(fmt.Errorf("fetch tomorrow appointments: %w", err))
	}

	// Group by patient
	patientGroups := groupAppointmentsByPatient(appointments)

	sentToday := t.remindersSentToday(ctx)

	slog.Info("whatsapp reminders", "date", tomorrow, "slots", len(appointments), "patients", len(patientGroups))
	if len(appointments) == 0 {
		return nil
	}

	sent := 0
	skipped := 0
	resent := 0 // reenvío manual: pendientes sin enviar reclamados para volver a mandarlos
	visited := 0
	// configStopped: un error de configuración de Néctar detuvo los ENVÍOS; el recorrido sigue
	// solo para dejar pending (y llamada IVR) a los pacientes que faltaban, sin ninguna apertura.
	configStopped := false
	var inDoubt []string
	// failed cuenta los envíos que fallaron por la línea (fuera de los en duda), para el aviso urgente;
	// rateLimited, cuántos de ellos fueron un 429.
	failed, rateLimited := 0, 0
	defer func() {
		logInDoubtSummary("confirmation", inDoubt)
		t.reportUnsent(ctx, "confirmation", len(inDoubt)+failed, rateLimited, configStopped)
	}()

	for _, group := range patientGroups {
		// Detener envíos si el contexto fue cancelado (apagado)
		if ctx.Err() != nil {
			break
		}
		visited++
		firstAppt := group[0]

		phone := utils.ParseColombianPhone(firstAppt.PatientPhone)
		if phone == "" {
			skipped++
			slog.Warn("skipping reminder - invalid phone",
				"patient_id", firstAppt.PatientID,
				"phone", utils.MaskPhone(firstAppt.PatientPhone))
			continue
		}

		if !t.Cfg.IsPhoneWhitelisted(phone) {
			skipped++
			continue
		}

		// Re-corrida del mismo día (reenvío manual, reintento tras un corte): quien YA recibió hoy la
		// plantilla de esta cita no la recibe otra vez, aunque su pending se haya cerrado al confirmar
		// (2026-12-15: 4 duplicados). Sale de lo que el bot registró, nunca del estado de SIESA: el
		// recordatorio del día antes va a todos, confirmados o no (regla del dueño).
		if sentToday[firstAppt.ID] {
			skipped++
			slog.Debug("skip reminder - ya recibió hoy la plantilla de esta cita", "appointment_id", firstAppt.ID)
			continue
		}

		// Idempotencia (N-37): si ya existe un pending para este teléfono (recordatorio ya enviado
		// hoy; restaurado desde BD tras un reinicio), no reenviar. Hace seguro el re-run del
		// catch-up cuando una corrida previa quedó cortada a media lista: notifica solo a los que
		// faltaban, sin duplicar. En la corrida normal de las 07:00 aún no hay pending para la cita
		// de mañana, así que no altera el flujo establecido. Por CONTACTO: con Néctar el pending vive
		// bajo "nectar:<id>" y el teléfono del paciente va en ContactPhone.
		if t.NotifyManager != nil && t.NotifyManager.HasPendingForContact(phone) {
			// Reenvío manual: el recordatorio que no salió (Unsent intacto de ESTA cita) se reclama y
			// se vuelve a mandar; si falla, las ramas de abajo dejan de nuevo el Unsent para el IVR.
			//nolint:contextcheck // ClaimUnsentForResend no toma ctx por diseño (plazo propio, como RegisterPending)
			if !resendUnsent || t.voiceRunning.Load() || !t.NotifyManager.ClaimUnsentForResend(phone, firstAppt.ID) {
				skipped++
				slog.Debug("skip reminder - already pending (idempotent re-run)", "phone", utils.MaskPhone(phone))
				continue
			}
			resent++
			slog.Info("reenvío manual: recordatorio sin enviar, se intenta por WhatsApp", "appointment_id", firstAppt.ID)
		}

		if configStopped {
			skipped++
			t.registerUnsentReminder(ctx, phone, firstAppt, "config_stop")
			continue
		}

		// Supresión por fallos de entrega (>=2 consecutivos confirmados por el webhook): el
		// template a un número sin WhatsApp se cobra y jamás llega. El IVR de las 13:00 lo llama.
		if t.NotifyManager != nil && !t.NotifyManager.Deliverable(ctx, phone) {
			skipped++
			slog.Warn("skip reminder - entregas de WhatsApp fallando (llamar al paciente)",
				"phone", utils.MaskPhone(phone), "appointment_id", firstAppt.ID)
			if t.Tracker != nil {
				t.Tracker.LogEvent(ctx, "", phone, "reminder_suppressed_no_whatsapp",
					map[string]interface{}{"appointment_id": firstAppt.ID})
			}
			observability.Emit(observability.TraceNotif(firstAppt.ID), "notif_recordatorio", "suppressed_no_whatsapp",
				observability.EmitOpts{Phone: phone})
			t.registerUnsentReminder(ctx, phone, firstAppt, "no_whatsapp")
			continue
		}

		proceduresText := buildReminderProcedures(ctx, group, t.ProcedureRepo)
		if groupRequiresCreatinine(ctx, group, t.ProcedureRepo) {
			proceduresText = appendCreatinineNotice(proceduresText)
		}

		appointmentDate := utils.FormatFriendlyDate(firstAppt.Date)
		appointmentTime := services.FormatTimeSlot(firstAppt.TimeSlot)

		// Send confirmation template
		tmpl := bird.TemplateConfig{
			ProjectID: t.Cfg.BirdTemplateConfirmProjectID,
			VersionID: t.Cfg.BirdTemplateConfirmVersionID,
			Locale:    t.Cfg.BirdTemplateConfirmLocale,
			Params: []bird.TemplateParam{
				{Type: "string", Key: "patient_name", Value: firstAppt.PatientName},
				{Type: "string", Key: "clinic_name", Value: t.Cfg.CenterName},
				{Type: "string", Key: "appointment_date", Value: appointmentDate},
				{Type: "string", Key: "appointment_time", Value: appointmentTime},
				{Type: "string", Key: "procedures", Value: proceduresText},
			},
		}

		// Plantilla proactiva: con Néctar abre la conversación y proactive.Key es la clave de la
		// sesión que contestará ("nectar:<id>"); en Bird, el teléfono de siempre.
		// Si el envío falla, la plantilla NO se reintenta (en duda = posible doble envío): se deja el
		// pending bajo el teléfono para que el IVR de las 13:00 llame al paciente.
		proactive, err := t.BirdClient.SendProactiveTemplate(ctx, phone, tmpl)
		if err != nil {
			if errors.Is(err, bird.ErrConversationWithAgent) {
				skipped++
				t.skipAgentOwned(ctx, phone, "confirmation", firstAppt.ID)
				t.registerUnsentReminder(ctx, phone, firstAppt, "agent_owned")
				continue
			}
			if errors.Is(err, nectar.ErrOpenInDoubt) {
				t.logInDoubt(ctx, phone, "confirmation", firstAppt.ID, err)
				inDoubt = append(inDoubt, firstAppt.ID)
				t.registerUnsentReminder(ctx, phone, firstAppt, "in_doubt")
				continue
			}
			// Configuración de Néctar (clave, plantilla, canal): falla igual con todos. Se dejan de
			// ENVIAR con UN solo error en vez de una apertura condenada por paciente; este paciente y
			// los que faltan quedan con pending para el IVR (configStopped).
			if bird.IsProactiveConfigError(err) {
				t.proactiveConfigStop(ctx, "confirmation", err, len(patientGroups)-visited+1)
				configStopped = true
				skipped++
				t.registerUnsentReminder(ctx, phone, firstAppt, "config_stop")
				continue
			}
			// H148: contacto no alcanzable = resultado esperado del gate (no fallo del servidor).
			// En WARN para no disparar una alerta Telegram por cada paciente username en la
			// corrida diaria; el conteo queda en el evento suppressed_no_whatsapp/funnel.
			if errors.Is(err, nectar.ErrTemplateParamInvalid) {
				// Un dato de ESE paciente (vacío o rechazado por Néctar): no es de configuración, la
				// corrida sigue (incidente 2026-12-15). Va al IVR; el error nombra el dato, sin su valor.
				skipped++
				t.logTemplateParamRejected("confirmation", firstAppt, err)
				t.registerUnsentReminder(ctx, phone, firstAppt, "template_param")
				continue
			}
			if errors.Is(err, bird.ErrNonContactable) {
				slog.Warn("recordatorio suprimido: contacto no alcanzable (sin costo)",
					"phone", utils.MaskPhone(phone), "appointment_id", firstAppt.ID)
				t.registerUnsentReminder(ctx, phone, firstAppt, "non_contactable")
			} else {
				slog.Error("send reminder failed", "phone", utils.MaskPhone(phone), "error", err)
				if lineSendFailure(err) {
					failed++
					if errors.Is(err, bird.ErrLineRateLimited) {
						rateLimited++
					}
				}
				t.registerUnsentReminder(ctx, phone, firstAppt, "send_error")
			}
			continue
		}
		msgID := proactive.MessageID
		slog.Info("reminder template sent", "phone", utils.MaskPhone(phone), "bird_msg_id", msgID)

		// Conversación del pending: la de Néctar, o la de Bird para el Inbox
		convID := t.BirdClient.ProactiveConversationID(phone, proactive) //nolint:contextcheck // la consulta lleva su propio plazo a propósito; no hereda el del llamador.

		// Register pending notification with 6h timer
		t.NotifyManager.RegisterPending(notifications.PendingNotification{
			Type:            "confirmation",
			Phone:           proactive.Key,
			ContactPhone:    proactive.ContactPhone(phone),
			AppointmentID:   firstAppt.ID,
			AppointmentSlot: firstAppt.TimeSlot,
			BirdMessageID:   msgID,
			ConversationID:  convID,
		})

		// Log event (con la clave de la sesión que responderá)
		if t.Tracker != nil {
			t.Tracker.LogEvent(ctx, "", proactive.Key, "notification_sent",
				map[string]interface{}{
					"type":            "confirmation",
					"appointment_id":  firstAppt.ID,
					"bird_msg_id":     msgID,
					"conversation_id": convID,
				})
		}
		observability.Emit(observability.TraceNotif(firstAppt.ID), "notif_recordatorio", "reminder_sent",
			observability.EmitOpts{Phone: phone, RefID: msgID})

		// par.8.1 #8: preparacion del examen (si el catalogo la tiene) como texto aparte.
		// Texto libre: WhatsApp solo lo entrega con la ventana de servicio abierta (el paciente
		// escribio hace <24h). Cerrada = Bird cobra el envio y no llega; se omite — la preparacion
		// completa viaja en la respuesta al confirmar (handleConfirmation). Con Néctar la ventana la
		// dice Néctar: la conversación recién abierta con la plantilla suele tenerla cerrada.
		if t.NotifyManager == nil || t.NotifyManager.WindowOpen(ctx, proactive.Key) {
			t.sendReminderPrep(ctx, proactive.Key, convID, firstAppt.ID, group)
		} else {
			slog.Info("reminder prep skipped: ventana WA cerrada", "phone", utils.MaskPhone(phone))
		}

		sent++

		// Rate limiting: 2 seconds between sends (respeta cancelación)
		if err := sleepWithContext(ctx, 2*time.Second); err != nil {
			break
		}
	}

	slog.Info("whatsapp reminders complete", "sent", sent, "skipped", skipped, "resend_attempted", resent)
	return nil
}

// === Task horaria: recordatorio de CORTA ANTELACIÓN (§8.1 #2) ===

// sameDayWindowCandidates filtra las citas de HOY cuya hora cae en [now+1h, now+2h): cada corrida
// horaria capta así cada cita exactamente una vez, ~1-2h antes de su hora. Excluye canceladas, ya
// confirmadas y TimeSlot no parseable (formato YYYYMMDDHHmm). Función pura para testear la ventana.
func sameDayWindowCandidates(now time.Time, appts []domain.Appointment) []domain.Appointment {
	lo := now.Add(1 * time.Hour)
	hi := now.Add(2 * time.Hour)
	var out []domain.Appointment
	for _, a := range appts {
		if a.Canceled || a.Confirmed {
			continue
		}
		slot, err := time.ParseInLocation("200601021504", a.TimeSlot, now.Location())
		if err != nil {
			continue
		}
		if !slot.Before(lo) && slot.Before(hi) {
			out = append(out, a)
		}
	}
	return out
}

// notStartedBy deja las citas cuya hora es posterior a t (las de TimeSlot no parseable ya las descartó
// la franja).
func notStartedBy(t time.Time, appts []domain.Appointment) []domain.Appointment {
	var out []domain.Appointment
	for _, a := range appts {
		slot, err := time.ParseInLocation("200601021504", a.TimeSlot, t.Location())
		if err == nil && slot.After(t) {
			out = append(out, a)
		}
	}
	return out
}

// sendSameDayReminders envía el recordatorio a citas de HOY que nunca recibieron el del día antes
// (agendadas después de la corrida de las 07:00). Es ADITIVO al flujo existente: misma plantilla,
// mismo mecanismo de respuesta (RegisterPending), pero de un solo disparo (SameDay=true → al vencer
// el timer se limpia en silencio, sin followups ni escalación; ver handleConfirmationTimeout).
// Dedup fail-closed: sin NotifHistory (o si falla la consulta) NO se envía — jamás un doble recordatorio.
func (t *Tasks) sendSameDayReminders(ctx context.Context) error {
	if t.Cfg != nil && (!t.Cfg.WhatsAppNotificationsEnabled || !t.Cfg.SameDayRemindersEnabled) {
		slog.Debug("same-day reminders skipped — disabled by config")
		return nil
	}
	if t.NotifHistory == nil {
		slog.Warn("same-day reminders skipped — NotifHistory not wired (fail-closed, no dedup possible)")
		return nil
	}

	// Un reintento calcula la franja desde la hora de su corrida: si no, las citas entre HH+1 y la
	// hora del reintento + 1h no las capta ninguna corrida (M-7).
	now := taskNow(ctx)
	today := now.Format("2006-01-02")

	appointments, err := t.AppointmentRepo.FindPendingByDate(ctx, today)
	if err != nil {
		return nothingSent(fmt.Errorf("fetch today appointments: %w", err))
	}

	// La franja sale de la hora de la corrida, pero si la lectura de SIESA se colgó más de una hora ya
	// incluye citas que empezaron: esas se descartan contra la hora real, de fin de lectura.
	candidates := notStartedBy(time.Now(), sameDayWindowCandidates(now, appointments))
	if len(candidates) == 0 {
		return nil
	}
	patientGroups := groupAppointmentsByPatient(candidates)
	slog.Info("same-day reminders", "date", today, "window_slots", len(candidates), "patients", len(patientGroups))

	sent := 0
	skipped := 0
	visited := 0
	var inDoubt []string
	// failed cuenta los envíos que fallaron por la línea (fuera de los en duda) y configStopped la detención por
	// configuración: los dos van al aviso urgente de Néctar.
	failed, rateLimited := 0, 0
	configStopped := false
	defer func() {
		logInDoubtSummary("confirmation_same_day", inDoubt)
		t.reportUnsent(ctx, "confirmation_same_day", len(inDoubt)+failed, rateLimited, configStopped)
	}()

	for _, group := range patientGroups {
		if ctx.Err() != nil {
			break
		}
		visited++
		firstAppt := group[0]

		phone := utils.ParseColombianPhone(firstAppt.PatientPhone)
		if phone == "" {
			skipped++
			continue
		}
		if !t.Cfg.IsPhoneWhitelisted(phone) {
			skipped++
			continue
		}
		// Ya hay un pending vivo para este teléfono (p.ej. otro recordatorio en curso) → no duplicar.
		// Por contacto, igual que el de día-antes (con Néctar la clave es "nectar:<id>").
		if t.NotifyManager != nil && t.NotifyManager.HasPendingForContact(phone) {
			skipped++
			continue
		}
		// Supresión por fallos de entrega confirmados (mismo gate que el recordatorio de día-antes).
		if t.NotifyManager != nil && !t.NotifyManager.Deliverable(ctx, phone) {
			skipped++
			slog.Warn("skip same-day reminder - entregas de WhatsApp fallando",
				"phone", utils.MaskPhone(phone), "appointment_id", firstAppt.ID)
			observability.Emit(observability.TraceNotif(firstAppt.ID), "notif_recordatorio", "suppressed_no_whatsapp",
				observability.EmitOpts{Phone: phone})
			continue
		}
		// Dedup contra el recordatorio de las 07:00 (o una corrida horaria previa): si la cita ya fue
		// notificada, no se reenvía. Ante error de consulta, fail-closed (mejor no molestar).
		notified, err := t.NotifHistory.WasAppointmentNotified(ctx, firstAppt.ID)
		if err != nil {
			skipped++
			slog.Warn("same-day reminder skipped - dedup check failed (fail-closed)",
				"appointment_id", firstAppt.ID, "error", err)
			continue
		}
		if notified {
			skipped++
			continue
		}

		proceduresText := buildReminderProcedures(ctx, group, t.ProcedureRepo)
		if groupRequiresCreatinine(ctx, group, t.ProcedureRepo) {
			proceduresText = appendCreatinineNotice(proceduresText)
		}
		tmpl := bird.TemplateConfig{
			ProjectID: t.Cfg.BirdTemplateConfirmProjectID,
			VersionID: t.Cfg.BirdTemplateConfirmVersionID,
			Locale:    t.Cfg.BirdTemplateConfirmLocale,
			Params: []bird.TemplateParam{
				{Type: "string", Key: "patient_name", Value: firstAppt.PatientName},
				{Type: "string", Key: "clinic_name", Value: t.Cfg.CenterName},
				{Type: "string", Key: "appointment_date", Value: utils.FormatFriendlyDate(firstAppt.Date)},
				{Type: "string", Key: "appointment_time", Value: services.FormatTimeSlot(firstAppt.TimeSlot)},
				{Type: "string", Key: "procedures", Value: proceduresText},
			},
		}

		proactive, err := t.BirdClient.SendProactiveTemplate(ctx, phone, tmpl)
		if err != nil {
			if errors.Is(err, bird.ErrConversationWithAgent) {
				skipped++
				t.skipAgentOwned(ctx, phone, "confirmation_same_day", firstAppt.ID)
				continue
			}
			if errors.Is(err, nectar.ErrOpenInDoubt) {
				t.logInDoubt(ctx, phone, "confirmation_same_day", firstAppt.ID, err)
				inDoubt = append(inDoubt, firstAppt.ID)
				continue
			}
			if bird.IsProactiveConfigError(err) {
				t.proactiveConfigStop(ctx, "confirmation_same_day", err, len(patientGroups)-visited+1)
				configStopped = true
				break
			}
			if errors.Is(err, nectar.ErrTemplateParamInvalid) {
				// Un dato de ESE paciente: no detiene la corrida (sin pending: el mismo día no tiene IVR).
				skipped++
				t.logTemplateParamRejected("confirmation_same_day", firstAppt, err)
				continue
			}
			slog.Error("same-day reminder send failed", "phone", utils.MaskPhone(phone), "error", err)
			if lineSendFailure(err) {
				failed++
				if errors.Is(err, bird.ErrLineRateLimited) {
					rateLimited++
				}
			}
			continue
		}
		msgID := proactive.MessageID

		convID := t.BirdClient.ProactiveConversationID(phone, proactive) //nolint:contextcheck // la consulta lleva su propio plazo a propósito; no hereda el del llamador.

		//nolint:contextcheck // RegisterPending no toma ctx por diseño (crea su propio timeout acotado; mismo patrón que waiting_list_check)
		t.NotifyManager.RegisterPending(notifications.PendingNotification{
			Type:            "confirmation",
			Phone:           proactive.Key,
			ContactPhone:    proactive.ContactPhone(phone),
			AppointmentID:   firstAppt.ID,
			AppointmentSlot: firstAppt.TimeSlot,
			BirdMessageID:   msgID,
			ConversationID:  convID,
			SameDay:         true,
		})

		if t.Tracker != nil {
			t.Tracker.LogEvent(ctx, "", proactive.Key, "notification_sent",
				map[string]interface{}{
					"type":            "confirmation_same_day",
					"appointment_id":  firstAppt.ID,
					"bird_msg_id":     msgID,
					"conversation_id": convID,
				})
		}
		observability.Emit(observability.TraceNotif(firstAppt.ID), "notif_recordatorio", "same_day_reminder_sent",
			observability.EmitOpts{Phone: phone, RefID: msgID})

		// Mismo gate de ventana WA que el recordatorio de dia-antes (texto libre no entregable).
		if t.NotifyManager == nil || t.NotifyManager.WindowOpen(ctx, proactive.Key) {
			t.sendReminderPrep(ctx, proactive.Key, convID, firstAppt.ID, group)
		} else {
			slog.Info("same-day prep skipped: ventana WA cerrada", "phone", utils.MaskPhone(phone))
		}

		sent++
		if err := sleepWithContext(ctx, 2*time.Second); err != nil {
			break
		}
	}

	slog.Info("same-day reminders complete", "sent", sent, "skipped", skipped)
	// Corte por ctx cancelado (apagado) es salida limpia, no fallo — mismo patrón que sendWhatsAppReminders.
	return nil //nolint:nilerr
}

// prepTextForGroup arma el texto de PREPARACION de los procedimientos de la cita (par.8.1 #8:
// suenio/EEG/RX tienen 15-20% de no-show; recordar la preparacion reduce inasistencia y estudios
// fallidos). Toma la preparacion del catalogo local; "" si ninguno la tiene. Va completa: si no cabe en un
// mensaje, SendLongText la reparte.
func prepTextForGroup(ctx context.Context, group []domain.Appointment, procRepo repository.ProcedureRepository) string {
	if procRepo == nil {
		return ""
	}
	seen := map[string]bool{}
	var preps []services.PrepItem
	for _, a := range group {
		for _, p := range a.Procedures {
			if p.CupCode == "" || seen[p.CupCode] {
				continue
			}
			seen[p.CupCode] = true
			proc, err := services.PrepRow(ctx, procRepo, p.CupCode)
			if err == nil && proc != nil && strings.TrimSpace(proc.Preparation) != "" {
				preps = append(preps, services.PrepItem{Name: p.CupName, Procedure: &domain.Procedure{Preparation: proc.Preparation}})
			}
		}
	}
	const header = "📋 *Preparacion para tu examen:*"
	switch groups := services.GroupPreparations(preps); len(groups) {
	case 0:
		return ""
	case 1:
		return header + "\n" + groups[0].Preparation
	default:
		return header + services.RenderPreparations(preps, "-", "Video")
	}
}

// skipAgentOwned deja constancia de una plantilla proactiva NO enviada porque el paciente ya conversa
// con un agente en Néctar (409 already_open, mine:false): no se le escribe encima. El pending lo
// decide quien llama (el recordatorio de día-antes lo deja para el IVR; el del mismo día, no).
func (t *Tasks) skipAgentOwned(ctx context.Context, phone, notifType, apptID string) {
	slog.Info("notificación omitida: el paciente conversa con un agente en Néctar",
		"phone", utils.MaskPhone(phone), "type", notifType, "appointment_id", apptID)
	if t.Tracker != nil {
		t.Tracker.LogEvent(ctx, "", phone, "notification_skipped_agent_owned",
			map[string]interface{}{"type": notifType, "appointment_id": apptID})
	}
}

// logInDoubt deja constancia de una apertura en Néctar EN DUDA: la plantilla pudo haber salido. No hay
// clave de sesión y no se reintenta (otra clave = plantilla doble). El pending lo decide quien llama
// (el recordatorio de día-antes lo deja bajo el teléfono para el IVR; el del mismo día, no).
func (t *Tasks) logInDoubt(ctx context.Context, phone, notifType, apptID string, err error) {
	slog.Warn("notificación en duda: la plantilla pudo haber salido, no se reintenta",
		"phone", utils.MaskPhone(phone), "type", notifType, "appointment_id", apptID, "error", err)
	if t.Tracker != nil {
		t.Tracker.LogEvent(ctx, "", phone, "notification_in_doubt",
			map[string]interface{}{"type": notifType, "appointment_id": apptID})
	}
}

// logInDoubtSummary deja UN error por corrida de recordatorios con las aperturas en duda: la plantilla
// pudo no haber llegado y el call center debe saber cuáles son. En el de día-antes esas citas quedan
// con pending bajo el teléfono y el IVR de las 13:00 las llama; el del mismo día no tiene IVR. Solo
// cuántas y qué citas: ningún teléfono.
func logInDoubtSummary(notifType string, apptIDs []string) {
	if len(apptIDs) == 0 {
		return
	}
	slog.Error("recordatorios en duda: la plantilla pudo no haber llegado, revisar en el call center",
		"type", notifType, "count", len(apptIDs), "appointment_ids", strings.Join(apptIDs, ","))
}

// proactiveConfigStop deja el único error de la corrida detenida por configuración de Néctar y
// dispara el aviso urgente de Néctar (sin aviso cableado, solo el error de siempre).
func (t *Tasks) proactiveConfigStop(ctx context.Context, run string, err error, unsent int) {
	bird.ReportProactiveConfigStop(ctx, t.Urgent, run, err, unsent)
}

// lineSendFailure dice si un envío fallido es falla de la línea y cuenta para el aviso urgente. No
// cuentan el tope local de envíos por destinatario, el contacto no alcanzable ni un rechazo
// permanente del destinatario (p. ej. 400 phone_invalid): ninguno se arregla volviendo a Bird.
func lineSendFailure(err error) bool {
	return !bird.IsPermanentSendError(err) && !errors.Is(err, bird.ErrSendRateLimited) &&
		!errors.Is(err, bird.ErrNonContactable)
}

// reportUnsent dispara el aviso urgente si la corrida dejó URGENT_UNSENT_THRESHOLD o más
// recordatorios en duda o con falla de la línea (no los suprimidos ni los de un agente). Una
// corrida detenida por configuración ya avisó con TriggerProactiveStopped y cuántos quedaron: no se
// avisa dos veces por la misma causa. Sin teléfonos. Config.Load garantiza un umbral ≥ 1
// (parsePositiveInt); el max cubre una Config armada a mano con 0, para que 0 sin enviar no avise.
// rateLimited (cuántos fueron un 429) se nombra aparte: un proxy limitando, no Néctar caído.
func (t *Tasks) reportUnsent(ctx context.Context, run string, unsent, rateLimited int, configStopped bool) {
	if t.Urgent == nil || t.Cfg == nil || configStopped || unsent < max(t.Cfg.UrgentUnsentThreshold, 1) {
		return
	}
	detail := fmt.Sprintf("corrida %s: %d recordatorios sin enviar o en duda (umbral %d)",
		run, unsent, t.Cfg.UrgentUnsentThreshold)
	if rateLimited > 0 {
		detail += fmt.Sprintf("; %d por límite de peticiones (HTTP 429)", rateLimited)
	}
	t.Urgent.Fire(ctx, monitor.TriggerRemindersUnsent, detail)
}

// logTemplateParamRejected deja UN error (llega a Telegram) por el recordatorio que no salió por un
// dato de ESE paciente: qué cita (y su fecha y hora), qué dato y por qué, en campos cortos (la alerta
// recorta cada valor) y sin el valor ni el teléfono. La cita se busca en SIESA por su número.
func (t *Tasks) logTemplateParamRejected(run string, appt domain.Appointment, err error) {
	var pe *nectar.TemplateParamError
	if !errors.As(err, &pe) {
		pe = &nectar.TemplateParamError{Reason: err.Error()}
	}
	slog.Error("recordatorio no enviado por WhatsApp: Néctar rechazó un dato de la plantilla (queda para el IVR)",
		"corrida", run,
		"cita", appt.ID,
		"fecha", appt.Date.Format("2006-01-02"),
		"hora", services.FormatTimeSlot(appt.TimeSlot),
		"medico", appt.DoctorID,
		"plantilla", pe.Template,
		"dato", pe.Placeholder,
		"motivo", pe.Reason)
}

// remindersSentToday son las citas a las que ya salió hoy (desde las 00:00 locales) la plantilla del
// recordatorio de día antes. Si la consulta falla se envía como siempre (solo arriesga un duplicado en una
// re-corrida; no enviar dejaría a todos sin recordatorio) con UN error a Telegram.
func (t *Tasks) remindersSentToday(ctx context.Context) map[string]bool {
	if t.NotifHistory == nil {
		return nil
	}
	y, m, d := time.Now().Date()
	sent, err := t.NotifHistory.RemindersSentSince(ctx, time.Date(y, m, d, 0, 0, 0, 0, time.Now().Location()))
	if err != nil {
		slog.Error("recordatorios: no se pudo leer a quién ya se le envió hoy; se envía sin ese filtro", "error", err)
		return nil
	}
	return sent
}

// registerUnsentReminder deja el pending de confirmación de un recordatorio de día-antes que NO salió
// (o quedó en duda), bajo el teléfono del paciente y sin mensaje ni conversación: así el IVR de las
// 13:00 lo llama (el cruce con SIESA en sendVoiceReminders descarta a quien ya confirmó o canceló).
// reason: in_doubt, agent_owned, no_whatsapp, non_contactable, config_stop, template_param o send_error.
func (t *Tasks) registerUnsentReminder(ctx context.Context, phone string, appt domain.Appointment, reason string) {
	if t.NotifyManager == nil {
		return
	}
	//nolint:contextcheck // RegisterPending no toma ctx por diseño (crea su propio timeout acotado; mismo patrón que waiting_list_check)
	if !t.NotifyManager.RegisterPending(notifications.PendingNotification{
		Type:            "confirmation",
		Phone:           phone,
		AppointmentID:   appt.ID,
		AppointmentSlot: appt.TimeSlot,
		Unsent:          true, // el mensaje del paciente sigue el flujo normal; solo el botón cuenta
	}) {
		slog.Error("recordatorio no enviado sin pending: el IVR no llamará a esta cita",
			"appointment_id", appt.ID, "reason", reason)
	}
	if t.Tracker != nil {
		t.Tracker.LogEvent(ctx, "", phone, "notification_send_failed",
			map[string]interface{}{"type": "confirmation", "appointment_id": appt.ID, "reason": reason})
	}
}

// sendReminderPrep envia la preparacion como texto aparte tras la plantilla (la plantilla es fija).
func (t *Tasks) sendReminderPrep(ctx context.Context, phone, convID, apptID string, group []domain.Appointment) {
	prep := prepTextForGroup(ctx, group, t.ProcedureRepo)
	if prep == "" {
		return
	}
	if err := t.BirdClient.SendLongText(phone, convID, prep); err != nil { //nolint:contextcheck // cliente Bird sin ctx (patron existente)
		slog.Warn("reminder prep send failed", "phone", utils.MaskPhone(phone), "error", err)
		return
	}
	if t.Tracker != nil {
		t.Tracker.LogEvent(ctx, "", phone, "reminder_prep_sent", map[string]interface{}{"appointment_id": apptID})
	}
}

// sendMorningReengagement (par.8.1 #9): un mensaje a quienes rebotaron fuera de horario ayer tarde.
func (t *Tasks) sendMorningReengagement(ctx context.Context) error {
	if t.Cfg != nil && (!t.Cfg.WhatsAppNotificationsEnabled || !t.Cfg.MorningReengageEnabled) {
		return nil
	}
	if t.ReengageSource == nil {
		return nil
	}
	phones, err := t.ReengageSource.PhonesForMorningReengage(ctx)
	if err != nil {
		return nothingSent(fmt.Errorf("reengage phones: %w", err))
	}
	sent := 0
	for _, phone := range phones {
		if ctx.Err() != nil {
			break
		}
		// Una sesión de Néctar llega con su clave ("nectar:<id>"): el saludo es texto libre y solo se
		// entrega con la ventana abierta, que en Néctar la publica Néctar. Los teléfonos de Bird
		// siguen exactamente como antes (la consulta ya los filtra por ventana).
		ph := phone
		viaNectar := session.IsNectarSession(phone)
		if !viaNectar {
			ph = utils.ParseColombianPhone(phone)
		}
		if ph == "" || !t.Cfg.IsPhoneWhitelisted(ph) {
			continue
		}
		// Solo Néctar contesta por su ventana: sin puente (ok=false) la clave no es un destino y se
		// salta como antes, sin caer al camino de Bird.
		if viaNectar {
			if open, ok := t.BirdClient.NectarWindowOpen(ctx, ph); !ok || !open {
				continue
			}
		}
		convID := t.BirdClient.GetCachedConversationID(ph)
		//nolint:contextcheck // cliente Bird sin ctx (patron existente)
		if _, err := t.BirdClient.SendText(ph, convID,
			"¡Buenos dias! 😊 Ya estamos disponibles. ¿Te ayudo a agendar tu cita? Escribeme *hola* para comenzar."); err != nil {
			slog.Warn("morning reengage send failed", "phone", utils.MaskPhone(ph), "error", err)
			continue
		}
		if t.Tracker != nil {
			t.Tracker.LogEvent(ctx, "", ph, "reengagement_sent", nil)
		}
		sent++
		if err := sleepWithContext(ctx, 2*time.Second); err != nil {
			break
		}
	}
	slog.Info("morning reengagement complete", "candidates", len(phones), "sent", sent)
	return nil //nolint:nilerr // corte por ctx cancelado = salida limpia
}

// === Task 15:00: Voice Reminders (IVR) ===
//
// Cambio 14: Uses escalation chain instead of broken !HasPending filter.
// Calls patients who completed WA follow-up chain (RetryCount==2),
// then sets post-IVR timer for final agent escalation.

// ivrCall es UNA llamada del IVR: el pending que recibe el DTMF y la cita que se anuncia, que es la
// suya (el DTMF actúa sobre la cita del pending, así que anunciar otra confirmaría lo que no se dijo).
type ivrCall struct {
	pending *notifications.PendingNotification
	appt    domain.Appointment
}

// ivrCalls decide las llamadas de la corrida: una por teléfono (Bird Voice cobra cada una), a la cita
// más próxima entre las de los pendings de ese teléfono. Los demás pendings de ese teléfono no se
// tocan: conservan su timer y su flujo normal, sin marcarse como llamados ni como respondidos. Un
// pending llama solo si su cita sigue en la lectura y con ese teléfono: si no, puede que ya la
// confirmaran o cancelaran.
//
// Se llama al teléfono del paciente (DialPhone): en Bird es la clave del pending; en Néctar la clave es
// "nectar:<id>" y el teléfono viene en ContactPhone, con el mismo formato "+57…" que la clave de Bird.
// Se normaliza igual por defensa (un dato viejo o a mano), sin costo si ya lo está.
func (t *Tasks) ivrCalls(targets []*notifications.PendingNotification, appointments []domain.Appointment) []ivrCall {
	type apptKey struct{ phone, id string }
	appts := make(map[apptKey]domain.Appointment, len(appointments))
	for _, appt := range appointments {
		if phone := utils.ParseColombianPhone(appt.PatientPhone); phone != "" {
			appts[apptKey{phone, appt.ID}] = appt
		}
	}

	var calls []ivrCall
	byPhone := make(map[string]int, len(targets)) // teléfono → índice en calls
	for _, pending := range targets {
		dialPhone := pending.DialPhone()
		if !t.Cfg.IsPhoneWhitelisted(dialPhone) {
			continue
		}
		phone := utils.ParseColombianPhone(dialPhone)
		appt, ok := appts[apptKey{phone, pending.AppointmentID}]
		if !ok {
			continue
		}
		i, seen := byPhone[phone]
		if !seen {
			byPhone[phone] = len(calls)
			calls = append(calls, ivrCall{pending, appt})
			continue
		}
		if call := calls[i]; ivrCallFirst(pending, appt, call) {
			calls[i] = ivrCall{pending, appt}
		}
	}
	return calls
}

// ivrCallFirst dice si (pending, appt) va antes que call: la hora más próxima (TimeSlot es
// YYYYMMDDHHmm, se ordena como texto) y, a igual hora, la clave, porque los pendings llegan sin orden.
func ivrCallFirst(pending *notifications.PendingNotification, appt domain.Appointment, call ivrCall) bool {
	if appt.TimeSlot != call.appt.TimeSlot {
		return appt.TimeSlot < call.appt.TimeSlot
	}
	return pending.Phone < call.pending.Phone
}

// voiceCaller es quien hace la llamada IVR: el inyectado (Telnyx) o, si no hay, Bird.
func (t *Tasks) voiceCaller() notifications.VoiceCaller {
	if t.VoiceCaller != nil {
		return t.VoiceCaller
	}
	return t.BirdClient
}

// voiceRemindersTimeout: las llamadas salen de a pocas (TELNYX_MAX_CONCURRENT) y no caben en el tope
// general de 1 h. Hasta las 15:00, cuando quien no fue llamado empieza a pasar a un asesor.
const voiceRemindersTimeout = 2 * time.Hour

func (t *Tasks) sendVoiceReminders(ctx context.Context) error {
	t.voiceRunning.Store(true)
	defer t.voiceRunning.Store(false)
	if t.Cfg != nil && !t.Cfg.IVRNotificationsEnabled {
		slog.Info("voice reminders skipped — IVR notifications disabled (IVR_NOTIFICATIONS_ENABLED=false)")
		return nil
	}

	// Get patients ready for IVR: RetryCount==0 (followup disabled) or RetryCount==2 (followup enabled)
	targets := t.NotifyManager.GetPendingForIVR()
	if len(targets) == 0 {
		slog.Info("voice reminders: no targets")
		return nil
	}

	// Get tomorrow's appointments for IVR call parameters
	tomorrow := time.Now().AddDate(0, 0, 1).Format("2006-01-02")
	appointments, err := t.AppointmentRepo.FindPendingByDate(ctx, tomorrow)
	if err != nil {
		return nothingSent(fmt.Errorf("fetch appointments for IVR: %w", err))
	}

	sent := 0
	for _, call := range t.ivrCalls(targets, appointments) {
		// Detener llamadas si el contexto fue cancelado (apagado)
		if ctx.Err() != nil {
			break
		}
		pending, appt := call.pending, call.appt
		dialPhone := pending.DialPhone()

		// La lista es de las 13:00: quien respondió (o ya pasó a un asesor) mientras tanto no se llama.
		//nolint:contextcheck // PendingForContact no toma ctx por diseño (plazo propio)
		if now, ok := t.NotifyManager.PendingForContact(pending.Phone); !ok || now.AppointmentID != pending.AppointmentID ||
			now.Type != pending.Type || now.RetryCount != pending.RetryCount {
			slog.Info("voice reminders: ya no está pendiente, sin llamada", "appointment_id", pending.AppointmentID)
			continue
		}

		callID, err := t.placeReminderCall(ctx, dialPhone, appt)
		if err != nil {
			slog.Error("voice call failed", "phone", utils.MaskPhone(dialPhone), "error", err)
			continue
		}

		t.trackReminderCall(ctx, callID, pending.Phone, pending.AppointmentID)

		sent++
		// Rate limit for calls (respeta cancelación)
		if err := sleepWithContext(ctx, 3*time.Second); err != nil {
			break
		}
	}

	slog.Info("voice reminders complete", "sent", sent, "targets", len(targets))
	return nil
}

// === Task 02:00: Cleanup ===

func (t *Tasks) cleanup(ctx context.Context) error {
	// Note: session cleanup is handled by StartInactivityChecker (Fase 20)

	// Expire old waiting list entries: cada una por su expires_at; los días son la cota de la más larga (sueño)
	if t.WaitingListRepo != nil {
		wlExpired, err := t.WaitingListRepo.ExpireOld(ctx, services.SleepWaitingDays)
		if err != nil {
			slog.Error("waiting list cleanup error", "error", err)
		} else if wlExpired > 0 {
			slog.Info("waiting list entries expired by cleanup", "count", wlExpired)
		}

		// Expirar ofertas sin respuesta > 24h (notified pero no agendó): se liberan para no bloquear
		// al paciente ni re-notificarle antes de responder; la oferta se re-evalúa para otros.
		staleExpired, err := t.WaitingListRepo.ExpireStaleNotified(ctx, 24)
		if err != nil {
			slog.Error("waiting list stale-notified cleanup error", "error", err)
		} else if staleExpired > 0 {
			slog.Info("waiting list stale notified expired", "count", staleExpired)
		}
	}

	// Clean up processed inbox messages older than 24h (WAL)
	if t.InboxRepo != nil {
		deleted, err := t.InboxRepo.DeleteOlderThan(ctx, 24)
		if err != nil {
			slog.Error("inbox cleanup error", "error", err)
		} else if deleted > 0 {
			slog.Info("inbox messages cleaned", "deleted", deleted)
		}
	}

	// Borrar historial de notificaciones > 45 días (notification_history) para que no crezca.
	if t.NotifyManager != nil {
		n, err := t.NotifyManager.CleanupHistory(ctx, 45)
		if err != nil {
			slog.Error("notification history cleanup error", "error", err)
		} else if n > 0 {
			slog.Info("notification history cleaned", "deleted", n)
		}
	}

	// Reconciliación de invariantes (Fase 2 observabilidad): cruza acciones del bot vs estado real
	// sobre la ventana reciente y emite anomalías consultables (/anomalies) + alerta Telegram.
	if t.Reconciler != nil {
		t.Reconciler.Run(ctx)
	}

	// Rollup del día anterior + purga de crudos > 45 días (Fase 3 observabilidad): los agregados
	// quedan en flow_daily_stats (sobreviven a la purga) y la tabla de crudos no crece.
	if t.FlowMaint != nil {
		if _, err := t.FlowMaint.RollupDay(ctx, time.Now().AddDate(0, 0, -1)); err != nil {
			slog.Error("flow rollup error", "error", err)
		}
		if purged, err := t.FlowMaint.PurgeOlderThan(ctx, 45); err != nil {
			slog.Error("flow purge error", "error", err)
		} else if purged > 0 {
			slog.Info("flow_events purged", "deleted", purged)
		}
	}

	return nil
}

// === Task 02:30: retención de PII de chat_events (C-04) ===

// Retención de PII de chat_events: a los 30 días el teléfono queda enmascarado y event_data sin las
// claves de PII. No se borra (los KPIs del dashboard leen la tabla entera). Lotes cortos con una
// pausa entre ellos para no encadenar UPDATEs; la pasada tiene más plazo que la de los bucles de
// fondo porque la primera recorre todo el histórico (lo que no alcance sigue al día siguiente desde
// la marca).
const (
	chatEventsPIIRetentionDays = 30
	chatEventsPIIBatchSize     = 500
	chatEventsPIIPassTimeout   = 10 * time.Minute
	chatEventsPIIBatchTimeout  = 2 * time.Minute
	chatEventsPIIBatchPause    = 200 * time.Millisecond
)

// purgeAIAgentTranscripts borra el texto de las conversaciones del asistente iniciadas antes de
// ahora − AI_AGENT_TRANSCRIPT_DAYS. Los conteos de bloqueados y los tokens sobreviven a la purga.
func (t *Tasks) purgeAIAgentTranscripts(ctx context.Context) error {
	if t.AIAgentTranscripts == nil {
		return nil
	}
	days := 30
	if t.Cfg != nil && t.Cfg.AIAgentTranscriptDays >= 1 {
		days = t.Cfg.AIAgentTranscriptDays
	}
	cutoff := time.Now().AddDate(0, 0, -days)
	deleted, err := t.AIAgentTranscripts.PurgeTranscripts(ctx, cutoff)
	if err != nil {
		return fmt.Errorf("purge ai agent transcripts: %w", err)
	}
	slog.Info("ai agent transcript retention", "messages_deleted", deleted, "days", days)
	return nil
}

// maskOldChatEventsPII corre UNA pasada de la retención: lote tras lote hasta que no queda nada
// vencido o vence el plazo de la pasada, que solo impide arrancar el lote siguiente. Cada lote tiene
// su propio ctx, derivado del de la tarea y no del plazo de la pasada. Vencer el plazo es lo
// esperado mientras se recorre el histórico (Info, sigue mañana) y el apagado corta sin más (Warn):
// ninguno es un fallo de la tarea ni sube a Telegram. Solo un error de la base corta y se reporta.
func (t *Tasks) maskOldChatEventsPII(ctx context.Context) error {
	if t.ChatEventsPII == nil {
		return nil
	}
	timeout := t.piiPassTimeout
	if timeout <= 0 {
		timeout = chatEventsPIIPassTimeout
	}
	pause := t.piiBatchPause
	if pause <= 0 {
		pause = chatEventsPIIBatchPause
	}
	deadline := time.Now().Add(timeout)
	cutoff := time.Now().AddDate(0, 0, -chatEventsPIIRetentionDays)

	var total int64
	stopped := func(reason string) error {
		slog.Warn("chat_events PII: pasada cortada", "reason", reason, "rows", total)
		return nil
	}
	batchCtx, cancel := context.WithTimeout(ctx, chatEventsPIIBatchTimeout)
	afterID, err := t.ChatEventsPII.PIIMaskStart(batchCtx)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return stopped("apagado")
		}
		return fmt.Errorf("chat_events pii retention: %w", err)
	}
	for {
		batchCtx, cancel := context.WithTimeout(ctx, chatEventsPIIBatchTimeout)
		lastID, masked, err := t.ChatEventsPII.MaskPIIBatch(batchCtx, afterID, cutoff, chatEventsPIIBatchSize)
		cancel()
		total += masked
		if err != nil {
			if ctx.Err() != nil {
				return stopped("apagado")
			}
			return fmt.Errorf("chat_events pii retention (%d filas enmascaradas): %w", total, err)
		}
		if lastID <= afterID {
			slog.Info("chat_events PII: retención al día", "rows", total)
			return nil
		}
		afterID = lastID
		if time.Now().After(deadline) {
			slog.Info("chat_events PII: venció el plazo de la pasada, sigue mañana desde la marca",
				"rows", total, "last_id", afterID, "timeout", timeout)
			return nil
		}
		select {
		case <-ctx.Done():
			return stopped("apagado")
		case <-time.After(pause):
		}
	}
}

// === Task 08:00: Waiting List Check ===

func (t *Tasks) checkWaitingList(ctx context.Context) error {
	if t.WaitingListRepo == nil {
		slog.Debug("waiting list check: dependencies not available")
		return nil
	}

	// 1. Expirar las vencidas (30 días; las de sueño, 90)
	expired, err := t.WaitingListRepo.ExpireOld(ctx, services.SleepWaitingDays)
	if err != nil {
		slog.Error("expire waiting list", "error", err)
	}
	if expired > 0 {
		slog.Info("waiting list entries expired", "count", expired)
	}

	// 2. Obtener CUPS distintos con entries en estado "waiting"
	cupsCodes, err := t.WaitingListRepo.GetDistinctWaitingCups(ctx)
	if err != nil {
		return nothingSent(fmt.Errorf("get waiting cups: %w", err))
	}

	if len(cupsCodes) == 0 {
		slog.Debug("waiting list check: no waiting entries")
		return nil
	}

	totalNotified := 0

	// El match oferta↔demanda (FIFO con skip + capacidad + claim-then-send) vive en
	// NotifyManager.CheckWaitingListForCups, compartido con el flujo en tiempo real (al liberarse un
	// cupo). La tarea diaria solo lo invoca por cada CUP en espera (los videos, juntos; los estudios de sueño, también).
	if t.NotifyManager == nil {
		slog.Warn("waiting list check: NotifyManager no disponible")
		return nil
	}
	runs := services.WaitingRuns(cupsCodes)
	for i, run := range runs {
		if ctx.Err() != nil {
			break
		}
		notified, configErr := t.NotifyManager.CheckWaitingListForCupsInRun(ctx, run...)
		totalNotified += notified
		if configErr != nil {
			// Configuración de Néctar: el próximo CUP fallaría igual. El error ya quedó registrado.
			slog.Warn("waiting list check detenido por configuración de Néctar",
				"runs_checked", i+1, "runs_total", len(runs))
			break
		}
		// Rate limit entre CUPS (respeta cancelación).
		if err := sleepWithContext(ctx, 2*time.Second); err != nil {
			return err
		}
	}

	slog.Info("waiting list check complete", "cups_checked", len(cupsCodes), "notified", totalNotified)
	return nil
}

// === Helpers ===

// ErrRemindersRunning es el choque con otro disparo de los recordatorios en curso (single-flight, A-08). El
// disparo manual lo distingue de un fallo: no es un error que avisar.
var ErrRemindersRunning = errors.New("whatsapp reminders: ya hay una corrida en curso")

// RemindersRunning dice si hay una corrida de recordatorios en curso, del cron o manual.
func (t *Tasks) RemindersRunning() bool {
	return t.remindersRunning.Load()
}

// nothingSent marca el error de una tarea que falló antes de su primer envío: el scheduler puede
// reintentarla sin duplicar mensajes ni llamadas (D-03).
func nothingSent(err error) error {
	return fmt.Errorf("%w: %w", err, ErrNothingSent)
}

// sleepWithContext espera la duración indicada o retorna antes si el contexto se cancela.
func sleepWithContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// buildReminderProcedures arma el texto de procedimientos del recordatorio. Si el paciente tiene
// VARIAS citas ese día (a horas distintas) incluye la hora de cada una, porque el param
// appointment_time del template solo refleja una; con una sola cita deja solo el nombre (la hora va
// en appointment_time). CupName puede venir igual al código si el catálogo no está cargado: en ese
// caso resuelve el nombre real vía procRepo. Rune-safe y acotado al límite del body de WhatsApp.
// groupRequiresCreatinine indica si alguna cita del grupo es CONTRASTADA (requiere creatinina vigente),
// combinando la observación de SIESA con el nombre del CUP (mismo criterio que al reprogramar). Se usa
// para agregar el aviso de creatinina en el recordatorio de WhatsApp.
func groupRequiresCreatinine(ctx context.Context, group []domain.Appointment, procRepo repository.ProcedureRepository) bool {
	for _, appt := range group {
		var names []string
		for _, proc := range appt.Procedures {
			name := proc.CupName
			if (name == "" || name == proc.CupCode) && procRepo != nil {
				if p, err := procRepo.FindByCode(ctx, utils.BaseCupCode(proc.CupCode)); err == nil && p != nil && p.Name != "" {
					name = p.Name
				}
			}
			names = append(names, name)
		}
		if utils.AppointmentIsContrasted(appt.Observations, names...) {
			return true
		}
	}
	return false
}

// appendCreatinineNotice agrega el aviso de creatinina al texto de procedimientos del recordatorio. Va
// EN UNA SOLA LÍNEA porque WhatsApp no admite saltos de línea en los parámetros de plantilla.
func appendCreatinineNotice(proceduresText string) string {
	return proceduresText + ". IMPORTANTE: por ser un examen con contraste, debes llevar tu examen de creatinina vigente (máximo 30 días de tomado)"
}

func buildReminderProcedures(ctx context.Context, group []domain.Appointment, procRepo repository.ProcedureRepository) string {
	multiAppt := len(group) > 1
	var procedures []string
	for _, appt := range group {
		seen := make(map[string]bool)
		var names []string
		for _, proc := range appt.Procedures {
			code := proc.CupCode
			if code == "" || seen[code] {
				continue
			}
			seen[code] = true
			name := proc.CupName
			if (name == "" || name == code) && procRepo != nil {
				if p, err := procRepo.FindByCode(ctx, utils.BaseCupCode(code)); err == nil && p != nil && p.Name != "" {
					name = p.Name
				}
			}
			if name == "" {
				name = code
			}
			names = append(names, name)
		}
		if len(names) == 0 {
			names = []string{"Procedimiento"}
		}
		entry := strings.Join(names, ", ")
		if multiAppt {
			entry += " (" + services.FormatTimeSlot(appt.TimeSlot) + ")"
		}
		procedures = append(procedures, entry)
	}
	if len(procedures) == 0 {
		return "Procedimiento"
	}
	text := strings.Join(procedures, " y ")
	if r := []rune(text); len(r) > 600 { // límite del body del template de WhatsApp (rune-safe)
		text = string(r[:599]) + "…"
	}
	return text
}

func groupAppointmentsByPatient(appointments []domain.Appointment) map[string][]domain.Appointment {
	groups := make(map[string][]domain.Appointment)
	for _, appt := range appointments {
		groups[appt.PatientID] = append(groups[appt.PatientID], appt)
	}
	return groups
}
