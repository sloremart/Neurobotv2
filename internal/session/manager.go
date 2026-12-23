package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// ErrActiveSessionExists lo devuelve Create cuando el índice único uq_active_phone (migración 032)
// rechaza una segunda sesión activa/escalada para el mismo teléfono. FindOrCreate lo maneja re-leyendo
// la sesión ganadora (cierra el race M3 worker↔NotificationManager sin compartir candado).
var ErrActiveSessionExists = errors.New("active session already exists for phone")

// SessionRepo define la interfaz que necesita el manager (implementada por local.SessionRepo)
type SessionRepo interface {
	FindActiveByPhone(ctx context.Context, phone string) (*Session, error)
	FindCurrentByPhone(ctx context.Context, phone string) (*Session, error)
	Create(ctx context.Context, session *Session) error
	Save(ctx context.Context, session *Session) error
	UpdateStatus(ctx context.Context, sessionID, status string) error
	UpdateConversationIDByPhone(ctx context.Context, phone, conversationID string) error
	RenewExpiry(ctx context.Context, sessionID string, expiresAt time.Time) error
	MarkEscalated(ctx context.Context, sessionID, teamID string) error
	ResumeSession(ctx context.Context, sessionID, newState string, timeoutMinutes int) error
	SetContext(ctx context.Context, sessionID, key, value string) error
	SetContextBatch(ctx context.Context, sessionID string, kvs map[string]string) error
	GetContext(ctx context.Context, sessionID, key string) (string, error)
	GetAllContext(ctx context.Context, sessionID string) (map[string]string, error)
	ClearContext(ctx context.Context, sessionID string, keys ...string) error
	ClearAllContext(ctx context.Context, sessionID string) error
	FindInactiveSessions(ctx context.Context, idleMinutes int) ([]InactiveSession, error)
	FindExpiredEscalatedSessions(ctx context.Context) ([]ExpiredEscalatedSession, error)
	FindEscalatedSessions(ctx context.Context) ([]EscalatedSession, error)
	TouchPatientActivity(ctx context.Context, sessionID string, expiresAt time.Time) error
	TouchAgentActivity(ctx context.Context, phone string) error
	IncrementAgentReminders(ctx context.Context, sessionID string) error
	MarkAbandoned(ctx context.Context, sessionID string) error
	CompleteActiveByPhone(ctx context.Context, phone string) error
	SetContactIdentifier(ctx context.Context, sessionID, contact string) error
}

// InactivityBirdClient defines the Bird client methods needed by the inactivity checker.
type InactivityBirdClient interface {
	SendText(to, conversationID, text string) (string, error)
	SendInternalText(phone, conversationID, text string) (string, error)
	UnassignFeedItem(phone, conversationID string, closed bool) error
	CloseFeedItems(phone, conversationID string) error
}

// EventLogger defines the event tracking method needed by the inactivity checker.
type EventLogger interface {
	LogEvent(ctx context.Context, sessionID, phone, event string, data map[string]interface{})
}

// InactivityDeps holds dependencies for the inactivity checker goroutine.
type InactivityDeps struct {
	BirdClient  InactivityBirdClient
	Tracker     EventLogger
	ReminderMin int // Minutes before sending the single reminder (active sessions)
	CloseMin    int // Minutes before silent close of an active session (must be > ReminderMin)

	// Escalated chats (agente humano)
	EscalationCloseMin int // Cierre por silencio del PACIENTE (no del agente)
	// NectarEscalationCloseMin es el umbral de cierre por silencio de las sesiones nectar:*.
	// Es más largo que el de Bird porque Néctar NO manda mensaje_entrante mientras el agente es
	// dueño de la conversación (last_patient_msg_at no se mueve): el fin normal de una escalación
	// de Néctar es conversacion_resuelta y este cierre es solo la red de seguridad. 0 = no cierra.
	NectarEscalationCloseMin int
	AgentReminderMin         int // Minutos sin respuesta del agente antes de recordarle
	AgentReminderMax         int // Máximo de recordatorios por ventana de espera
	// Resumer devuelve al bot las escalaciones no atendidas por el agente (no-show). nil = no actúa
	// (en ese caso el no-show no se procesa y la escalación sigue hasta el cierre por silencio).
	Resumer EscalationResumer
	// NextOpen devuelve la próxima apertura del horario después de t; acota la exención de las
	// escalaciones encoladas para el próximo día (escalationExempt). nil = la exención no caduca.
	NextOpen func(time.Time) time.Time
	// Hours devuelve el horario de atención VIGENTE (cfg.Hours(): el de siempre o el de Néctar),
	// leído en cada decisión para seguir sus cambios en vivo. Con él, el no-show y los
	// recordatorios al agente de Bird cuentan solo minutos abiertos (openWait). nil = reloj
	// (TESTING_ALWAYS_OPEN y pruebas viejas).
	Hours func() config.BusinessHours
	// AIAgentAbandoned cierra como abandonada la bitácora del asistente con IA (ai_agent_conversations)
	// de una sesión que se cierra por inactividad estando con él. nil = sin asistente.
	AIAgentAbandoned func(ctx context.Context, conversationID int64)
}

// birdNoShowWallCap es el tope de reloj del «sin atender» de Bird desde el último mensaje del
// paciente: el aviso de devolución tiene que salir con la ventana de 24 h de WhatsApp abierta
// (Bird cobra también el envío que falla). Es el mismo tope que la cola de Néctar.
const birdNoShowWallCap = time.Duration(config.DefaultQueueMaxWaitMin) * time.Minute

