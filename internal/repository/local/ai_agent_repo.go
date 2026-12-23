package local

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

const (
	// aiAgentMessageMaxRunes es el largo máximo de un mensaje guardado (igual que la transcripción del modelo).
	aiAgentMessageMaxRunes = 1000
	// aiAgentSummaryMaxRunes es el largo máximo del resumen del traspaso.
	aiAgentSummaryMaxRunes = 500
	// aiAgentPurgeBatch es cuántos mensajes borra cada pasada de la retención.
	aiAgentPurgeBatch = 1000
)

// maskAndTrim enmascara el texto (correos y números largos) y lo recorta a max runas; nunca guarda el original.
func maskAndTrim(text string, maxRunes int) string {
	masked := strings.TrimSpace(utils.MaskAIAgentText(text))
	if r := []rune(masked); len(r) > maxRunes {
		return string(r[:maxRunes])
	}
	return masked
}

// aiAgentActionDetailMaxRunes es el largo de la columna ai_agent_actions.detail (VARCHAR(40)).
const aiAgentActionDetailMaxRunes = 40

// trimRunes recorta s a limit runas.
func trimRunes(s string, limit int) string {
	if r := []rune(s); len(r) > limit {
		return string(r[:limit])
	}
	return s
}

// AIAgentRepo guarda la bitácora del asistente con IA de la escalación (migración 055): una fila por
// conversación, sus acciones (sin argumentos: pueden traer datos del paciente) y el contador mensual.
type AIAgentRepo struct {
	db *sql.DB
}

// NewAIAgentRepo crea el repositorio sobre la BD local del bot.
func NewAIAgentRepo(db *sql.DB) *AIAgentRepo {
	return &AIAgentRepo{db: db}
}

// AIAgentSummary resume las conversaciones del asistente iniciadas en un rango.
type AIAgentSummary struct {
	// ByReason cuenta conversaciones por motivo de la escalación (reason).
	ByReason map[string]int
	// ByOutcome cuenta conversaciones por desenlace; las aún abiertas van bajo la clave "open".
	ByOutcome map[string]int
	// TotalTurns suma los turnos del modelo de todas las conversaciones del rango.
	TotalTurns int
}

// Start abre la conversación del asistente y devuelve su id; guarda el modelo con que atiende.
func (r *AIAgentRepo) Start(ctx context.Context, sessionID, convID, reason, step, model string) (int64, error) {
	res, err := r.db.ExecContext(ctx,
		"INSERT INTO ai_agent_conversations (session_id, conversation_id, reason, step, model, started_at) VALUES (?, ?, ?, ?, ?, ?)",
		sessionID, convID, reason, step, nullIfEmpty(model), time.Now())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// AddTurn suma una llamada al modelo y sus tokens: input_tokens es la entrada a precio completo
// (sin la caché); los de la caché van aparte (migración 056), porque se cobran distinto.
func (r *AIAgentRepo) AddTurn(ctx context.Context, id int64, u llm.Usage) error {
	_, err := r.db.ExecContext(ctx,
		"UPDATE ai_agent_conversations SET turns = turns + 1, input_tokens = input_tokens + ?, output_tokens = output_tokens + ?, "+
			"cache_write_tokens = cache_write_tokens + ?, cache_read_tokens = cache_read_tokens + ? WHERE id = ?",
		u.InputTokens, u.OutputTokens, u.CacheWriteTokens, u.CacheReadTokens, id)
	return err
}

// AddOrderUsage suma una lectura de la orden (segunda lectura, con su propio modelo): la entrada incluye
// la caché (se cobra aparte del turno de la conversación) y fija el modelo usado.
func (r *AIAgentRepo) AddOrderUsage(ctx context.Context, id int64, model string, u llm.Usage) error {
	_, err := r.db.ExecContext(ctx,
		"UPDATE ai_agent_conversations SET order_input_tokens = order_input_tokens + ?, order_output_tokens = order_output_tokens + ?, "+
			"order_model = ? WHERE id = ?",
		u.InputTokens+u.CacheWriteTokens+u.CacheReadTokens, u.OutputTokens, model, id)
	return err
}

// AddMessage guarda un mensaje de la conversación, ENMASCARADO (correos y números de 7+ dígitos) y recortado
// a 1.000 runas; seq es el siguiente de la conversación. Un texto vacío no se guarda.
func (r *AIAgentRepo) AddMessage(ctx context.Context, id int64, role, text string) error {
	clean := maskAndTrim(text, aiAgentMessageMaxRunes)
	if clean == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx,
		"INSERT INTO ai_agent_messages (conversation_id, seq, role, `text`, created_at) "+
			"SELECT ?, COALESCE(MAX(seq), 0) + 1, ?, ?, ? FROM ai_agent_messages WHERE conversation_id = ?",
		id, role, clean, time.Now(), id)
	return err
}

