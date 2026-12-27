package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// ChatEvent represents an event record in the chat_events table.
type ChatEvent struct {
	ID          int64
	SessionID   string
	PhoneNumber string
	EventType   string
	EventData   map[string]interface{}
	StateFrom   string
	StateTo     string
	// NectarLine es la línea de Néctar del evento («main», «legacy» o vacía = principal o Bird).
	NectarLine string
	CreatedAt  time.Time
}

// EventRepo handles persistence and querying of chat events.
type EventRepo struct {
	db *sql.DB
	// tagProactiveMain: con el puente de Néctar encendido, los eventos proactivos sin sesión (lista
	// cerrada en proactive_event_types.go) se etiquetan nectar_line='main'.
	tagProactiveMain bool
}

// NewEventRepo creates a new EventRepo.
func NewEventRepo(db *sql.DB) *EventRepo {
	return &EventRepo{db: db}
}

// SetProactiveLineTagging enciende o apaga el etiquetado 'main' de los eventos proactivos (se llama
// al armar, antes de atender). Sin puente queda apagado y esos eventos conservan NULL.
func (r *EventRepo) SetProactiveLineTagging(on bool) { r.tagProactiveMain = on }

// eventLine es el valor de respaldo de nectar_line cuando el evento no tiene sesión de la que copiarlo.
func (r *EventRepo) eventLine(eventType string) interface{} {
	if r.tagProactiveMain && isProactiveEventType(eventType) {
		return "main"
	}
	return nil
}

// PhonesForMorningReengage devuelve telefonos que rebotaron FUERA DE HORARIO ayer desde las 17:00
// (ventana de 24h de WhatsApp aun abierta a las 07:05) y que NO han vuelto hoy (par.8.1 #9). Solo lectura.
func (r *EventRepo) PhonesForMorningReengage(ctx context.Context) ([]string, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT DISTINCT phone_number FROM chat_events
		 WHERE event_type = 'out_of_hours'
		   AND created_at >= CONCAT(CURDATE() - INTERVAL 1 DAY, ' 17:00:00')
		   AND created_at < CURDATE()
		   AND phone_number IS NOT NULL AND phone_number <> ''
		   AND phone_number NOT IN (
			SELECT DISTINCT phone_number FROM chat_events
			WHERE event_type = 'session_started' AND created_at >= CURDATE())
		 LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var phones []string
	for rows.Next() {
		var ph string
		if err := rows.Scan(&ph); err != nil {
			return nil, err
		}
		phones = append(phones, ph)
	}
	return phones, rows.Err()
}

// WasAppointmentNotified informa si la cita ya recibió un recordatorio (evento notification_sent con
// ese appointment_id en los últimos 3 días). Lo usa el recordatorio de corta antelación para NO
// duplicar el de las 07:00 ni una corrida horaria previa. Solo lectura.
func (r *EventRepo) WasAppointmentNotified(ctx context.Context, appointmentID string) (bool, error) {
	var n int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM chat_events
		 WHERE event_type = 'notification_sent'
		   AND created_at >= NOW() - INTERVAL 3 DAY
		   AND JSON_UNQUOTE(JSON_EXTRACT(event_data, '$.appointment_id')) = ?`,
		appointmentID).Scan(&n)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// RemindersSentSince devuelve las citas a las que salió la plantilla del recordatorio de día antes
// (chat_events notification_sent con type confirmation, el que deja sendWhatsAppReminders tras un envío
// exitoso) desde since. Lo usa la corrida para no repetir la plantilla en una re-corrida del mismo día.
func (r *EventRepo) RemindersSentSince(ctx context.Context, since time.Time) (map[string]bool, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT DISTINCT JSON_UNQUOTE(JSON_EXTRACT(event_data, '$.appointment_id')) FROM chat_events
		 WHERE event_type = 'notification_sent' AND created_at >= ?
		   AND JSON_UNQUOTE(JSON_EXTRACT(event_data, '$.type')) = 'confirmation'`, since)
	if err != nil {
		return nil, fmt.Errorf("reminders sent since: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]bool)
	for rows.Next() {
		var id sql.NullString
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan reminders sent since: %w", err)
		}
		if id.Valid && id.String != "" {
			out[id.String] = true
		}
	}
	return out, rows.Err()
}

