package notifications

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/monitor"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// PendingNotification tracks a proactive notification awaiting response.
type PendingNotification struct {
	Type  string // "confirmation", "reschedule", "cancellation", "waiting_list"
	Phone string // clave del pending: el teléfono (Bird) o la clave de sesión "nectar:<id>" (Néctar)
	// ContactPhone: teléfono E.164 del paciente cuando Phone es una clave de sesión de Néctar.
	// Vacío = Phone ya es el teléfono (Bird). Lo usan la idempotencia por teléfono y el IVR.
	ContactPhone string
	// Unsent: el recordatorio NO salió (se registró igual para que el IVR de las 13:00 llame). Con
	// esta marca solo el botón de la plantilla cuenta como respuesta; cualquier otro mensaje sigue
	// el flujo normal del bot (HandleInvalidInput no lo consume). Se persiste.
	Unsent bool
	// PassThrough: el paciente tocó «Seguir con mi cita» con este aviso en espera. Sus mensajes siguen al worker
	// (HandleInvalidInput no los consume) y solo los botones del propio aviso lo resuelven; el IVR y el
	// vencimiento no cambian. No se persiste: tras un reinicio se pierde y el aviso vuelve a pedir sus botones.
	PassThrough   bool
	AppointmentID string
	// AppointmentSlot: fecha y hora (TimeSlot YYYYMMDDHHmm) de la cita recordada, si se conoce. Se
	// persiste: si la respuesta queda pendiente de SIESA (D-04), detecta la cita movida con el mismo id.
	AppointmentSlot string
	WaitingListID   string // only for waiting_list type
	// WLTrigger: origen de la notificación WL (WLTriggerSlotRelease | WLTriggerDailyCheck) — viaja
	// al contexto de la sesión y al reason de lista_espera/booked (KPI recuperación de cupos).
	// No se persiste: tras un reinicio, el booked de un pending restaurado queda sin reason (edge menor).
	WLTrigger      string
	BirdMessageID  string
	ConversationID string
	CallID         string // Bird IVR call ID (set after PlaceCall, persisted for restart recovery)
	// SameDay: la cita es HOY (recordatorio de corta antelación). Solo cambia la PALABRA "mañana"→"hoy"
	// en los textos de followup; con false (default y todo el flujo preexistente) los textos son
	// EXACTAMENTE los de siempre. No se persiste: tras un reinicio un followup diría "mañana" (edge menor).
	SameDay       bool
	Timer         *time.Timer
	RetryCount    int
	InvalidInputs int // free-text messages received while waiting for button press
	CreatedAt     time.Time
	// ExpiresAt es el instante de vencimiento de la entrada vigente. N-19: handleTimeout lo
	// re-valida antes de actuar, para no procesar como "vencida" una entrada que fue re-armada
	// (p.ej. el timer post-IVR de MarkIVRSent) cuando la dispara un trigger viejo.
	ExpiresAt time.Time
}

// DialPhone devuelve el teléfono al que se llama o se compara al paciente: ContactPhone si lo hay,
// si no la clave (en Bird la clave ya es el teléfono).
func (p PendingNotification) DialPhone() string {
	if p.ContactPhone != "" {
		return p.ContactPhone
	}
	return p.Phone
}

// sessionContact es el contacto con el que queda la sesión que el NotificationManager abre desde
// este pending: el teléfono del paciente tal como lo da Néctar (E.164 sin «+») cuando la clave es de
// una conversación de Néctar; "" en Bird, donde la sesión sale como siempre.
func (p PendingNotification) sessionContact() string {
	if p.ContactPhone == "" || !session.IsNectarSession(p.Phone) {
		return ""
	}
	return strings.TrimPrefix(p.ContactPhone, "+")
}

// attachNewSessionContact deja el contacto en una sesión que todavía no se insertó: la columna
// contact_identifier (Create la inserta) y la clave de contexto CtxContactIdentifier (viaja en el
// SetContextBatch que sigue). Es lo que SessionManager.AttachContact deja en una sesión ya creada,
// sin un UPDATE más. Vacío no toca nada (Bird).
func attachNewSessionContact(sess *session.Session, sessCtx map[string]string, contact string) {
	if contact == "" {
		return
	}
	sess.ContactIdentifier = contact
	sessCtx[session.CtxContactIdentifier] = contact
}

// WaitingListFinder reads/updates waiting list entries (avoids importing repo/local directly).
type WaitingListFinder interface {
	FindByID(ctx context.Context, id string) (*domain.WaitingListEntry, error)
	UpdateStatus(ctx context.Context, id, status string) error
	// ResolveIfNotified pasa la entrada a un estado terminal SOLO si sigue en 'notified' (evita
	// pisar una entrada ya 'scheduled' desde el bot). Devuelve true si esta llamada la resolvió.
	ResolveIfNotified(ctx context.Context, id, status string) (bool, error)
}

// SessionCreator creates sessions and sets context (avoids importing repo/local directly).
type SessionCreator interface {
	Create(ctx context.Context, s *session.Session) error
	// FindCurrentByPhone devuelve la sesión que OCUPA el cupo único del teléfono (activa o escalada),
	// SIN filtrar por vencimiento — el mismo predicado del índice único. Es la vista que hay que
	// consultar antes de crear: una escalada ya vencida sigue bloqueando el INSERT.
	FindCurrentByPhone(ctx context.Context, phone string) (*session.Session, error)
	SetContextBatch(ctx context.Context, sessionID string, kvs map[string]string) error
	// GetContext lee una clave del contexto de la sesión ("" si no está).
	GetContext(ctx context.Context, sessionID, key string) (string, error)
	UpdateStatus(ctx context.Context, sessionID, status string) error
	CompleteActiveByPhone(ctx context.Context, phone string) error
	// RenewExpiry fija el vencimiento de la sesión (y toca su última actividad).
	RenewExpiry(ctx context.Context, sessionID string, expiresAt time.Time) error
	// LastPatientMessageAt: último mensaje DEL paciente en cualquier sesión del teléfono (nil si
	// nunca escribió) — la referencia de la ventana de servicio de 24h de WhatsApp.
	LastPatientMessageAt(ctx context.Context, phone string) (*time.Time, error)
}

// VirtualEnqueuer enqueues virtual messages for the worker pool.
type VirtualEnqueuer interface {
	EnqueueVirtual(phone string)
}

// PreparationFinder looks up procedure preparation data.
type PreparationFinder interface {
	FindByCode(ctx context.Context, code string) (*domain.Procedure, error)
}

// NotificationPersister persists pending notifications to the database.
type NotificationPersister interface {
	Upsert(ctx context.Context, phone, nType, apptID, apptSlot, wlID, birdMsgID, convID, contactPhone string, unsent bool, retryCount int, expiresAt time.Time) error
	UpdateCallID(ctx context.Context, phone, callID string) error
	// Rekey cambia la clave de la fila de oldPhone a newPhone, con su conversación y su contacto
	// (adopción del pending de un recordatorio fallido por una conversación de Néctar).
	Rekey(ctx context.Context, oldPhone, newPhone, convID, contactPhone string) error
	Resolve(ctx context.Context, phone, status string) error
	DeleteHistoryOlderThan(ctx context.Context, days int) (int64, error)
	FindExpired(ctx context.Context) ([]PendingRow, error)
	FindAll(ctx context.Context) ([]PendingRow, error)
}

// CallTracker persists IVR call records to the database for KPI tracking.
type CallTracker interface {
	InsertCall(ctx context.Context, callID, phone, appointmentID string) error
	UpdateCallResult(ctx context.Context, callID, status, result string) error
}

// PendingRow represents a pending notification row from the database.
type PendingRow struct {
	Phone           string
	Type            string
	AppointmentID   string
	AppointmentSlot string
	WaitingListID   string
	BirdMessageID   string
	ConversationID  string
	ContactPhone    string
	Unsent          bool
	CallID          string
	RetryCount      int
	ExpiresAt       time.Time
	CreatedAt       time.Time
}

// EventLogger logs notification events for auditing.
type EventLogger interface {
	LogEvent(ctx context.Context, sessionID, phone, eventType string, data map[string]interface{})
}

// SlotSearcher checks slot availability (used by Cambio 13 real-time WL check).
type SlotSearcher interface {
	GetAvailableSlots(ctx context.Context, query services.SlotQuery) ([]services.AvailableSlot, error)
	// VideoPlaces son los lugares para video de esos cupos con los equipos y las camas que quedan libres.
	VideoPlaces(ctx context.Context, slots []services.AvailableSlot) (*services.VideoPlaces, error)
	// SleepFreeUnits es cuántos pacientes de sueño caben en las noches con cupo y cuántos de ellos con CPAP.
	SleepFreeUnits(ctx context.Context) (beds, cpap int, err error)
}

// PatientReader lee la ficha del paciente en SIESA. La usa la lista de espera para el teléfono de
// las entradas que nacieron en una sesión de Néctar (guardan la clave "nectar:<id>", no un teléfono).
type PatientReader interface {
	FindByID(ctx context.Context, id string) (*domain.Patient, error)
}

// FutureAppointmentChecker checks if a patient already has a future appointment for a CUPS.
type FutureAppointmentChecker interface {
	HasFutureForCup(ctx context.Context, patientID, cupCode string) (bool, error)
}

// WaitingListChecker reads and updates waiting list entries for real-time notification.
type WaitingListChecker interface {
	GetWaitingByCups(ctx context.Context, cupsCode string, limit int) ([]domain.WaitingListEntry, error)
	// GetWaitingByCupsIn returns waiting entries for ANY of the given CUPS, FIFO — el pool de
	// candidatos de un slot liberado (todos los CUPS elegibles de su médico+asuntos).
	GetWaitingByCupsIn(ctx context.Context, cupsCodes []string, limit int) ([]domain.WaitingListEntry, error)
	MarkNotified(ctx context.Context, id string) (bool, error)
	UpdateStatus(ctx context.Context, id, status string) error
}

// AgendaAsuntoResolver devuelve los asuntos que atiende una agenda (SIESA), para saber a qué CUPS
// puede reutilizarse un slot liberado.
type AgendaAsuntoResolver interface {
	GetAsuntosByAgenda(ctx context.Context, agendaID int) ([]int, error)
}

// EligibleCupsResolver devuelve los CUPS que un médico puede realizar dentro de un conjunto de
// asuntos (cups_medico ∩ asuntos), para armar el pool elegible de un slot liberado.
type EligibleCupsResolver interface {
	FindCupsForDoctorAndAsuntos(ctx context.Context, medicoID int, asuntos []int) ([]string, error)
}