// LogAction registra una acción del asistente (nombre y resultado, nunca argumentos). detail solo lleva
// valores de listas cerradas (opción del menú, CUPS decidido, número de llamadas), nunca texto libre.
func (r *AIAgentRepo) LogAction(ctx context.Context, id int64, name, result, detail string, ms int) error {
	_, err := r.db.ExecContext(ctx,
		"INSERT INTO ai_agent_actions (conversation_id, name, result, detail, ms, created_at) VALUES (?, ?, ?, ?, ?, ?)",
		id, name, result, nullIfEmpty(trimRunes(detail, aiAgentActionDetailMaxRunes)), ms, time.Now())
	return err
}

// Finish cierra la conversación con su desenlace, su causa y el resumen del traspaso (enmascarado y
// recortado a 500 runas); solo la primera vez: un cierre posterior no pisa el primero.
func (r *AIAgentRepo) Finish(ctx context.Context, id int64, outcome, cause, summary string) error {
	_, err := r.db.ExecContext(ctx,
		"UPDATE ai_agent_conversations SET ended_at = ?, outcome = ?, cause = ?, handoff_summary = ? WHERE id = ? AND outcome IS NULL",
		time.Now(), outcome, nullIfEmpty(cause), nullIfEmpty(maskAndTrim(summary, aiAgentSummaryMaxRunes)), id)
	return err
}

// PurgeTranscripts es la retención: borra los mensajes de las conversaciones iniciadas antes de cutoff (por
// lotes) y quita su resumen del traspaso y el detalle de sus devoluciones al bot. La fila de la conversación, sus tokens y sus acciones se conservan.
// Devuelve los mensajes borrados.
func (r *AIAgentRepo) PurgeTranscripts(ctx context.Context, cutoff time.Time) (int64, error) {
	var total int64
	for {
		res, err := r.db.ExecContext(ctx,
			"DELETE FROM ai_agent_messages WHERE conversation_id IN "+
				"(SELECT id FROM ai_agent_conversations WHERE started_at < ?) LIMIT ?",
			cutoff, aiAgentPurgeBatch)
		if err != nil {
			return total, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, err
		}
		total += n
		if n < aiAgentPurgeBatch {
			break
		}
	}
	if _, err := r.db.ExecContext(ctx,
		"UPDATE ai_agent_conversations SET handoff_summary = NULL WHERE started_at < ? AND handoff_summary IS NOT NULL", cutoff); err != nil {
		return total, err
	}
	// La opción elegida al devolver al bot puede ser un dato del paciente (tipo de sangre, estado civil).
	if _, err := r.db.ExecContext(ctx,
		"UPDATE ai_agent_actions SET detail = NULL WHERE name = 'devolver_al_bot' AND detail IS NOT NULL AND conversation_id IN "+
			"(SELECT id FROM ai_agent_conversations WHERE started_at < ?)", cutoff); err != nil {
		return total, err
	}
	return total, nil
}

// nullIfEmpty guarda NULL en vez de la cadena vacía.
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// TryReserveMonth reserva un cupo del mes calendario actual de forma atómica y devuelve cuántos van con
// este (cada número lo recibe una sola reserva). limit<=0 = sin tope: siempre permite y no escribe.
func (r *AIAgentRepo) TryReserveMonth(ctx context.Context, limit int) (used int, ok bool, err error) {
	if limit <= 0 {
		return 0, true, nil
	}
	month := time.Now().Format("2006-01")
	if _, err := r.db.ExecContext(ctx, "INSERT IGNORE INTO ai_agent_monthly (month, `count`) VALUES (?, 0)", month); err != nil {
		return 0, false, err
	}
	res, err := r.db.ExecContext(ctx,
		"UPDATE ai_agent_monthly SET `count` = LAST_INSERT_ID(`count` + 1) WHERE month = ? AND `count` < ?", month, limit)
	if err != nil {
		return 0, false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return 0, false, err
	}
	last, err := res.LastInsertId()
	if err != nil {
		// El cupo ya quedó reservado: sin el número solo se pierde el aviso.
		return 0, true, nil //nolint:nilerr // la reserva vale
	}
	return int(last), true, nil
}