// noShowWallCapAt es el instante del tope de reloj del «sin atender» de Bird: 20 h desde el último
// mensaje del paciente (birdNoShowWallCap). Si ese instante cae fuera de la ventana de avisos al
// paciente (config.PatientNoticeWindow, 07–20 h), el «No pudimos conectarte…» saldría de
// madrugada: se adelanta a las 19:59 del día anterior (o del mismo día si el tope cae a las
// 20:00 o después; la ventana es [07, 20), así que las 20:00 ya quedan fuera), siempre dentro de
// las 24 h de WhatsApp. Nunca antes de la ventana de reloj desde escalated_at (anchorWindow), el
// ancla contra el bucle no-show↔re-escalación. loc es la zona del reloj del checker.
func noShowWallCapAt(lastPatientMsg, escalationAnchor time.Time, anchorWindow time.Duration, loc *time.Location) time.Time {
	capAt := lastPatientMsg.Add(birdNoShowWallCap).In(loc)
	w := config.PatientNoticeWindow
	if !w.Open(capAt) {
		day := capAt
		if capAt.Hour() < w.StartHour {
			day = capAt.AddDate(0, 0, -1)
		}
		capAt = time.Date(day.Year(), day.Month(), day.Day(), w.EndHour-1, 59, 0, 0, loc)
	}
	if floor := escalationAnchor.Add(anchorWindow); capAt.Before(floor) {
		capAt = floor
	}
	return capAt
}

// openWait es cuánto lleva esperando desde `since` según el reloj del «sin atender» de Bird: los
// minutos con el horario abierto (deps.Hours), o el reloj sin horario cableado.
func openWait(deps InactivityDeps, since, now time.Time) time.Duration {
	if deps.Hours == nil {
		return now.Sub(since)
	}
	return deps.Hours().OpenDuration(since, now)
}

// EscalationRecorder registra el ciclo de vida de cada escalación en la tabla `escalations`
// (una fila por escalación, para el SLA y el KPI por paso). Opcional (nil = no registra).
type EscalationRecorder interface {
	TouchAgent(ctx context.Context, phone string) error
	Resume(ctx context.Context, phone string) error
	Close(ctx context.Context, phone string) error
	Expire(ctx context.Context, sessionID string) error
	NoShow(ctx context.Context, sessionID string) error // agente nunca atendió → bot retoma
	// SetResolution guarda quién resolvió y quién escaló en la escalación ABIERTA del teléfono;
	// va antes de Close, que le pone el outcome.
	SetResolution(ctx context.Context, phone, resolvedBy, escalatedBy string) error
}

// EscalationResumer devuelve al bot una escalación que el agente NUNCA atendió (no-show): reanuda la
// sesión en su pre_escalation_state y re-muestra el paso al paciente. Lo implementa el worker (necesita
// la state machine para re-promptear); el checker de escalaciones lo invoca. Opcional (nil = no actúa).
type EscalationResumer interface {
	ResumeEscalationNoShow(phone string)
}

type SessionManager struct {
	repo        SessionRepo
	mutex       *PhoneMutex
	timeout     time.Duration
	escalations EscalationRecorder
	// passTimeout acota cada consulta del checker de inactividad (0 = utils.BackgroundPassTimeout).
	passTimeout time.Duration
}

func NewSessionManager(repo SessionRepo, timeoutMinutes int) *SessionManager {
	return &SessionManager{
		repo:    repo,
		mutex:   NewPhoneMutex(),
		timeout: time.Duration(timeoutMinutes) * time.Minute,
	}
}

// SetEscalationRecorder inyecta el registro por-escalación (opcional).
func (m *SessionManager) SetEscalationRecorder(e EscalationRecorder) { m.escalations = e }

// FindForAgentCommand devuelve la sesión que ocupa el cupo del teléfono (activa o escalada), AUNQUE
// esté vencida, con su contexto cargado. Un comando de agente NUNCA debe crear sesión: la escalada
// vencida es invisible para FindOrCreate (filtra expires_at) pero bloquea el Create → el comando
// fallaba con ErrActiveSessionExists en bucle (el checker lo re-encolaba cada minuto). Devuelve nil
// sin error si no hay sesión activa/escalada.
func (m *SessionManager) FindForAgentCommand(ctx context.Context, phone string) (*Session, error) {
	s, err := m.repo.FindCurrentByPhone(ctx, phone)
	if err != nil || s == nil {
		return nil, err
	}
	ctxMap, err := m.repo.GetAllContext(ctx, s.ID)
	if err != nil {
		return nil, err
	}
	s.Context = ctxMap
	return s, nil
}

// FindOrCreate busca sesión activa o crea una nueva.
// Retorna (session, isNew, error).
func (m *SessionManager) FindOrCreate(ctx context.Context, phone string) (*Session, bool, error) {
	s, err := m.repo.FindActiveByPhone(ctx, phone)
	if err != nil {
		return nil, false, err
	}

	if s != nil {
		// Cargar contexto desde BD
		ctxMap, err := m.repo.GetAllContext(ctx, s.ID)
		if err != nil {
			return nil, false, err
		}
		s.Context = ctxMap
		return s, false, nil
	}

	// Crear nueva sesión
	newSession := &Session{
		ID:           uuid.New().String(),
		PhoneNumber:  phone,
		CurrentState: "CHECK_BUSINESS_HOURS",
		Status:       StatusActive,
		ExpiresAt:    time.Now().Add(m.timeout),
		Context:      make(map[string]string),
	}

	if err := m.repo.Create(ctx, newSession); err != nil {
		// M3: otra ruta (worker/NotificationManager) creó la sesión activa de este teléfono entre nuestro
		// FindActiveByPhone y el Create (índice único uq_active_phone). Re-leemos la ganadora en vez de
		// duplicar — así nunca quedan dos sesiones activas para el mismo teléfono.
		//
		// La re-lectura usa FindCurrentByPhone, NO FindActiveByPhone: el índice único no mira expires_at
		// y esta vista tampoco, así que ve también la sesión VENCIDA que ocupa el cupo (típico de una
		// escalación que nadie cerró). Con la vista filtrada por vencimiento la recuperación quedaba
		// ciega y el paciente recibía "estamos experimentando dificultades técnicas" en cada mensaje
		// mientras viviera la fantasma (auditoría ciclo 129/130: 9 ocurrencias en 5 días).
		if errors.Is(err, ErrActiveSessionExists) {
			if existing, ferr := m.repo.FindCurrentByPhone(ctx, phone); ferr == nil && existing != nil {
				ctxMap, cerr := m.repo.GetAllContext(ctx, existing.ID)
				if cerr != nil {
					return nil, false, cerr
				}
				existing.Context = ctxMap
				return existing, false, nil
			}
		}
		return nil, false, err
	}

	return newSession, true, nil
}

