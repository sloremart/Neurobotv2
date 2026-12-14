package siesa

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

// consultAsuntos son los asuntos de consulta médica para la analítica (CLAUDE.md, «TRES TIPOS DE CITA»),
// más las teleconsultas de neurología de SIESA (sis_asunto 21 y 22). El flujo de agendamiento no la usa.
const consultAsuntos = "1, 7, 8, 9, 10, 11, 21, 22"

// citaValuesQuery valora cada cita del período del panel de dirección (spec 2026-11-29 panel-direccion):
// atendidas (estado 'A') con fecha en [@p1, @p2) más las pendientes del bot (no canceladas, fecha ≥ @p4).
// Consulta: el Valor guardado al agendar; si falta o es 0, la tarifa del contrato por AsuntoPctos.
// Procedimiento/imagen: Σ Cantidad × tarifa del código exacto o, si no, del código base (sin sufijo).
// El manual del contrato se normaliza como en PriceRepo.FindPrice ("08" → "8") y se compara como texto
// para no sacar Cod_manual del índice. @p3 = cédula del bot (” = nada cuenta como bot).
const citaValuesQuery = `
	WITH c AS (
	    SELECT c.id, asunto = ISNULL(c.asunto, 0), c.fecha_solicitud,
	           bot = CASE WHEN @p3 <> '' AND c.cod_user_asigna_cita = @p3 THEN 1 ELSE 0 END,
	           attended = CASE WHEN c.estado = 'A' THEN 1 ELSE 0 END,
	           manual = CAST(TRY_CAST(ct.manual AS INT) AS VARCHAR(20))
	    FROM citas c WITH (NOLOCK)
	    LEFT JOIN contratos ct WITH (NOLOCK) ON ct.codigo = TRY_CAST(c.contrato AS BIGINT)
	    WHERE c.fecha >= @p1 AND c.fecha < @p2
	      AND (c.estado = 'A' OR (ISNULL(c.estado, '') <> 'C' AND c.fecha >= @p4
	                              AND @p3 <> '' AND c.cod_user_asigna_cita = @p3))
	), saved AS (
	    SELECT c.id, v = MAX(ISNULL(cpa.Valor, 0))
	    FROM c JOIN citas_procedimientos_asuntos cpa WITH (NOLOCK) ON cpa.IdCita = c.id
	    WHERE c.asunto IN (` + consultAsuntos + `)
	    GROUP BY c.id
	), tariff AS (
	    SELECT c.id, v = MAX(spp.Precio)
	    FROM c
	    JOIN AsuntoPctos ap WITH (NOLOCK) ON ap.Asunto = c.asunto
	    JOIN sis_proc_precios spp WITH (NOLOCK)
	      ON spp.Cod_manual = c.manual AND spp.Codigo_proc = ap.CodProcedimiento AND spp.Tipo_proc = '256'
	    WHERE c.asunto IN (` + consultAsuntos + `)
	    GROUP BY c.id
	), procs AS (
	    SELECT c.id, v = SUM(CAST(ISNULL(NULLIF(cp.Cantidad, 0), 1) AS DECIMAL(18, 2)) * ISNULL(pr.Precio, 0))
	    FROM c
	    JOIN citas_procedimientos cp WITH (NOLOCK) ON cp.id_cita = c.id
	    OUTER APPLY (
	        SELECT TOP 1 spp.Precio FROM sis_proc_precios spp WITH (NOLOCK)
	        WHERE spp.Cod_manual = c.manual AND spp.Tipo_proc = '256'
	          AND spp.Codigo_proc IN (RTRIM(cp.id_procedimiento),
	              LEFT(RTRIM(cp.id_procedimiento), CHARINDEX('-', RTRIM(cp.id_procedimiento) + '-') - 1))
	        ORDER BY CASE WHEN spp.Codigo_proc = RTRIM(cp.id_procedimiento) THEN 0 ELSE 1 END
	    ) pr
	    WHERE c.asunto NOT IN (` + consultAsuntos + `)
	    GROUP BY c.id
	)
	SELECT CAST(c.id AS VARCHAR(20)), c.asunto, c.bot, c.attended, c.fecha_solicitud,
	       value = CAST(CASE WHEN c.asunto IN (` + consultAsuntos + `)
	                    THEN CASE WHEN ISNULL(s.v, 0) > 0 THEN s.v ELSE ISNULL(t.v, 0) END
	                    ELSE ISNULL(p.v, 0) END AS FLOAT)
	FROM c
	LEFT JOIN saved s ON s.id = c.id
	LEFT JOIN tariff t ON t.id = c.id
	LEFT JOIN procs p ON p.id = c.id
	OPTION (MAXDOP 1)`

