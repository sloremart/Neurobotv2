// Package aiagent es el asistente virtual con IA que atiende ciertas escalaciones antes que un asesor
// humano (spec docs/superpowers/specs/2026-12-15-agente-ia-escalacion-design.md). Conversa con el
// paciente por turnos, con un modelo detrás de llm.Client, y solo actúa por acciones cerradas:
// devolver al bot por el menú de retorno del asesor, pasar a una persona o terminar.
//
// No conoce a Néctar, al worker ni al proveedor del modelo: todo lo de fuera entra por Ports y Store.
package aiagent

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/neuro-bot/neuro-bot/internal/session"
)

// ErrNotMine es la respuesta de un puerto cuando la conversación ya no es del bot (Néctar responde
// 404: una persona la tomó, está en cola o resuelta). El asistente calla: corta el turno sin enviar
// nada y deja la sesión en manos de la persona.
var ErrNotMine = errors.New("aiagent: la conversación ya no es del bot")

// Ports es lo que el asistente necesita del resto del bot.
type Ports interface {
	// ReturnToBot devuelve la conversación al bot por el mismo camino que el asesor: el valor del
	// menú de retorno y sus valores v1, tal cual.
	ReturnToBot(ctx context.Context, sess *session.Session, option string, values json.RawMessage) error
	// HumanOwns dice si una persona tomó la conversación (o ErrNotMine).
	HumanOwns(ctx context.Context, sess *session.Session) (bool, error)
	// Enabled es el interruptor del asistente en Néctar (`assistant_enabled` de GET …/state).
	Enabled(ctx context.Context, sess *session.Session) (bool, error)
	// ReadOrderCode es la segunda lectura del código de la orden (acción leer_orden, tarea 9).
	ReadOrderCode(ctx context.Context, sess *session.Session) (OrderReading, error)
}

// OrderReading es el resultado de la segunda lectura de la orden.
type OrderReading struct {
	Code      string
	Confident bool
}

// Store es la bitácora del asistente (local.AIAgentRepo, migración 055).
type Store interface {
	Start(ctx context.Context, sessionID, convID, reason, step string) (int64, error)
	AddTurn(ctx context.Context, id int64, in, out int) error
	LogAction(ctx context.Context, id int64, name, result string, ms int) error
	Finish(ctx context.Context, id int64, outcome string) error
	TryReserveMonth(ctx context.Context, limit int) (bool, error)
}

// Desenlaces de una conversación (ai_agent_conversations.outcome, migración 055).
const (
	outcomeReturned      = "returned_to_bot"
	outcomePerson        = "person"
	outcomeEnded         = "ended"
	outcomeCap           = "cap"
	outcomeHumanTookOver = "human_took_over"
	outcomeError         = "error"
	outcomeDisabled      = "disabled"
)