// NotificationManager handles responses to proactive WhatsApp templates.
type NotificationManager struct {
	pending         sync.Map // phone → *PendingNotification
	callIDMap       sync.Map // callId → phone (for IVR DTMF result correlation)
	testCalls       sync.Map // callId → time.Time de las llamadas de prueba del IVR (RegisterTestCall)
	contactIndex    sync.Map // ContactPhone → clave del pending (UNA por contacto, ver storePending)
	birdClient      *bird.Client
	apptSvc         *services.AppointmentService
	cfg             *config.Config
	waitingListRepo WaitingListFinder
	// wlCoverage revisa el convenio de una entrada de lista de espera antes de avisarla (nil = no se
	// revisa). Ver SetWaitingListCoverage.
	wlCoverage     WaitingListCoverage
	sessionRepo    SessionCreator
	workerPool     VirtualEnqueuer
	procRepo       PreparationFinder
	addrMapper     *services.AddressMapper
	persister      NotificationPersister
	siesaPending   SiesaPendingStore // respuestas al recordatorio pendientes de SIESA (nil = sin diferir)
	callTracker    CallTracker
	tracker        EventLogger
	escalations    EscalationRecorder
	deliverability DeliverabilityChecker // supresión de templates a números sin WhatsApp (nil = off)

	// Cambio 13: real-time WL notification on cancellation
	slotSearcher   SlotSearcher
	apptChecker    FutureAppointmentChecker
	wlChecker      WaitingListChecker
	agendaResolver AgendaAsuntoResolver // matching por slot: asuntos de la agenda liberada
	cupsResolver   EligibleCupsResolver // matching por slot: CUPS elegibles del médico+asuntos
	patientReader  PatientReader        // teléfono en SIESA de las entradas nacidas en Néctar (nil = se saltan)
	urgent         UrgentReporter       // aviso urgente de Néctar (nil = sin aviso)

	// phoneLock serializa por-teléfono TODO acceso al estado de notificación (pending/callIDMap),
	// que es propiedad exclusiva de este manager. Cierra el data race N-17 (campos de
	// *PendingNotification mutados desde webhooks, timers y el scheduler) y el TOCTOU N-19. Es
	// una instancia PROPIA (no la del worker pool): el worker no toca `pending`, así que un
	// candado dedicado los protege al 100% y evita deadlocks al cruzar EnqueueVirtual.
	phoneLock *session.PhoneMutex

	// passTimeout acota cada pasada del checker de expiraciones (0 = utils.BackgroundPassTimeout).
	passTimeout time.Duration
	// siesaReadTimeout acota la lectura de SIESA de una fila pendiente (0 = siesaReadTimeout).
	siesaReadTimeout time.Duration
	// noticeWindow es la ventana de los avisos diferidos (nil = config.PatientNoticeWindow).
	noticeWindow *config.NoticeWindow

	// responses rastrea las respuestas a plantillas lanzadas en segundo plano (GoHandleResponse)
	// para que el apagado las espere (WaitResponses, D-10). responsesMu y responsesClosed cierran la
	// carrera Add/Wait como closeMu en el worker pool: tras WaitResponses no se registra ninguna.
	responses       sync.WaitGroup
	responsesMu     sync.RWMutex
	responsesClosed bool
}

// notifLockTimeout acota la ESPERA por el candado de un teléfono (no cuánto se sostiene).
const notifLockTimeout = 30 * time.Second

// NewNotificationManager creates a new notification manager.
func NewNotificationManager(birdClient *bird.Client, apptSvc *services.AppointmentService, cfg *config.Config) *NotificationManager {
	return &NotificationManager{
		birdClient: birdClient,
		apptSvc:    apptSvc,
		cfg:        cfg,
		phoneLock:  session.NewPhoneMutex(),
	}
}

// lockPhone adquiere el candado por-teléfono del estado de notificación. Devuelve false si no
// pudo (timeout); el caller debe abortar la operación. Si no hay candado configurado (tests que
// construyen el manager por literal), procede sin serializar.
func (m *NotificationManager) lockPhone(phone string) bool {
	if m.phoneLock == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), notifLockTimeout)
	defer cancel()
	if err := m.phoneLock.Lock(ctx, phone); err != nil {
		slog.Warn("notif_phone_lock_timeout", "phone", utils.MaskPhone(phone), "error", err)
		return false
	}
	return true
}

func (m *NotificationManager) unlockPhone(phone string) {
	if m.phoneLock != nil {
		m.phoneLock.Unlock(phone)
	}
}

// storePending guarda p bajo key y mantiene el índice de contacto: si la entrada que reemplaza
// tenía otro ContactPhone, ese teléfono deja de apuntar a key. Toda escritura de `pending` pasa por aquí.
//
// El índice guarda UNA clave por contacto: Néctar mantiene una sola conversación viva por contacto y
// canal, así que un teléfono no tiene dos pendings "nectar:<id>" a la vez. Si los tuviera, gana el
// último guardado (el anterior sigue vivo bajo su clave; solo deja de encontrarse por el teléfono).
func (m *NotificationManager) storePending(key string, p *PendingNotification) {
	if old, ok := m.pending.Load(key); ok {
		if op, _ := old.(*PendingNotification); op != nil && op.ContactPhone != p.ContactPhone {
			m.unindexContact(key, op.ContactPhone)
		}
	}
	m.pending.Store(key, p)
	if p.ContactPhone != "" {
		m.contactIndex.Store(p.ContactPhone, key)
	}
}

// takePending quita atómicamente el pending de key (reclama su propiedad, como LoadAndDelete) y su
// entrada en el índice de contacto. Toda baja de `pending` pasa por aquí.
func (m *NotificationManager) takePending(key string) (*PendingNotification, bool) {
	val, ok := m.pending.LoadAndDelete(key)
	if !ok {
		return nil, false
	}
	p := val.(*PendingNotification)
	m.unindexContact(key, p.ContactPhone)
	return p, true
}

// unindexContact borra contact → key solo si sigue apuntando a key (otra clave pudo tomarlo después).
func (m *NotificationManager) unindexContact(key, contact string) {
	if contact != "" {
		m.contactIndex.CompareAndDelete(contact, key)
	}
}

// waServiceWindow: margen bajo las 24h de la ventana de servicio de WhatsApp, para no enviar al
// filo del cierre (el mensaje podría llegar a Bird con la ventana ya vencida).
const waServiceWindow = 23*time.Hour + 30*time.Minute

// WindowOpen reporta si la ventana de servicio de WhatsApp del teléfono está abierta (el paciente
// escribió hace menos de ~24h). Fuera de ella WhatsApp NO entrega texto libre (solo templates),
// pero Bird cobra el intento igual. Fail-open ante falta de repo o error de BD: un fallo de
// infraestructura no debe silenciar los followups.
//
// Con una clave de sesión de Néctar ("nectar:<id>") la ventana la publica Néctar y se le pregunta a
// él (error = cerrada): la conversación que abre una plantilla no tiene aún mensajes del paciente
// en la BD del bot, y la ventana de Néctar es la que de verdad gobierna la entrega.
func (m *NotificationManager) WindowOpen(ctx context.Context, phone string) bool {
	if open, ok := m.birdClient.NectarWindowOpen(ctx, phone); ok {
		return open
	}
	if m.sessionRepo == nil {
		return true
	}
	ts, err := m.sessionRepo.LastPatientMessageAt(ctx, phone)
	if err != nil {
		slog.Warn("wa window check failed (fail-open)", "phone", utils.MaskPhone(phone), "error", err)
		return true
	}
	if ts == nil {
		return false
	}
	return time.Since(*ts) < waServiceWindow
}

// SetWaitingListDeps injects Phase 13 dependencies after construction.
func (m *NotificationManager) SetWaitingListDeps(wlRepo WaitingListFinder, sessRepo SessionCreator, wp VirtualEnqueuer) {
	m.waitingListRepo = wlRepo
	m.sessionRepo = sessRepo
	m.workerPool = wp
}

// SetProcedureRepo injects the procedure repository for preparation lookups.
func (m *NotificationManager) SetProcedureRepo(repo PreparationFinder) {
	m.procRepo = repo
}

// SetAddressMapper injects the address-to-maps-URL mapper.
func (m *NotificationManager) SetAddressMapper(am *services.AddressMapper) {
	m.addrMapper = am
}

// SetPersister injects the database persister for pending notifications.
func (m *NotificationManager) SetPersister(p NotificationPersister) {
	m.persister = p
}

// CleanupHistory borra el historial de notificaciones (notification_history) con más de `days`
// días, para que la tabla de auditoría no crezca indefinidamente. Devuelve cuántas borró.
func (m *NotificationManager) CleanupHistory(ctx context.Context, days int) (int64, error) {
	if m.persister == nil {
		return 0, nil
	}
	return m.persister.DeleteHistoryOlderThan(ctx, days)
}

// SetCallTracker injects the KPI tracker for IVR call records.
func (m *NotificationManager) SetCallTracker(ct CallTracker) {
	m.callTracker = ct
}

// SetTracker injects the event logger for auditing.
func (m *NotificationManager) SetTracker(t EventLogger) {
	m.tracker = t
}

// EscalationRecorder registra una escalación en la tabla `escalations` (una fila por escalación).
type EscalationRecorder interface {
	Create(ctx context.Context, sessionID, phone, fromState, reason, teamID, agentID, agentName string) error
}

// SetEscalationRecorder injects the per-escalation recorder (tabla escalations) for SLA tracking.
func (m *NotificationManager) SetEscalationRecorder(e EscalationRecorder) {
	m.escalations = e
}

// UrgentReporter es el aviso urgente de Néctar (monitor.UrgentAlerter): la corrida de lista de
// espera lo dispara cuando se detiene por configuración de Néctar.
type UrgentReporter interface {
	Fire(ctx context.Context, trigger monitor.UrgentTrigger, detail string)
}

// SetUrgentReporter inyecta el aviso urgente (opcional: main lo cablea solo con Telegram y el puente).
func (m *NotificationManager) SetUrgentReporter(r UrgentReporter) {
	m.urgent = r
}

// SetPatientReader inyecta la lectura de la ficha del paciente (teléfono de las entradas de lista de
// espera nacidas en Néctar). Sin ella esas entradas se saltan: no hay a qué teléfono ofrecerles.
func (m *NotificationManager) SetPatientReader(p PatientReader) {
	m.patientReader = p
}

// SetWaitingListCheckDeps injects Cambio 13 dependencies for real-time WL notification.
// ar/cr habilitan el matching por SLOT (CheckWaitingListForSlot); pueden ser nil y en ese caso solo
// se usa el matching por CUP (CheckWaitingListForCups).
func (m *NotificationManager) SetWaitingListCheckDeps(ss SlotSearcher, ac FutureAppointmentChecker, wlc WaitingListChecker, ar AgendaAsuntoResolver, cr EligibleCupsResolver) {
	m.slotSearcher = ss
	m.apptChecker = ac
	m.wlChecker = wlc
	m.agendaResolver = ar
	m.cupsResolver = cr
}

