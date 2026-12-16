package local

import (
	"context"
	"database/sql"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/llm"
)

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

// Start abre la conversación del asistente y devuelve su id.
func (r *AIAgentRepo) Start(ctx context.Context, sessionID, convID, reason, step string) (int64, error) {
	res, err := r.db.ExecContext(ctx,
		"INSERT INTO ai_agent_conversations (session_id, conversation_id, reason, step, started_at) VALUES (?, ?, ?, ?, ?)",
		sessionID, convID, reason, step, time.Now())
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

// LogAction registra una acción del asistente (nombre y resultado, nunca argumentos).
func (r *AIAgentRepo) LogAction(ctx context.Context, id int64, name, result string, ms int) error {
	_, err := r.db.ExecContext(ctx,
		"INSERT INTO ai_agent_actions (conversation_id, name, result, ms, created_at) VALUES (?, ?, ?, ?, ?)",
		id, name, result, ms, time.Now())
	return err
}

// Finish cierra la conversación con su desenlace (solo la primera vez: un cierre posterior no pisa el primero).
func (r *AIAgentRepo) Finish(ctx context.Context, id int64, outcome string) error {
	_, err := r.db.ExecContext(ctx,
		"UPDATE ai_agent_conversations SET ended_at = ?, outcome = ? WHERE id = ? AND outcome IS NULL",
		time.Now(), outcome, id)
	return err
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