// AttachContact guarda en la sesión el contacto de su conversación de Néctar (D2): la columna
// sessions.contact_identifier —de donde chat_events y escalations lo copian al insertar— y la
// clave de contexto CtxContactIdentifier. Vacío no borra nada (un fallo al leerlo no es «sin
// contacto»); el mismo valor no se reescribe. Si el contexto se vació (ClearAllContext) pero la
// columna sigue, solo se repone el contexto.
func (m *SessionManager) AttachContact(ctx context.Context, s *Session, contact string) error {
	if contact == "" {
		return nil
	}
	if s.ContactIdentifier != contact {
		if err := m.repo.SetContactIdentifier(ctx, s.ID, contact); err != nil {
			return err
		}
		s.ContactIdentifier = contact
	}
	if s.GetContext(CtxContactIdentifier) != contact {
		return m.SetContext(ctx, s, CtxContactIdentifier, contact)
	}
	return nil
}

// RenewTimeout renueva el expires_at con cada mensaje (TTL de liveness de la sesión).
// Lo usa tanto el flujo del paciente como el del agente, así que NO toca los relojes de
// actividad del paciente — para eso está TouchPatientActivity.
//
// Como TouchPatientActivity, NUNCA acorta el vencimiento: el comando de un agente sobre una
// escalación encolada para el próximo día hábil (ExtendExpiry) no la devuelve al TTL normal.
func (m *SessionManager) RenewTimeout(ctx context.Context, s *Session) error {
	if renewed := time.Now().Add(m.timeout); renewed.After(s.ExpiresAt) {
		s.ExpiresAt = renewed
	}
	return m.repo.RenewExpiry(ctx, s.ID, s.ExpiresAt)
}

// ExtendExpiry estira el vencimiento de la sesión hasta `until`, y NUNCA lo acorta.
//
// Existe por la escalación ENCOLADA para el próximo día hábil: el TTL normal
// (SESSION_TIMEOUT_MINUTES) se agota antes de que abran, y una escalada vencida deja de existir
// para todo lo que filtra expires_at (la respuesta del agente, el refresco del conversation_id).
// El plazo lo calcula quien sabe del horario —este paquete no lo conoce—; aquí solo se persiste.
// No acorta porque el vencimiento que la sesión ya tiene puede venir de un mensaje más reciente.
func (m *SessionManager) ExtendExpiry(ctx context.Context, s *Session, until time.Time) error {
	if !until.After(s.ExpiresAt) {
		return nil
	}
	s.ExpiresAt = until
	return m.repo.RenewExpiry(ctx, s.ID, until)
}

// TouchPatientActivity registra un mensaje inbound del paciente: renueva el TTL y sella el reloj de
// actividad del paciente (last_patient_msg_at), reiniciando la ventana de recordatorios al agente.
// Debe llamarse SOLO desde el flujo del paciente (no desde comandos del agente).
//
// NUNCA acorta el vencimiento: una escalación encolada para el próximo día hábil vive hasta la
// apertura + 8 h (ExtendExpiry), y un mensaje del paciente mientras espera no puede devolverla
// al TTL normal. En el caso común el vencimiento previo es menor que now+timeout y se renueva
// como siempre. La sesión llega cargada de la BD, así que s.ExpiresAt es el vigente.
func (m *SessionManager) TouchPatientActivity(ctx context.Context, s *Session) error {
	if renewed := time.Now().Add(m.timeout); renewed.After(s.ExpiresAt) {
		s.ExpiresAt = renewed
	}
	return m.repo.TouchPatientActivity(ctx, s.ID, s.ExpiresAt)
}

// TouchAgentActivity sella last_agent_msg_at para la sesión escalada del teléfono (si existe).
// La invoca el webhook outbound cuando el agente responde; frena el recordatorio al agente.
func (m *SessionManager) TouchAgentActivity(ctx context.Context, phone string) error {
	if m.escalations != nil {
		if err := m.escalations.TouchAgent(ctx, phone); err != nil {
			slog.Warn("escalation touch agent failed", "error", err)
		}
	}
	return m.repo.TouchAgentActivity(ctx, phone)
}

// SaveState persiste el estado y contexto de la sesión después de procesar un handler
func (m *SessionManager) SaveState(ctx context.Context, s *Session, nextState string, updateCtx map[string]string, clearCtx []string) error {
	s.CurrentState = nextState

	// Guardar sesión
	if err := m.repo.Save(ctx, s); err != nil {
		return err
	}

	// Borrar contexto primero (para que un set posterior en la misma cadena tenga precedencia)
	if len(clearCtx) > 0 {
		if err := m.repo.ClearContext(ctx, s.ID, clearCtx...); err != nil {
			return err
		}
		// Borrar en memoria también
		for _, k := range clearCtx {
			delete(s.Context, k)
		}
	}

	// Actualizar contexto (después del clear, para que el set gane sobre el clear)
	if len(updateCtx) > 0 {
		if err := m.repo.SetContextBatch(ctx, s.ID, updateCtx); err != nil {
			return err
		}
		// Actualizar en memoria también
		for k, v := range updateCtx {
			s.SetContext(k, v)
		}
	}

	return nil
}

// SetContext guarda un valor de contexto (BD + memoria)
func (m *SessionManager) SetContext(ctx context.Context, s *Session, key, value string) error {
	if err := m.repo.SetContext(ctx, s.ID, key, value); err != nil {
		return err
	}
	s.SetContext(key, value)
	return nil
}