// RegisterPending registers a pending notification with a type-appropriate timeout.
// Confirmation/reschedule use configurable ConfirmFollowup1Hours; others default to 6h.
// RegisterPending almacena un pending. Devuelve false si NO se pudo registrar (timeout del lock por
// teléfono): el caller que necesite garantizar el seguimiento de la respuesta puede recuperarse
// (p.ej. la lista de espera revierte el claim a 'waiting'). L12.
func (m *NotificationManager) RegisterPending(notif PendingNotification) bool {
	if !m.lockPhone(notif.Phone) {
		slog.Warn("register pending: phone lock timeout, not stored", "phone", utils.MaskPhone(notif.Phone), "type", notif.Type)
		return false
	}
	defer m.unlockPhone(notif.Phone)

	notif.CreatedAt = time.Now()

	// Confirmation/reschedule: when followup disabled, keep pending alive until after 1 PM IVR
	// (timer fires at 8h to not interfere); when enabled, use configurable follow-up hours.
	var duration time.Duration
	switch notif.Type {
	case "confirmation", "reschedule":
		if m.cfg.ConfirmFollowupEnabled {
			duration = time.Duration(safeHours(m.cfg.ConfirmFollowup1Hours, 3)) * time.Hour
		} else {
			duration = 8 * time.Hour // fires at ~3 PM, well after 1 PM IVR
		}
	default:
		duration = 6 * time.Hour
	}

	expiresAt := notif.CreatedAt.Add(duration)
	notif.ExpiresAt = expiresAt // N-19

	// #6 (auditoría): detener el timer del pending PREVIO (si existe) antes de sobreescribirlo, o su
	// time.AfterFunc seguiría vivo y dispararía handleTimeout sobre datos viejos (fuga de timer).
	if old, ok := m.pending.Load(notif.Phone); ok {
		if op, _ := old.(*PendingNotification); op != nil && op.Timer != nil {
			op.Timer.Stop()
		}
	}

	// In-memory timer (handles timeout while running)
	notif.Timer = time.AfterFunc(duration, func() {
		m.handleTimeout(notif.Phone)
	})

	m.storePending(notif.Phone, &notif)

	// Persist to DB (survives restarts)
	if m.persister != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := m.persister.Upsert(ctx, notif.Phone, notif.Type,
			notif.AppointmentID, notif.AppointmentSlot, notif.WaitingListID, notif.BirdMessageID, notif.ConversationID, notif.ContactPhone,
			notif.Unsent, notif.RetryCount, expiresAt); err != nil {
			slog.Error("persist pending notification", "phone", utils.MaskPhone(notif.Phone), "error", err)
		}
	}

	slog.Info("pending notification registered", "phone", utils.MaskPhone(notif.Phone), "type", notif.Type)
	return true
}

// GoHandleResponse corre HandleResponse en segundo plano, registrada para el apagado (D-10). Quien
// la llama ya acusó el webhook y cerró la fila del WAL, así que ni Bird ni el replay la repetirían:
// si un deploy la cortara a medias (el pending ya salió de la BD), la pulsación se perdería. El
// apagado la espera con WaitResponses antes de cerrar las BD. Si el apagado ya empezó a esperar,
// corre en el llamador.
func (m *NotificationManager) GoHandleResponse(phone, payload, conversationID string) {
	m.responsesMu.RLock()
	if m.responsesClosed {
		m.responsesMu.RUnlock()
		m.handleResponseRecovered(phone, payload, conversationID)
		return
	}
	m.responses.Add(1)
	m.responsesMu.RUnlock()
	go func() {
		defer m.responses.Done()
		m.handleResponseRecovered(phone, payload, conversationID)
	}()
}

// handleResponseRecovered es HandleResponse con un pánico registrado en vez de tumbar el proceso.
func (m *NotificationManager) handleResponseRecovered(phone, payload, conversationID string) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("PANIC in background goroutine", "goroutine", "notification-response",
				"phone", utils.MaskPhone(phone), "error", fmt.Sprintf("%v", r), "stack", string(debug.Stack()))
		}
	}()
	m.HandleResponse(phone, payload, conversationID)
}

// WaitResponses espera, hasta timeout, las respuestas en vuelo de GoHandleResponse (D-10). Se llama
// en el apagado, antes de cerrar las BD. Best-effort: si vence, el apagado sigue.
func (m *NotificationManager) WaitResponses(timeout time.Duration) {
	m.responsesMu.Lock()
	m.responsesClosed = true
	m.responsesMu.Unlock()
	done := make(chan struct{})
	go func() {
		m.responses.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		slog.Warn("apagado: timeout esperando respuestas a plantillas en vuelo", "timeout", timeout)
	}
}

// HandleResponse processes a patient's response to a proactive template.
// Uses LoadAndDelete to atomically claim ownership and prevent race with handleTimeout.
func (m *NotificationManager) HandleResponse(phone, payload, conversationID string) {
	if !m.lockPhone(phone) {
		return
	}
	defer m.unlockPhone(phone)

	pending, ok := m.takePending(phone)
	if !ok {
		slog.Warn("no pending notification for phone", "phone", utils.MaskPhone(phone), "payload", payload)
		return
	}

	if pending.Timer != nil { // #18: entradas restauradas de la BD pueden no tener Timer en memoria
		pending.Timer.Stop()
	}
	// Cleanup callIDMap
	if pending.CallID != "" {
		m.callIDMap.Delete(pending.CallID)
	}
	// Only overwrite if the webhook provides a non-empty conversationID.
	// Template responses often arrive without conversationId; don't lose the
	// stored value from the original template send or outbound webhook.
	if conversationID != "" {
		pending.ConversationID = conversationID
	}
	// If still empty, try cache (outbound webhook may have populated it) or API lookup
	if pending.ConversationID == "" {
		if cached := m.birdClient.GetCachedConversationID(phone); cached != "" {
			pending.ConversationID = cached
		} else if looked, err := m.birdClient.LookupConversationByPhone(phone); err == nil && looked != "" {
			pending.ConversationID = looked
		}
	}

	normalized := normalizePostback(payload)

	// Mover a notification_history con el estado según la respuesta del paciente (evidencia +
	// conversation_id), y quitar de la tabla activa.
	if m.persister != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = m.persister.Resolve(ctx, phone, responseStatus(normalized))
	}

	switch pending.Type {
	case "confirmation":
		m.handleConfirmation(phone, normalized, pending)
	case "reschedule":
		m.handleReschedule(phone, normalized, pending)
	case "cancellation":
		m.handleCancellation(phone, normalized, pending)
	case "waiting_list":
		if m.waitingListRepo != nil {
			m.handleWaitingList(phone, normalized, pending)
		}
	}
}

// HandleNotifPendingCommand processes a /bot resume NOTIF_PENDING command from an agent.
// Called when the pending notification was already removed from memory (escalated path),
// so the appointment data is reconstructed from the session context.
func (m *NotificationManager) HandleNotifPendingCommand(phone, action, convID, appointmentID, notifType, waitingListID string) {
	if !m.lockPhone(phone) {
		return
	}
	defer m.unlockPhone(phone)

	slog.Info(
		"agent handling notif_pending command",
		"phone", utils.MaskPhone(phone),
		"action", action,
		"appointment_id", appointmentID,
		"notif_type", notifType,
	)

	pending := &PendingNotification{
		Phone:          phone,
		AppointmentID:  appointmentID,
		Type:           notifType,
		ConversationID: convID,
		WaitingListID:  waitingListID,
	}

	normalized := normalizePostback(action)

	switch notifType {
	case "confirmation":
		m.handleConfirmation(phone, normalized, pending)
	case "reschedule":
		m.handleReschedule(phone, normalized, pending)
	case "cancellation":
		m.handleCancellation(phone, normalized, pending)
	case "waiting_list":
		if m.waitingListRepo == nil {
			slog.Warn("HandleNotifPendingCommand: waiting list sin repositorio, acción descartada",
				"phone", utils.MaskPhone(phone), "action", action, "waiting_list_id", waitingListID)
			return
		}
		m.handleWaitingList(phone, normalized, pending)
	default:
		// Unknown type — treat as confirmation (safest fallback)
		slog.Warn("HandleNotifPendingCommand: unknown notif type, treating as confirmation",
			"phone", utils.MaskPhone(phone), "notif_type", notifType)
		m.handleConfirmation(phone, normalized, pending)
	}
}

// HasPending checks if there's a pending notification for a phone number.
func (m *NotificationManager) HasPending(phone string) bool {
	_, ok := m.pending.Load(phone)
	return ok
}

// HasPendingForContact reporta si hay un pending cuya clave o cuyo teléfono del paciente es phone.
// Con Néctar la clave es "nectar:<id>" y el teléfono vive en ContactPhone; en Bird equivale a HasPending.
func (m *NotificationManager) HasPendingForContact(phone string) bool {
	_, ok := m.pendingKeyForContact(phone)
	return ok
}

// pendingKeyForContact es la clave del pending cuya clave o cuyo teléfono del paciente es phone.
func (m *NotificationManager) pendingKeyForContact(phone string) (string, bool) {
	if m.HasPending(phone) {
		return phone, true
	}
	key, ok := m.contactIndex.Load(phone)
	if !ok {
		return "", false
	}
	val, ok := m.pending.Load(key)
	if !ok || val.(*PendingNotification).ContactPhone != phone {
		return "", false
	}
	return key.(string), true
}

// ClaimUnsentForResend reclama el pending de un recordatorio que NO salió (Unsent) para volver a
// mandarlo por WhatsApp (reenvío manual, incidente 2026-12-15). Solo si sigue intacto bajo el
// teléfono: confirmación de ESA cita, sin llamada del IVR (CallID) ni intento marcado (RetryCount). Lo
// quita de memoria y de la BD (historial «resend_whatsapp», que el detalle cuenta como no enviado y
// pierde frente al resultado del reenvío). Si el envío falla, quien llama vuelve a dejar el Unsent.
func (m *NotificationManager) ClaimUnsentForResend(phone, appointmentID string) bool {
	if !m.lockPhone(phone) {
		return false
	}
	defer m.unlockPhone(phone)
	val, ok := m.pending.Load(phone)
	if !ok {
		return false
	}
	p := val.(*PendingNotification)
	if !p.Unsent || p.Type != "confirmation" || p.AppointmentID != appointmentID || p.CallID != "" || p.RetryCount != 0 {
		return false
	}
	// Primero la BD: si no se cierra ahí, un reinicio lo restauraría y el IVR llamaría a quien ya
	// recibió el WhatsApp. Sin cerrar en la BD no se reclama.
	if m.persister != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := m.persister.Resolve(ctx, phone, "resend_whatsapp"); err != nil {
			slog.Error("reenvío: no se pudo cerrar el pending sin enviar en la BD; se deja para el IVR",
				"appointment_id", appointmentID, "error", err)
			return false
		}
	}
	m.takePending(phone)
	if p.Timer != nil {
		p.Timer.Stop()
	}
	return true
}

