package local

import (
	"context"
	"database/sql"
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
		id, name, result, nullIfEmpty(detail), ms, time.Now())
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
// lotes) y quita su resumen del traspaso. La fila de la conversación, sus tokens y sus acciones se conservan.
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
	return total, nil
}

// nullIfEmpty guarda NULL en vez de la cadena vacía.
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// TryReserveMonth reserva un cupo del mes calendario actual de forma atómica. limit<=0 = sin tope: siempre
// permite y no escribe.
func (r *AIAgentRepo) TryReserveMonth(ctx context.Context, limit int) (bool, error) {
	if limit <= 0 {
		return true, nil
	}
	month := time.Now().Format("2006-01")
	if _, err := r.db.ExecContext(ctx, "INSERT IGNORE INTO ai_agent_monthly (month, `count`) VALUES (?, 0)", month); err != nil {
		return false, err
	}
	res, err := r.db.ExecContext(ctx,
		"UPDATE ai_agent_monthly SET `count` = `count` + 1 WHERE month = ? AND `count` < ?", month, limit)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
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
