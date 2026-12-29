package worker

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/aiagent"
	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/llm/llmtest"
	"github.com/neuro-bot/neuro-bot/internal/session"
	"github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// takeoverPorts: una persona ya tomó la conversación en Néctar.
type takeoverPorts struct{}

func (takeoverPorts) ReturnToBot(context.Context, *session.Session, int64, string, json.RawMessage) error {
	return nil
}

func (takeoverPorts) HumanOwns(context.Context, *session.Session) (bool, error) { return true, nil }
func (takeoverPorts) Enabled(context.Context, *session.Session) (bool, error)   { return true, nil }
func (takeoverPorts) ReadOrderCode(context.Context, string, string) (aiagent.OrderReading, error) {
	return aiagent.OrderReading{}, nil
}

func (takeoverPorts) ActiveProcedureName(context.Context, string) (string, bool, error) {
	return "", false, nil
}
func (takeoverPorts) NamesConflict(string, string) bool  { return false }
func (takeoverPorts) OtherSpecialty(string, string) bool { return false }
func (takeoverPorts) SameProcedure(string, string) bool  { return false }
func (takeoverPorts) HasDiagnosisMarker(string) bool     { return false }

type takeoverStore struct{}

func (takeoverStore) Start(context.Context, string, string, string, string, string) (int64, error) {
	return 1, nil
}
func (takeoverStore) AddTurn(context.Context, int64, llm.Usage) error                     { return nil }
func (takeoverStore) AddOrderUsage(context.Context, int64, string, llm.Usage) error       { return nil }
func (takeoverStore) AddMessage(context.Context, int64, string, string) error             { return nil }
func (takeoverStore) LogAction(context.Context, int64, string, string, string, int) error { return nil }
func (takeoverStore) Finish(context.Context, int64, string, string, string) error         { return nil }
func (takeoverStore) TryReserveMonth(context.Context, int) (int, bool, error)             { return 0, true, nil }
func (takeoverStore) ClaimMonthFullNotice(context.Context, int) (bool, error)             { return false, nil }
func (takeoverStore) MonthUsed(context.Context) (int, error)                              { return 0, nil }

// Una persona toma la conversación del asistente: la sesión queda REALMENTE escalada (estado,
// escalated_at, paso de origen), así que la devolución de Néctar (conversacion_devuelta) la retoma
// en el paso donde estaba el paciente en vez de descartarse por «no escalated session».
func TestAIAgentTakeover_NectarReturnResumesAtStep(t *testing.T) {
	f := aiAgentFixture(t, "ASK_DOCUMENT")
	agent := aiagent.New(aiagent.Config{
		Enabled: true, Model: "m", Reasons: []string{"max_reintentos"}, MaxEntries: 6, MaxTurns: 12,
		MaxDuration: time.Hour, TurnBudget: time.Second, MaxActionsPerTurn: 4,
	}, &llmtest.Fake{Responses: []llm.Response{{Text: "no debería salir"}}}, takeoverPorts{}, takeoverStore{})
	f.pool.SetBotEnabled(true)
	f.sm.findOrCreateFn = func(context.Context, string) (*session.Session, bool, error) { return f.sess, false, nil }
	f.machine.processFn = func(ctx context.Context, s *session.Session, msg bird.InboundMessage) (*statemachine.StateResult, error) {
		if s.CurrentState == statemachine.StateAIAgent {
			return agent.Turn(ctx, s, msg)
		}
		f.processed = append(f.processed, msg)
		return &statemachine.StateResult{NextState: s.CurrentState}, nil
	}

	f.pool.processMessage(context.Background(), bird.InboundMessage{
		ID: "m-1", Phone: testNectarPhone, MessageType: "text", Text: "hola", ReceivedAt: time.Now(),
	})
	if f.sess.Status != session.StatusEscalated || f.sess.EscalatedAt == nil {
		t.Fatalf("la toma deja la sesión escalada: status %q, escalated_at %v", f.sess.Status, f.sess.EscalatedAt)
	}
	if f.sess.CurrentState != statemachine.StateEscalated {
		t.Fatalf("estado = %s", f.sess.CurrentState)
	}

	// Néctar: la persona devuelve la conversación (conversacion_devuelta) un rato después.
	f.pool.processAgentCommand(context.Background(), AgentCommand{
		Action: "resume", Phone: testNectarPhone, EventID: "ev-1", OccurredAt: time.Now().Add(time.Minute),
	})
	if f.resumes != 1 {
		t.Fatalf("la devolución de Néctar debe retomar la sesión: resumes=%d", f.resumes)
	}
	if f.sess.Status != session.StatusActive || f.sess.CurrentState != "ASK_DOCUMENT" {
		t.Fatalf("el paciente vuelve al paso: status %q estado %s", f.sess.Status, f.sess.CurrentState)
	}
}