// CitaValues devuelve las citas del período valoradas a tarifa (atendidas y pendientes desde today),
// una fila por cita. Es de uso interno: el endpoint del panel solo publica agregados.
func (r *AnalyticsRepo) CitaValues(ctx context.Context, botCedula, from, to, today string) ([]domain.CitaValue, error) {
	key := "dirval:" + botCedula + ":" + from + "|" + to + "|" + today
	if v, ok := r.cached(key); ok {
		return v.([]domain.CitaValue), nil
	}
	rows, err := r.db.QueryContext(ctx, citaValuesQuery, from, to, botCedula, today)
	if err != nil {
		return nil, fmt.Errorf("siesa cita values: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]domain.CitaValue, 0, 1024)
	for rows.Next() {
		var v domain.CitaValue
		var bot, attended int
		var requested sql.NullTime
		if err := rows.Scan(&v.CitaID, &v.Asunto, &bot, &attended, &requested, &v.Value); err != nil {
			return nil, fmt.Errorf("scan cita values: %w", err)
		}
		v.Bot, v.Attended, v.Priced = bot == 1, attended == 1, v.Value > 0
		if !v.Priced {
			v.Value = 0
		}
		v.RequestedAt = wallClock(requested)
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("siesa cita values rows: %w", err)
	}
	r.store(key, out)
	return out, nil
}

// wallClock pasa un DATETIME de SIESA (hora local sin zona, que el driver entrega en UTC con la hora de
// pared) a time.Local. NULL = tiempo cero: la cita no cuenta como pedida fuera de horario.
func wallClock(t sql.NullTime) time.Time {
	if !t.Valid {
		return time.Time{}
	}
	r := t.Time
	return time.Date(r.Year(), r.Month(), r.Day(), r.Hour(), r.Minute(), r.Second(), 0, time.Local)
}

// PeriodOccupancy devuelve la ocupación de la agenda en [from, to): cupos ocupados por asunto de su cita
// (y cuántos de citas del bot) y cupos libres por la lista de asuntos de su agenda. Misma regla de
// libre que Occupancy (sin cita, no bloqueado, con programación) y solo agendas activas.
func (r *AnalyticsRepo) PeriodOccupancy(ctx context.Context, botCedula, from, to string) (domain.PeriodOccupancy, error) {
	key := "dirocc:" + botCedula + ":" + from + "|" + to
	if v, ok := r.cached(key); ok {
		return v.(domain.PeriodOccupancy), nil
	}
	var out domain.PeriodOccupancy

	occRows, err := r.db.QueryContext(ctx, `
		SELECT ISNULL(c.asunto, 0), COUNT(*),
		       SUM(CASE WHEN @p3 <> '' AND c.cod_user_asigna_cita = @p3 THEN 1 ELSE 0 END)
		FROM programacion_medico_detalle pmd WITH (NOLOCK)
		JOIN programacion_medico pm WITH (NOLOCK) ON pm.id = pmd.IdProgramacionMedico AND pm.activo = 1
		JOIN citas c WITH (NOLOCK) ON c.id = pmd.IdCita
		WHERE pmd.Fecha >= @p1 AND pmd.Fecha < @p2
		GROUP BY ISNULL(c.asunto, 0)
		OPTION (MAXDOP 1)`, from, to, botCedula)
	if err != nil {
		return out, fmt.Errorf("siesa period occupancy: %w", err)
	}
	defer func() { _ = occRows.Close() }()
	for occRows.Next() {
		var o domain.OccupiedAsuntoRow
		if err := occRows.Scan(&o.Asunto, &o.Occupied, &o.OccupiedBot); err != nil {
			return out, fmt.Errorf("scan period occupancy: %w", err)
		}
		out.Occupied = append(out.Occupied, o)
	}
	if err := occRows.Err(); err != nil {
		return out, fmt.Errorf("siesa period occupancy rows: %w", err)
	}

	free, err := r.freeByAgenda(ctx, from, to)
	if err != nil {
		return out, err
	}
	asuntos, err := r.agendaAsuntos(ctx, from, to)
	if err != nil {
		return out, err
	}
	byKey := map[string]*domain.FreeAgendaRow{}
	keys := []string{}
	for agenda, n := range free {
		list := asuntos[agenda]
		sort.Ints(list)
		k := intsKey(list)
		row, ok := byKey[k]
		if !ok {
			row = &domain.FreeAgendaRow{Asuntos: append([]int{}, list...)}
			byKey[k] = row
			keys = append(keys, k)
		}
		row.Free += n
	}
	sort.Strings(keys)
	for _, k := range keys {
		out.Free = append(out.Free, *byKey[k])
	}

	r.store(key, out)
	return out, nil
}

// freeByAgenda cuenta los cupos libres del período por agenda (programacion_medico.id).
func (r *AnalyticsRepo) freeByAgenda(ctx context.Context, from, to string) (map[int]int, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT pmd.IdProgramacionMedico, COUNT(*)
		FROM programacion_medico_detalle pmd WITH (NOLOCK)
		JOIN programacion_medico pm WITH (NOLOCK) ON pm.id = pmd.IdProgramacionMedico AND pm.activo = 1
		WHERE pmd.Fecha >= @p1 AND pmd.Fecha < @p2
		  AND pmd.IdCita IS NULL AND pmd.Bloqueado = 0 AND pmd.SinProgramacion = 0
		GROUP BY pmd.IdProgramacionMedico
		OPTION (MAXDOP 1)`, from, to)
	if err != nil {
		return nil, fmt.Errorf("siesa free by agenda: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int]int{}
	for rows.Next() {
		var agenda, n int
		if err := rows.Scan(&agenda, &n); err != nil {
			return nil, fmt.Errorf("scan free by agenda: %w", err)
		}
		out[agenda] = n
	}
	return out, rows.Err()
}

// agendaAsuntos devuelve los asuntos de cada agenda activa con cupos en el período.
func (r *AnalyticsRepo) agendaAsuntos(ctx context.Context, from, to string) (map[int][]int, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT DISTINCT pm.id, pmra.IdAsunto
		FROM programacion_medico pm WITH (NOLOCK)
		JOIN programacion_medico_relacion pmr WITH (NOLOCK) ON pmr.id_programacion = pm.id_programacion
		JOIN programacion_medico_relacion_asunto pmra WITH (NOLOCK) ON pmra.IdProgramacionMedicoRelacion = pmr.Id
		WHERE pm.activo = 1 AND pm.id IN (
		    SELECT DISTINCT pmd.IdProgramacionMedico FROM programacion_medico_detalle pmd WITH (NOLOCK)
		    WHERE pmd.Fecha >= @p1 AND pmd.Fecha < @p2)
		OPTION (MAXDOP 1)`, from, to)
	if err != nil {
		return nil, fmt.Errorf("siesa agenda asuntos: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int][]int{}
	for rows.Next() {
		var agenda, asunto int
		if err := rows.Scan(&agenda, &asunto); err != nil {
			return nil, fmt.Errorf("scan agenda asuntos: %w", err)
		}
		out[agenda] = append(out[agenda], asunto)
	}
	return out, rows.Err()
}

// intsKey es la clave de una lista ordenada de asuntos ("8,9"; vacía = "").
func intsKey(list []int) string {
	parts := make([]string, len(list))
	for i, n := range list {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ",")
}