// PendingForContact devuelve una COPIA del pending de ese teléfono (por clave o por contacto), leída
// con su candado. Si el candado no se consigue devuelve el pending sin cita: el llamador lo trata
// como ocupado.
func (m *NotificationManager) PendingForContact(phone string) (PendingNotification, bool) {
	key, ok := m.pendingKeyForContact(phone)
	if !ok {
		return PendingNotification{}, false
	}
	if !m.lockPhone(key) {
		return PendingNotification{Phone: key}, true
	}
	defer m.unlockPhone(key)
	val, ok := m.pending.Load(key)
	if !ok {
		return PendingNotification{}, false
	}
	cp := *val.(*PendingNotification)
	cp.Timer = nil
	return cp, true
}

// AdoptPhonePending mueve a sessionKey ("nectar:<id>") el pending de confirmación/reprogramación
// que quedó bajo el teléfono contactPhone («+57…») porque el recordatorio no salió: con Néctar la
// respuesta del paciente llega bajo la clave de la conversación, y sin esto no contaría y el IVR
// de las 13:00 lo llamaría igual. Devuelve true si adoptó. payload es el botón que pulsó el paciente
// (ya traducido del título): solo un botón de ESA plantilla adopta; el de otra (lista de espera,
// aviso de cancelación) no responde a la cita y el pending sigue para el IVR.
//
// Adopta cualquier pending de confirmación bajo el teléfono, no solo los Unsent: con Néctar un
// pending con clave de teléfono solo sale de un envío fallido o de uno de Bird restaurado tras el
// cambio, y en los dos casos la respuesta del paciente debe contar.
//
// No adopta (y el pending del teléfono sigue para el IVR) si ya hay pending bajo sessionKey, si el
// del teléfono ya venció (lo procesa su timeout), si la sesión de la conversación está escalada
// —el paciente lo atiende un agente; el bot no le contesta, igual que el worker— o si no se puede
// comprobar, ni si la BD no deja cambiar la clave (un reinicio lo restauraría bajo el teléfono).
// El vencimiento es el que ya tenía: el timer se re-arma con ExpiresAt, no se reinicia.
func (m *NotificationManager) AdoptPhonePending(contactPhone, sessionKey, conversationID, payload string) bool {
	// Antes de los candados solo se mira el mapa (sin leer campos del pending, que se escriben bajo
	// el candado): ahorra la consulta de la sesión cuando no hay nada que adoptar.
	if contactPhone == "" || sessionKey == "" || contactPhone == sessionKey || !m.HasPending(contactPhone) || m.HasPending(sessionKey) {
		return false
	}
	if !m.sessionFreeForAdoption(sessionKey) {
		return false
	}

	// Los dos candados en orden fijo: otro camino que tome los dos en orden inverso haría deadlock.
	first, second := contactPhone, sessionKey
	if second < first {
		first, second = second, first
	}
	if !m.lockPhone(first) {
		return false
	}
	defer m.unlockPhone(first)
	if !m.lockPhone(second) {
		return false
	}
	defer m.unlockPhone(second)

	// Validar bajo los candados: una respuesta, un timeout o un registro pudo cruzarse.
	if !m.adoptable(contactPhone, payload) || m.HasPending(sessionKey) {
		return false
	}
	if m.persister != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := m.persister.Rekey(ctx, contactPhone, sessionKey, conversationID, contactPhone); err != nil {
			slog.Error("adopt phone pending: rekey failed, not adopted", "phone", utils.MaskPhone(contactPhone), "error", err)
			return false
		}
	}

	p, _ := m.takePending(contactPhone)
	if p.Timer != nil {
		p.Timer.Stop() // un disparo ya en vuelo no encuentra nada bajo la clave vieja
	}
	p.Phone = sessionKey
	p.ConversationID = conversationID
	p.ContactPhone = contactPhone
	// Mismo callback que tendría bajo la clave vieja: la gracia post-IVR (seguimiento apagado)
	// cierra con expireIVRGrace, todo lo demás con handleTimeout.
	onExpire := m.handleTimeout
	if p.RetryCount == 3 && !m.cfg.ConfirmFollowupEnabled {
		onExpire = m.expireIVRGrace
	}
	p.Timer = time.AfterFunc(time.Until(p.ExpiresAt), func() { onExpire(sessionKey) })
	if p.CallID != "" {
		m.callIDMap.Store(p.CallID, sessionKey) // el DTMF de una llamada en curso sigue correlacionando
	}
	// Si el IVR ya leyó este pending (GetPendingForIVR) su RegisterCallID/MarkIVRSent con la clave
	// vieja no encuentran nada: a lo sumo sale una llamada de más (aceptado).
	m.storePending(sessionKey, p)

	slog.Info("phone pending adopted by nectar conversation",
		"phone", utils.MaskPhone(contactPhone), "session_key", sessionKey, "type", p.Type)
	return true
}

// adoptable: hay bajo phone un pending de confirmación/reprogramación aún vigente al que payload
// responde. Se llama con el candado de phone tomado.
func (m *NotificationManager) adoptable(phone, payload string) bool {
	val, ok := m.pending.Load(phone)
	if !ok {
		return false
	}
	p := val.(*PendingNotification)
	return (p.Type == "confirmation" || p.Type == "reschedule") && answersType(p.Type, payload) &&
		time.Now().Before(p.ExpiresAt)
}

// AcceptsPostback dice si HandleResponse debe tomar el postback de notificación payload para phone.
// Siempre sí (lo de siempre), salvo con un recordatorio que no salió (Unsent): ahí solo cuenta un
// botón de su plantilla; otro (p. ej. el «Agendar» de una lista de espera ya resuelta) caería en
// handleConfirmation sin caso y se perdería la cita del IVR, así que sigue el flujo normal.
func (m *NotificationManager) AcceptsPostback(phone, payload string) bool {
	if !m.lockPhone(phone) {
		return true // sin candado, lo de siempre: HandleResponse espera el suyo
	}
	defer m.unlockPhone(phone)
	val, ok := m.pending.Load(phone)
	if !ok {
		return true
	}
	p := val.(*PendingNotification)
	return !p.Unsent || answersType(p.Type, payload)
}

// LetMessagesThrough marca el pending de phone para que los mensajes del paciente sigan al worker sin
// resolverlo (PassThrough). Lo llama el toque del botón del WhatsApp de una llamada. Sin pending no hace nada.
func (m *NotificationManager) LetMessagesThrough(phone string) {
	if !m.HasPending(phone) {
		return
	}
	if !m.lockPhone(phone) {
		return // ya avisó: el mensaje sigue al worker y el aviso queda como estaba
	}
	defer m.unlockPhone(phone)
	val, ok := m.pending.Load(phone)
	if !ok {
		return // lo resolvió una respuesta en curso
	}
	p := val.(*PendingNotification)
	p.PassThrough = true
	m.storePending(phone, p)
}

// PassesPostback dice si la pulsación id, tal como llegó (sin traducir), es del flujo de chat y debe seguir al
// worker aunque phone tenga un aviso en espera. Solo con PassThrough; sin la marca, siempre false.
func (m *NotificationManager) PassesPostback(phone, id string) bool {
	if !m.lockPhone(phone) {
		return flowButtonIDs[id] // sin candado no se ve la marca: un id que también es del flujo no resuelve nada
	}
	defer m.unlockPhone(phone)
	val, ok := m.pending.Load(phone)
	if !ok {
		return false
	}
	p := val.(*PendingNotification)
	return p.PassThrough && !answersOwnButton(p.Type, id)
}

// sessionFreeForAdoption: la conversación no está con un agente. Es la señal que respeta el worker
// (sesión escalada = el bot no procesa); con Néctar la toma de un agente también deja la sesión
// escalada. Sin repositorio o con error no se puede saber: no se adopta.
func (m *NotificationManager) sessionFreeForAdoption(sessionKey string) bool {
	if m.sessionRepo == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sess, err := m.sessionRepo.FindCurrentByPhone(ctx, sessionKey)
	if err != nil {
		slog.Warn("adopt phone pending: session lookup failed, not adopted", "session_key", sessionKey, "error", err)
		return false
	}
	return sess == nil || sess.Status != session.StatusEscalated
}

// HandleInvalidInput is called when a patient sends free text while a notification is pending.
// Resends the confirmation prompt (up to 3 times) instead of starting a new bot session.
// Returns true if the message was consumed (caller should not route to state machine).
func (m *NotificationManager) HandleInvalidInput(phone, conversationID string) bool {
	if !m.lockPhone(phone) {
		return false
	}
	defer m.unlockPhone(phone)

	// Recordatorio que no salió: el paciente no tiene botones que repetirle; su mensaje sigue el
	// flujo normal y el pending queda intacto para el IVR (regla del dueño). Igual con PassThrough.
	if val, ok := m.pending.Load(phone); ok {
		if p := val.(*PendingNotification); p.Unsent || p.PassThrough {
			return false
		}
	}

	p, ok := m.takePending(phone) // atomic claim
	if !ok {
		return false
	}

	// Intercept all notification types that show buttons
	switch p.Type {
	case "confirmation", "reschedule", "cancellation", "waiting_list":
		// These types have interactive buttons — intercept free text
	default:
		m.storePending(phone, p) // re-store: not our type
		return false
	}

	p.InvalidInputs++

	if p.InvalidInputs > 3 {
		// Demasiados intentos inválidos — escalar al agente para que gestione
		if p.Timer != nil {
			p.Timer.Stop()
		}
		if p.CallID != "" {
			m.callIDMap.Delete(p.CallID)
		}
		if m.persister != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_ = m.persister.Resolve(ctx, phone, "escalated_agent")
		}
		// Actualizar caché con el convID del mensaje entrante (puede diferir del template)
		if conversationID != "" {
			m.birdClient.CacheConversationID(phone, conversationID)
		}
		m.escalateNotifToAgent(p, conversationID)
		return true
	}

	m.storePending(phone, p)

	convID := conversationID
	if convID == "" {
		convID = p.ConversationID
	}
	if convID == "" {
		if cached := m.birdClient.GetCachedConversationID(phone); cached != "" {
			convID = cached
		} else if looked, lookErr := m.birdClient.LookupConversationByPhone(phone); lookErr == nil && looked != "" {
			convID = looked
		}
	}

	// Actualizar caché: el paciente puede estar en una conversación diferente al template
	if conversationID != "" {
		m.birdClient.CacheConversationID(phone, conversationID)
	}

	// Re-send type-appropriate buttons (tabla única en template_buttons.go)
	switch p.Type {
	case "confirmation", "reschedule":
		m.birdClient.SendButtons(phone, convID,
			"Por favor selecciona una opción para gestionar tu cita de mañana:",
			buttonsFor(p.Type))
	case "cancellation":
		m.birdClient.SendButtons(phone, convID,
			"Por favor selecciona una opción para continuar con tu cita:",
			buttonsFor(p.Type))
	case "waiting_list":
		m.birdClient.SendButtons(phone, convID,
			"Se liberó un espacio para tu procedimiento. ¿Deseas agendar la cita?",
			buttonsFor(p.Type))
	}

	slog.Info(
		"notification invalid input — resent prompt",
		"phone", utils.MaskPhone(phone),
		"type", p.Type,
		"invalid_inputs", p.InvalidInputs,
	)
	return true
}

