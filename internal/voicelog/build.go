// Package voicelog guarda las llamadas del canal de voz de Bird para las métricas: entrantes, salientes, timbres
// y grabaciones. Bird aporta los hechos y las horas; el motor (birdvoice), el motivo. Nunca interviene en la
// atención. Diseño: docs/superpowers/specs/2026-12-14-metricas-de-voz-design.md.
package voicelog

import (
	"strconv"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/birdvoice"
)

// Resultados de una llamada. Uno solo por llamada cerrada; la suma es el total.
const (
	Answered    = "answered"
	WhatsApp    = "whatsapp"
	Closed      = "closed"
	QueueFull   = "queue_full"
	NoAgents    = "no_agents"
	MaxWait     = "max_wait"
	Short       = "short"
	Abandoned   = "abandoned"
	NotTaken    = "not_taken"
	Unknown     = "unknown"
	NoAnswer    = "no_answer" // salientes desde aquí
	Busy        = "busy"
	Failed      = "failed"
	AgentHungUp = "agent_hung_up"
)

// Sentidos de una llamada y plazos para cerrarla.
const (
	Incoming = "incoming"
	Outgoing = "outgoing"

	// shortCall: quien cuelga antes de esto no alcanzó a esperar.
	shortCall = 10 * time.Second
	// settle es cuánto después de terminar se cierra la llamada: la tecla 1 se confirma tras colgar.
	settle = 2 * time.Minute
	// staleAfter: Bird deja algunas llamadas «timbrando» para siempre; pasado esto ya no se esperan.
	staleAfter = 12 * time.Hour
	// sameEnd: el asesor y el paciente terminan a la vez; une el timbre cuando no hay conferencia.
	sameEnd = 3 * time.Second
)

// Row es una llamada con un paciente.
type Row struct {
	CallID, ChannelID, Direction, Phone, PhoneHash, Status, HangupSource string
	CreatedAt                                                            time.Time
	AnsweredAt, EndedAt                                                  *time.Time
	AgentID, AgentName                                                   string
	AgentAnsweredAt                                                      *time.Time
	Price                                                                float64
	Currency                                                             string
	ByFlow                                                               bool // la atendió el flujo de Bird: su motivo no se sabe
	Note                                                                 Note
	Outcome                                                              string // vacío = sin cerrar
}

// Note es lo que anotó el motor. Answered: vio contestar a un asesor, aunque el timbre no se pueda unir a la llamada.
type Note struct {
	Reason, WhatsAppStatus string
	KeyOne, Answered       bool
	GreetingMs             int
}

// Ring es un timbre a un asesor.
type Ring struct {
	LegID, CallID, AgentID, AgentName, Status string
	CreatedAt                                 time.Time
	RingingAt, AnsweredAt, EndedAt            *time.Time
}

