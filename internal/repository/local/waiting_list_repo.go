package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

// waitingListCols es el orden de columnas compartido por las queries que devuelven entradas completas
// (GetWaitingByCups / GetWaitingByCupsIn); scanWaitingListRows escanea exactamente en este orden.
const waitingListCols = `id, phone_number, patient_id, patient_doc, patient_name, patient_age, patient_gender, patient_entity, patient_contract,
	cups_code, cups_name, is_contrasted, is_sedated, espacios, procedures_json, procedure_type,
	gfr_creatinine, gfr_height_cm, gfr_weight_kg, gfr_disease_type, gfr_calculated,
	is_pregnant, baby_weight_cat, preferred_doctor_doc,
	status, created_at, expires_at, excluded_slots`

// scanWaitingListRows escanea filas de waiting_list (en el orden de waitingListCols) al dominio.
func scanWaitingListRows(rows *sql.Rows) ([]domain.WaitingListEntry, error) {
	var entries []domain.WaitingListEntry
	for rows.Next() {
		var e domain.WaitingListEntry
		var gfrCreatinine, gfrWeightKg, gfrCalculated sql.NullFloat64
		var gfrHeightCm sql.NullInt32
		var gfrDiseaseType, babyWeightCat, preferredDoctorDoc sql.NullString
		var isPregnant sql.NullBool
		var excludedSlots sql.NullString

		if err := rows.Scan(
			&e.ID, &e.PhoneNumber, &e.PatientID, &e.PatientDoc,
			&e.PatientName, &e.PatientAge, &e.PatientGender, &e.PatientEntity, &e.ContractCode,
			&e.CupsCode, &e.CupsName, &e.IsContrasted, &e.IsSedated,
			&e.Espacios, &e.ProceduresJSON, &e.ProcedureType,
			&gfrCreatinine, &gfrHeightCm, &gfrWeightKg, &gfrDiseaseType, &gfrCalculated,
			&isPregnant, &babyWeightCat, &preferredDoctorDoc,
			&e.Status, &e.CreatedAt, &e.ExpiresAt, &excludedSlots,
		); err != nil {
			return nil, fmt.Errorf("scan waiting list entry: %w", err)
		}
		e.ExcludedSlots = decodeExcludedSlots(excludedSlots)

		if gfrCreatinine.Valid {
			e.GfrCreatinine = gfrCreatinine.Float64
		}
		if gfrHeightCm.Valid {
			e.GfrHeightCm = int(gfrHeightCm.Int32)
		}
		if gfrWeightKg.Valid {
			e.GfrWeightKg = gfrWeightKg.Float64
		}
		if gfrDiseaseType.Valid {
			e.GfrDiseaseType = gfrDiseaseType.String
		}
		if gfrCalculated.Valid {
			e.GfrCalculated = gfrCalculated.Float64
		}
		if isPregnant.Valid {
			e.IsPregnant = isPregnant.Bool
		}
		if babyWeightCat.Valid {
			e.BabyWeightCat = babyWeightCat.String
		}
		if preferredDoctorDoc.Valid {
			e.PreferredDoctorDoc = preferredDoctorDoc.String
		}

		entries = append(entries, e)
	}
	return entries, rows.Err()
}

type WaitingListRepo struct {
	db *sql.DB
}

func NewWaitingListRepo(db *sql.DB) *WaitingListRepo {
	return &WaitingListRepo{db: db}
}