// chatEventInsertSQL inserta un chat_event copiando el contacto de Néctar de su sesión
// (sessions.contact_identifier, migración 045): sin sesión o en Bird queda NULL. Se copia en el
// INSERT, y no desde cada llamador, porque los eventos salen de decenas de sitios que solo
// conocen el id de la sesión. Lo mismo con la línea (sessions.nectar_line, migración 049), con el
// respaldo de eventLine si no hay sesión. Los dos últimos parámetros son el session_id y ese respaldo.
const chatEventInsertSQL = `INSERT INTO chat_events
	(session_id, phone_number, event_type, event_data, state_from, state_to, created_at, contact_identifier, nectar_line)
	VALUES (?, ?, ?, ?, ?, ?, ?, (SELECT s.contact_identifier FROM sessions s WHERE s.id = ?),
	COALESCE((SELECT s.nectar_line FROM sessions s WHERE s.id = ?), ?))`

// Insert persists a single chat event.
func (r *EventRepo) Insert(ctx context.Context, event *ChatEvent) error {
	dataJSON, err := json.Marshal(event.EventData)
	if err != nil {
		dataJSON = []byte("{}")
	}

	_, err = r.db.ExecContext(ctx,
		chatEventInsertSQL,
		event.SessionID, event.PhoneNumber, event.EventType, string(dataJSON),
		nullString(event.StateFrom), nullString(event.StateTo), event.CreatedAt, event.SessionID,
		event.SessionID, r.eventLine(event.EventType))
	if err != nil {
		return fmt.Errorf("insert chat event: %w", err)
	}
	return nil
}

// InsertBatch persists multiple events in a single transaction.
func (r *EventRepo) InsertBatch(ctx context.Context, events []ChatEvent) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx,
		chatEventInsertSQL)
	if err != nil {
		return fmt.Errorf("prepare stmt: %w", err)
	}
	defer stmt.Close()

	for _, event := range events {
		dataJSON, _ := json.Marshal(event.EventData)
		if _, err := stmt.ExecContext(
			ctx,
			event.SessionID, event.PhoneNumber, event.EventType, string(dataJSON),
			nullString(event.StateFrom), nullString(event.StateTo), event.CreatedAt, event.SessionID,
			event.SessionID, r.eventLine(event.EventType),
		); err != nil {
			return fmt.Errorf("insert event %s: %w", event.EventType, err)
		}
	}

	return tx.Commit()
}