// SetContextBatch guarda múltiples valores de contexto (BD + memoria)
func (m *SessionManager) SetContextBatch(ctx context.Context, s *Session, kvs map[string]string) error {
	if err := m.repo.SetContextBatch(ctx, s.ID, kvs); err != nil {
		return err
	}
	for k, v := range kvs {
		s.SetContext(k, v)
	}
	return nil
}

// ClearAllContext borra todo el contexto de la sesión (BD + memoria)
func (m *SessionManager) ClearAllContext(ctx context.Context, s *Session) error {
	if err := m.repo.ClearAllContext(ctx, s.ID); err != nil {
		return err
	}
	s.Context = make(map[string]string)
	// El paciente identificado vive también en columnas de la sesión (no en el contexto). Un reinicio
	// lo olvida igual: si no, el siguiente paciente de la misma conversación heredaba su nombre y
	// documento en el resumen del asesor (N12). El SaveState que sigue al reinicio persiste los vacíos.
	s.PatientID, s.PatientDoc, s.PatientName = "", "", ""
	s.PatientAge, s.PatientGender, s.PatientEntity = 0, "", ""
	s.MenuOption = ""
	return nil
}

// SetResolution deja en la escalación abierta de la sesión quién la resolvió y quién la escaló
// (conversacion_resuelta de Néctar). Hay que llamarlo ANTES de Complete: Complete cierra la
// escalación y después ya no hay fila abierta que encontrar. Sin registro de escalaciones no hace
// nada.
func (m *SessionManager) SetResolution(ctx context.Context, s *Session, resolvedBy, escalatedBy string) error {
	if m.escalations == nil {
		return nil
	}
	return m.escalations.SetResolution(ctx, s.PhoneNumber, resolvedBy, escalatedBy)
}

// Complete marca la sesión como completada
func (m *SessionManager) Complete(ctx context.Context, s *Session) error {
	// Si se completa una sesión ESCALADA (p.ej. el agente cerró con /bot cerrar), marca la escalación.
	if s.Status == StatusEscalated && m.escalations != nil {
		if err := m.escalations.Close(ctx, s.PhoneNumber); err != nil {
			slog.Warn("escalation close failed", "error", err)
		}
	}
	s.Status = StatusCompleted
	return m.repo.UpdateStatus(ctx, s.ID, StatusCompleted)
}

// CompleteAsNoShow completa la sesión como Complete, pero si estaba escalada deja la escalación en
// 'agent_no_show' (y sella resumed_at, igual que el no-show de Bird) en vez de 'completed'. Lo usa
// la cola vencida de Néctar: ningún asesor tomó el caso. No llama a Close: la escalación ya
// quedó marcada y Close solo buscaría otra abierta del mismo teléfono.
func (m *SessionManager) CompleteAsNoShow(ctx context.Context, s *Session) error {
	if s.Status == StatusEscalated && m.escalations != nil {
		if err := m.escalations.NoShow(ctx, s.ID); err != nil {
			slog.Warn("escalation no-show mark failed", "error", err)
		}
	}
	s.Status = StatusCompleted
	return m.repo.UpdateStatus(ctx, s.ID, StatusCompleted)
}

// Escalate marca la sesión como escalada a agente con tracking de equipo.
func (m *SessionManager) Escalate(ctx context.Context, s *Session, teamID string) error {
	s.Status = StatusEscalated
	s.EscalatedTeam = teamID
	now := time.Now()
	s.EscalatedAt = &now
	if err := m.repo.MarkEscalated(ctx, s.ID, teamID); err != nil {
		return err
	}
	// Una persona tomó la conversación: lo que recordaba el asistente ya no sirve.
	for _, k := range AIAgentMemoryKeys {
		delete(s.Context, k)
	}
	if err := m.repo.ClearContext(ctx, s.ID, AIAgentMemoryKeys...); err != nil {
		slog.Warn("clear ai agent memory on takeover failed", "session_id", s.ID, "error", err)
	}
	return nil
}

// ResumeFromEscalation transitions a session from escalated back to active at a specific state.
func (m *SessionManager) ResumeFromEscalation(ctx context.Context, s *Session, targetState string) error {
	s.Status = StatusActive
	s.CurrentState = targetState
	now := time.Now()
	s.ResumedAt = &now
	s.ExpiresAt = now.Add(m.timeout)
	if m.escalations != nil {
		if err := m.escalations.Resume(ctx, s.PhoneNumber); err != nil {
			slog.Warn("escalation resume failed", "error", err)
		}
	}
	return m.repo.ResumeSession(ctx, s.ID, targetState, int(m.timeout.Minutes()))
}

// ResumeFromEscalationNoShow reanuda igual que ResumeFromEscalation pero marca la escalación como
// 'agent_no_show' (el agente nunca atendió), no como 'returned'. Lo usa el worker al devolver al bot
// una escalación que agotó los recordatorios sin respuesta del agente.
func (m *SessionManager) ResumeFromEscalationNoShow(ctx context.Context, s *Session, targetState string) error {
	s.Status = StatusActive
	s.CurrentState = targetState
	now := time.Now()
	s.ResumedAt = &now
	s.ExpiresAt = now.Add(m.timeout)
	if m.escalations != nil {
		if err := m.escalations.NoShow(ctx, s.ID); err != nil {
			slog.Warn("escalation no-show mark failed", "error", err)
		}
	}
	return m.repo.ResumeSession(ctx, s.ID, targetState, int(m.timeout.Minutes()))
}