// Create inserts a new waiting list entry.
func (r *WaitingListRepo) Create(ctx context.Context, entry *domain.WaitingListEntry) error {
	query := `INSERT INTO waiting_list (
		id, phone_number, patient_id, patient_doc, patient_name, patient_age, patient_gender, patient_entity, patient_contract,
		cups_code, cups_name, is_contrasted, is_sedated, espacios, procedures_json, procedure_type,
		gfr_creatinine, gfr_height_cm, gfr_weight_kg, gfr_disease_type, gfr_calculated,
		is_pregnant, baby_weight_cat, preferred_doctor_doc,
		status, expires_at, excluded_slots
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	_, err := r.db.ExecContext(ctx, query,
		entry.ID, entry.PhoneNumber, entry.PatientID, entry.PatientDoc,
		entry.PatientName, entry.PatientAge, entry.PatientGender, entry.PatientEntity, entry.ContractCode,
		entry.CupsCode, entry.CupsName, entry.IsContrasted, entry.IsSedated,
		entry.Espacios, entry.ProceduresJSON, entry.ProcedureType,
		nullFloat(entry.GfrCreatinine), nullInt(entry.GfrHeightCm),
		nullFloat(entry.GfrWeightKg), nullString(entry.GfrDiseaseType),
		nullFloat(entry.GfrCalculated),
		nullBool(entry.IsPregnant), nullString(entry.BabyWeightCat),
		nullString(entry.PreferredDoctorDoc),
		entry.Status, entry.ExpiresAt, encodeExcludedSlots(entry.ExcludedSlots),
	)
	if err != nil {
		return fmt.Errorf("create waiting list entry: %w", err)
	}
	return nil
}

// encodeExcludedSlots guarda los horarios excluidos como arreglo JSON; sin ninguno, NULL (la
// entrada se comporta como siempre).
func encodeExcludedSlots(keys []string) sql.NullString {
	if len(keys) == 0 {
		return sql.NullString{}
	}
	b, err := json.Marshal(keys)
	if err != nil {
		return sql.NullString{}
	}
	return sql.NullString{String: string(b), Valid: true}
}

// decodeExcludedSlots lee excluded_slots; NULL o ilegible = sin exclusiones (avisar como siempre
// antes que callar una entrada por un dato dañado).
func decodeExcludedSlots(v sql.NullString) []string {
	if !v.Valid || v.String == "" {
		return nil
	}
	var keys []string
	if err := json.Unmarshal([]byte(v.String), &keys); err != nil {
		return nil
	}
	return keys
}

// FindByID retrieves a waiting list entry by ID.
func (r *WaitingListRepo) FindByID(ctx context.Context, id string) (*domain.WaitingListEntry, error) {
	query := `SELECT id, phone_number, patient_id, patient_doc, patient_name, patient_age, patient_gender, patient_entity, patient_contract,
		cups_code, cups_name, is_contrasted, is_sedated, espacios, procedures_json, procedure_type,
		gfr_creatinine, gfr_height_cm, gfr_weight_kg, gfr_disease_type, gfr_calculated,
		is_pregnant, baby_weight_cat, preferred_doctor_doc,
		status, notified_at, resolved_at, created_at, expires_at
		FROM waiting_list WHERE id = ?`

	e := &domain.WaitingListEntry{}
	var gfrCreatinine, gfrWeightKg, gfrCalculated sql.NullFloat64
	var gfrHeightCm sql.NullInt32
	var gfrDiseaseType, babyWeightCat, preferredDoctorDoc sql.NullString
	var isPregnant sql.NullBool
	var notifiedAt, resolvedAt sql.NullTime

	err := r.db.QueryRowContext(ctx, query, id).Scan(
		&e.ID, &e.PhoneNumber, &e.PatientID, &e.PatientDoc,
		&e.PatientName, &e.PatientAge, &e.PatientGender, &e.PatientEntity, &e.ContractCode,
		&e.CupsCode, &e.CupsName, &e.IsContrasted, &e.IsSedated,
		&e.Espacios, &e.ProceduresJSON, &e.ProcedureType,
		&gfrCreatinine, &gfrHeightCm, &gfrWeightKg, &gfrDiseaseType, &gfrCalculated,
		&isPregnant, &babyWeightCat, &preferredDoctorDoc,
		&e.Status, &notifiedAt, &resolvedAt, &e.CreatedAt, &e.ExpiresAt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find waiting list entry: %w", err)
	}

	if gfrCreatinine.Valid {
		e.GfrCreatinine = gfrCreatinine.Float64
	}
	if gfrHeightCm.Valid {
		e.GfrHeightCm = int(gfrHeightCm.Int32)
	}
	if gfrWeightKg.Valid {
		e.GfrWeightKg = gfrWeightKg.Float64
	}
	if gfrDiseaseType.Valid {
		e.GfrDiseaseType = gfrDiseaseType.String
	}
	if gfrCalculated.Valid {
		e.GfrCalculated = gfrCalculated.Float64
	}
	if isPregnant.Valid {
		e.IsPregnant = isPregnant.Bool
	}
	if babyWeightCat.Valid {
		e.BabyWeightCat = babyWeightCat.String
	}
	if preferredDoctorDoc.Valid {
		e.PreferredDoctorDoc = preferredDoctorDoc.String
	}
	if notifiedAt.Valid {
		e.NotifiedAt = &notifiedAt.Time
	}
	if resolvedAt.Valid {
		e.ResolvedAt = &resolvedAt.Time
	}

	return e, nil
}

// HasActiveForPatientAndCups checks if patient already has an active entry for this CUPS.
func (r *WaitingListRepo) HasActiveForPatientAndCups(ctx context.Context, patientID, cupsCode string) (bool, error) {
	var count int
	err := r.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM waiting_list WHERE patient_id = ? AND cups_code = ? AND status IN ('waiting', 'notified')",
		patientID, cupsCode).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("check active waiting list: %w", err)
	}
	return count > 0, nil
}

// GetActiveByPatient devuelve las entradas ACTIVAS (waiting/notified) de un paciente, más recientes
// primero. Se usa para ofrecerle, al iniciar un agendamiento, elegir una cita ya en espera. Trae
// todos los campos porque al elegirla se alimenta directamente la búsqueda de slots.
func (r *WaitingListRepo) GetActiveByPatient(ctx context.Context, patientID string) ([]domain.WaitingListEntry, error) {
	query := `SELECT id, phone_number, patient_id, patient_doc, patient_name, patient_age, patient_gender, patient_entity, patient_contract,
		cups_code, cups_name, is_contrasted, is_sedated, espacios, procedures_json, procedure_type,
		gfr_creatinine, gfr_height_cm, gfr_weight_kg, gfr_disease_type, gfr_calculated,
		is_pregnant, baby_weight_cat, preferred_doctor_doc,
		status, created_at, expires_at
		FROM waiting_list
		WHERE patient_id = ? AND status IN ('waiting', 'notified')
		ORDER BY created_at DESC`

	rows, err := r.db.QueryContext(ctx, query, patientID)
	if err != nil {
		return nil, fmt.Errorf("get active by patient: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var entries []domain.WaitingListEntry
	for rows.Next() {
		var e domain.WaitingListEntry
		var gfrCreatinine, gfrWeightKg, gfrCalculated sql.NullFloat64
		var gfrHeightCm sql.NullInt32
		var gfrDiseaseType, babyWeightCat, preferredDoctorDoc sql.NullString
		var isPregnant sql.NullBool

		if err := rows.Scan(
			&e.ID, &e.PhoneNumber, &e.PatientID, &e.PatientDoc,
			&e.PatientName, &e.PatientAge, &e.PatientGender, &e.PatientEntity, &e.ContractCode,
			&e.CupsCode, &e.CupsName, &e.IsContrasted, &e.IsSedated,
			&e.Espacios, &e.ProceduresJSON, &e.ProcedureType,
			&gfrCreatinine, &gfrHeightCm, &gfrWeightKg, &gfrDiseaseType, &gfrCalculated,
			&isPregnant, &babyWeightCat, &preferredDoctorDoc,
			&e.Status, &e.CreatedAt, &e.ExpiresAt,
		); err != nil {
			return nil, fmt.Errorf("scan active by patient: %w", err)
		}

		if gfrCreatinine.Valid {
			e.GfrCreatinine = gfrCreatinine.Float64
		}
		if gfrHeightCm.Valid {
			e.GfrHeightCm = int(gfrHeightCm.Int32)
		}
		if gfrWeightKg.Valid {
			e.GfrWeightKg = gfrWeightKg.Float64
		}
		if gfrDiseaseType.Valid {
			e.GfrDiseaseType = gfrDiseaseType.String
		}
		if gfrCalculated.Valid {
			e.GfrCalculated = gfrCalculated.Float64
		}
		if isPregnant.Valid {
			e.IsPregnant = isPregnant.Bool
		}
		if babyWeightCat.Valid {
			e.BabyWeightCat = babyWeightCat.String
		}
		if preferredDoctorDoc.Valid {
			e.PreferredDoctorDoc = preferredDoctorDoc.String
		}

		entries = append(entries, e)
	}
	return entries, rows.Err()
}

// GetDistinctWaitingCups returns distinct CUPS codes with waiting entries.
func (r *WaitingListRepo) GetDistinctWaitingCups(ctx context.Context) ([]string, error) {
	rows, err := r.db.QueryContext(ctx,
		"SELECT DISTINCT cups_code FROM waiting_list WHERE status = 'waiting' ORDER BY cups_code")
	if err != nil {
		return nil, fmt.Errorf("get distinct waiting cups: %w", err)
	}
	defer rows.Close()

	var codes []string
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			return nil, fmt.Errorf("scan cups code: %w", err)
		}
		codes = append(codes, code)
	}
	return codes, rows.Err()
}

// GetWaitingByCups returns waiting entries for a CUPS code, ordered FIFO, limited to N.
func (r *WaitingListRepo) GetWaitingByCups(ctx context.Context, cupsCode string, limit int) ([]domain.WaitingListEntry, error) {
	query := `SELECT ` + waitingListCols + `
		FROM waiting_list
		WHERE cups_code = ? AND status = 'waiting'
		ORDER BY created_at ASC
		LIMIT ?`

	rows, err := r.db.QueryContext(ctx, query, cupsCode, limit)
	if err != nil {
		return nil, fmt.Errorf("get waiting by cups: %w", err)
	}
	defer rows.Close()
	return scanWaitingListRows(rows)
}

// GetWaitingByCupsIn returns waiting entries whose cups_code is in the given set, ordered FIFO across
// all of them, limited to N. Es el pool de candidatos de un slot liberado (todos los CUPS elegibles de
// su médico+asuntos), no un solo CUP. cupsCodes vacío → nil.
func (r *WaitingListRepo) GetWaitingByCupsIn(ctx context.Context, cupsCodes []string, limit int) ([]domain.WaitingListEntry, error) {
	if len(cupsCodes) == 0 {
		return nil, nil
	}
	ph := make([]string, len(cupsCodes))
	args := make([]interface{}, 0, len(cupsCodes)+1)
	for i, c := range cupsCodes {
		ph[i] = "?"
		args = append(args, c)
	}
	args = append(args, limit)
	//nolint:gosec // G202: ph = placeholders `?` fijos, valores parametrizados; sin input de usuario en el SQL.
	query := `SELECT ` + waitingListCols + `
		FROM waiting_list
		WHERE cups_code IN (` + strings.Join(ph, ",") + `) AND status = 'waiting'
		ORDER BY created_at ASC
		LIMIT ?`

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("get waiting by cups in: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanWaitingListRows(rows)
}

// UpdateStatus changes the status of a waiting list entry.
func (r *WaitingListRepo) UpdateStatus(ctx context.Context, id, status string) error {
	query := "UPDATE waiting_list SET status = ?, resolved_at = NOW(), updated_at = NOW() WHERE id = ?"
	_, err := r.db.ExecContext(ctx, query, status, id)
	if err != nil {
		return fmt.Errorf("update waiting list status: %w", err)
	}
	return nil
}

// MarkScheduled sella la entrada como 'scheduled' CON la cita creada — el vínculo permanente
// lista-de-espera→cita del KPI de recuperación de cupos (flow_events se purga a 45 días).
func (r *WaitingListRepo) MarkScheduled(ctx context.Context, id, appointmentID string) error {
	query := "UPDATE waiting_list SET status = 'scheduled', appointment_id = ?, resolved_at = NOW(), updated_at = NOW() WHERE id = ?"
	_, err := r.db.ExecContext(ctx, query, appointmentID, id)
	if err != nil {
		return fmt.Errorf("mark waiting list scheduled: %w", err)
	}
	return nil
}

// MarkNotified marks an entry as notified with timestamp.
// MarkNotified reclama la entrada para notificar: la marca 'notified' SOLO si sigue en 'waiting'
// (claim-then-send). Devuelve true si ESTA llamada la reclamó (RowsAffected==1); false si otra
// corrida concurrente ya la había reclamado. Evita doble notificación al mismo paciente (N-33).
func (r *WaitingListRepo) MarkNotified(ctx context.Context, id string) (bool, error) {
	query := "UPDATE waiting_list SET status = 'notified', notified_at = NOW(), updated_at = NOW() WHERE id = ? AND status = 'waiting'"
	res, err := r.db.ExecContext(ctx, query, id)
	if err != nil {
		return false, fmt.Errorf("mark notified: %w", err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ResolveIfNotified lleva una entrada de 'notified' a un estado terminal (p.ej. 'expired' por timeout,
// 'declined' por respuesta del paciente) SOLO si sigue en 'notified' (claim, como MarkNotified). Evita
// pisar una entrada ya resuelta: si el paciente agendó esa oferta desde el bot (→ 'scheduled') mientras
// aún había un timer/decline pendiente, un UPDATE incondicional la degradaba a 'expired'/'declined' y
// corrompía los KPIs. Devuelve true si ESTA llamada la resolvió (RowsAffected==1).
func (r *WaitingListRepo) ResolveIfNotified(ctx context.Context, id, status string) (bool, error) {
	res, err := r.db.ExecContext(ctx,
		"UPDATE waiting_list SET status = ?, resolved_at = NOW(), updated_at = NOW() WHERE id = ? AND status = 'notified'",
		status, id)
	if err != nil {
		return false, fmt.Errorf("resolve if notified: %w", err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ExpireStaleNotified expira entradas notificadas que no respondieron en `hours` horas: pasan a
// 'expired' (salen de la lista activa) para no bloquear al paciente ni re-notificarle antes de que
// responda. Devuelve cuántas expiró.
func (r *WaitingListRepo) ExpireStaleNotified(ctx context.Context, hours int) (int64, error) {
	res, err := r.db.ExecContext(ctx,
		"UPDATE waiting_list SET status = 'expired', resolved_at = NOW() WHERE status = 'notified' AND notified_at < (NOW() - INTERVAL ? HOUR)",
		hours)
	if err != nil {
		return 0, fmt.Errorf("expire stale notified: %w", err)
	}
	return res.RowsAffected()
}

// ExpireOld expira entradas en espera vencidas: por su propio expires_at (services.WaitingListDays al crearse) o, como
// cota dura, más antiguas que `days` días desde su creación. #13 (auditoría): antes el parámetro `days`
// se ignoraba (la firma mentía); ahora se aplica.
func (r *WaitingListRepo) ExpireOld(ctx context.Context, days int) (int64, error) {
	result, err := r.db.ExecContext(ctx,
		`UPDATE waiting_list SET status = 'expired', resolved_at = NOW()
		 WHERE status = 'waiting' AND (expires_at < NOW() OR created_at < DATE_SUB(NOW(), INTERVAL ? DAY))`, days)
	if err != nil {
		return 0, fmt.Errorf("expire waiting list: %w", err)
	}
	return result.RowsAffected()
}

// List returns paginated waiting list entries with optional filters.
func (r *WaitingListRepo) List(ctx context.Context, filters domain.WaitingListFilters, page, pageSize int) ([]domain.WaitingListEntry, int, error) {
	where := "1=1"
	var args []interface{}

	if filters.Status != "" {
		where += " AND status = ?"
		args = append(args, filters.Status)
	}
	if filters.CupsCode != "" {
		where += " AND cups_code = ?"
		args = append(args, filters.CupsCode)
	}
	if filters.Phone != "" {
		where += " AND phone_number = ?"
		args = append(args, filters.Phone)
	}
	if filters.DateFrom != "" {
		where += " AND created_at >= ?"
		args = append(args, filters.DateFrom)
	}
	if filters.DateTo != "" {
		where += " AND created_at <= ?"
		// N-24: solo añadir " 23:59:59" si DateTo es una fecha pura (YYYY-MM-DD). Si ya trae
		// hora u otro formato, usarlo tal cual evita un datetime inválido coercionado a NULL/0.
		dateTo := filters.DateTo
		if _, err := time.Parse("2006-01-02", filters.DateTo); err == nil {
			dateTo = filters.DateTo + " 23:59:59"
		}
		args = append(args, dateTo)
	}

	// Count total
	var total int
	countQuery := fmt.Sprintf("SELECT COUNT(*) FROM waiting_list WHERE %s", where)
	if err := r.db.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count waiting list: %w", err)
	}

	// Fetch page
	offset := (page - 1) * pageSize
	dataQuery := fmt.Sprintf(`SELECT id, phone_number, patient_id, patient_doc, patient_name,
		cups_code, cups_name, status, created_at, expires_at
		FROM waiting_list WHERE %s ORDER BY created_at DESC LIMIT ? OFFSET ?`, where)
	dataArgs := append(args, pageSize, offset)

	rows, err := r.db.QueryContext(ctx, dataQuery, dataArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list waiting list: %w", err)
	}
	defer rows.Close()

	var entries []domain.WaitingListEntry
	for rows.Next() {
		var e domain.WaitingListEntry
		if err := rows.Scan(
			&e.ID, &e.PhoneNumber, &e.PatientID, &e.PatientDoc, &e.PatientName,
			&e.CupsCode, &e.CupsName, &e.Status, &e.CreatedAt, &e.ExpiresAt,
		); err != nil {
			return nil, 0, fmt.Errorf("scan waiting list: %w", err)
		}
		entries = append(entries, e)
	}
	return entries, total, rows.Err()
}

// --- Helpers ---

func nullFloat(f float64) sql.NullFloat64 {
	if f == 0 {
		return sql.NullFloat64{}
	}
	return sql.NullFloat64{Float64: f, Valid: true}
}

func nullBool(b bool) sql.NullBool {
	return sql.NullBool{Bool: b, Valid: true}
}

// CountWLBookings cuenta cuántos de los IDs de cita dados nacieron de la lista de espera. Es el
// numerador "re-llenados vía lista de espera" del KPI de recuperación de cupos.
func (r *WaitingListRepo) CountWLBookings(ctx context.Context, apptIDs []string) (int, error) {
	booked, err := r.WLBookedAppointments(ctx, apptIDs, time.Time{})
	if err != nil {
		return 0, err
	}
	return len(booked), nil
}

// wlLookupBatch es el máximo de IDs por consulta en los cruces por lista de IDs.
const wlLookupBatch = 500

// WLBookedAppointments devuelve cuáles de los IDs de cita dados nacieron de la lista de espera. Fuente
// doble: waiting_list.appointment_id (vínculo permanente, migración 039) UNION flow_events
// lista_espera/booked ref_id (puente para las citas anteriores a la columna; crudos con retención
// de 45 días). since no cero acota las dos fuentes por fecha de creación (el panel de dirección pasa
// el inicio del período menos la antelación máxima). Lotes de wlLookupBatch IDs; lista vacía = mapa vacío.
func (r *WaitingListRepo) WLBookedAppointments(ctx context.Context, apptIDs []string, since time.Time) (map[string]bool, error) {
	out := map[string]bool{}
	for start := 0; start < len(apptIDs); start += wlLookupBatch {
		if err := r.wlBookedBatch(ctx, apptIDs[start:min(start+wlLookupBatch, len(apptIDs))], since, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// wlBookedBatch marca en out los IDs del lote que nacieron de la lista de espera.
func (r *WaitingListRepo) wlBookedBatch(ctx context.Context, batch []string, since time.Time, out map[string]bool) error {
	ph := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
	args := make([]interface{}, 0, len(batch)*2+2)
	for _, id := range batch {
		args = append(args, id)
	}
	args = append(args, since)
	for _, id := range batch {
		args = append(args, id)
	}
	args = append(args, since)
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT appointment_id AS id FROM waiting_list
		WHERE appointment_id IS NOT NULL AND appointment_id IN (%s) AND created_at >= ?
		UNION
		SELECT ref_id FROM flow_events
		WHERE flow = 'lista_espera' AND step = 'booked' AND ref_id IN (%s) AND created_at >= ?`, ph, ph), args...)
	if err != nil {
		return fmt.Errorf("wl booked appointments: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return fmt.Errorf("scan wl booked appointments: %w", err)
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("wl booked appointments rows: %w", err)
	}
	return nil
}
