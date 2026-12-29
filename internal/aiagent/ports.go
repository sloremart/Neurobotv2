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

	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/session"
)

// ErrNotMine es la respuesta de un puerto cuando la conversación ya no es del bot (Néctar responde
// 404: una persona la tomó, está en cola o resuelta). El asistente calla: corta el turno sin enviar
// nada y deja la sesión en manos de la persona.
var ErrNotMine = errors.New("aiagent: la conversación ya no es del bot")

// Ports es lo que el asistente necesita del resto del bot.
type Ports interface {
	// ReturnToBot devuelve la conversación al bot por el mismo camino que el asesor: el valor del
	// menú de retorno y sus valores v1, tal cual. stayID es la bitácora de la estancia que la pide: en el
	// turno de entrada la sesión aún no la tiene.
	ReturnToBot(ctx context.Context, sess *session.Session, stayID int64, option string, values json.RawMessage) error
	// HumanOwns dice si una persona tomó la conversación (o ErrNotMine).
	HumanOwns(ctx context.Context, sess *session.Session) (bool, error)
	// Enabled es el interruptor del asistente en Néctar (`assistant_enabled` de GET …/state).
	Enabled(ctx context.Context, sess *session.Session) (bool, error)
	// ReadOrderCode es la segunda lectura del código de UN procedimiento de la orden (acción
	// leer_orden) con otro proveedor (AI_AGENT_ORDER_MODEL): baja la orden de orderURL y devuelve el
	// código impreso junto a procedureName, o vacío si no es legible.
	ReadOrderCode(ctx context.Context, orderURL, procedureName string) (OrderReading, error)
	// OrderRules son las reglas del catálogo de hoy con que se decide un código (orderrules.Rules).
	OrderRules
}

// OrderReading es el resultado de la segunda lectura de la orden.
type OrderReading struct {
	Code      string
	Confident bool
	// Model y Usage son el modelo y el uso de la llamada (vacío = no se llamó al modelo). Se llenan en
	// todo camino que llamó al modelo, también rechazo, corte, JSON ilegible o error: se cobra igual.
	Model string
	Usage llm.Usage
}

// OrderRules son las reglas del catálogo de hoy que decide leer_orden. El núcleo del asistente no
// conoce el catálogo ni services: las implementa orderrules.Rules con las MISMAS funciones que
// VALIDATE_OCR.
type OrderRules interface {
	// ActiveProcedureName es el nombre del catálogo del código si está activo (o, con sufijo, su
	// código base, como VALIDATE_OCR); ok=false si no está o está inactivo.
	ActiveProcedureName(ctx context.Context, code string) (name string, ok bool, err error)
	// NamesConflict es services.CupsNamesConflict (lo leído contradice el nombre del catálogo).
	NamesConflict(read, catalog string) bool
	// SameProcedure dice si lo leído es el MISMO procedimiento que el nombre del catálogo
	// (services.CompareCupsNames == CupsNamesEqual, el criterio con que VALIDATE_OCR corrige; solo por
	// prefijo, singular/plural, es duda).
	SameProcedure(read, catalog string) bool
	// OtherSpecialty es services.OCRSpecialtyMismatch (lo leído es de otra especialidad).
	OtherSpecialty(read, catalog string) bool
	// HasDiagnosisMarker es services.HasDiagnosisMarker (diagnóstico escrito junto al nombre).
	HasDiagnosisMarker(read string) bool
}

// Store es la bitácora del asistente (local.AIAgentRepo, migraciones 055, 056 y 058).
type Store interface {
	Start(ctx context.Context, sessionID, convID, reason, step, model string) (int64, error)
	// AddTurn suma una llamada al modelo con su uso (entrada sin caché, salida y tokens de la caché).
	AddTurn(ctx context.Context, id int64, u llm.Usage) error
	// AddOrderUsage suma una lectura de la orden (segunda lectura) con su modelo.
	AddOrderUsage(ctx context.Context, id int64, model string, u llm.Usage) error
	// AddMessage guarda un mensaje de la conversación (el repositorio lo enmascara y recorta).
	AddMessage(ctx context.Context, id int64, role, text string) error
	LogAction(ctx context.Context, id int64, name, result, detail string, ms int) error
	Finish(ctx context.Context, id int64, outcome, cause, summary string) error
	// TryReserveMonth reserva un cupo del mes y devuelve los gastados con este (0 sin tope); ok=false = lleno.
	TryReserveMonth(ctx context.Context, limit int) (used int, ok bool, err error)
	// ClaimMonthFullNotice dice si toca avisar que se agotó este tope en el mes: true una sola vez.
	ClaimMonthFullNotice(ctx context.Context, limit int) (bool, error)
	// MonthUsed son los cupos gastados en el mes, sin reservar.
	MonthUsed(ctx context.Context) (int, error)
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
