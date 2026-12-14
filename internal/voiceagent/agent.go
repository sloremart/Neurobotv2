// Package voiceagent es el núcleo del agente de voz: qué acciones hay, con qué instrucciones trabaja la IA y qué
// pasa en cada llamada viva. No conoce a ningún proveedor de telefonía: los adaptadores (providers/*) lo llaman
// por Agent. Diseño: docs/superpowers/specs/2026-12-14-agente-voz-design.md.
package voiceagent

import (
	"context"
	"encoding/json"
	"time"
)

// Agent es lo que el núcleo ofrece. Todo adaptador lo llama; el núcleo nunca llama al adaptador.
type Agent interface {
	Start(ctx context.Context, c CallStart) (Briefing, error)
	Do(ctx context.Context, callID string, a Action) (Reply, error)
	End(ctx context.Context, callID string, e CallEnd) error
}

// CallStart es una llamada que entra.
type CallStart struct {
	Provider, CallID string
	CallerPhone      string // como llegó; Start lo deja en el celular «+573…», o "" si no lo es o es el número desviado
	StartedAt        time.Time
}

// Briefing es lo que el adaptador necesita para encender la IA.
type Briefing struct {
	Greeting     string
	Instructions string
	Actions      []ActionSpec
	MaxDuration  time.Duration
	Token        string // secreto de ESTA llamada
}

// Action es lo que pide la IA.
type Action struct {
	Name string
	Args json.RawMessage
}

// Reply es lo que se le responde a la IA.
type Reply struct {
	Status  string   // StatusOK, StatusRetry, StatusGoWhatsApp, StatusFinished o StatusError
	Say     string   // lo que hay que decir; si trae hechos, se dicen tal cual
	StepID  string   // paso abierto; hay que devolverlo en responder_paso
	Options []Option // las únicas respuestas válidas
}

// Option es una respuesta posible a un paso.
type Option struct{ ID, Label string }

// CallEnd es el fin de la llamada.
type CallEnd struct {
	EndedAt time.Time
	Cause   string
}

// Estados de Reply.
const (
	StatusOK         = "ok"
	StatusRetry      = "retry"
	StatusGoWhatsApp = "go_whatsapp"
	StatusFinished   = "finished"
	StatusError      = "error"
)
