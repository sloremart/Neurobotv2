// Package siesa implementa los repositorios sobre la BD clínica SIESA (SQL Server, solo lectura
// para KPIs/referencia; lectura-escritura para citas/agenda).
package siesa

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

// AnalyticsRepo expone KPIs agregados de SIESA (ocupación de agenda, citas por estado, citas del
// bot para conciliación) para el dashboard.
//
// Seguridad sobre la BD clínica de producción (no afectar la UI de SIESA):
//   - WITH (NOLOCK) en toda lectura: no toma locks compartidos, no bloquea las escrituras de la UI.
//   - Agrega en el servidor (GROUP BY / SUM): devuelve decenas de filas, nunca miles.
//   - Acota por fecha con predicado de rango sobre la columna indexada (sin CAST en la columna).
//   - OPTION (MAXDOP 1): no acapara CPU.
//   - Cache en memoria con TTL por clave: N cargas del dashboard = 1 query a SIESA por ventana.
type AnalyticsRepo struct {
	db  *sql.DB
	ttl time.Duration

	mu    sync.RWMutex
	cache map[string]cacheEntry
}

type cacheEntry struct {
	at   time.Time
	data interface{}
}

// NewAnalyticsRepo crea el repo de KPIs de SIESA con cache de TTL dado.
func NewAnalyticsRepo(db *sql.DB, ttl time.Duration) *AnalyticsRepo {
	return &AnalyticsRepo{db: db, ttl: ttl, cache: make(map[string]cacheEntry)}
}

func (r *AnalyticsRepo) cached(key string) (interface{}, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.cache[key]
	if ok && time.Since(e.at) <= r.ttl {
		return e.data, true
	}
	return nil, false
}

func (r *AnalyticsRepo) store(key string, data interface{}) {
	r.mu.Lock()
	// M7: la clave es `from|to` del query string → rangos arbitrarios crean entradas sin tope.
	// Se purgan las vencidas en cada store (el mapa es chico; iterar es barato).
	for k, e := range r.cache {
		if time.Since(e.at) > r.ttl {
			delete(r.cache, k)
		}
	}
	r.cache[key] = cacheEntry{at: time.Now(), data: data}
	r.mu.Unlock()
}