// GetPendingForIVR returns pending confirmations/reschedules ready for IVR call.
// When followup chain is disabled: returns anyone who received the initial reminder (RetryCount==0).
// When followup chain is enabled: returns those who completed the WA chain (RetryCount==2).
func (m *NotificationManager) GetPendingForIVR() []*PendingNotification {
	targetRetry := 2
	if !m.cfg.ConfirmFollowupEnabled {
		targetRetry = 0
	}
	var result []*PendingNotification
	m.pending.Range(func(key, val interface{}) bool {
		phone, _ := key.(string)
		if !m.lockPhone(phone) {
			return true
		}
		p := val.(*PendingNotification)
		if (p.Type == "confirmation" || p.Type == "reschedule") && p.RetryCount == targetRetry {
			// N-17: devolver una COPIA consistente (leída bajo el lock), no el puntero vivo del
			// mapa, para que el scheduler no aliase un *PendingNotification que MarkIVRSent muta.
			cp := *p
			cp.Timer = nil
			result = append(result, &cp)
		}
		m.unlockPhone(phone)
		return true
	})
	return result
}

// MarkIVRSent updates a pending notification after IVR call was placed.
// Stops old safety-net timer, sets RetryCount=3, starts post-IVR timer (minutes).
func (m *NotificationManager) MarkIVRSent(phone string) {
	if !m.lockPhone(phone) {
		return
	}
	defer m.unlockPhone(phone)

	val, ok := m.pending.Load(phone)
	if !ok {
		return
	}
	p := val.(*PendingNotification)
	if p.Timer != nil {
		p.Timer.Stop()
	}
	p.RetryCount = 3

	if !m.cfg.ConfirmFollowupEnabled {
		// H1 (auditoría): followup deshabilitado, pero el paciente AÚN NO contestó el DTMF. Antes se
		// borraba el pending de inmediato y, al llegar el webhook de voz, HandleVoiceGatherResult ya no
		// encontraba la cita (AppointmentID/ConversationID solo viven en el pending) → confirmar/cancelar
		// por teléfono se perdían (cupo ocupado, no-show garantizado). Ahora se mantiene el pending durante
		// una ventana de gracia (ConfirmPostIVRMinutes) para que el DTMF se procese; si el paciente no
		// contesta, se limpia (pending + callIDMap) y se resuelve como escalado a IVR — SIN cadena de
		// followup (que es justo lo que este flag deshabilita).
		duration := time.Duration(safeMinutes(m.cfg.ConfirmPostIVRMinutes, 30)) * time.Minute
		p.ExpiresAt = time.Now().Add(duration)
		p.Timer = time.AfterFunc(duration, func() { m.expireIVRGrace(phone) })
		m.storePending(phone, p)
		if m.persister != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := m.persister.Upsert(ctx, p.Phone, p.Type,
				p.AppointmentID, p.AppointmentSlot, p.WaitingListID, p.BirdMessageID, p.ConversationID, p.ContactPhone,
				p.Unsent, p.RetryCount, p.ExpiresAt); err != nil {
				slog.Error("persist IVR sent (followup disabled)", "phone", utils.MaskPhone(phone), "error", err)
			}
		}
		slog.Info("IVR sent (followup disabled), grace window started", "phone", utils.MaskPhone(phone), "minutes", safeMinutes(m.cfg.ConfirmPostIVRMinutes, 30))
		return
	}

	duration := time.Duration(safeMinutes(m.cfg.ConfirmPostIVRMinutes, 30)) * time.Minute
	expiresAt := time.Now().Add(duration)
	p.ExpiresAt = expiresAt // N-19
	p.Timer = time.AfterFunc(duration, func() {
		m.handleTimeout(phone)
	})
	m.storePending(phone, p)

	if m.persister != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := m.persister.Upsert(ctx, p.Phone, p.Type,
			p.AppointmentID, p.AppointmentSlot, p.WaitingListID, p.BirdMessageID, p.ConversationID, p.ContactPhone,
			p.Unsent, p.RetryCount, expiresAt); err != nil {
			slog.Error("persist IVR sent notification", "phone", utils.MaskPhone(phone), "error", err)
		}
	}

	slog.Info("IVR sent, post-IVR timer started", "phone", utils.MaskPhone(phone), "retry", p.RetryCount, "minutes", safeMinutes(m.cfg.ConfirmPostIVRMinutes, 30))
}

// expireIVRGrace cierra la ventana de gracia post-IVR (seguimiento deshabilitado) cuando el paciente
// no contestó el DTMF: limpia el pending y el callIDMap y lo resuelve como escalado a IVR, sin cadena.
func (m *NotificationManager) expireIVRGrace(phone string) {
	if !m.lockPhone(phone) {
		return
	}
	defer m.unlockPhone(phone)
	pp, ok := m.takePending(phone)
	if !ok {
		return // el DTMF ya lo consumió
	}
	if pp.CallID != "" {
		m.callIDMap.Delete(pp.CallID) // evita el leak de callIDMap en llamadas sin respuesta
		pp.CallID = ""
	}
	if holdsUntilEvening(pp) {
		m.holdUntilEvening(pp) // Néctar: sigue abierto hasta las 19:59 (Upsert reemplaza la fila)
		return
	}
	if m.persister != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = m.persister.Resolve(ctx, phone, "escalated_to_ivr")
	}
	slog.Info("IVR grace window expired (followup disabled), pending cleared", "phone", utils.MaskPhone(phone))
	m.closeIdleNectarConversation(pp)
}

// RegisterCallID stores the mapping callId → phone so that when Bird sends the
// voice webhook (call_command_gather_finished), we can resolve the patient.
// Also persists callId to DB (restart recovery) and inserts a KPI call record.
func (m *NotificationManager) RegisterCallID(callID, phone string) {
	if !m.lockPhone(phone) {
		return
	}
	defer m.unlockPhone(phone)

	m.callIDMap.Store(callID, phone)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Store callID in the in-memory pending so MarkIVRSent can carry it forward.
	// dialPhone es el número marcado (DialPhone): el registro de la llamada guarda el teléfono del
	// paciente, nunca la clave "nectar:<id>"; callIDMap y el pending siguen bajo la clave.
	apptID := ""
	dialPhone := phone
	if val, ok := m.pending.Load(phone); ok {
		p := val.(*PendingNotification)
		p.CallID = callID
		m.storePending(phone, p)
		apptID = p.AppointmentID
		dialPhone = p.DialPhone()
	}

	// Persist callId to notification_pending for restart recovery
	if m.persister != nil {
		if err := m.persister.UpdateCallID(ctx, phone, callID); err != nil {
			slog.Error("persist call_id to notification_pending", "phone", utils.MaskPhone(phone), "callId", callID, "error", err)
		}
	}

	// KPI: insert call record into communication_calls
	if m.callTracker != nil {
		if err := m.callTracker.InsertCall(ctx, callID, dialPhone, apptID); err != nil {
			slog.Error("insert ivr call record", "callId", callID, "phone", utils.MaskPhone(dialPhone), "error", err)
		}
	}
}

// testCallTTL: cuánto se recuerda una llamada de prueba; de sobra para que llegue su DTMF y su cierre.
const testCallTTL = time.Hour

// RegisterTestCall marca una llamada de prueba del IVR (test-voice-call). No se ata a ningún
// recordatorio: su DTMF y su cierre solo quedan en el log, sin tocar pendings, citas, notas de Bird
// ni el registro de llamadas. La marca se lee, no se consume (el DTMF puede llegar por las dos vías
// del webhook), y se olvida pasado testCallTTL.
func (m *NotificationManager) RegisterTestCall(callID string) {
	now := time.Now()
	m.testCalls.Range(func(key, val any) bool {
		if now.Sub(val.(time.Time)) > testCallTTL {
			m.testCalls.Delete(key)
		}
		return true
	})
	m.testCalls.Store(callID, now)
}

func (m *NotificationManager) isTestCall(callID string) bool {
	_, ok := m.testCalls.Load(callID)
	return ok
}

// VoiceOutcome es lo que pasó con la respuesta del paciente en la llamada IVR. Con Telnyx el bot se lo
// dice al paciente antes de colgar (nunca «confirmada» si SIESA falló).
type VoiceOutcome string

// Resultados posibles de HandleVoiceGatherResult.
const (
	VoiceConfirmed   VoiceOutcome = "confirmed"
	VoiceCancelled   VoiceOutcome = "cancelled"
	VoiceError       VoiceOutcome = "error"
	VoiceNoKey       VoiceOutcome = "no_key"
	VoiceUnknownCall VoiceOutcome = "unknown_call"
	VoiceTestCall    VoiceOutcome = "test"
)

// VoiceCaller hace la llamada IVR de un recordatorio (Bird Voice o Telnyx); devuelve el id de la llamada
// con el que llegan sus eventos.
type VoiceCaller interface {
	PlaceCall(to string, params map[string]string) (string, error)
}

// CallDetails son los datos de una llamada que llegan con sus eventos (Telnyx); vacío o nil = no tocar.
type CallDetails struct {
	Provider, Keys, HangupCause string
	AnsweredAt                  *time.Time
	DurationSec                 *int
	Voicemail                   bool // contestó un buzón de voz
}