// Build arma las llamadas y los timbres de un canal con lo que Bird lista. names: asesor → nombre.
func Build(channelID string, legs []birdvoice.Call, confs []birdvoice.Conference, names map[string]string) ([]*Row, []Ring) {
	byID := make(map[string]birdvoice.Call, len(legs))
	for _, l := range legs {
		byID[l.ID] = l
	}
	var rows []*Row
	incoming := map[string]*Row{}
	for _, l := range legs {
		if l.Type != "pstn" {
			continue
		}
		r := &Row{
			CallID: l.ID, ChannelID: channelID, Direction: l.Direction, Status: l.Status, HangupSource: l.HangupSource,
			CreatedAt: l.CreatedAt, AnsweredAt: l.AnsweredAt, EndedAt: l.EndedAt, Currency: l.Price.Currency, Price: amount(l),
		}
		switch l.Direction {
		case Incoming:
			r.Phone = l.From
			incoming[l.ID] = r
		case Outgoing:
			// Solo la que marcó un asesor: su pata (client:<asesor>) es el padre. Las demás del canal (p. ej. el IVR
			// de recordatorios) no son de un asesor: inflarían «Salientes» y se bajarían sus audios.
			parent, ok := byID[l.ParentID]
			if !ok || agentOf(parent.From) == "" {
				continue
			}
			r.Phone = l.To
			r.AgentID = agentOf(parent.From)
			r.AgentName = names[r.AgentID]
			r.Price += amount(parent)
		default:
			continue
		}
		rows = append(rows, r)
	}

	callOf := map[string]string{} // timbre → llamada del paciente
	for _, c := range confs {
		for _, p := range c.Participants {
			r := incoming[p.ID]
			if r == nil {
				continue
			}
			r.ByFlow = r.ByFlow || c.ByFlow()
			for _, q := range c.Participants {
				if q.Type == "agent" {
					callOf[q.ID] = p.ID
				}
			}
		}
	}

	var rings []Ring
	for _, l := range legs {
		if l.Type != "webrtc" || l.Direction != Outgoing || agentOf(l.To) == "" {
			continue
		}
		call := callOf[l.ID]
		if call == "" && l.Status == "completed" {
			call = endedWith(l, incoming)
		}
		ring := Ring{
			LegID: l.ID, CallID: call, AgentID: agentOf(l.To), AgentName: names[agentOf(l.To)], Status: l.Status,
			CreatedAt: l.CreatedAt, RingingAt: l.RingingAt, AnsweredAt: l.AnsweredAt, EndedAt: l.EndedAt,
		}
		rings = append(rings, ring)
		r := incoming[call]
		if r == nil {
			continue
		}
		r.Price += amount(l)
		if l.AnsweredAt != nil && (r.AgentAnsweredAt == nil || l.AnsweredAt.Before(*r.AgentAnsweredAt)) {
			r.AgentID, r.AgentName, r.AgentAnsweredAt = ring.AgentID, ring.AgentName, l.AnsweredAt
		}
	}
	return rows, rings
}

// endedWith busca la única llamada que terminó a la vez que el timbre; con varias no se adivina.
func endedWith(leg birdvoice.Call, incoming map[string]*Row) string {
	found := ""
	if leg.EndedAt == nil {
		return ""
	}
	for id, r := range incoming {
		if r.EndedAt == nil || r.EndedAt.Sub(*leg.EndedAt).Abs() > sameEnd {
			continue
		}
		if found != "" {
			return ""
		}
		found = id
	}
	return found
}

// agentOf saca el asesor de client:<id>; vacío si no es un asesor.
func agentOf(number string) string {
	id, ok := strings.CutPrefix(number, "client:")
	if !ok {
		return ""
	}
	return id
}

func amount(c birdvoice.Call) float64 {
	v, _ := strconv.ParseFloat(c.Price.Amount, 64) // sin precio todavía = 0
	return v
}

// Resolve da el resultado de una llamada; vacío si sigue en curso o acaba de terminar. El orden manda: gana el
// primero que se cumpla.
func Resolve(r *Row, now time.Time) string {
	if r.EndedAt == nil && now.Sub(r.CreatedAt) > staleAfter {
		return Unknown
	}
	if r.EndedAt == nil || now.Sub(*r.EndedAt) < settle {
		return ""
	}
	if r.Direction == Outgoing {
		return resolveOutgoing(r)
	}
	lasted := r.EndedAt.Sub(r.CreatedAt)
	switch {
	case r.AgentAnsweredAt != nil, r.Note.Answered:
		return Answered
	case r.Note.KeyOne:
		return WhatsApp
	case r.Note.Reason != "":
		return r.Note.Reason
	case r.ByFlow:
		return Unknown
	case lasted < shortCall && r.HangupSource != "api":
		return Short
	case r.AnsweredAt == nil:
		return NotTaken
	case r.HangupSource == "caller":
		return Abandoned
	}
	return Unknown
}

func resolveOutgoing(r *Row) string {
	switch r.Status {
	case "completed":
		return Answered // Bird no distingue persona de buzón
	case "no-answer":
		return NoAnswer
	case "busy":
		return Busy
	case "failed", "rejected":
		return Failed
	case "cancelled", "canceled":
		if r.HangupSource == "caller" {
			return AgentHungUp
		}
		return NoAnswer
	}
	return Unknown
}