// UpdateConversationID persiste el conversationID en la sesión activa/escalada del teléfono.
// H2: hace un UPDATE DIRIGIDO de solo esa columna (no FindActiveByPhone + Save de la fila completa).
// El viejo enfoque corría desde el webhook outbound FUERA del phone-lock y, al reescribir toda la
// fila desde un snapshot viejo, podía revertir current_state y la PII del paciente a mitad de un
// agendamiento (lost update). Un UPDATE de una columna no puede pisar el resto de la fila.
func (m *SessionManager) UpdateConversationID(ctx context.Context, phone, conversationID string) error {
	if phone == "" || conversationID == "" {
		return nil
	}
	if err := m.repo.UpdateConversationIDByPhone(ctx, phone, conversationID); err != nil {
		slog.Error(
			"update_conversation_id_failed",
			"phone", utils.MaskPhone(phone),
			"conversation_id", conversationID,
			"error", err,
		)
		return err
	}
	return nil
}

// PhoneMutex retorna el mutex para uso del worker pool
func (m *SessionManager) PhoneMutex() *PhoneMutex {
	return m.mutex
}

// StartInactivityChecker runs a goroutine that checks for inactive sessions every minute.
// For active sessions: sends reminders at configured intervals and auto-closes after final timeout.
// For escalated sessions: marks as abandoned when SESSION_TIMEOUT_MINUTES expires and closes Bird feed item.
func (m *SessionManager) StartInactivityChecker(ctx context.Context, deps InactivityDeps) {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	var checking atomic.Bool // prevents concurrent checks if a tick takes > 1 min

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !checking.CompareAndSwap(false, true) {
				slog.Debug("inactivity check skipped, previous still running")
				continue
			}
			m.runInactivityPass(ctx, deps)
			checking.Store(false)
		}
	}
}

// runInactivityPass es UNA pasada del checker: sesiones activas inactivas y chats escalados. Cada
// parte corre con su propio plazo (D-07): con MySQL colgado la pasada termina, `checking` se suelta
// y el tick siguiente vuelve a intentar; y una parte colgada no deja sin pasada a la otra.
func (m *SessionManager) runInactivityPass(ctx context.Context, deps InactivityDeps) {
	utils.RunPass(ctx, "inactive-sessions", m.passTimeout, func(ctx context.Context) {
		m.checkInactiveSessions(ctx, deps)
	})
	utils.RunPass(ctx, "escalated-sessions", m.passTimeout, func(ctx context.Context) {
		m.checkEscalatedSessions(ctx, deps)
	})
}

// checkInactiveSessions handles reminder sending and auto-close for active sessions.
// Two tiers: (1) single reminder at ReminderMin, (2) silent close at CloseMin.
func (m *SessionManager) checkInactiveSessions(ctx context.Context, deps InactivityDeps) {
	// Query sessions idle for at least the reminder threshold
	sessions, err := m.repo.FindInactiveSessions(ctx, deps.ReminderMin)
	if err != nil {
		if ctx.Err() == nil { // pasada vencida: el error ya lo deja RunPass
			slog.Error("inactivity check error", "error", err)
		}
		return
	}

	for _, s := range sessions {
		if ctx.Err() != nil {
			return // pasada vencida o apagado: las que faltan, en la pasada siguiente
		}
		rowCtx, cancel := utils.RowContext(ctx)
		m.checkInactiveSession(rowCtx, deps, s)
		cancel()
	}
}

// checkInactiveSession decide UNA sesión activa inactiva. ctx es el de la fila (utils.RowContext):
// el cierre y su traza se completan aunque la pasada venza a mitad.
func (m *SessionManager) checkInactiveSession(ctx context.Context, deps InactivityDeps, s InactiveSession) {
	elapsed := time.Since(s.LastActivity)
	elapsedMin := int(elapsed.Minutes())

	// Cierre: normalmente exige que el recordatorio ya se marcó (Reminders>=1). FALLBACK
	// anti-sesión-inmortal (misma clase que el incidente 11/12-ago-2026): si la marca nunca se
	// pudo persistir (SetContext fallando), sin este OR la sesión no cerraba NUNCA y se
	// reevaluaba cada minuto; pasada una ventana extra de ReminderMin se cierra igual.
	if elapsedMin >= deps.CloseMin && (s.Reminders >= 1 || elapsedMin >= deps.CloseMin+deps.ReminderMin) {
		// Cierre por inactividad = ABANDONO (no "completada"): el paciente dejó de responder.
		// Antes se marcaba 'completed', mezclando abandono con finalización real en sessions.status.
		if err := m.repo.UpdateStatus(ctx, s.ID, StatusAbandoned); err != nil {
			slog.Error("inactivity close failed", "session_id", s.ID, "error", err)
			return
		}
		// Privacidad: el documento y los estudios del flujo de resultados, y la transcripción del
		// asistente con IA, no quedan en una sesión cerrada. El contador de entradas al asistente se
		// conserva (no es de la estancia).
		if err := m.repo.ClearContext(ctx, s.ID, slices.Concat(ResultsFlowKeys, AIAgentFlowKeys, AIAgentMemoryKeys)...); err != nil {
			slog.Warn("clear results context on inactivity close failed", "session_id", s.ID, "error", err)
		}
		if id, err := strconv.ParseInt(s.AIAgentConvID, 10, 64); err == nil && id > 0 && deps.AIAgentAbandoned != nil {
			deps.AIAgentAbandoned(ctx, id)
		}
		if s.ConversationID != "" {
			_ = deps.BirdClient.CloseFeedItems(s.PhoneNumber, s.ConversationID)
		}
		if deps.Tracker != nil {
			markCtx, cancel := utils.MarkContext(ctx) // tras CloseFeedItems (Bird, sin ctx)
			// state y CUPS alimentan la vista Fricción del dashboard (abandono por paso y por especialidad).
			data := map[string]interface{}{"idle_minutes": elapsedMin, "state": s.CurrentState}
			if s.CupsCode != "" && inactivityCupsPattern.MatchString(s.CupsCode) {
				data["cups_code"] = s.CupsCode
			}
			if codes := inactivityCupsCodes(s.CupsCode, s.OCRCupsJSON); len(codes) > 0 {
				data["cups_codes"] = codes
			}
			deps.Tracker.LogEvent(markCtx, s.ID, s.PhoneNumber, "session_closed_inactivity", data)
			cancel()
		}
		slog.Info("session closed by inactivity",
			"session_id", s.ID, "phone", utils.MaskPhone(s.PhoneNumber), "idle_min", elapsedMin)
		observability.Emit(observability.TraceSession(s.ID), "infra", "session_abandoned",
			observability.EmitOpts{
				Phone: s.PhoneNumber,
				Attrs: map[string]interface{}{"duration_ms": elapsed.Milliseconds()},
			})

	} else if elapsedMin >= deps.ReminderMin && s.Reminders == 0 {
		// El "¿Sigues ahí?" se ELIMINÓ (2026-08-31): no se envía en ningún estado. Buena parte de
		// esos avisos ni siquiera se podían entregar —la ventana de servicio de 24 h del paciente
		// ya había cerrado— y Bird los rechazaba con "no active session… use an approved template",
		// cobrando el intento igual. Al que seguía dentro de la ventana tampoco le aportaba nada:
		// si volvía, volvía solo.
		//
		// La MARCA se conserva aunque ya no se envíe nada: es la que mantiene el cierre en
		// CloseMin. Sin ella, el fallback anti-sesión-inmortal de arriba retrasaría cada cierre
		// hasta CloseMin+ReminderMin. El cierre sigue siendo SILENCIOSO: no hay ningún mensaje
		// que le anuncie al paciente que su sesión se cerró, ni aquí ni después.
		if err := m.repo.SetContext(ctx, s.ID, "inactivity_reminders", "1"); err != nil {
			slog.Error("set reminder mark failed", "session_id", s.ID, "error", err)
		}
	}
}

