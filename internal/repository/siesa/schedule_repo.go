package siesa

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/repository"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

var _ repository.ScheduleRepository = (*ScheduleRepo)(nil)

// ScheduleRepo lee los slots de SIESA desde programacion_medico_detalle.
// En SIESA los slots ya están pre-calculados (un row = un slot de tiempo).
// AgendaID en el dominio = programacion_medico.id (= IdProgramacionMedico).
type ScheduleRepo struct {
	db *sql.DB
}

func NewScheduleRepo(db *sql.DB) *ScheduleRepo {
	return &ScheduleRepo{db: db}
}

// GetAsuntosByAgenda returns the distinct SIESA subjects (IdAsunto) that an ACTIVE agenda serves,
// via its consultorio relation. agendaID = programacion_medico.id (= domain Appointment.AgendaID).
// Se une por `pmr.id_programacion = pm.id_programacion` (NO `pm.id`) — misma nota de corrección que
// FindAvailableSlots (id e id_programacion divergen en ~64% de agendas).
func (r *ScheduleRepo) GetAsuntosByAgenda(ctx context.Context, agendaID int) ([]int, error) {
	const q = `SELECT DISTINCT pmra.IdAsunto
FROM programacion_medico pm WITH (NOLOCK)
JOIN programacion_medico_relacion pmr WITH (NOLOCK)
    ON pmr.id_programacion = pm.id_programacion
JOIN programacion_medico_relacion_asunto pmra WITH (NOLOCK)
    ON pmra.IdProgramacionMedicoRelacion = pmr.Id
WHERE pm.id = @p1 AND pm.activo = 1`
	rows, err := r.db.QueryContext(ctx, q, agendaID)
	if err != nil {
		return nil, fmt.Errorf("get asuntos by agenda: %w", err)
	}
	defer func() { _ = rows.Close() }()
	asuntos := make([]int, 0, 4)
	for rows.Next() {
		var a int
		if err := rows.Scan(&a); err != nil {
			return nil, err
		}
		asuntos = append(asuntos, a)
	}
	return asuntos, rows.Err()
}

// FindAvailableSlots returns every free SIESA slot for agendas that serve the given
// subject (asunto_id), within the 3h..90-day window. Each row is one bookable slot.
//
// Agenda eligibility = agendas whose programacion_medico_relacion (el CONSULTORIO elegido al
// crear la agenda en SIESA) declara el @asuntoId en programacion_medico_relacion_asunto.
//
// ⚠️ CLAVE (validado contra BD): la relación se une por `pmr.id_programacion = pm.id_programacion`,
// NO por `pm.id`. En programacion_medico, `id` (PK del detalle/citas) e `id_programacion`
// DIVERGEN en el 64% de las agendas (349/544). Unir por `pm.id` agarra la relación de OTRA
// agenda vecina → asunto equivocado. Con el join correcto, el médico real atiende el asunto en
// el 100% de las agendas (532/532 vía sis_asuntoMedico) y coincide con el consultorio.
// NO se usa el historial de citas como fallback: con el join correcto hay 0 agendas huérfanas,
// y `citas.asunto` histórico es poco fiable (lo llenó el bot con un catálogo viejo).
//
// The 3h floor and 90-day ceiling are range predicates on pmd.Fecha (no CAST on the
// column) so the datetime index is preserved. afterDate (YYYY-MM-DD, incluido) paginates forward.
// availableSlotsRowCap acota las filas transferidas por la query de slots (la más ejecutada del
// bot). Es un cap de seguridad, no una página: con agendas normales el resultado queda muy por
// debajo; si algún día se supera, la paginación por afterDate sigue alcanzando la cola porque el
// ORDER BY entrega siempre los slots más próximos primero (auditoría queries P1).
const availableSlotsRowCap = 1500