// monthFullNoticeKey es la fila de ai_agent_monthly que recuerda el aviso de cupo agotado del mes (no choca con
// los contadores, que son 'AAAA-MM'); su `count` es el tope que se avisó.
func monthFullNoticeKey() string { return "F" + time.Now().Format("06-01") }

// ClaimMonthFullNotice dice si toca avisar que se agotó este tope en el mes: true una sola vez por mes y tope.
func (r *AIAgentRepo) ClaimMonthFullNotice(ctx context.Context, limit int) (bool, error) {
	res, err := r.db.ExecContext(ctx,
		"INSERT INTO ai_agent_monthly (month, `count`) VALUES (?, ?) ON DUPLICATE KEY UPDATE `count` = VALUES(`count`)",
		monthFullNoticeKey(), limit)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected() // 1 = nueva, 2 = otro tope, 0 = ya avisado
	return n > 0, err
}

// MonthUsed son los cupos gastados en el mes calendario actual.
func (r *AIAgentRepo) MonthUsed(ctx context.Context) (int, error) {
	var used int
	err := r.db.QueryRowContext(ctx, "SELECT `count` FROM ai_agent_monthly WHERE month = ?", time.Now().Format("2006-01")).Scan(&used)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return used, err
}

// Summary cuenta las conversaciones iniciadas en [from, to) por motivo y por desenlace, y suma sus turnos.
func (r *AIAgentRepo) Summary(ctx context.Context, from, to time.Time) (AIAgentSummary, error) {
	sum := AIAgentSummary{ByReason: map[string]int{}, ByOutcome: map[string]int{}}
	rows, err := r.db.QueryContext(ctx,
		"SELECT reason, COALESCE(outcome, 'open'), COUNT(*), COALESCE(SUM(turns), 0) FROM ai_agent_conversations WHERE started_at >= ? AND started_at < ? GROUP BY reason, outcome",
		from, to)
	if err != nil {
		return sum, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var reason, outcome string
		var n, turns int
		if err := rows.Scan(&reason, &outcome, &n, &turns); err != nil {
			return sum, err
		}
		sum.ByReason[reason] += n
		sum.ByOutcome[outcome] += n
		sum.TotalTurns += turns
	}
	return sum, rows.Err()
}

// aiAgentListLimit es el tope de conversaciones por listado; se pide una más para saber si hubo recorte.
const aiAgentListLimit = 1000

// AIAgentFilter acota el listado; vacío = sin filtro. Outcome "open" = conversaciones aún abiertas (outcome NULL).
type AIAgentFilter struct{ Reason, Outcome, Cause string }

// AIAgentConversationRow es una conversación del asistente con sus totales; los textos NULL salen "".
type AIAgentConversationRow struct {
	ID                                  int64
	SessionID, Reason, Step             string
	StartedAt                           time.Time
	EndedAt                             *time.Time
	Outcome, Cause, Model, OrderModel   string // Outcome "" = abierta
	Turns                               int
	Usage                               llm.Usage // tokens de la conversación
	OrderInputTokens, OrderOutputTokens int
	// MaxTurnMs es el MAX(ms) de las acciones "turno"; Blocked cuenta las acciones "bloqueado" (sobreviven a la retención).
	MaxTurnMs, Blocked int
}

// AIAgentMessageRow es un mensaje guardado (ya enmascarado) de la conversación.
type AIAgentMessageRow struct {
	Seq       int
	Role      string
	Text      string
	CreatedAt time.Time
}

// AIAgentActionRow es una acción registrada del asistente.
type AIAgentActionRow struct {
	Name, Result, Detail string
	Ms                   int
	CreatedAt            time.Time
}

// AIAgentConversationDetail es una conversación con su traspaso, mensajes y acciones.
type AIAgentConversationDetail struct {
	AIAgentConversationRow
	HandoffSummary string
	Messages       []AIAgentMessageRow // por seq
	Actions        []AIAgentActionRow  // por id
}

// aiAgentSelect trae las columnas de AIAgentConversationRow; MaxTurnMs y Blocked salen de subconsultas
// correlacionadas sobre las acciones.
const aiAgentSelect = "SELECT c.id, c.session_id, c.reason, c.step, c.started_at, c.ended_at, c.outcome, c.cause, c.model, c.order_model, " +
	"c.turns, c.input_tokens, c.output_tokens, c.cache_write_tokens, c.cache_read_tokens, c.order_input_tokens, c.order_output_tokens, " +
	"COALESCE((SELECT MAX(a.ms) FROM ai_agent_actions a WHERE a.conversation_id = c.id AND a.name = 'turno'), 0), " +
	"(SELECT COUNT(*) FROM ai_agent_actions a WHERE a.conversation_id = c.id AND a.name = 'bloqueado') " +
	"FROM ai_agent_conversations c"

