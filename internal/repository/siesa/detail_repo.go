package siesa

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

// citaOutcomesQuery: todas las citas con fecha en [@p1, @p2) (también canceladas) con su resultado según
// la definición de NoShowByDay (Operación SIESA), su paciente y su entidad (alias, nombre o «Contrato
// <código>», como la oportunidad). @p3 = cédula del bot (” = nada es del bot), @p4 = hoy.
const citaOutcomesQuery = `
	SELECT CAST(c.id AS VARCHAR(20)),
	       RTRIM(ISNULL(CAST(c.contrato AS VARCHAR(20)), '')),
	       RTRIM(ISNULL(COALESCE(NULLIF(RTRIM(ct.alias), ''), NULLIF(RTRIM(ct.nombre), '')), '')),
	       RTRIM(ISNULL(CAST(c.autoid AS VARCHAR(30)), '')),
	       CONVERT(VARCHAR(10), c.fecha, 23),
	       ISNULL(c.asunto, 0),
	       CASE WHEN @p3 <> '' AND c.cod_user_asigna_cita = @p3 THEN 1 ELSE 0 END,
	       CASE WHEN c.estado = 'C' THEN 1 ELSE 0 END,
	       CASE WHEN c.fecha < @p4 THEN 1 ELSE 0 END,
	       CASE WHEN ISNULL(c.estado, '') = 'A' THEN 1 ELSE 0 END,
	       CASE WHEN ISNULL(c.estado, '') NOT IN ('C', 'A')
	                 AND (ISNULL(c.AsistenciaConfirmada, 0) = 1 OR c.estado = 'CC') THEN 1 ELSE 0 END
	FROM citas c WITH (NOLOCK)
	LEFT JOIN contratos ct WITH (NOLOCK) ON ct.codigo = TRY_CAST(c.contrato AS BIGINT)
	WHERE c.fecha >= @p1 AND c.fecha < @p2
	OPTION (MAXDOP 1)`

// CitaOutcomes devuelve las citas del período con su resultado, una fila por cita (uso interno).
func (r *AnalyticsRepo) CitaOutcomes(ctx context.Context, botCedula, from, to, today string) ([]domain.CitaOutcome, error) {
	key := "detout:" + botCedula + ":" + from + "|" + to + "|" + today
	if v, ok := r.cached(key); ok {
		return v.([]domain.CitaOutcome), nil
	}
	rows, err := r.db.QueryContext(ctx, citaOutcomesQuery, from, to, botCedula, today)
	if err != nil {
		return nil, fmt.Errorf("siesa cita outcomes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]domain.CitaOutcome, 0, 1024)
	for rows.Next() {
		var c domain.CitaOutcome
		var bot, cancelled, past, attended, unclosed int
		if err := rows.Scan(&c.CitaID, &c.Contract, &c.ContractName, &c.PatientID, &c.Date, &c.Asunto,
			&bot, &cancelled, &past, &attended, &unclosed); err != nil {
			return nil, fmt.Errorf("scan cita outcomes: %w", err)
		}
		c.Bot, c.Cancelled, c.Past, c.Attended, c.Unclosed = bot == 1, cancelled == 1, past == 1, attended == 1, unclosed == 1
		if c.ContractName == "" {
			c.ContractName = "Contrato " + c.Contract
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("siesa cita outcomes rows: %w", err)
	}
	r.store(key, out)
	return out, nil
}

// patientDatesBatch es el máximo de IDs por consulta en CitaPatientDates.
const patientDatesBatch = 500

// CitaPatientDates devuelve el paciente (autoid) y la fecha de cada cita dada (las de los avisos de
// confirmación); un ID que no existe no aparece. Lotes de patientDatesBatch; sin caché.
func (r *AnalyticsRepo) CitaPatientDates(ctx context.Context, citaIDs []string) (map[string]domain.PatientDate, error) {
	out := map[string]domain.PatientDate{}
	for start := 0; start < len(citaIDs); start += patientDatesBatch {
		if err := r.patientDatesBatch(ctx, citaIDs[start:min(start+patientDatesBatch, len(citaIDs))], out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (r *AnalyticsRepo) patientDatesBatch(ctx context.Context, batch []string, out map[string]domain.PatientDate) error {
	ph := make([]string, 0, len(batch))
	args := make([]interface{}, 0, len(batch))
	for _, id := range batch {
		// Por la clave primaria (c.id IN …): comparar como texto obligaba a recorrer toda la tabla.
		n, err := strconv.ParseInt(strings.TrimSpace(id), 10, 64)
		if err != nil {
			continue // un ID que no es número no es una cita de SIESA
		}
		args = append(args, n)
		ph = append(ph, fmt.Sprintf("@p%d", len(args)))
	}
	if len(args) == 0 {
		return nil
	}
	// Solo los marcadores @pN se insertan en el texto; los valores van como parámetros.
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT CAST(c.id AS VARCHAR(20)), RTRIM(ISNULL(CAST(c.autoid AS VARCHAR(30)), '')), CONVERT(VARCHAR(10), c.fecha, 23)
		FROM citas c WITH (NOLOCK)
		WHERE c.id IN (%s)
		OPTION (MAXDOP 1)`, strings.Join(ph, ",")), args...)
	if err != nil {
		return fmt.Errorf("siesa cita patient dates: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var pd domain.PatientDate
		if err := rows.Scan(&id, &pd.PatientID, &pd.Date); err != nil {
			return fmt.Errorf("scan cita patient dates: %w", err)
		}
		out[id] = pd
	}
	return rows.Err()
}