// HandleVoiceGatherResult processes the DTMF result from a Bird voice IVR call.
//
//   - keys == "1"  → confirm in DB, internal note to Bird Inbox, clear pending (no WA to patient)
//   - keys != "" && != "1" → cancel in DB, internal note, clear pending (no WA to patient)
//   - keys == ""   → patient didn't press any key (gather timed out after 50s);
//     leave appointment and pending untouched, send internal note only
//
// If the call was never answered: no gather webhook fires, the post-IVR timer
// continues and eventually escalates to a human agent.
func (m *NotificationManager) HandleVoiceGatherResult(callID, keys string) VoiceOutcome {
	if m.isTestCall(callID) {
		slog.Info("IVR test call: gather result, no appointment action", "callId", callID, "keys", keys)
		return VoiceTestCall
	}
	val, ok := m.callIDMap.LoadAndDelete(callID)
	if !ok {
		slog.Error("voice gather result: unknown or already processed callId", "callId", callID)
		return VoiceUnknownCall
	}
	phone := val.(string)

	if !m.lockPhone(phone) {
		return VoiceError
	}
	// El DTMF aplica a todas las citas del paciente en esa fecha: sus otros pendings (otra clave para
	// la misma persona, otra cita del día) se resuelven igual, después de soltar este candado.
	var applied []domain.Appointment
	var appliedOutcome string
	defer func() { m.resolveOtherPendings(phone, applied, appliedOutcome) }()
	defer m.unlockPhone(phone)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	switch {
	case keys == "1":
		// ── CONFIRM ──────────────────────────────────────────────────────────
		slog.Info("IVR: patient confirmed", "phone", utils.MaskPhone(phone), "callId", callID)

		p, ok := m.takePending(phone)
		if !ok {
			return VoiceUnknownCall
		}
		if p.Timer != nil {
			p.Timer.Stop()
		}
		if m.persister != nil {
			_ = m.persister.Resolve(ctx, phone, "confirmed")
		}

		appt, _, err := m.apptSvc.FindBlockByAppointmentID(ctx, p.AppointmentID)
		// N-16: capturar el resultado real de la BD; no afirmar "confirmada" si falló.
		// bug_001: cita no encontrada (appt==nil sin error) también es fallo, no éxito.
		confirmErr := err
		if err == nil && appt == nil {
			confirmErr = errors.New("appointment not found")
		}
		if err == nil && appt != nil {
			// Confirm ALL patient's appointments for this date
			allAppts, aErr := m.apptSvc.GetPatientAppointmentsForDate(ctx, appt.PatientID, appt.Date)
			if aErr != nil || len(allAppts) == 0 {
				allAppts = []domain.Appointment{*appt}
			}
			confirmErr = m.apptSvc.ConfirmBlock(ctx, allAppts, "ivr", callID)
			if confirmErr == nil {
				applied, appliedOutcome = allAppts, "confirmed"
			}
		}

		if confirmErr != nil {
			slog.Error("IVR confirm failed", "phone", utils.MaskPhone(phone), "callId", callID, "error", confirmErr)
			m.ivrInternalNote(p.ConversationID, phone, callID,
				"⚠️ *IVR — El paciente oprimio *1* (confirmar) pero la confirmacion FALLO en el sistema.*\n"+
					"Revisar y confirmar la cita manualmente.")
			if m.callTracker != nil {
				_ = m.callTracker.UpdateCallResult(ctx, callID, "completed", "error")
			}
			observability.Emit(observability.TraceNotif(p.AppointmentID), "notif_recordatorio", "error",
				observability.EmitOpts{Phone: phone, Reason: "ivr_confirm_persist"})
			return VoiceError
		} else {
			m.ivrInternalNote(p.ConversationID, phone, callID,
				"✅ *IVR — Cita CONFIRMADA por el paciente via llamada telefonica.*\n"+
					"El paciente oprimio *1*. La cita queda confirmada en el sistema.")
			if m.callTracker != nil {
				_ = m.callTracker.UpdateCallResult(ctx, callID, "completed", "confirmed")
			}
			if m.tracker != nil {
				m.tracker.LogEvent(ctx, "", phone, "notification_confirmed_ivr",
					map[string]interface{}{"appointment_id": p.AppointmentID, "call_id": callID})
			}
			observability.Emit(observability.TraceNotif(p.AppointmentID), "notif_recordatorio", "confirmed",
				observability.EmitOpts{Phone: phone, Reason: "ivr"})
			return VoiceConfirmed
		}

	case keys != "":
		// ── CANCEL (pressed any key other than 1) ────────────────────────────
		slog.Info("IVR: patient cancelled", "phone", utils.MaskPhone(phone), "keys", keys, "callId", callID)

		p, ok := m.takePending(phone)
		if !ok {
			return VoiceUnknownCall
		}
		if p.Timer != nil {
			p.Timer.Stop()
		}
		if m.persister != nil {
			_ = m.persister.Resolve(ctx, phone, "cancelled")
		}

		appt, _, err := m.apptSvc.FindBlockByAppointmentID(ctx, p.AppointmentID)
		// N-16: capturar el resultado real; un slot que el paciente cree liberado pero sigue
		// ocupado en SIESA debe quedar marcado como error (no "cancelada") para revisión manual.
		// bug_001: cita no encontrada (appt==nil sin error) también es fallo.
		cancelErr := err
		if err == nil && appt == nil {
			cancelErr = errors.New("appointment not found")
		}
		if err == nil && appt != nil {
			// Cancel ALL patient's appointments for this date
			allAppts, aErr := m.apptSvc.GetPatientAppointmentsForDate(ctx, appt.PatientID, appt.Date)
			if aErr != nil || len(allAppts) == 0 {
				allAppts = []domain.Appointment{*appt}
			}
			cancelErr = m.apptSvc.CancelBlock(ctx, allAppts, "Cancelada por paciente via llamada IVR", "ivr", "")
			if cancelErr == nil {
				applied, appliedOutcome = allAppts, "cancelled"
			}
		}

		if cancelErr != nil {
			slog.Error("IVR cancel failed", "phone", utils.MaskPhone(phone), "callId", callID, "error", cancelErr)
			m.ivrInternalNote(p.ConversationID, phone, callID,
				fmt.Sprintf("⚠️ *IVR — El paciente oprimio *%s* (cancelar) pero la cancelacion FALLO en el sistema.*\n"+
					"La cita puede seguir ocupando el cupo. Revisar y cancelar manualmente.", keys))
			if m.callTracker != nil {
				_ = m.callTracker.UpdateCallResult(ctx, callID, "completed", "error")
			}
			observability.Emit(observability.TraceNotif(p.AppointmentID), "notif_recordatorio", "error",
				observability.EmitOpts{Phone: phone, Reason: "ivr_cancel_persist"})
			return VoiceError
		} else {
			m.ivrInternalNote(p.ConversationID, phone, callID,
				"❌ *IVR — Cita CANCELADA por el paciente via llamada telefonica.*\n"+
					fmt.Sprintf("El paciente oprimio *%s* (≠1). La cita fue cancelada en el sistema.", keys))
			if m.callTracker != nil {
				_ = m.callTracker.UpdateCallResult(ctx, callID, "completed", "cancelled")
			}
			if m.tracker != nil {
				m.tracker.LogEvent(ctx, "", phone, "notification_cancelled_ivr",
					map[string]interface{}{"appointment_id": p.AppointmentID, "call_id": callID, "keys": keys})
			}
			observability.Emit(observability.TraceNotif(p.AppointmentID), "notif_recordatorio", "cancelled",
				observability.EmitOpts{Phone: phone, Reason: "ivr"})
			return VoiceCancelled
		}

	default:
		// ── NO KEY PRESSED (gather timed out after 50 s) ─────────────────────
		// Appointment stays unconfirmed; post-IVR timer continues.
		slog.Info("IVR: no DTMF received (timeout)", "phone", utils.MaskPhone(phone), "callId", callID)

		convID := ""
		if pendVal, ok := m.pending.Load(phone); ok {
			convID = pendVal.(*PendingNotification).ConversationID
		}
		m.ivrInternalNote(convID, phone, callID,
			"⚠️ *IVR — El paciente NO oprimio ninguna tecla durante la llamada.*\n"+
				"La cita queda pendiente de confirmacion. El sistema continuara el flujo de seguimiento.")

		if m.callTracker != nil {
			_ = m.callTracker.UpdateCallResult(ctx, callID, "completed", "no_dtmf") // L11: KPI best-effort
		}
		return VoiceNoKey
	}
}

// resolveOtherPendings resuelve con outcome los pendings, bajo otra clave que key, de las citas que el
// DTMF acaba de confirmar o cancelar: sin esto, su timer escalaría «sin respuesta» una cita ya resuelta.
// Se llama sin el candado de key; cada clave se toma con el suyo.
func (m *NotificationManager) resolveOtherPendings(key string, appts []domain.Appointment, outcome string) {
	if len(appts) == 0 {
		return
	}
	ids := make(map[string]bool, len(appts))
	for _, a := range appts {
		ids[a.ID] = true
	}
	var keys []string
	m.pending.Range(func(k, v any) bool {
		if other, _ := k.(string); other != key && ids[v.(*PendingNotification).AppointmentID] {
			keys = append(keys, other)
		}
		return true
	})
	for _, other := range keys {
		m.resolveOtherPending(other, ids, outcome)
	}
}

// resolveOtherPending saca el pending de key si sigue siendo de una de esas citas.
func (m *NotificationManager) resolveOtherPending(key string, ids map[string]bool, outcome string) {
	if !m.lockPhone(key) {
		return
	}
	defer m.unlockPhone(key)
	val, ok := m.pending.Load(key)
	if !ok || !ids[val.(*PendingNotification).AppointmentID] {
		return
	}
	p, _ := m.takePending(key)
	if p.Timer != nil {
		p.Timer.Stop()
	}
	if m.persister != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := m.persister.Resolve(ctx, key, outcome); err != nil {
			slog.Error("IVR: resolver otro pending del paciente", "phone", utils.MaskPhone(key), "error", err)
		}
	}
	slog.Info("IVR: pending de otra cita del paciente resuelto por el DTMF", "phone", utils.MaskPhone(key),
		"appointment_id", p.AppointmentID, "outcome", outcome)
}

// HandleVoiceCallCompleted is called when a voice call completes (via notification webhook).
// If the callId is still in callIDMap at this point (no gather webhook was received),
// it means the call was not answered or went to voicemail. Sends an internal note and cleans up.
func (m *NotificationManager) HandleVoiceCallCompleted(callID string) {
	if m.isTestCall(callID) {
		slog.Info("IVR test call completed", "callId", callID)
		return
	}
	val, ok := m.callIDMap.LoadAndDelete(callID)
	if !ok {
		return // Already handled by gather result
	}
	phone := val.(string)

	if !m.lockPhone(phone) {
		return
	}
	defer m.unlockPhone(phone)

	slog.Info("IVR: call completed without gather (no answer / voicemail)", "phone", utils.MaskPhone(phone), "callId", callID)

	convID := ""
	if pendVal, ok := m.pending.Load(phone); ok {
		convID = pendVal.(*PendingNotification).ConversationID
	}
	m.ivrInternalNote(convID, phone, callID,
		"📵 *IVR — Llamada no contestada o cayo en buzon de voz.*\n"+
			"La grabacion queda disponible en Bird. La cita sigue pendiente de confirmacion.")

	if m.callTracker != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = m.callTracker.UpdateCallResult(ctx, callID, "completed", "no_answer") // L11: KPI best-effort
	}
}

// ivrInternalNote sends an internal (agent-only) note to Bird Inbox for the voice call.
// If convID is empty, looks up the conversation by phone.
func (m *NotificationManager) ivrInternalNote(convID, phone, callID, note string) {
	if convID == "" {
		convID = m.birdClient.GetCachedConversationID(phone)
	}
	msg := note + fmt.Sprintf("\n\n🎙️ CallID: `%s`\n_(La grabacion esta disponible en la seccion de Grabaciones de Bird)_", callID)
	_, _ = m.birdClient.SendInternalText(phone, convID, msg)
}