// Occupancy devuelve la ocupación (slots ocupados vs libres) por médico y día para los próximos
// windowDays días. Agregado sobre programacion_medico_detalle (la única tabla grande): devuelve
// ~médicos×días filas (decenas/cientos), nunca los slots crudos.
func (r *AnalyticsRepo) Occupancy(ctx context.Context, windowDays int) ([]domain.OccupancyRow, error) {
	if windowDays <= 0 || windowDays > 60 {
		windowDays = 14
	}
	key := fmt.Sprintf("occ:%d", windowDays)
	if v, ok := r.cached(key); ok {
		return v.([]domain.OccupancyRow), nil
	}

	rows, err := r.db.QueryContext(ctx, `
		SELECT pmd.Medico, RTRIM(ISNULL(m.nombre,'')) AS nombre,
		       CONVERT(VARCHAR(10), pmd.Fecha, 23) AS dia,
		       SUM(CASE WHEN pmd.IdCita IS NOT NULL THEN 1 ELSE 0 END) AS ocupados,
		       SUM(CASE WHEN pmd.IdCita IS NULL AND pmd.Bloqueado=0
		                 AND pmd.SinProgramacion=0 THEN 1 ELSE 0 END) AS libres
		FROM programacion_medico_detalle pmd WITH (NOLOCK)
		JOIN programacion_medico pm WITH (NOLOCK)
		     ON pm.id = pmd.IdProgramacionMedico AND pm.activo = 1
		JOIN sis_medi m WITH (NOLOCK) ON m.codigo = pmd.Medico
		WHERE pmd.Fecha >= CAST(GETDATE() AS DATE)
		  AND pmd.Fecha <  DATEADD(DAY, @p1, CAST(GETDATE() AS DATE))
		GROUP BY pmd.Medico, RTRIM(ISNULL(m.nombre,'')), CONVERT(VARCHAR(10), pmd.Fecha, 23)
		ORDER BY pmd.Medico, dia
		OPTION (MAXDOP 1)`, windowDays)
	if err != nil {
		return nil, fmt.Errorf("siesa occupancy: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]domain.OccupancyRow, 0, 256)
	for rows.Next() {
		var o domain.OccupancyRow
		if err := rows.Scan(&o.Medico, &o.Nombre, &o.Fecha, &o.Ocupados, &o.Libres); err != nil {
			return nil, fmt.Errorf("scan occupancy: %w", err)
		}
		o.Nombre = strings.TrimSpace(o.Nombre)
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	r.store(key, out)
	return out, nil
}

// AppointmentsByState devuelve el conteo de citas por día y SITUACIÓN en [from, to) (YYYY-MM-DD).
// La situación usa la definición de SIESA que dedujimos (no el estado crudo): cancelada = estado 'C';
// atendida = estado 'A'; confirmada = AsistenciaConfirmada=1 o estado 'CC'; pendiente = el resto.
// Si from/to vienen vacías, usa los últimos 30 días. Agregado: devuelve ~días×4 filas.
func (r *AnalyticsRepo) AppointmentsByState(ctx context.Context, from, to string) ([]domain.AppointmentStateRow, error) {
	if from == "" || to == "" {
		now := time.Now()
		from = now.AddDate(0, 0, -30).Format("2006-01-02")
		to = now.AddDate(0, 0, 1).Format("2006-01-02")
	}
	key := "state:" + from + "|" + to
	if v, ok := r.cached(key); ok {
		return v.([]domain.AppointmentStateRow), nil
	}

	// El CASE se repite en SELECT y GROUP BY (SQL Server no permite agrupar por alias).
	const situacionExpr = `CASE
		WHEN estado = 'C' THEN 'cancelada'
		WHEN estado = 'A' THEN 'atendida'
		WHEN ISNULL(AsistenciaConfirmada,0) = 1 OR estado = 'CC' THEN 'confirmada'
		ELSE 'pendiente' END`
	rows, err := r.db.QueryContext(ctx, `
		SELECT CONVERT(VARCHAR(10), fecha, 23) AS dia, `+situacionExpr+` AS situacion, COUNT(*) AS total
		FROM citas WITH (NOLOCK)
		WHERE fecha >= @p1 AND fecha < @p2
		GROUP BY CONVERT(VARCHAR(10), fecha, 23), `+situacionExpr+`
		ORDER BY dia
		OPTION (MAXDOP 1)`, from, to)
	if err != nil {
		return nil, fmt.Errorf("siesa citas-estado: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]domain.AppointmentStateRow, 0, 128)
	for rows.Next() {
		var s domain.AppointmentStateRow
		if err := rows.Scan(&s.Fecha, &s.Situacion, &s.Total); err != nil {
			return nil, fmt.Errorf("scan citas-estado: %w", err)
		}
		s.Situacion = strings.TrimSpace(s.Situacion)
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	r.store(key, out)
	return out, nil
}

// NoShowByDay devuelve la inasistencia (no-show) REAL por día en [from, to) (YYYY-MM-DD), calculada
// SOLO sobre citas pasadas (fecha < hoy): de las no canceladas, cuántas se atendieron (estado 'A') y
// cuántas quedaron sin finalizar (no-show). El predicado fecha < CAST(GETDATE() AS DATE) excluye las
// citas futuras (pendientes que aún no ocurren), que no son inasistencia. estado NULL cuenta como
// no-show (no atendida, no cancelada). Si from/to vienen vacías, usa los últimos 30 días.
func (r *AnalyticsRepo) NoShowByDay(ctx context.Context, from, to string) ([]domain.NoShowRow, error) {
	if from == "" || to == "" {
		now := time.Now()
		from = now.AddDate(0, 0, -30).Format("2006-01-02")
		to = now.AddDate(0, 0, 1).Format("2006-01-02")
	}
	key := "noshow:" + from + "|" + to
	if v, ok := r.cached(key); ok {
		return v.([]domain.NoShowRow), nil
	}

	// Se separa el no-show PURO (pasada, no cancelada, no atendida y NO confirmada) de "sin cerrar"
	// (confirmada vía AsistenciaConfirmada=1 o estado='CC' pero no finalizada): esta última pudo haber
	// asistido y no haberse cerrado en SIESA, así que atribuirla a inasistencia inflaría el no-show. Misma
	// definición de "confirmada" que AppointmentsByState.
	rows, err := r.db.QueryContext(ctx, `
		SELECT CONVERT(VARCHAR(10), fecha, 23) AS dia,
		       SUM(CASE WHEN ISNULL(estado,'') = 'A' THEN 1 ELSE 0 END) AS atendidas,
		       SUM(CASE WHEN ISNULL(estado,'') NOT IN ('C','A')
		                 AND (ISNULL(AsistenciaConfirmada,0) = 1 OR estado = 'CC') THEN 1 ELSE 0 END) AS sin_cerrar,
		       SUM(CASE WHEN ISNULL(estado,'') NOT IN ('C','A')
		                 AND NOT (ISNULL(AsistenciaConfirmada,0) = 1 OR estado = 'CC') THEN 1 ELSE 0 END) AS no_show
		FROM citas WITH (NOLOCK)
		WHERE fecha >= @p1 AND fecha < @p2 AND fecha < CAST(GETDATE() AS DATE)
		GROUP BY CONVERT(VARCHAR(10), fecha, 23)
		ORDER BY dia
		OPTION (MAXDOP 1)`, from, to)
	if err != nil {
		return nil, fmt.Errorf("siesa no-show: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]domain.NoShowRow, 0, 64)
	for rows.Next() {
		var n domain.NoShowRow
		if err := rows.Scan(&n.Fecha, &n.Atendidas, &n.SinCerrar, &n.NoShow); err != nil {
			return nil, fmt.Errorf("scan no-show: %w", err)
		}
		n.Esperadas = n.Atendidas + n.SinCerrar + n.NoShow
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	r.store(key, out)
	return out, nil
}

// NoShowByLeadTime agrupa el no-show puro por ANTELACION de agendamiento (misma definicion de
// no-show que NoShowByDay). Solo lectura con NOLOCK.
func (r *AnalyticsRepo) NoShowByLeadTime(ctx context.Context, from, to string) ([]domain.NoShowLeadRow, error) {
	if from == "" || to == "" {
		now := time.Now()
		from = now.AddDate(0, 0, -30).Format("2006-01-02")
		to = now.AddDate(0, 0, 1).Format("2006-01-02")
	}
	key := "noshowlead:" + from + "|" + to
	if v, ok := r.cached(key); ok {
		return v.([]domain.NoShowLeadRow), nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT CASE WHEN DATEDIFF(DAY, fecha_solicitud, fecha) <= 1 THEN '0-1d'
		            WHEN DATEDIFF(DAY, fecha_solicitud, fecha) <= 3 THEN '2-3d'
		            WHEN DATEDIFF(DAY, fecha_solicitud, fecha) <= 7 THEN '4-7d'
		            WHEN DATEDIFF(DAY, fecha_solicitud, fecha) <= 15 THEN '8-15d'
		            ELSE '>15d' END AS bucket,
		       COUNT(*) AS esperadas,
		       SUM(CASE WHEN ISNULL(estado,'') NOT IN ('C','A')
		                 AND NOT (ISNULL(AsistenciaConfirmada,0) = 1 OR estado = 'CC') THEN 1 ELSE 0 END) AS no_show
		FROM citas WITH (NOLOCK)
		WHERE fecha >= @p1 AND fecha < @p2 AND fecha < CAST(GETDATE() AS DATE)
		  AND ISNULL(estado,'') <> 'C' AND fecha_solicitud IS NOT NULL
		GROUP BY CASE WHEN DATEDIFF(DAY, fecha_solicitud, fecha) <= 1 THEN '0-1d'
		            WHEN DATEDIFF(DAY, fecha_solicitud, fecha) <= 3 THEN '2-3d'
		            WHEN DATEDIFF(DAY, fecha_solicitud, fecha) <= 7 THEN '4-7d'
		            WHEN DATEDIFF(DAY, fecha_solicitud, fecha) <= 15 THEN '8-15d'
		            ELSE '>15d' END
		OPTION (MAXDOP 1)`, from, to)
	if err != nil {
		return nil, fmt.Errorf("siesa no-show lead: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]domain.NoShowLeadRow, 0, 5)
	for rows.Next() {
		var n domain.NoShowLeadRow
		if err := rows.Scan(&n.Bucket, &n.Esperadas, &n.NoShow); err != nil {
			return nil, fmt.Errorf("scan no-show lead: %w", err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	r.store(key, out)
	return out, nil
}

// BotCreatedByDay cuenta las citas REALES creadas por el bot en SIESA por día (cod_user_asigna_cita
// = botCedula, sobre fecha_solicitud) en [from, to) (YYYY-MM-DD, to exclusivo). Es la verdad de
// negocio para la conversión real bot→SIESA. Filtrado por usuario del bot + ventana acotada → pocas
// filas (días×1). Sin usuario del bot configurado devuelve nil (no hay nada que medir).
func (r *AnalyticsRepo) BotCreatedByDay(ctx context.Context, botCedula, from, to string) ([]domain.BotCreatedRow, error) {
	if strings.TrimSpace(botCedula) == "" {
		return nil, nil
	}
	if from == "" || to == "" {
		now := time.Now()
		from = now.AddDate(0, 0, -30).Format("2006-01-02")
		to = now.AddDate(0, 0, 1).Format("2006-01-02")
	}
	key := fmt.Sprintf("created:%s:%s|%s", botCedula, from, to)
	if v, ok := r.cached(key); ok {
		return v.([]domain.BotCreatedRow), nil
	}

	rows, err := r.db.QueryContext(ctx, `
		SELECT CONVERT(VARCHAR(10), fecha_solicitud, 23) AS dia, COUNT(*) AS total
		FROM citas WITH (NOLOCK)
		WHERE cod_user_asigna_cita = @p1
		  AND fecha_solicitud >= @p2 AND fecha_solicitud < @p3
		GROUP BY CONVERT(VARCHAR(10), fecha_solicitud, 23)
		ORDER BY dia
		OPTION (MAXDOP 1)`, botCedula, from, to)
	if err != nil {
		return nil, fmt.Errorf("siesa bot-created: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]domain.BotCreatedRow, 0, 64)
	for rows.Next() {
		var b domain.BotCreatedRow
		if err := rows.Scan(&b.Fecha, &b.Total); err != nil {
			return nil, fmt.Errorf("scan bot-created: %w", err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	r.store(key, out)
	return out, nil
}

// CreatedByDay cuenta TODAS las citas creadas por día (cualquier usuario, sobre fecha_solicitud) en
// [from, to) (YYYY-MM-DD, to exclusivo). Se compara con BotCreatedByDay para medir la participación
// del bot frente a los demás usuarios. Agregado en el servidor → días×1 filas.
func (r *AnalyticsRepo) CreatedByDay(ctx context.Context, from, to string) ([]domain.BotCreatedRow, error) {
	if from == "" || to == "" {
		now := time.Now()
		from = now.AddDate(0, 0, -30).Format("2006-01-02")
		to = now.AddDate(0, 0, 1).Format("2006-01-02")
	}
	key := fmt.Sprintf("createdall:%s|%s", from, to)
	if v, ok := r.cached(key); ok {
		return v.([]domain.BotCreatedRow), nil
	}

	rows, err := r.db.QueryContext(ctx, `
		SELECT CONVERT(VARCHAR(10), fecha_solicitud, 23) AS dia, COUNT(*) AS total
		FROM citas WITH (NOLOCK)
		WHERE fecha_solicitud >= @p1 AND fecha_solicitud < @p2
		GROUP BY CONVERT(VARCHAR(10), fecha_solicitud, 23)
		ORDER BY dia
		OPTION (MAXDOP 1)`, from, to)
	if err != nil {
		return nil, fmt.Errorf("siesa created-all: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]domain.BotCreatedRow, 0, 64)
	for rows.Next() {
		var b domain.BotCreatedRow
		if err := rows.Scan(&b.Fecha, &b.Total); err != nil {
			return nil, fmt.Errorf("scan created-all: %w", err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	r.store(key, out)
	return out, nil
}

// BotAppointmentsWithCups devuelve las citas-procedimiento creadas por el bot (cod_user_asigna_cita
// = botCedula) en los últimos `days` días, con su CUPS y médico. El cruce con cups_medico (catálogo
// local) lo hace el llamador para detectar médico mal asignado. Filtrado por usuario del bot +
// ventana corta → pocas filas; no escanea la historia completa.
func (r *AnalyticsRepo) BotAppointmentsWithCups(ctx context.Context, botCedula, from, to string) ([]domain.BotAppointmentCup, error) {
	if strings.TrimSpace(botCedula) == "" {
		return nil, nil // sin usuario del bot configurado no hay nada que conciliar
	}
	key := "bot:" + botCedula + ":" + from + "|" + to
	if v, ok := r.cached(key); ok {
		return v.([]domain.BotAppointmentCup), nil
	}

	// Incluye procedimientos/imágenes (citas_procedimientos) Y consultas (citas_procedimientos_asuntos),
	// que antes quedaban fuera de la conciliación. UNION ALL: una fila por (cita, CUPS).
	rows, err := r.db.QueryContext(ctx, `
		SELECT c.id, c.cod_medi, RTRIM(ISNULL(cp.id_procedimiento,'')) AS cups,
		       CONVERT(VARCHAR(10), c.fecha, 23) AS dia
		FROM citas c WITH (NOLOCK)
		JOIN citas_procedimientos cp WITH (NOLOCK) ON cp.id_cita = c.id
		WHERE c.cod_user_asigna_cita = @p1
		  AND c.fecha_solicitud >= @p2 AND c.fecha_solicitud < @p3
		UNION ALL
		SELECT c.id, c.cod_medi, RTRIM(ISNULL(cpa.CodProcedimiento,'')) AS cups,
		       CONVERT(VARCHAR(10), c.fecha, 23) AS dia
		FROM citas c WITH (NOLOCK)
		JOIN citas_procedimientos_asuntos cpa WITH (NOLOCK) ON cpa.IdCita = c.id
		WHERE c.cod_user_asigna_cita = @p1
		  AND c.fecha_solicitud >= @p2 AND c.fecha_solicitud < @p3
		OPTION (MAXDOP 1)`, botCedula, from, to)
	if err != nil {
		return nil, fmt.Errorf("siesa bot-citas: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]domain.BotAppointmentCup, 0, 64)
	for rows.Next() {
		var b domain.BotAppointmentCup
		if err := rows.Scan(&b.CitaID, &b.CodMedi, &b.Cups, &b.Fecha); err != nil {
			return nil, fmt.Errorf("scan bot-cita: %w", err)
		}
		b.Cups = strings.TrimSpace(b.Cups)
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	r.store(key, out)
	return out, nil
}

// SlotRecovery calcula el KPI "recuperación de cupos cancelados" sobre [from, to) por
// fecha de la CITA, acotado a slots cuya fecha YA PASÓ (desenlace final: un slot futuro liberado
// aún puede llenarse y contarlo subestimaría la tasa): slots cuya cita quedó cancelada
// (estado='C') y cuántos se RE-OCUPARON con una
// cita nueva sobre el mismo (médico, fecha, hora, meridiano) creada después. Devuelve además los
// IDs de las citas que re-ocuparon, para que el caller los cruce con la lista de espera local.
// Mismas reglas que el resto del repo: NOLOCK, agregación en servidor, rango sobre columna
// indexada, MAXDOP 1, cache TTL.
func (r *AnalyticsRepo) SlotRecovery(ctx context.Context, from, to string) (domain.SlotRecoveryData, error) {
	key := "slotrec|" + from + "|" + to
	if v, ok := r.cached(key); ok {
		return v.(domain.SlotRecoveryData), nil
	}

	var out domain.SlotRecoveryData
	// Serie por día. La correlación "re-ocupado" exige igualdad exacta de slot; el par de citas se
	// compara por fecha_solicitud (la nueva se creó después o al tiempo).
	rows, err := r.db.QueryContext(ctx, `
		WITH canc AS (
		    SELECT c1.fecha, refill = CASE WHEN EXISTS (
		            SELECT 1 FROM citas c2 WITH (NOLOCK)
		            WHERE c2.cod_medi = c1.cod_medi AND c2.fecha = c1.fecha
		              AND c2.hora = c1.hora AND c2.meridiano = c1.meridiano
		              AND c2.estado <> 'C' AND c2.id <> c1.id
		              AND c2.fecha_solicitud >= c1.fecha_solicitud) THEN 1 ELSE 0 END
		    FROM citas c1 WITH (NOLOCK)
		    WHERE c1.estado = 'C' AND c1.fecha >= @p1 AND c1.fecha < @p2
		      AND c1.fecha < CAST(GETDATE() AS DATE)
		)
		SELECT CONVERT(VARCHAR(10), fecha, 23) AS dia, COUNT(*) AS canceladas, SUM(refill) AS rellenadas
		FROM canc GROUP BY CONVERT(VARCHAR(10), fecha, 23)
		ORDER BY dia
		OPTION (MAXDOP 1)`, from, to)
	if err != nil {
		return out, fmt.Errorf("siesa slot recovery serie: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var d domain.SlotRecoveryDay
		if err := rows.Scan(&d.Dia, &d.Canceladas, &d.Rellenadas); err != nil {
			return out, fmt.Errorf("siesa slot recovery scan: %w", err)
		}
		out.PorDia = append(out.PorDia, d)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("siesa slot recovery rows: %w", err)
	}

	// IDs de las citas que re-ocuparon un slot cancelado (decenas-cientos por ventana): el cruce
	// con la lista de espera local decide cuáles nacieron de una notificación WL.
	idRows, err := r.db.QueryContext(ctx, `
		SELECT DISTINCT c2.id
		FROM citas c1 WITH (NOLOCK)
		JOIN citas c2 WITH (NOLOCK)
		  ON c2.cod_medi = c1.cod_medi AND c2.fecha = c1.fecha
		 AND c2.hora = c1.hora AND c2.meridiano = c1.meridiano
		 AND c2.estado <> 'C' AND c2.id <> c1.id
		 AND c2.fecha_solicitud >= c1.fecha_solicitud
		WHERE c1.estado = 'C' AND c1.fecha >= @p1 AND c1.fecha < @p2
		      AND c1.fecha < CAST(GETDATE() AS DATE)
		OPTION (MAXDOP 1)`, from, to)
	if err != nil {
		return out, fmt.Errorf("siesa slot recovery ids: %w", err)
	}
	defer func() { _ = idRows.Close() }()
	for idRows.Next() {
		var id string
		if err := idRows.Scan(&id); err != nil {
			return out, fmt.Errorf("siesa slot recovery id scan: %w", err)
		}
		out.RefillCitaIDs = append(out.RefillCitaIDs, id)
	}
	if err := idRows.Err(); err != nil {
		return out, fmt.Errorf("siesa slot recovery id rows: %w", err)
	}

	r.store(key, out)
	return out, nil
}

// opportunityBase es el conjunto de citas que mide la oportunidad (spec KPIs parte 1, D): no canceladas,
// solicitadas en [@p1, @p2); la espera se cuenta desde la fecha que el paciente pidió solo si cae entre
// la solicitud y la cita, si no desde la solicitud; se descartan esperas negativas. @p3 = cédula del bot
// (” = sin configurar: nada cuenta como bot).
const opportunityBase = `
	WITH base AS (
	    SELECT c.asunto, c.contrato,
	           bot = CASE WHEN @p3 <> '' AND c.cod_user_asigna_cita = @p3 THEN 1 ELSE 0 END,
	           dias = DATEDIFF(DAY,
	               CASE WHEN c.fecha_usuario_desea_cita > c.fecha_solicitud AND c.fecha_usuario_desea_cita <= c.fecha
	                    THEN c.fecha_usuario_desea_cita ELSE c.fecha_solicitud END,
	               c.fecha)
	    FROM citas c WITH (NOLOCK)
	    WHERE c.fecha_solicitud >= @p1 AND c.fecha_solicitud < @p2
	      AND ISNULL(c.estado,'') <> 'C' AND c.fecha IS NOT NULL
	), valid AS (SELECT * FROM base WHERE dias >= 0)`

// OpportunityHistogram devuelve los histogramas de oportunidad de cita (días entre la solicitud y la
// cita) de TODAS las citas de Neuro solicitadas en [from, to), por asunto y por contrato, separando las
// del bot. Agregado en el servidor (asunto/contrato × bot × días: cientos de filas), NOLOCK, MAXDOP 1,
// caché TTL como el resto del repo.
func (r *AnalyticsRepo) OpportunityHistogram(ctx context.Context, botCedula, from, to string) (domain.OpportunityData, error) {
	key := "opp:" + botCedula + ":" + from + "|" + to
	if v, ok := r.cached(key); ok {
		return v.(domain.OpportunityData), nil
	}
	var out domain.OpportunityData

	rows, err := r.db.QueryContext(ctx, opportunityBase+`
		SELECT ISNULL(asunto, 0), bot, dias, COUNT(*) FROM valid
		GROUP BY asunto, bot, dias
		OPTION (MAXDOP 1)`, from, to, botCedula)
	if err != nil {
		return out, fmt.Errorf("siesa oportunidad asunto: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var a domain.OpportunityAsuntoRow
		var bot int
		if err := rows.Scan(&a.Asunto, &bot, &a.Days, &a.Count); err != nil {
			return out, fmt.Errorf("scan oportunidad asunto: %w", err)
		}
		a.Bot = bot == 1
		out.ByAsunto = append(out.ByAsunto, a)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("siesa oportunidad asunto rows: %w", err)
	}

	crows, err := r.db.QueryContext(ctx, opportunityBase+`
		, named AS (
		    SELECT contrato = RTRIM(ISNULL(CAST(v.contrato AS VARCHAR(20)), '')),
		           nombre = RTRIM(ISNULL(COALESCE(NULLIF(RTRIM(ct.alias), ''), NULLIF(RTRIM(ct.nombre), '')), '')),
		           consulta = CASE WHEN v.asunto IN (`+consultAsuntos+`) THEN 1 ELSE 0 END,
		           v.bot, v.dias
		    FROM valid v
		    LEFT JOIN contratos ct WITH (NOLOCK) ON ct.codigo = TRY_CAST(v.contrato AS INT)
		)
		SELECT contrato, nombre, consulta, bot, dias, COUNT(*) FROM named
		GROUP BY contrato, nombre, consulta, bot, dias
		OPTION (MAXDOP 1)`, from, to, botCedula)
	if err != nil {
		return out, fmt.Errorf("siesa oportunidad contrato: %w", err)
	}
	defer func() { _ = crows.Close() }()
	for crows.Next() {
		var c domain.OpportunityContractRow
		var consult, bot int
		if err := crows.Scan(&c.Contract, &c.Name, &consult, &bot, &c.Days, &c.Count); err != nil {
			return out, fmt.Errorf("scan oportunidad contrato: %w", err)
		}
		c.Consult, c.Bot = consult == 1, bot == 1
		if c.Name == "" {
			c.Name = "Contrato " + c.Contract
		}
		out.ByContract = append(out.ByContract, c)
	}
	if err := crows.Err(); err != nil {
		return out, fmt.Errorf("siesa oportunidad contrato rows: %w", err)
	}

	r.store(key, out)
	return out, nil
}

// sleepStudyCountsQuery cuenta por celda las citas no canceladas de los médicos 24 y 25. La hora sale del
// primer cupo que ocupa la cita (programacion_medico_detalle.Fecha, en 24 h; OUTER APPLY con TOP 1: una
// cita puede ocupar varios cupos y un JOIN multiplicaría sus filas). Sin cupo, c.hora con su meridiano
// pasada a 24 h (12 am → 0, pm suma 12 salvo las 12); sin hora legible, la de c.fecha. Las citas creadas
// desde SIESA guardan c.hora en 12 h, a veces sin meridiano (ver timecodeFromAppointment).
const sleepStudyCountsQuery = `
		WITH base AS (
		    SELECT c.id,
		           cups = RTRIM(ISNULL(cp.id_procedimiento, '')),
		           weekday = DATEDIFF(DAY, '19000107', CAST(c.fecha AS DATE)) % 7,
		           hour = COALESCE(DATEPART(HOUR, slot.Fecha),
		                  CASE WHEN h.h12 IS NULL OR h.h12 > 23 THEN DATEPART(HOUR, c.fecha)
		                       WHEN h.mer = 'p' AND h.h12 < 12 THEN h.h12 + 12
		                       WHEN h.mer = 'a' AND h.h12 = 12 THEN 0
		                       ELSE h.h12 END),
		           tipo = ISNULL(c.tipo_servicio, 0),
		           pvc = ISNULL(c.primera_vez_control, 0),
		           cantidad = ISNULL(cp.Cantidad, 1),
		           bot = CASE WHEN @p3 <> '' AND c.cod_user_asigna_cita = @p3 THEN 1 ELSE 0 END
		    FROM citas c WITH (NOLOCK)
		    JOIN citas_procedimientos cp WITH (NOLOCK) ON cp.id_cita = c.id
		    OUTER APPLY (
		        SELECT TOP 1 pmd.Fecha
		        FROM programacion_medico_detalle pmd WITH (NOLOCK)
		        WHERE pmd.IdCita = c.id ORDER BY pmd.Fecha
		    ) slot
		    CROSS APPLY (
		        SELECT h12 = TRY_CAST(LEFT(LTRIM(ISNULL(c.hora, '')), CHARINDEX(':', LTRIM(ISNULL(c.hora, '')) + ':') - 1) AS INT),
		               mer = LOWER(LEFT(LTRIM(ISNULL(c.meridiano, '')), 1))
		    ) h
		    WHERE c.cod_medi IN (24, 25)
		      AND c.fecha >= @p1 AND c.fecha < @p2
		      AND ISNULL(c.estado,'') <> 'C'
		)
		SELECT cups, weekday, hour, tipo, pvc, cantidad, bot, COUNT(DISTINCT id)
		FROM base
		GROUP BY cups, weekday, hour, tipo, pvc, cantidad, bot
		ORDER BY cups, weekday, hour
		OPTION (MAXDOP 1)`

// SleepStudyCounts cuenta las citas no canceladas de los médicos de sueño y EEG (24 y 25) con fecha de
// cita en [from, to), por CUPS, día de la semana (0 = domingo), hora (la del cupo que ocupa; ver
// sleepStudyCountsQuery), tipo de servicio, primera vez/control, cantidad y si las creó el bot. Solo
// agregados: ninguna columna de paciente. NOLOCK, MAXDOP 1, caché TTL como el resto del repo.
func (r *AnalyticsRepo) SleepStudyCounts(ctx context.Context, botCedula, from, to string) ([]domain.SleepStudyCount, error) {
	key := "sleep:" + botCedula + ":" + from + "|" + to
	if v, ok := r.cached(key); ok {
		return v.([]domain.SleepStudyCount), nil
	}
	rows, err := r.db.QueryContext(ctx, sleepStudyCountsQuery, from, to, botCedula)
	if err != nil {
		return nil, fmt.Errorf("siesa estudios-sueno: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]domain.SleepStudyCount, 0, 32)
	for rows.Next() {
		var s domain.SleepStudyCount
		var bot int
		if err := rows.Scan(&s.Cups, &s.Weekday, &s.Hour, &s.TipoServicio, &s.PrimeraVezControl, &s.Cantidad, &bot, &s.Citas); err != nil {
			return nil, fmt.Errorf("scan estudios-sueno: %w", err)
		}
		s.ByBot = bot == 1
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("siesa estudios-sueno rows: %w", err)
	}
	r.store(key, out)
	return out, nil
}

// MRCGroupMonthlyConsumption devuelve el consumo del mes de un grupo MRC — la MISMA métrica que
// usa el gate del bot (CountMonthlyByGroup: SUM de cantidad por sufijo o Cantidad, contratos 5/6,
// estado<>'C') — y cuánto de ese consumo tiene al BOT como creador (cod_user_asigna_cita = su
// cédula). Para validar reportes de sobrecupo de la entidad y monitoreo del auditor (H145).
// Solo lectura; sin NOLOCK deliberadamente: es la métrica de cupo, debe coincidir con el gate.
func (r *AnalyticsRepo) MRCGroupMonthlyConsumption(ctx context.Context, cupsCodes []string, year, month int, botCedula string) (total, bot int, err error) {
	if len(cupsCodes) == 0 {
		return 0, 0, nil
	}
	startDate := fmt.Sprintf("%04d-%02d-01", year, month)
	endDate := time.Date(year, time.Month(month)+1, 1, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
	clause, cupsArgs := mrcGroupPredicate(cupsCodes, 4)
	clauseCpa, cupsArgsCpa := mrcGroupPredicateCol("cpa.CodProcedimiento", cupsCodes, 4+len(cupsArgs))
	allArgs := append([]interface{}{startDate, endDate, botCedula}, cupsArgs...)
	allArgs = append(allArgs, cupsArgsCpa...)

	// H147: incluye las CONSULTAS (citas_procedimientos_asuntos) — misma corrección que el gate.
	err = r.db.QueryRowContext(ctx, fmt.Sprintf(`
	SELECT t1.total + t2.total AS total, t1.bot + t2.bot AS bot FROM (
	  SELECT
	    ISNULL(SUM(qty.n), 0) AS total,
	    ISNULL(SUM(CASE WHEN LTRIM(RTRIM(ISNULL(c.cod_user_asigna_cita,''))) = @p3 THEN qty.n ELSE 0 END), 0) AS bot
	  FROM citas c
	  JOIN citas_procedimientos cp ON cp.id_cita = c.id
	  CROSS APPLY (SELECT CASE WHEN CHARINDEX('-', cp.id_procedimiento) > 0
	            AND TRY_CONVERT(INT, SUBSTRING(cp.id_procedimiento, CHARINDEX('-', cp.id_procedimiento) + 1, 10)) IS NOT NULL
	       THEN TRY_CONVERT(INT, SUBSTRING(cp.id_procedimiento, CHARINDEX('-', cp.id_procedimiento) + 1, 10))
	       ELSE ISNULL(cp.Cantidad, 1) END AS n) qty
	  WHERE c.fecha >= @p1 AND c.fecha < @p2
	    AND c.contrato IN ('5', '6')
	    AND %s
	    AND c.estado <> 'C'
	) t1 CROSS JOIN (
	  SELECT
	    ISNULL(COUNT(*), 0) AS total,
	    ISNULL(SUM(CASE WHEN LTRIM(RTRIM(ISNULL(c.cod_user_asigna_cita,''))) = @p3 THEN 1 ELSE 0 END), 0) AS bot
	  FROM citas c
	  JOIN citas_procedimientos_asuntos cpa ON cpa.IdCita = c.id
	  WHERE c.fecha >= @p1 AND c.fecha < @p2
	    AND c.contrato IN ('5', '6')
	    AND %s
	    AND c.estado <> 'C'
	) t2`, clause, clauseCpa), allArgs...,
	).Scan(&total, &bot)
	if err != nil {
		return 0, 0, fmt.Errorf("siesa mrc consumption: %w", err)
	}
	return total, bot, nil
}