// buildAvailableSlotsQuery arma la query de slots disponibles (extraída de FindAvailableSlots
// para poder testearla sin BD).
func buildAvailableSlotsQuery(asuntoID int, afterDate string, allowedDoctors []int) (string, []interface{}) {
	var sb strings.Builder
	args := []interface{}{asuntoID}

	fmt.Fprintf(&sb, `
WITH eligible AS (
    SELECT pm.id AS aid
    FROM programacion_medico pm WITH (NOLOCK)
    JOIN programacion_medico_relacion pmr WITH (NOLOCK)
        ON pmr.id_programacion = pm.id_programacion
    JOIN programacion_medico_relacion_asunto pmra WITH (NOLOCK)
        ON pmra.IdProgramacionMedicoRelacion = pmr.Id
    WHERE pm.activo = 1 AND pmra.IdAsunto = @p1
)
SELECT TOP (%d)
    pmd.Fecha,`, availableSlotsRowCap)
	sb.WriteString(`
    CAST(m.cedula AS VARCHAR(20)),
    RTRIM(m.nombre),
    CAST(m.codigo AS VARCHAR(20)),
    pm.id,
    ISNULL(NULLIF(pm.intervalo, 0), 30),
    pm.id_sede
FROM programacion_medico_detalle pmd WITH (NOLOCK)
JOIN programacion_medico pm WITH (NOLOCK) ON pm.id = pmd.IdProgramacionMedico AND pm.activo = 1
JOIN eligible e ON e.aid = pm.id
JOIN sis_medi m WITH (NOLOCK) ON m.codigo = pmd.Medico
WHERE pmd.IdCita IS NULL
  AND pmd.Bloqueado = 0
  AND pmd.SinProgramacion = 0
  AND pmd.Fecha >= DATEADD(HOUR, 3, GETDATE())
  AND pmd.Fecha <= DATEADD(DAY, 90, GETDATE())
  -- Consistencia con PK_citas(cod_medi,fecha,hora,meridiano,estado): no ofrecer un médico+hora
  -- que ya tiene una cita activa 'P'. Sin esto, un slot puede verse libre por su fila de detalle
  -- (IdCita IS NULL) mientras el médico ya está ocupado a esa hora en OTRA fila/agenda → el INSERT
  -- en citas colisionaría con la PK. El seek usa el prefijo de PK_citas (cod_medi -> fecha -> hora).
  AND NOT EXISTS (
      SELECT 1 FROM citas c WITH (NOLOCK)
      WHERE c.cod_medi = pmd.Medico
        AND c.fecha    = CAST(pmd.Fecha AS DATE)
        AND c.hora     = CONVERT(VARCHAR(5), pmd.Fecha, 108)
        AND c.estado   = 'P'
  )
  -- Doble validación (agenda Y médico deben coincidir en el asunto): el médico del slot
  -- debe atender el asunto buscado según sis_asuntoMedico. Esto descarta agendas mal
  -- configuradas (asunto asignado a una agenda cuyo médico no hace ese asunto). Fail-open:
  -- si el médico no está catalogado en sis_asuntoMedico, no se filtra (no ocultar cupos).
  AND (
      EXISTS (SELECT 1 FROM sis_asuntoMedico sam WITH (NOLOCK)
              WHERE sam.Medico = pmd.Medico AND sam.Asunto = @p1)
      OR NOT EXISTS (SELECT 1 FROM sis_asuntoMedico sam2 WITH (NOLOCK)
              WHERE sam2.Medico = pmd.Medico)
  )`)

	// Restricción por médicos que realizan ESTE CUPS (cups_medico). El médico del slot
	// (pmd.Medico = sis_medi.codigo) debe estar en la lista. Cierra el hueco de granularidad de
	// sis_asuntoMedico (asunto compartido por varios médicos que hacen procedimientos distintos).
	// Lista vacía = fail-open (no restringir): lo decide el llamador antes de invocar.
	if len(allowedDoctors) > 0 {
		sb.WriteString(` AND pmd.Medico IN (`)
		for i, doc := range allowedDoctors {
			if i > 0 {
				sb.WriteString(`, `)
			}
			args = append(args, doc)
			fmt.Fprintf(&sb, `@p%d`, len(args))
		}
		sb.WriteString(`)`)
	}

	if afterDate != "" {
		args = append(args, afterDate)
		// Desde ESE día (incluido): la página siguiente sigue por los cupos del mismo día del último
		// horario mostrado; los ya vistos los quita la búsqueda (SlotQuery.Exclude).
		fmt.Fprintf(&sb, ` AND pmd.Fecha >= CAST(@p%d AS DATE)`, len(args))
	}
	sb.WriteString(` ORDER BY pmd.Fecha`)
	return sb.String(), args
}