// scanAIAgentConversation lee una fila de aiAgentSelect.
func scanAIAgentConversation(sc interface{ Scan(...any) error }) (AIAgentConversationRow, error) {
	var r AIAgentConversationRow
	var ended sql.NullTime
	var outcome, cause, model, orderModel sql.NullString
	if err := sc.Scan(&r.ID, &r.SessionID, &r.Reason, &r.Step, &r.StartedAt, &ended, &outcome, &cause, &model, &orderModel,
		&r.Turns, &r.Usage.InputTokens, &r.Usage.OutputTokens, &r.Usage.CacheWriteTokens, &r.Usage.CacheReadTokens,
		&r.OrderInputTokens, &r.OrderOutputTokens, &r.MaxTurnMs, &r.Blocked); err != nil {
		return r, err
	}
	if ended.Valid {
		t := ended.Time
		r.EndedAt = &t
	}
	r.Outcome, r.Cause, r.Model, r.OrderModel = outcome.String, cause.String, model.String, orderModel.String
	return r, nil
}

// ListConversations lista las conversaciones iniciadas en [from, to), de la más reciente a la más antigua, con un
// tope de 1000; truncated=true si había más.
func (r *AIAgentRepo) ListConversations(ctx context.Context, from, to time.Time, f AIAgentFilter) ([]AIAgentConversationRow, bool, error) {
	query := aiAgentSelect + " WHERE c.started_at >= ? AND c.started_at < ?"
	args := []any{from, to}
	if f.Reason != "" {
		query += " AND c.reason = ?"
		args = append(args, f.Reason)
	}
	switch f.Outcome {
	case "":
	case "open":
		query += " AND c.outcome IS NULL"
	default:
		query += " AND c.outcome = ?"
		args = append(args, f.Outcome)
	}
	if f.Cause != "" {
		query += " AND c.cause = ?"
		args = append(args, f.Cause)
	}
	query += " ORDER BY c.started_at DESC, c.id DESC LIMIT ?"
	args = append(args, aiAgentListLimit+1)

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	var out []AIAgentConversationRow
	for rows.Next() {
		row, err := scanAIAgentConversation(rows)
		if err != nil {
			return nil, false, err
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	truncated := len(out) > aiAgentListLimit
	if truncated {
		out = out[:aiAgentListLimit]
	}
	return out, truncated, nil
}

// GetConversation devuelve una conversación con su traspaso, mensajes y acciones; false si no existe.
func (r *AIAgentRepo) GetConversation(ctx context.Context, id int64) (AIAgentConversationDetail, bool, error) {
	var d AIAgentConversationDetail
	row, err := scanAIAgentConversation(r.db.QueryRowContext(ctx, aiAgentSelect+" WHERE c.id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return d, false, nil
	}
	if err != nil {
		return d, false, err
	}
	d.AIAgentConversationRow = row

	var summary sql.NullString
	if err := r.db.QueryRowContext(ctx, "SELECT handoff_summary FROM ai_agent_conversations WHERE id = ?", id).Scan(&summary); err != nil {
		return d, false, err
	}
	d.HandoffSummary = summary.String

	msgs, err := r.db.QueryContext(ctx, "SELECT seq, role, `text`, created_at FROM ai_agent_messages WHERE conversation_id = ? ORDER BY seq", id)
	if err != nil {
		return d, false, err
	}
	defer func() { _ = msgs.Close() }()
	for msgs.Next() {
		var m AIAgentMessageRow
		if err := msgs.Scan(&m.Seq, &m.Role, &m.Text, &m.CreatedAt); err != nil {
			return d, false, err
		}
		d.Messages = append(d.Messages, m)
	}
	if err := msgs.Err(); err != nil {
		return d, false, err
	}

	acts, err := r.db.QueryContext(ctx, "SELECT name, result, detail, ms, created_at FROM ai_agent_actions WHERE conversation_id = ? ORDER BY id", id)
	if err != nil {
		return d, false, err
	}
	defer func() { _ = acts.Close() }()
	for acts.Next() {
		var a AIAgentActionRow
		var detail sql.NullString
		if err := acts.Scan(&a.Name, &a.Result, &detail, &a.Ms, &a.CreatedAt); err != nil {
			return d, false, err
		}
		a.Detail = detail.String
		d.Actions = append(d.Actions, a)
	}
	return d, true, acts.Err()
}