// LoadPendingForTest exposes the pending sync.Map entry for test manipulation.
// Do NOT use in production code.
func (m *NotificationManager) LoadPendingForTest(phone string) (*PendingNotification, bool) {
	val, ok := m.pending.Load(phone)
	if !ok {
		return nil, false
	}
	return val.(*PendingNotification), true
}

// RetrySiesaPendingForTest corre UNA pasada de las respuestas pendientes de SIESA (D-04) con el
// reloj dado. Do NOT use in production code.
func (m *NotificationManager) RetrySiesaPendingForTest(ctx context.Context, now time.Time) {
	m.retrySiesaPending(ctx, now)
}

// PendingCount returns the number of pending notifications.
func (m *NotificationManager) PendingCount() int {
	count := 0
	m.pending.Range(func(_, _ interface{}) bool {
		count++
		return true
	})
	return count
}

// RestorePending loads pending notifications from the database on startup.
// Already-expired entries are processed immediately via handleTimeout.
func (m *NotificationManager) RestorePending(ctx context.Context) {
	if m.persister == nil {
		return
	}

	rows, err := m.persister.FindAll(ctx)
	if err != nil {
		slog.Error("restore pending notifications", "error", err)
		return
	}

	now := time.Now()
	restored := 0
	expired := 0
	var expiredPhones []string // L10: se procesan después del loop, fuera del camino de arranque

	for _, row := range rows {
		notif := &PendingNotification{
			Type:            row.Type,
			Phone:           row.Phone,
			AppointmentID:   row.AppointmentID,
			AppointmentSlot: row.AppointmentSlot,
			WaitingListID:   row.WaitingListID,
			BirdMessageID:   row.BirdMessageID,
			ConversationID:  row.ConversationID,
			ContactPhone:    row.ContactPhone,
			Unsent:          row.Unsent,
			CallID:          row.CallID,
			RetryCount:      row.RetryCount,
			CreatedAt:       row.CreatedAt,
			ExpiresAt:       row.ExpiresAt, // N-19
		}

		// Rebuild callIDMap so in-flight IVR webhooks are correlated after restart
		if row.CallID != "" {
			m.callIDMap.Store(row.CallID, row.Phone)
		}

		if now.After(row.ExpiresAt) {
			// Ya vencida. L10: NO procesar inline (handleTimeout adquiere lock 30s + red si el followup
			// está activo → serializaría el arranque). Guardar y recolectar; se procesa tras el loop.
			m.storePending(row.Phone, notif)
			expiredPhones = append(expiredPhones, row.Phone)
			expired++
			continue
		}

		// Still valid — set timer for remaining duration
		remaining := time.Until(row.ExpiresAt)
		phone := row.Phone
		notif.Timer = time.AfterFunc(remaining, func() {
			m.handleTimeout(phone)
		})
		m.storePending(row.Phone, notif)
		restored++
	}

	if restored > 0 || expired > 0 {
		slog.Info("pending notifications restored", "restored", restored, "expired", expired)
	}

	// L10: procesar las vencidas en UNA goroutine secuencial (no serializa el arranque ni dispara una
	// estampida de locks/red). Respeta el ctx para parar en el apagado.
	if len(expiredPhones) > 0 {
		go func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("restore pending: panic processing expired timeouts", "panic", r)
				}
			}()
			for _, phone := range expiredPhones {
				if ctx.Err() != nil {
					return
				}
				//nolint:contextcheck // handleTimeout no toma ctx por diseño (callback de timer; gestiona su propio lock/timeout acotado).
				m.handleTimeout(phone)
			}
		}()
	}
}

// StartExpirationChecker runs a ticker that checks for expired notifications in the DB.
// This catches any expirations missed by in-memory timers (e.g., after restart + race).
func (m *NotificationManager) StartExpirationChecker(ctx context.Context) {
	if m.persister == nil {
		return
	}

	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.runExpirationPass(ctx)
		}
	}
}

// runExpirationPass es UNA pasada del checker de expiraciones, con plazo propio (D-07): con MySQL
// colgado la pasada termina y la siguiente vuelve a intentar.
func (m *NotificationManager) runExpirationPass(ctx context.Context) {
	utils.RunPass(ctx, "notification-expiry", m.passTimeout, m.checkExpired)
}

func (m *NotificationManager) checkExpired(ctx context.Context) {
	rows, err := m.persister.FindExpired(ctx)
	if err != nil {
		if ctx.Err() == nil { // pasada vencida: el error ya lo deja RunPass
			slog.Error("check expired notifications", "error", err)
		}
		return
	}

	for _, row := range rows {
		if ctx.Err() != nil {
			return // pasada vencida o apagado: las que faltan, en la pasada siguiente
		}
		// Only process if still in sync.Map (LoadAndDelete atomicity prevents double-processing)
		if _, ok := m.pending.Load(row.Phone); ok {
			m.handleTimeout(row.Phone)
		} else {
			// Stale DB row — moverla a historial como expirada. Con el ctx de la fila: el plazo de la
			// pasada no la corta a mitad.
			rowCtx, cancel := utils.RowContext(ctx)
			_ = m.persister.Resolve(rowCtx, row.Phone, "expired")
			cancel()
		}
	}
}

// handleTimeout is called when a patient doesn't respond within 6 hours.
// Uses LoadAndDelete to atomically claim ownership and prevent race with HandleResponse.
func (m *NotificationManager) handleTimeout(phone string) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error(
				"PANIC in handleTimeout",
				"phone", utils.MaskPhone(phone),
				"error", fmt.Sprintf("%v", r),
				"stack", string(debug.Stack()),
			)
		}
	}()

	if !m.lockPhone(phone) {
		return
	}
	defer m.unlockPhone(phone)

	pending, ok := m.takePending(phone)
	if !ok {
		return
	}

	// N-19: si la entrada fue re-armada con un ExpiresAt futuro (p.ej. MarkIVRSent fijó el timer
	// post-IVR), y este disparo viene de un trigger viejo (checkExpired sobre un snapshot de BD
	// rancio, o un timer anterior), NO procesarla como vencida: re-insertarla y salir.
	if !pending.ExpiresAt.IsZero() && time.Now().Before(pending.ExpiresAt) {
		m.storePending(phone, pending)
		slog.Debug("handleTimeout: entry re-armed, not expired yet — skipping", "phone", utils.MaskPhone(phone))
		return
	}

	// Cleanup callIDMap
	if pending.CallID != "" {
		m.callIDMap.Delete(pending.CallID)
	}

	// Mover a historial como expirada (sin respuesta). Si hay reintento/escalación, se re-inserta
	// una nueva pendiente más abajo.
	if m.persister != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = m.persister.Resolve(ctx, phone, "expired")
	}

	// Resolve conversationID if still empty (template sends don't always return it).
	// By timeout time, outbound webhooks or conversation.created may have populated the cache.
	if pending.ConversationID == "" {
		if cached := m.birdClient.GetCachedConversationID(phone); cached != "" {
			pending.ConversationID = cached
		} else if looked, err := m.birdClient.LookupConversationByPhone(phone); err == nil && looked != "" {
			pending.ConversationID = looked
		}
	}

	// Log timeout event
	if m.tracker != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		m.tracker.LogEvent(ctx, "", phone, "notification_timeout",
			map[string]interface{}{
				"type":            pending.Type,
				"appointment_id":  pending.AppointmentID,
				"retry":           pending.RetryCount,
				"conversation_id": pending.ConversationID,
			})
	}

	switch pending.Type {
	case "confirmation":
		m.handleConfirmationTimeout(pending)
	case "reschedule":
		m.handleConfirmationTimeout(pending) // Same behavior
	case "cancellation":
		// No timeout action — patient didn't respond to confirmation step
		m.closeIdleNectarConversation(pending)
	case "waiting_list":
		if m.waitingListRepo != nil {
			m.handleWaitingListTimeout(pending)
		}
	}
}

// closeIdleNectarConversation cierra en Néctar la conversación que el bot abrió con una plantilla
// cuando el pending ya terminó SIN respuesta y sin escalar: se llama solo desde esas ramas, después
// de que la lógica de siempre acabó con la cita o la entrada, y no cambia nada de ella. Solo para
// claves "nectar:<id>" y solo si no hay sesión viva bajo la clave (activa o escalada); sin poder
// comprobarlo, no se cierra. Con el puente apagado no sale nada: CloseFeedItems devuelve
// ErrNectarBridgeOff sin tocar Bird, y eso es «nada que cerrar», no una falla. «Ya no es mía» lo
// ignora CloseFeedItems: el objetivo está cumplido.
func (m *NotificationManager) closeIdleNectarConversation(p *PendingNotification) {
	if p == nil || !session.IsNectarSession(p.Phone) || m.sessionRepo == nil || m.birdClient == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	current, err := m.sessionRepo.FindCurrentByPhone(ctx, p.Phone)
	if err != nil {
		slog.Warn("nectar: no se pudo consultar la sesión; la conversación no se cierra",
			"phone", utils.MaskPhone(p.Phone), "type", p.Type, "error", err)
		return
	}
	if current != nil {
		return // la conversación sigue en uso
	}
	err = m.birdClient.CloseFeedItems(p.Phone, "")
	if errors.Is(err, bird.ErrNectarBridgeOff) {
		return
	}
	if err != nil {
		slog.Warn("nectar: cerrar la conversación sin respuesta falló",
			"phone", utils.MaskPhone(p.Phone), "type", p.Type, "error", err)
		return
	}
	slog.Info("nectar: conversación sin respuesta cerrada", "phone", utils.MaskPhone(p.Phone), "type", p.Type)
}

// normalizePostback maps Bird template postbacks to internal actions.
func normalizePostback(payload string) string {
	switch payload {
	case "confirm":
		return "confirm"
	case "cancelar": // Confirmation flow uses "cancelar"
		return "cancel"
	case "cancel": // Reschedule flow uses "cancel"
		return "cancel"
	case "understood":
		return "acknowledge"
	case "reprogramar": // Self-service reschedule button
		return "reschedule"
	case "reschedule": // Legacy cancellation flow button
		return "reschedule"
	case "wl_schedule":
		return "schedule"
	case "wl_decline":
		return "decline"
	default:
		return payload
	}
}

// responseStatus mapea la respuesta del paciente (payload ya normalizado por normalizePostback) al
// estado con el que se archiva la notificación en notification_history.
// responseStatus traduce la respuesta del paciente al estado que se archiva en notification_history.
// L8: las acciones que solo INICIAN un flujo asíncrono (reschedule/cancel/schedule arrancan una
// sesión en el state machine que puede no completarse) se archivan como "*_requested" — el historial
// es evidencia de la RESPUESTA a la notificación, no del desenlace de la cita (que vive en el ciclo
// de la cita). Antes se archivaban como 'rescheduled'/'cancelled'/'wl_scheduled', sobre-declarando el
// resultado por el solo hecho de pulsar el botón. confirm/acknowledge/decline sí son terminales.
func responseStatus(normalized string) string {
	switch strings.ToLower(normalized) {
	case "confirm":
		return "confirmed"
	case "cancel":
		return "cancel_requested"
	case "reschedule":
		return "reschedule_requested"
	case "schedule":
		return "schedule_requested"
	case "decline":
		return "declined"
	case "acknowledge":
		return "acknowledged"
	default:
		return "responded"
	}
}