// FindAvailableSlots devuelve los slots libres del asunto (ver buildAvailableSlotsQuery y el
// comentario grande de arriba: joins, ventana de 90 días, doble validación por sis_asuntoMedico).
func (r *ScheduleRepo) FindAvailableSlots(ctx context.Context, asuntoID int, afterDate string, allowedDoctors []int) ([]domain.AvailableSlotRow, error) {
	query, args := buildAvailableSlotsQuery(asuntoID, afterDate, allowedDoctors)
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("FindAvailableSlots asunto=%d: %w", asuntoID, err)
	}
	defer rows.Close()

	var slots []domain.AvailableSlotRow
	for rows.Next() {
		var s domain.AvailableSlotRow
		var fecha time.Time
		if err := rows.Scan(&fecha, &s.DoctorDocument, &s.DoctorName, &s.DoctorSiesaCode,
			&s.AgendaID, &s.DurationMin, &s.AgendaSede); err != nil {
			return nil, err
		}
		s.SlotTime = fecha
		slots = append(slots, s)
	}
	return slots, rows.Err()
}

// videoDoctor es el cod_medi con el que SIESA agenda las videotelemetrías (y los EEG).
const videoDoctor = 24

// FindVideoBookings devuelve las videotelemetrías no canceladas entre dos fechas civiles, las dos incluidas:
// una por cita, con su duración y su hora de inicio (ver videoStart). Es la cuenta de equipos ocupados: sin caché y sin topes.
func (r *ScheduleRepo) FindVideoBookings(ctx context.Context, from, to time.Time) ([]domain.VideoBooking, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT CAST(c.id AS VARCHAR(20)), CAST(c.fecha AS DATE), RTRIM(cp.id_procedimiento), ISNULL(CAST(cp.Cantidad AS INT), 0),
       slot.Fecha, LTRIM(ISNULL(c.hora, '')), LTRIM(ISNULL(c.meridiano, ''))
FROM citas c WITH (NOLOCK)
JOIN citas_procedimientos cp WITH (NOLOCK) ON cp.id_cita = c.id
OUTER APPLY (
    SELECT TOP 1 pmd.Fecha
    FROM programacion_medico_detalle pmd WITH (NOLOCK)
    WHERE pmd.IdCita = c.id ORDER BY pmd.Fecha
) slot
WHERE c.cod_medi = @p1
  AND c.fecha >= CAST(@p2 AS DATE) AND c.fecha < CAST(@p3 AS DATE)
  AND ISNULL(c.estado, '') <> 'C'
  AND cp.id_procedimiento LIKE '891901%'
ORDER BY c.id`,
		videoDoctor, from.Format("2006-01-02"), to.AddDate(0, 0, 1).Format("2006-01-02"))
	if err != nil {
		return nil, fmt.Errorf("find video bookings: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var bookings []domain.VideoBooking
	for rows.Next() {
		var b domain.VideoBooking
		var code, clock, meridiem string
		var qty int
		var slot sql.NullTime
		if err := rows.Scan(&b.AppointmentID, &b.Date, &code, &qty, &slot, &clock, &meridiem); err != nil {
			return nil, fmt.Errorf("find video bookings: %w", err)
		}
		b.Hours = videoBookedHours(code, qty)
		b.Start = videoStart(b.Date, slot, clock, meridiem)
		bookings = addVideoBooking(bookings, b)
	}
	return bookings, rows.Err()
}

// videoStart es la fecha y hora de inicio de un video: la de su primer cupo y, si no tiene, la de la cita con su
// meridiano, como en sleepStudyCountsQuery (SIESA guarda citas.hora en 12 h, a veces sin meridiano). Sin hora
// legible o sin saber si es a. m. o p. m., domain.VideoUnknownStartHour: mejor contar una cama de más que de menos.
func videoStart(date time.Time, slot sql.NullTime, clock, meridiem string) time.Time {
	if slot.Valid {
		return slot.Time
	}
	hour, minute, _ := strings.Cut(strings.TrimSpace(clock), ":")
	h, err := strconv.Atoi(hour)
	if err != nil || h < 0 || h > 23 {
		return date.Add(domain.VideoUnknownStartHour * time.Hour)
	}
	switch mer := strings.ToLower(strings.TrimSpace(meridiem)); {
	case strings.HasPrefix(mer, "p") && h < 12:
		h += 12
	case strings.HasPrefix(mer, "a") && h == 12:
		h = 0
	case mer == "" && h < 12: // «05:00» sin a. m. ni p. m.: puede ser el de las 5 de la tarde
		return date.Add(domain.VideoUnknownStartHour * time.Hour)
	}
	m, err := strconv.Atoi(strings.TrimSpace(minute))
	if err != nil || m < 0 || m > 59 {
		m = 0
	}
	return date.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)
}

// videoBookedHours es la duración de un video ya agendado: las horas del código, si no la cantidad y, si
// ninguna es una duración, 24 (mejor contar un equipo de más que de menos).
func videoBookedHours(code string, qty int) int {
	if n := utils.CupQuantity(code); domain.VideoDurations[n] {
		return n
	}
	if domain.VideoDurations[qty] {
		return qty
	}
	return 24
}

// addVideoBooking suma b a la lista, que llega ordenada por cita: dos filas de la misma cita son un solo
// equipo, el tiempo de la más larga.
func addVideoBooking(bookings []domain.VideoBooking, b domain.VideoBooking) []domain.VideoBooking {
	if last := len(bookings) - 1; last >= 0 && bookings[last].AppointmentID == b.AppointmentID {
		bookings[last].Hours = max(bookings[last].Hours, b.Hours)
		return bookings
	}
	return append(bookings, b)
}

// sleepDoctor es el cod_medi con el que SIESA agenda las camas de sueño; polysomnographyCup y cpapCup son los códigos
// base de la polisomnografía y de la titulación de CPAP.
const (
	sleepDoctor        = 25
	polysomnographyCup = "891704"
	cpapCup            = "891703"
)

// FindSleepBookings devuelve las citas no canceladas del médico de las camas entre dos fechas civiles, las dos
// incluidas: una por cita, traiga el procedimiento que traiga o ninguno. Es la cuenta de camas ocupadas: sin
// caché y sin topes.
func (r *ScheduleRepo) FindSleepBookings(ctx context.Context, from, to time.Time) ([]domain.SleepBooking, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT CAST(c.id AS VARCHAR(20)), CAST(c.fecha AS DATE), RTRIM(ISNULL(cp.id_procedimiento, ''))
FROM citas c WITH (NOLOCK)
LEFT JOIN citas_procedimientos cp WITH (NOLOCK) ON cp.id_cita = c.id
WHERE c.cod_medi = @p1
  AND c.fecha >= CAST(@p2 AS DATE) AND c.fecha < CAST(@p3 AS DATE)
  AND ISNULL(c.estado, '') <> 'C'
ORDER BY c.id`,
		sleepDoctor, from.Format("2006-01-02"), to.AddDate(0, 0, 1).Format("2006-01-02"))
	if err != nil {
		return nil, fmt.Errorf("find sleep bookings: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var bookings []domain.SleepBooking
	for rows.Next() {
		var id, code string
		var date time.Time
		if err := rows.Scan(&id, &date, &code); err != nil {
			return nil, fmt.Errorf("find sleep bookings: %w", err)
		}
		bookings = addSleepBooking(bookings, id, date, code)
	}
	return bookings, rows.Err()
}

// addSleepBooking suma una fila a la lista, que llega ordenada por cita: varias filas de la misma cita son una
// sola cama, de CPAP si alguna lo es.
func addSleepBooking(bookings []domain.SleepBooking, id string, date time.Time, code string) []domain.SleepBooking {
	if last := len(bookings) - 1; last < 0 || bookings[last].AppointmentID != id {
		bookings = append(bookings, domain.SleepBooking{AppointmentID: id, Date: date})
	}
	if strings.HasPrefix(code, cpapCup) {
		bookings[len(bookings)-1].CPAP = true
	}
	return bookings
}

// FindByScheduleID busca una agenda en programacion_medico por ID y tipo de procedimiento.
// En SIESA no hay columna descripcion — el tipo se determina por los asuntos asignados:
//   - "procedimiento"/"nocturno": agenda tiene asuntos 13-16 (procedimientos) y ninguno 1-12
//   - "sedacion": agenda tiene asunto 17 (soporte sedación)
//   - default: agenda tiene al menos un asunto 1-12 (consultas/imágenes)
func (r *ScheduleRepo) FindByScheduleID(ctx context.Context, scheduleID int, scheduleType string) (*domain.Schedule, error) {
	// Se trae también id_programacion: la relación (consultorio/asuntos) se une por
	// pm.id_programacion, NO por pm.id (divergen en el 64% de las agendas). Ver nota en
	// FindAvailableSlots.
	var s domain.Schedule
	var idProgramacion int
	err := r.db.QueryRowContext(ctx,
		`SELECT pm.id, pm.id_programacion, CAST(ISNULL(pm.id_medico, 0) AS VARCHAR(20))
		 FROM programacion_medico pm WITH (NOLOCK)
		 WHERE pm.id = @p1 AND pm.activo = 1`,
		scheduleID).Scan(&s.ID, &idProgramacion, &s.DoctorDocument)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("FindByScheduleID %d: %w", scheduleID, err)
	}

	if scheduleType == "" {
		return &s, nil
	}

	// Asuntos de esta agenda via programacion_medico_relacion_asunto (join por id_programacion).
	subjectRows, err := r.db.QueryContext(ctx,
		`SELECT pmra.IdAsunto
		 FROM programacion_medico_relacion pmr WITH (NOLOCK)
		 JOIN programacion_medico_relacion_asunto pmra WITH (NOLOCK) ON pmra.IdProgramacionMedicoRelacion = pmr.Id
		 WHERE pmr.id_programacion = @p1`,
		idProgramacion)
	if err != nil {
		return nil, fmt.Errorf("FindByScheduleID asuntos %d: %w", scheduleID, err)
	}
	defer subjectRows.Close()

	var subjectTypes []int
	for subjectRows.Next() {
		var a int
		if err := subjectRows.Scan(&a); err != nil {
			return nil, err
		}
		subjectTypes = append(subjectTypes, a)
	}
	if err := subjectRows.Err(); err != nil {
		return nil, err
	}

	st := strings.ToLower(scheduleType)

	// Con el join correcto no hay agendas huérfanas (toda agenda activa tiene relacion_asunto).
	// Si excepcionalmente no hubiera asuntos, no se asume tipo desde el historial (poco fiable):
	// se rechaza para no ofrecer un tipo equivocado.
	if len(subjectTypes) == 0 {
		return nil, nil
	}

	switch st {
	case "sedacion":
		// Requiere asunto 17 (SOPORTE SEDACION)
		for _, a := range subjectTypes {
			if a == 17 {
				return &s, nil
			}
		}
		return nil, nil

	case "procedimiento", "nocturno":
		// Agenda de procedimientos: asuntos en rango 13-16, sin asuntos de consulta (1-12)
		hasProcedure := false
		for _, a := range subjectTypes {
			if a >= 1 && a <= 12 {
				return nil, nil // tiene asunto de consulta → no es agenda de procedimientos
			}
			if a >= 13 && a <= 16 {
				hasProcedure = true
			}
		}
		if hasProcedure {
			return &s, nil
		}
		return nil, nil

	default:
		// Consultas/exámenes: requiere al menos un asunto 1-12.
		// Agendas con solo asuntos 13-16 (procedimientos puros) quedan excluidas,
		// evitando que CUPS de consulta aparezcan en agendas de procedimientos.
		for _, a := range subjectTypes {
			if a >= 1 && a <= 12 {
				return &s, nil
			}
		}
		return nil, nil
	}
}

// FindWorkingDayException no aplica en SIESA (los slots ya están pre-generados).
func (r *ScheduleRepo) FindWorkingDayException(ctx context.Context, agendaID int, doctorDoc, date string) (*domain.WorkingDay, error) {
	return nil, nil
}

// UpdateWorkingDayExceptionDate no aplica en SIESA.
func (r *ScheduleRepo) UpdateWorkingDayExceptionDate(ctx context.Context, agendaID int, doctorDoc, oldDate, newDate string) (bool, error) {
	return false, nil
}

// DeleteWorkingDayException no aplica en SIESA.
func (r *ScheduleRepo) DeleteWorkingDayException(ctx context.Context, agendaID int, doctorDoc, date string) (bool, error) {
	return false, nil
}