// closeEscalatedBySilence cierra una escalación porque el PACIENTE lleva en silencio más de
// EscalationCloseMin: marca la sesión abandonada, expira la escalación y cierra el feed del
// canal. En Néctar, CloseFeedItems devuelve nil aunque Néctar responda 404 (ErrNotMine), así
// que ese caso cuenta como cierre exitoso.
func (m *SessionManager) closeEscalatedBySilence(ctx context.Context, deps InactivityDeps, s EscalatedSession, patientSilent time.Duration) {
	if err := m.repo.MarkAbandoned(ctx, s.ID); err != nil {
		slog.Error("mark escalated abandoned failed", "session_id", s.ID, "error", err)
		return
	}
	if m.escalations != nil {
		if err := m.escalations.Expire(ctx, s.ID); err != nil {
			slog.Warn("escalation expire failed", "session_id", s.ID, "error", err)
		}
	}
	if s.ConversationID != "" {
		if err := deps.BirdClient.CloseFeedItems(s.PhoneNumber, s.ConversationID); err != nil {
			slog.Warn("close feed on escalated close failed", "session_id", s.ID, "error", err)
		}
	}
	if deps.Tracker != nil {
		markCtx, cancel := utils.MarkContext(ctx) // tras CloseFeedItems (Bird, sin ctx)
		deps.Tracker.LogEvent(markCtx, s.ID, s.PhoneNumber, "escalation_expired", map[string]interface{}{
			"patient_silent_min": int(patientSilent.Minutes()),
		})
		cancel()
	}
	observability.Emit(observability.TraceSession(s.ID), "escalacion", "escalation_expired",
		observability.EmitOpts{
			Phone: s.PhoneNumber,
			Attrs: map[string]interface{}{"duration_ms": patientSilent.Milliseconds()},
		})
	slog.Info("escalated session closed by patient silence",
		"session_id", s.ID, "phone", utils.MaskPhone(s.PhoneNumber),
		"patient_silent_min", int(patientSilent.Minutes()))
}

// NectarSilenceWallCap es el tope de reloj del cierre por silencio de Néctar (que cuenta horas
// hábiles): pasado, se cierra aunque el horario casi no haya abierto. Cubre un puente festivo
// largo (viernes 16:00 → martes 13:00 son ~93 h). El chequeo de zombis lo usa como gracia extra.
const NectarSilenceWallCap = 96 * time.Hour

// nectarSilenceAnchor devuelve desde cuándo se cuenta el silencio del paciente en una sesión de
// Néctar. Normalmente es su último mensaje; pero en una escalación ENCOLADA para el próximo día
// ese mensaje es de la víspera (~12 h antes de abrir) y, al caducar la exención, el primer tick
// la cerraría como abandonada. Para la encolada el silencio se cuenta desde la apertura.
func nectarSilenceAnchor(s EscalatedSession, nextOpen func(time.Time) time.Time) time.Time {
	since := s.LastPatientMsg
	if s.QueuedForNextDay && nextOpen != nil && !s.EscalatedAt.IsZero() {
		if open := nextOpen(s.EscalatedAt); open.After(since) {
			since = open
		}
	}
	return since
}

// checkEscalatedSessions, por cada chat escalado, decide UNA de dos cosas:
//  1. Cerrar (marcar abandonado + cerrar feed) si el PACIENTE lleva EscalationCloseMin en silencio.
//     El silencio del agente NUNCA cierra el chat (last_patient_msg_at solo lo mueve el paciente).
//  2. Si el paciente sigue esperando y el agente no ha respondido, recordarle al agente vía Inbox
//     cada AgentReminderMin (hasta AgentReminderMax) sin molestar al paciente.
func (m *SessionManager) checkEscalatedSessions(ctx context.Context, deps InactivityDeps) {
	sessions, err := m.repo.FindEscalatedSessions(ctx)
	if err != nil {
		if ctx.Err() == nil { // pasada vencida: el error ya lo deja RunPass
			slog.Error("escalated sessions check error", "error", err)
		}
		return
	}

	now := time.Now()
	for _, s := range sessions {
		if ctx.Err() != nil {
			return // pasada vencida o apagado: las que faltan, en la pasada siguiente
		}
		// La fila corre con su propio ctx: un recordatorio enviado queda con su marca y un cierre
		// con su escalación expirada aunque la pasada venza a mitad.
		rowCtx, cancel := utils.RowContext(ctx)
		m.checkEscalatedSession(rowCtx, deps, s, now)
		cancel()
	}
}