// escalateNotifToAgent escala al agente cuando el paciente envió texto libre repetidamente
// durante el flujo de confirmación proactiva. Crea una sesión escalada en estado NOTIF_PENDING
// para que el agente tenga comandos disponibles (/bot resume NOTIF_PENDING confirm/reschedule/cancel).
func (m *NotificationManager) escalateNotifToAgent(p *PendingNotification, incomingConvID string) {
	convID := incomingConvID
	if convID == "" {
		convID = p.ConversationID
	}
	if convID == "" {
		convID = m.birdClient.GetCachedConversationID(p.Phone)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Obtener datos de la cita para el mensaje al agente
	apptDate := ""
	apptTime := ""
	cupsName := ""
	cupsCode := ""
	patientName := ""
	if appt, _, err := m.apptSvc.FindBlockByAppointmentID(ctx, p.AppointmentID); err == nil && appt != nil {
		apptDate = utils.FormatFriendlyDate(appt.Date)
		apptTime = services.FormatTimeSlot(appt.TimeSlot)
		patientName = appt.PatientName
		if len(appt.Procedures) > 0 {
			cupsName = appt.Procedures[0].CupName
			cupsCode = appt.Procedures[0].CupCode
		}
	}

	sessCtx := map[string]string{
		"notif_appointment_id":      p.AppointmentID,
		"notif_type":                p.Type,
		"notif_appt_date":           apptDate,
		"notif_appt_time":           apptTime,
		"notif_cups_name":           cupsName,
		sm.CtxNotifCupsCode:         cupsCode,
		sm.CtxNotifWaitingListID:    p.WaitingListID,
		"notif_conv_id":             convID,
		"notif_bird_msg_id":         p.BirdMessageID,
		"patient_name":              patientName,
		"pre_escalation_state":      sm.StateNotifPending,
		sm.CtxNotifEscalationDetail: sm.EscalationReasonNotifFreeText,
	}
	// En Bird la sesión se persiste antes de escalar (comportamiento de siempre). En Néctar solo
	// tras una escalación exitosa: una sesión ESCALATED sin agente deja al paciente sin respuesta
	// del bot hasta que el barrido de vencidas la libere.
	nectarSession := session.IsNectarSession(p.Phone)
	var sessID string
	if !nectarSession {
		sessID = m.escalatedNotifSession(ctx, p.Phone, convID, p.sessionContact(), sessCtx)
	}

	// Nota interna + mensaje al paciente + asignación de agente
	note := fmt.Sprintf("Paciente envio texto libre repetidamente durante confirmacion de cita.\n"+
		"Cita ID: %s | Fecha: %s %s | Procedimiento: %s\n"+
		"Requiere gestion manual del agente.",
		p.AppointmentID, apptDate, apptTime, cupsName)

	slog.Info(
		"escalateNotifToAgent",
		"phone", utils.MaskPhone(p.Phone),
		"conv_id", convID,
		"appointment_id", p.AppointmentID,
		"team_fallback", m.cfg.BirdTeamFallback,
	)

	commands := fmt.Sprintf(
		"Comandos disponibles:\n" +
			"  /bot resume NOTIF_PENDING confirm — Confirmar la cita\n" +
			"  /bot resume NOTIF_PENDING reschedule — Reprogramar la cita\n" +
			"  /bot resume NOTIF_PENDING cancel — Cancelar la cita\n" +
			"  /bot cerrar — Cerrar la conversacion",
	)

	// Send patient message first — this populates the convID cache via Channels API if empty
	m.birdClient.SendText(p.Phone, convID,
		"Te voy a conectar con un agente para gestionar tu cita. Un momento por favor...")

	// Pick up convID from cache (SendText via Channels API caches it)
	if convID == "" {
		convID = m.birdClient.GetCachedConversationID(p.Phone)
	}
	if convID == "" {
		slog.Error("escalateNotifToAgent: no conversation ID — cannot assign agent", "phone", utils.MaskPhone(p.Phone))
		return
	}

	// Los comandos `/bot resume` son del Inbox de Bird: en Néctar las opciones viajan en el sobre.
	// La nota del caso va como resumen de la escalación (Bird la manda tras asignar al agente).
	if !session.IsNectarSession(p.Phone) {
		_, _ = m.birdClient.SendInternalText(p.Phone, convID, commands)
	}

	esc := notifEscalation(m.cfg, p.Phone, &session.Session{Context: sessCtx}, sm.EscalationReasonNotifFreeText, note)
	if _, _, err := m.birdClient.EscalateToAgentWithSummary(ctx, convID, p.Phone,
		m.cfg.BirdTeamFallback, "Call Center",
		patientName, m.cfg.BirdTeamFallback, esc); err != nil {
		slog.Error(
			"escalateNotifToAgent: EscalateToAgent failed",
			"phone", utils.MaskPhone(p.Phone),
			"conv_id", convID,
			"team", m.cfg.BirdTeamFallback,
			"error", err,
		)
		return
	}
	if nectarSession {
		sessCtx["notif_conv_id"] = convID
		sessID = m.escalatedNotifSession(ctx, p.Phone, convID, p.sessionContact(), sessCtx)
	}

	// Escalación efectiva: registrar el evento (cuenta en 'Escaladas' y en el KPI de paso from_state) y
	// la fila en la tabla escalations (SLA por escalación, #11). from_state = NOTIF_PENDING.
	if sessID != "" {
		if m.tracker != nil {
			m.tracker.LogEvent(ctx, sessID, p.Phone, "escalated_to_agent", map[string]interface{}{
				"from_state": sm.StateNotifPending,
				"agent":      "Call Center",
			})
		}
		if m.escalations != nil {
			if err := m.escalations.Create(ctx, sessID, p.Phone, sm.StateNotifPending, sm.EscalationReasonNotifFreeText, m.cfg.BirdTeamFallback, "", "Call Center"); err != nil {
				slog.Warn("escalateNotifToAgent: record escalation", "error", err, "phone", utils.MaskPhone(p.Phone))
			}
		}
	}

	slog.Info("notif escalated to agent (invalid inputs)", "phone", utils.MaskPhone(p.Phone), "appointment_id", p.AppointmentID)
}

// escalatedNotifSession deja al paciente en una sesión ESCALADA en NOTIF_PENDING con el contexto
// de la notificación, para que el retorno del agente tenga sobre qué actuar. Devuelve su id, o ""
// si no hay repo de sesiones o no se pudo crear (el error ya queda logueado).
//
// Si el paciente YA tiene una sesión ocupando el cupo del teléfono, se escala SOBRE ella en vez
// de crear otra. Auditoría 2026-07-21/26: el Create a ciegas chocaba con el índice único
// ("active session already exists for phone"); el error solo se logueaba y la escalación seguía
// con sessID vacío, así que el handoff a Bird ocurría pero NO se registraba (sin fila en
// escalations → sin SLA, sin recordatorio al agente, sin no-show) y la sesión original quedaba
// activa: el bot le seguía respondiendo al paciente mientras el agente lo atendía.
//
// contact (sessionContact del pending) va en la sesión NUEVA; "" en Bird.
func (m *NotificationManager) escalatedNotifSession(ctx context.Context, phone, convID, contact string, sessCtx map[string]string) (sessionID string) {
	if m.sessionRepo == nil {
		return ""
	}
	existing, ferr := m.sessionRepo.FindCurrentByPhone(ctx, phone)
	if ferr != nil {
		slog.Warn("escalatedNotifSession: lookup session", "error", ferr, "phone", utils.MaskPhone(phone))
	}

	if existing != nil {
		// Marcarla escalada: el worker deja de responder automáticamente y el chat queda del agente.
		if existing.Status != session.StatusEscalated {
			if err := m.sessionRepo.UpdateStatus(ctx, existing.ID, session.StatusEscalated); err != nil {
				slog.Error("escalatedNotifSession: escalate existing session", "error", err,
					"phone", utils.MaskPhone(phone), "session_id", existing.ID)
			}
		}
		if err := m.sessionRepo.SetContextBatch(ctx, existing.ID, sessCtx); err != nil {
			slog.Error("escalatedNotifSession: set context", "error", err, "phone", utils.MaskPhone(phone))
		}
		// En Néctar el retorno del agente llega horas después: sin renovar el vencimiento, el
		// barrido de vencidas podría cerrar la sesión antes y el retorno se descartaría. En Bird no
		// se toca: adelantar o atrasar ese barrido cambiaría lo que el paciente recibe y cuándo.
		if session.IsNectarSession(phone) {
			if err := m.sessionRepo.RenewExpiry(ctx, existing.ID, time.Now().Add(24*time.Hour)); err != nil {
				slog.Error("escalatedNotifSession: renew expiry", "error", err,
					"phone", utils.MaskPhone(phone), "session_id", existing.ID)
			}
		}
		slog.Info("escalatedNotifSession: reusing active session", "phone", utils.MaskPhone(phone),
			"session_id", existing.ID, "prev_status", existing.Status)
		return existing.ID
	}

	sess := &session.Session{
		ID:             uuid.New().String(),
		PhoneNumber:    phone,
		CurrentState:   sm.StateNotifPending,
		ConversationID: convID,
		Status:         session.StatusEscalated,
		ExpiresAt:      time.Now().Add(24 * time.Hour),
	}
	attachNewSessionContact(sess, sessCtx, contact)
	if err := m.sessionRepo.Create(ctx, sess); err != nil {
		slog.Error("escalatedNotifSession: create session", "error", err, "phone", utils.MaskPhone(phone))
		return ""
	}
	if err := m.sessionRepo.SetContextBatch(ctx, sess.ID, sessCtx); err != nil {
		slog.Error("escalatedNotifSession: set context", "error", err, "phone", utils.MaskPhone(phone))
	}
	// Sesión proactiva: contarla en total_sessions/sesiones-por-hora como las demás.
	if m.tracker != nil {
		m.tracker.LogEvent(ctx, sess.ID, phone, "session_started", map[string]interface{}{"proactive": true})
	}
	return sess.ID
}

// safeHours returns v if > 0, otherwise fallback. Guards against zero-value configs in tests.
func safeHours(v, fallback int) int {
	if v > 0 {
		return v
	}
	return fallback
}

// safeMinutes returns v if > 0, otherwise fallback. Guards against zero-value configs in tests.
func safeMinutes(v, fallback int) int {
	if v > 0 {
		return v
	}
	return fallback
}