// FindByPhone returns chat events filtered by phone number and optional date range / event type.
// Results are ordered chronologically (oldest first), limited to maxRows.
//
// Casa también los eventos de las sesiones de Néctar cuyo contacto es ese teléfono (con o sin «+»).
// Va por la sesión y en UNION, no con un OR sobre chat_events.contact_identifier: esa columna no
// tiene índice y el OR recorrería la tabla entera; así cada rama usa su índice (idx_phone en
// chat_events; idx_sessions_contact e idx_session_created por la sesión). Es el mismo dato: el
// INSERT copia el contacto de la sesión.
func (r *EventRepo) FindByPhone(ctx context.Context, phone string, from, to time.Time, eventType string, maxRows int) ([]ChatEvent, error) {
	if maxRows <= 0 || maxRows > 500 {
		maxRows = 200
	}

	filters := ""
	var filterArgs []interface{}
	if !from.IsZero() {
		filters += " AND created_at >= ?"
		filterArgs = append(filterArgs, from)
	}
	if !to.IsZero() {
		filters += " AND created_at <= ?"
		filterArgs = append(filterArgs, to)
	}
	if eventType != "" {
		filters += " AND event_type = ?"
		filterArgs = append(filterArgs, eventType)
	}

	const cols = `id, session_id, phone_number, event_type, event_data,
		COALESCE(state_from,'') AS state_from, COALESCE(state_to,'') AS state_to,
		COALESCE(nectar_line,'') AS nectar_line, created_at`
	// La segunda rama excluye lo que ya trajo la primera (UNION ALL no deduplica).
	query := fmt.Sprintf(`SELECT %[1]s FROM chat_events WHERE phone_number = ?%[2]s
		UNION ALL
		SELECT %[1]s FROM chat_events
		WHERE session_id IN (SELECT s.id FROM sessions s WHERE s.contact_identifier IN (?, ?))
		  AND phone_number <> ?%[2]s
		ORDER BY created_at ASC LIMIT ?`, cols, filters)
	args := append([]interface{}{phone}, filterArgs...)
	args = append(args, contactForms(phone)...)
	args = append(args, phone)
	args = append(args, filterArgs...)
	args = append(args, maxRows)

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("find events by phone: %w", err)
	}
	defer rows.Close()

	var events []ChatEvent
	for rows.Next() {
		var e ChatEvent
		var dataJSON string
		if err := rows.Scan(&e.ID, &e.SessionID, &e.PhoneNumber, &e.EventType,
			&dataJSON, &e.StateFrom, &e.StateTo, &e.NectarLine, &e.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan event row: %w", err)
		}
		if dataJSON != "" {
			json.Unmarshal([]byte(dataJSON), &e.EventData)
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

// === KPI Queries ===

// FunnelData contains conversion funnel metrics.
type FunnelData struct {
	FromDate             string  `json:"from_date"`
	ToDate               string  `json:"to_date"`
	TotalSessions        int     `json:"total_sessions"`
	IdentifiedPatients   int     `json:"identified_patients"`
	MenuSelected         int     `json:"menu_selected"`
	DocumentEntered      int     `json:"document_entered"`
	PatientFound         int     `json:"patient_found"`
	MedicalOrderStarted  int     `json:"medical_order_started"`
	OCRCompleted         int     `json:"ocr_completed"`
	ValidationsComplete  int     `json:"validations_complete"`
	SlotsFound           int     `json:"slots_found"`
	BookingConfirmed     int     `json:"booking_confirmed"`
	AppointmentCreated   int     `json:"appointment_created"`
	DropAfterGreeting    float64 `json:"drop_after_greeting"`
	DropAfterDocument    float64 `json:"drop_after_document"`
	DropAfterOrder       float64 `json:"drop_after_order"`
	DropAfterValidations float64 `json:"drop_after_validations"`
	DropAfterSlots       float64 `json:"drop_after_slots"`
	ConversionRate       float64 `json:"conversion_rate"`
}

// GetFunnel returns conversion funnel data for a date range.
func (r *EventRepo) GetFunnel(ctx context.Context, from, to time.Time) (*FunnelData, error) {
	funnel := &FunnelData{
		FromDate: from.Format("2006-01-02"),
		ToDate:   to.Format("2006-01-02"),
	}

	// L2: rango half-open [from, to+1día) — consistente con el resto del repo (N-44). El BETWEEN
	// inclusivo con created_at TIMESTAMP excluía todos los eventos del último día (00:00:01–23:59:59).
	toExclusive := to.AddDate(0, 0, 1)
	rows, err := r.db.QueryContext(ctx,
		`SELECT event_type, COUNT(DISTINCT session_id) as sessions
		 FROM chat_events
		 WHERE created_at >= ? AND created_at < ?
		 AND event_type IN (
			 'session_started', 'patient_identified', 'menu_selected',
			 'document_entered', 'patient_found', 'order_method_selected',
			 'ocr_validated', 'validations_complete', 'slots_found',
			 'booking_confirmed', 'appointment_created'
		 )
		 GROUP BY event_type`, from, toExclusive)
	if err != nil {
		return nil, fmt.Errorf("get funnel: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var eventType string
		var count int
		if err := rows.Scan(&eventType, &count); err != nil {
			return nil, fmt.Errorf("scan funnel row: %w", err)
		}

		switch eventType {
		case "session_started":
			funnel.TotalSessions = count
		case "patient_identified":
			funnel.IdentifiedPatients = count
		case "menu_selected":
			funnel.MenuSelected = count
		case "document_entered":
			funnel.DocumentEntered = count
		case "patient_found":
			funnel.PatientFound = count
		case "order_method_selected":
			funnel.MedicalOrderStarted = count
		case "ocr_validated":
			funnel.OCRCompleted = count
		case "validations_complete":
			funnel.ValidationsComplete = count
		case "slots_found":
			funnel.SlotsFound = count
		case "booking_confirmed":
			funnel.BookingConfirmed = count
		case "appointment_created":
			funnel.AppointmentCreated = count
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate funnel rows: %w", err)
	}

	// Calculate drop-off rates
	if funnel.TotalSessions > 0 {
		funnel.ConversionRate = float64(funnel.AppointmentCreated) / float64(funnel.TotalSessions) * 100
		funnel.DropAfterGreeting = float64(funnel.TotalSessions-funnel.DocumentEntered) / float64(funnel.TotalSessions) * 100
	}
	if funnel.DocumentEntered > 0 {
		funnel.DropAfterDocument = float64(funnel.DocumentEntered-funnel.PatientFound) / float64(funnel.DocumentEntered) * 100
	}
	if funnel.MedicalOrderStarted > 0 {
		funnel.DropAfterOrder = float64(funnel.MedicalOrderStarted-funnel.OCRCompleted) / float64(funnel.MedicalOrderStarted) * 100
	}
	if funnel.ValidationsComplete > 0 {
		funnel.DropAfterValidations = float64(funnel.ValidationsComplete-funnel.SlotsFound) / float64(funnel.ValidationsComplete) * 100
	}
	if funnel.SlotsFound > 0 {
		funnel.DropAfterSlots = float64(funnel.SlotsFound-funnel.AppointmentCreated) / float64(funnel.SlotsFound) * 100
	}

	return funnel, nil
}

// CountAppointmentsCreated cuenta las FILAS del evento appointment_created (una por cita creada,
// slots.go lo emite una vez por cita) en la ventana [from, to+1día). A diferencia del embudo
// (COUNT(DISTINCT session_id)), esto cuenta citas, no sesiones — la unidad correcta para comparar
// contra las filas de la tabla citas de SIESA en la discrepancia de conversión real.
func (r *EventRepo) CountAppointmentsCreated(ctx context.Context, from, to time.Time) (int, error) {
	toExclusive := to.AddDate(0, 0, 1)
	var count int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM chat_events
		 WHERE event_type = 'appointment_created' AND created_at >= ? AND created_at < ?`,
		from, toExclusive).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count appointments created: %w", err)
	}
	return count, nil
}

// === Retención de PII (C-04) ===

// chatEventsPIIMark es la fila de scheduler_runs que guarda hasta qué created_at se enmascaró la
// PII de chat_events: last_run_at hace de marca. No es una tarea; el scheduler no la lee.
const chatEventsPIIMark = "chat_events_pii_masked_until"

// chatEventsPIISlack es cuánto antes de la marca arranca la pasada siguiente: el id y el created_at
// no van exactamente en el mismo orden (unos segundos de diferencia entre inserciones concurrentes)
// y una fila vieja con id posterior a la primera reciente de un lote queda para esa pasada.
const chatEventsPIISlack = time.Hour

// piiMaskedPhoneSQL enmascara una columna de teléfono con la regla de utils.MaskPhoneAlways (como
// mucho los últimos 4: «***3616»; 2 si es corto; ninguno con 4 o menos). Idempotente: lo que ya
// empieza por *** queda igual, y NULL queda NULL. Las claves nectar: no son un teléfono y se
// conservan: el dashboard separa las líneas por ese prefijo.
const piiMaskedPhoneSQL = `CASE WHEN %[1]s LIKE 'nectar:%%' OR %[1]s LIKE '***%%' THEN %[1]s
	WHEN CHAR_LENGTH(%[1]s) <= 4 THEN '***'
	WHEN CHAR_LENGTH(%[1]s) < 10 THEN CONCAT('***', RIGHT(%[1]s, 2))
	ELSE CONCAT('***', RIGHT(%[1]s, 4)) END`

// piiEventDataKeys son las claves de event_data que pueden llevar PII del paciente y se quitan al
// vencer la retención: lo que escribe (input, last_input, text, query, description), su nombre,
// documento y datos de contacto. El dashboard no lee ninguna (lee type, option, code, cups_*,
// error, regimen, proactive…). JSON_REMOVE quita solo claves de PRIMER nivel: un evento que anide
// PII (p. ej. {"patient": {"name": …}}) no queda cubierto; hoy ningún escritor lo hace.
var piiEventDataKeys = []string{
	"name", "email", "phone", "text", "input", "last_input", "doc", "document", "query", "description",
	"keyword", // hasta el 26-dic-2026 escalation_requested guardaba la frase entera
}

// piiErrorEventType es el evento cuyo `error` puede traer valores del paciente (el error de SQL
// Server al registrarlo cita el valor truncado: nombre, dirección). Solo a ese se le quita: el
// dashboard lee el `error` de ocr_failed.
const piiErrorEventType = "registration_failed"

// maskPIISQL enmascara la PII de las filas (id > ?, id <= ?) que ya pasaron la retención
// (created_at < ?): teléfono y contacto enmascarados y event_data sin las claves de PII. El resto
// de la fila (tipo, fecha, sesión, demás claves) queda igual para los KPIs.
var maskPIISQL = func() string {
	paths := make([]string, len(piiEventDataKeys))
	for i, k := range piiEventDataKeys {
		paths[i] = "'$." + k + "'"
	}
	return `UPDATE chat_events SET
		phone_number = ` + fmt.Sprintf(piiMaskedPhoneSQL, "phone_number") + `,
		contact_identifier = ` + fmt.Sprintf(piiMaskedPhoneSQL, "contact_identifier") + `,
		event_data = CASE WHEN JSON_TYPE(event_data) = 'OBJECT'
			THEN JSON_REMOVE(
				IF(event_type = '` + piiErrorEventType + `', JSON_REMOVE(event_data, '$.error'), event_data),
				` + strings.Join(paths, ", ") + `)
			ELSE event_data END
		WHERE id > ? AND id <= ? AND created_at < ?`
}()

// piiMaskSince es desde qué created_at arranca la pasada siguiente, dada la marca.
func piiMaskSince(mark time.Time) time.Time {
	return mark.Add(-chatEventsPIISlack)
}

// chatEventStamp es el id y la fecha de una fila de chat_events, para decidir el tramo de un lote.
type chatEventStamp struct {
	id        int64
	createdAt time.Time
}

// piiMaskRange dice hasta qué id de un lote (en orden de id) se enmascara: el tramo inicial con
// created_at < cutoff; la primera fila reciente lo corta. until es el created_at más nuevo del tramo
// (la marca). upTo = 0: nada que enmascarar en este lote.
func piiMaskRange(rows []chatEventStamp, cutoff time.Time) (upTo int64, until time.Time) {
	for _, r := range rows {
		if !r.createdAt.Before(cutoff) {
			break
		}
		upTo = r.id
		if r.createdAt.After(until) {
			until = r.createdAt
		}
	}
	return upTo, until
}

// chatEventStamps lee id y created_at de hasta limit filas con id > afterID, en orden de id.
func (r *EventRepo) chatEventStamps(ctx context.Context, afterID int64, limit int) ([]chatEventStamp, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, created_at FROM chat_events WHERE id > ? ORDER BY id LIMIT ?`, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("pii mask read: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var stamps []chatEventStamp
	for rows.Next() {
		var s chatEventStamp
		if err := rows.Scan(&s.id, &s.createdAt); err != nil {
			return nil, fmt.Errorf("pii mask scan: %w", err)
		}
		stamps = append(stamps, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pii mask rows: %w", err)
	}
	return stamps, nil
}

// PIIMaskStart da el id después del cual arranca la retención: un poco antes de la marca guardada
// (chatEventsPIISlack), o desde el principio si nunca corrió. Sin filas desde la marca, el último id.
func (r *EventRepo) PIIMaskStart(ctx context.Context) (int64, error) {
	until, err := NewSchedulerRunRepo(r.db).GetLastRun(ctx, chatEventsPIIMark)
	if err != nil {
		return 0, fmt.Errorf("pii mask mark: %w", err)
	}
	if until.IsZero() {
		return 0, nil
	}
	var start int64
	err = r.db.QueryRowContext(ctx,
		`SELECT COALESCE(MIN(id) - 1, (SELECT COALESCE(MAX(id), 0) FROM chat_events))
		 FROM chat_events WHERE created_at >= ?`, piiMaskSince(until)).Scan(&start)
	if err != nil {
		return 0, fmt.Errorf("pii mask start: %w", err)
	}
	return start, nil
}

// MaskPIIBatch enmascara la PII de hasta limit filas con id > afterID que ya pasaron la retención
// (created_at < cutoff) y guarda la marca. Devuelve el último id enmascarado (afterID si no había
// nada: la pasada terminó) y cuántas filas cambiaron. Idempotente: repetir un tramo no lo altera.
func (r *EventRepo) MaskPIIBatch(ctx context.Context, afterID int64, cutoff time.Time, limit int) (lastID, masked int64, err error) {
	stamps, err := r.chatEventStamps(ctx, afterID, limit)
	if err != nil {
		return afterID, 0, err
	}
	upTo, until := piiMaskRange(stamps, cutoff)
	if upTo == 0 {
		return afterID, 0, nil
	}
	res, err := r.db.ExecContext(ctx, maskPIISQL, afterID, upTo, cutoff)
	if err != nil {
		return afterID, 0, fmt.Errorf("pii mask update: %w", err)
	}
	masked, _ = res.RowsAffected()
	if err := NewSchedulerRunRepo(r.db).SetLastRun(ctx, chatEventsPIIMark, until); err != nil {
		return upTo, masked, fmt.Errorf("pii mask mark: %w", err)
	}
	return upTo, masked, nil
}

// ReminderRescheduledAppointments devuelve cuáles de los IDs de cita dados los creó una reprogramación
// que empezó en un recordatorio (panel de dirección, criterio «salvada por el recordatorio»): su
// appointment_created lleva reschedule_from = el appointment_id de un notification_reschedule_self_service,
// o está en una sesión con notification_reschedule_confirmed (que no lleva id). since acota los eventos
// por fecha. Tres lecturas simples por tipo de evento (índice event_type, created_at) y el cruce en Go:
// la versión con EXISTS correlacionados por lote de IDs tardaba 1,6 s por cada 500 citas.
func (r *EventRepo) ReminderRescheduledAppointments(ctx context.Context, apptIDs []string, since time.Time) (map[string]bool, error) {
	out := map[string]bool{}
	if len(apptIDs) == 0 {
		return out, nil
	}
	wanted := make(map[string]bool, len(apptIDs))
	for _, id := range apptIDs {
		wanted[id] = true
	}
	selfService, err := r.stringSet(ctx, `
		SELECT COALESCE(JSON_UNQUOTE(JSON_EXTRACT(event_data, '$.appointment_id')), '')
		FROM chat_events WHERE event_type = 'notification_reschedule_self_service' AND created_at >= ?`, since)
	if err != nil {
		return nil, fmt.Errorf("reminder self-service: %w", err)
	}
	confirmedSessions, err := r.stringSet(ctx, `
		SELECT DISTINCT COALESCE(session_id, '')
		FROM chat_events WHERE event_type = 'notification_reschedule_confirmed' AND created_at >= ?`, since)
	if err != nil {
		return nil, fmt.Errorf("reminder confirmed sessions: %w", err)
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT COALESCE(session_id, ''),
		       COALESCE(JSON_UNQUOTE(JSON_EXTRACT(event_data, '$.appointment_id')), ''),
		       COALESCE(JSON_UNQUOTE(JSON_EXTRACT(event_data, '$.reschedule_from')), '')
		FROM chat_events WHERE event_type = 'appointment_created' AND created_at >= ?`, since)
	if err != nil {
		return nil, fmt.Errorf("reminder appointments: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var session, appt, from string
		if err := rows.Scan(&session, &appt, &from); err != nil {
			return nil, fmt.Errorf("scan reminder appointments: %w", err)
		}
		if !wanted[appt] {
			continue
		}
		if (from != "" && from != "null" && selfService[from]) || (session != "" && confirmedSessions[session]) {
			out[appt] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reminder appointments rows: %w", err)
	}
	return out, nil
}

// stringSet lee una columna de texto como conjunto (sin vacíos).
func (r *EventRepo) stringSet(ctx context.Context, query string, args ...interface{}) (map[string]bool, error) {
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	set := map[string]bool{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		if v != "" {
			set[v] = true
		}
	}
	return set, rows.Err()
}