// checkEscalatedSession decide UNA sesión escalada (ver checkEscalatedSessions). ctx es el de la
// fila (utils.RowContext).
func (m *SessionManager) checkEscalatedSession(ctx context.Context, deps InactivityDeps, s EscalatedSession, now time.Time) {
	patientSilent := now.Sub(s.LastPatientMsg)
	agentEverReplied := s.LastAgentMsg != nil

	// Escalación encolada para el próximo día: ni cierre por silencio ni no-show mientras
	// dure la espera (escalationExempt).
	if escalationExempt(s, now, deps.NextOpen) {
		slog.Debug("escalation exempt: encolada para el próximo día",
			"session_id", s.ID, "phone", utils.MaskPhone(s.PhoneNumber))
		return
	}

	// Néctar: la cola es de Néctar, así que NO corren el no-show ni los recordatorios al
	// agente. Lo único que el bot hace con la sesión es cerrarla por silencio del PACIENTE
	// (aunque ningún agente haya respondido: no hay Resumer al que devolverla).
	//
	// El silencio cuenta minutos con el horario ABIERTO (openWait), no reloj (2026-12-14): un caso
	// escalado a las 16:00 no se cierra a medianoche; el asesor de la mañana lo encuentra. Sin
	// horario cableado, reloj como antes.
	// Tope de reloj (NectarSilenceWallCap): con un horario que casi no abre (festivos seguidos,
	// horario de Néctar vacío) la escalación no queda viva sin fin.
	if IsNectarSession(s.PhoneNumber) {
		anchor := nectarSilenceAnchor(s, deps.NextOpen)
		silent := openWait(deps, anchor, now)
		if now.Sub(anchor) >= NectarSilenceWallCap {
			silent = now.Sub(anchor)
		}
		if deps.NectarEscalationCloseMin > 0 && silent >= time.Duration(deps.NectarEscalationCloseMin)*time.Minute {
			m.closeEscalatedBySilence(ctx, deps, s, now.Sub(anchor)) // métrica: silencio de reloj
		}
		return
	}

	// (0) Agente NO-SHOW: el agente NUNCA respondió y ya pasó la ventana de recordatorios
	// (AgentReminderMin*(Max+1); con 75 y Max=3 → 300 min = 5h, un intervalo tras el 3er
	// recordatorio de los 225). NO es abandono del paciente
	// (estaba esperando una respuesta que no llegó) → se DEVUELVE al bot en su paso (el worker
	// re-promptea) y se marca 'agent_no_show' para la métrica del agente. Requiere el resumer.
	//
	// ANCLA DOBLE (incidente 11/12-ago-2026): la ventana debe haber pasado desde el último
	// mensaje del paciente Y desde que ESTA escalación se creó (escalated_at). Con solo
	// last_patient_msg, una re-escalación heredaba un silencio ya >300min y el no-show
	// re-disparaba al MINUTO (tick del checker) → bucle no-show↔re-escalación, 1 WhatsApp/min
	// por paciente toda la noche. MarkEscalated sella escalated_at=NOW() en cada escalación,
	// así toda escalación nueva obtiene su ventana completa. Fallback a last_patient_msg si
	// la fila es vieja y no tiene escalated_at.
	noShowWindow := time.Duration(deps.AgentReminderMin*(deps.AgentReminderMax+1)) * time.Minute
	escalationAnchor := s.EscalatedAt
	if escalationAnchor.IsZero() {
		escalationAnchor = s.LastPatientMsg
	}
	//
	// HORARIO (2026-11-28): la ventana cuenta minutos con el horario abierto (openWait), no
	// reloj: una escalación de las 17:00 la ve el asesor de la mañana siguiente, no un no-show a
	// las 22:00. Tope: a las 20 h de reloj desde el último mensaje del paciente dispara igual
	// (birdNoShowWallCap; si cae fuera de la ventana de avisos, a las 19:59 anteriores:
	// noShowWallCapAt), pero también con la ventana de reloj cumplida desde escalated_at, para
	// que una re-escalación con el mensaje del paciente viejo no vuelva al bucle de arriba.
	noShowDue := openWait(deps, s.LastPatientMsg, now) >= noShowWindow &&
		openWait(deps, escalationAnchor, now) >= noShowWindow
	byWallCap := false
	if !noShowDue && deps.Hours != nil {
		byWallCap = !now.Before(noShowWallCapAt(s.LastPatientMsg, escalationAnchor, noShowWindow, now.Location()))
		noShowDue = byWallCap
	}
	if !agentEverReplied && deps.Resumer != nil && deps.AgentReminderMin > 0 && noShowDue {
		deps.Resumer.ResumeEscalationNoShow(s.PhoneNumber)
		slog.Info("escalation no-show: agente nunca atendió, devolviendo al bot",
			"session_id", s.ID, "phone", utils.MaskPhone(s.PhoneNumber),
			"patient_silent_min", int(patientSilent.Minutes()), "reminders_sent", s.RemindersSent,
			"by_wall_cap", byWallCap)
		return
	}

	// (1) Cierre por silencio del PACIENTE — solo si el agente YA atendió al menos una vez. Si el
	// agente nunca atendió, lo maneja (0) no-show; el fallback (sin resumer) cierra igual para no
	// fugar la sesión.
	if deps.EscalationCloseMin > 0 && patientSilent >= time.Duration(deps.EscalationCloseMin)*time.Minute &&
		(agentEverReplied || deps.Resumer == nil) {
		m.closeEscalatedBySilence(ctx, deps, s, patientSilent)
		return
	}

	// (2) Recordatorio al agente: el paciente espera y el agente no ha respondido a su último mensaje.
	if deps.AgentReminderMin <= 0 || s.ConversationID == "" {
		return
	}
	agentReplied := s.LastAgentMsg != nil && !s.LastAgentMsg.Before(s.LastPatientMsg)
	if agentReplied || s.RemindersSent >= deps.AgentReminderMax {
		return
	}
	// Próximo recordatorio en AgentReminderMin * (enviados + 1) minutos ABIERTOS tras el último
	// mensaje del paciente (openWait); con el tope de reloj del no-show cumplido, sale el pendiente.
	dueAfter := time.Duration(deps.AgentReminderMin*(s.RemindersSent+1)) * time.Minute
	waited := openWait(deps, s.LastPatientMsg, now)
	if deps.Hours != nil && patientSilent >= birdNoShowWallCap {
		waited = patientSilent
	}
	if waited < dueAfter {
		return
	}
	reminder := fmt.Sprintf(
		"Recordatorio interno: el paciente lleva %s esperando respuesta en este chat escalado. "+
			"Por favor atiéndelo. (aviso %d de %d)",
		formatMinutes(int(patientSilent.Minutes())), s.RemindersSent+1, deps.AgentReminderMax,
	)
	_, err := deps.BirdClient.SendInternalText(s.PhoneNumber, s.ConversationID, reminder)
	// Lo que sigue registra un envío que ya salió (o que Bird rechazó): con un ctx nuevo, creado tras
	// el envío, para que un envío lento no deje la marca sin guardar y el recordatorio se repita.
	ctx, cancel := utils.MarkContext(ctx)
	defer cancel()
	if err != nil {
		// BUG-005: si Bird responde que la conversación ya NO está activa (el agente la cerró),
		// el recordatorio nunca tendrá éxito. Sin esto, el checker reintentaba cada minuto
		// indefinidamente (no incrementa RemindersSent en el error) hasta la expiración a las 6h.
		// La conversación cerrada = el agente terminó el chat → cerrar la escalación, igual que el
		// cierre por silencio del paciente.
		if errors.Is(err, bird.ErrConversationNotActive) {
			if cerr := m.repo.MarkAbandoned(ctx, s.ID); cerr != nil {
				slog.Error("close escalated on inactive conversation failed", "session_id", s.ID, "error", cerr)
				return
			}
			if m.escalations != nil {
				// Con su propio ctx: un MarkAbandoned lento no le gasta el plazo y deja la escalación abierta.
				expireCtx, expireCancel := utils.MarkContext(ctx)
				if eerr := m.escalations.Expire(expireCtx, s.ID); eerr != nil {
					slog.Warn("escalation expire failed", "session_id", s.ID, "error", eerr)
				}
				expireCancel()
			}
			if deps.Tracker != nil {
				deps.Tracker.LogEvent(ctx, s.ID, s.PhoneNumber, "escalation_closed_conversation_inactive", nil)
			}
			observability.Emit(observability.TraceSession(s.ID), "escalacion", "agent_closed",
				observability.EmitOpts{Phone: s.PhoneNumber, Reason: "conversation_inactive"})
			slog.Info("escalated session closed: bird conversation inactive (agente la cerró)",
				"session_id", s.ID, "phone", utils.MaskPhone(s.PhoneNumber))
			return
		}
		slog.Error("agent reminder send failed", "session_id", s.ID, "conversation_id", s.ConversationID, "error", err)
		// ENDURECIMIENTO anti-retry-1/min (cacería 12-ago-2026): un error GENÉRICO persistente
		// (Bird caído, 403, conversación borrada…) reintentaba cada tick del checker sin avanzar
		// el contador — hasta ~300 intentos por sesión. El fallo CONSUME el intento: el siguiente
		// espera su ventana normal y el total queda acotado a AgentReminderMax, como los éxitos.
		// (BUG-005 arriba maneja aparte el caso conversación-inactiva, que cierra la escalación.)
		if ierr := m.repo.IncrementAgentReminders(ctx, s.ID); ierr != nil {
			slog.Error("increment agent reminders (tras fallo de envío) failed", "session_id", s.ID, "error", ierr)
		}
		return
	}
	if err := m.repo.IncrementAgentReminders(ctx, s.ID); err != nil {
		slog.Error("increment agent reminders failed", "session_id", s.ID, "error", err)
	}
	if deps.Tracker != nil {
		deps.Tracker.LogEvent(ctx, s.ID, s.PhoneNumber, "agent_reminder_sent", map[string]interface{}{
			"reminder_n":         s.RemindersSent + 1,
			"patient_silent_min": int(patientSilent.Minutes()),
		})
	}
	observability.Emit(observability.TraceSession(s.ID), "escalacion", "agent_reminder_sent",
		observability.EmitOpts{
			Phone: s.PhoneNumber,
			Attrs: map[string]interface{}{"n": s.RemindersSent + 1, "duration_ms": patientSilent.Milliseconds()},
		})
	slog.Info("agent reminder sent",
		"session_id", s.ID, "phone", utils.MaskPhone(s.PhoneNumber),
		"reminder_n", s.RemindersSent+1, "patient_silent_min", int(patientSilent.Minutes()))
}

// formatMinutes convierte minutos a texto legible: "1 hora", "2 horas", "1 hora 30 minutos", etc.
func formatMinutes(m int) string {
	if m < 0 {
		m = 0 // L17: un override con CLOSE_MIN <= REMINDER_MIN daría closeIn negativo → "-5 minutos"
	}
	if m < 60 {
		return fmt.Sprintf("%d minutos", m)
	}
	h := m / 60
	rem := m % 60
	var hText string
	if h == 1 {
		hText = "1 hora"
	} else {
		hText = fmt.Sprintf("%d horas", h)
	}
	if rem == 0 {
		return hText
	}
	return fmt.Sprintf("%s %d minutos", hText, rem)
}
