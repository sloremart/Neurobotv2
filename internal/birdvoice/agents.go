package birdvoice

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// presence resume si hay a quién hacerle timbrar.
type presence int

const (
	nobody presence = iota // nadie conectado
	busy                   // hay gente, pero toda hablando
	free                   // al menos uno libre
)

const (
	agentsTTL    = 3 * time.Second
	agentsRead   = 4 * time.Second // plazo de la lectura: nadie espera más por ella
	ghostStrikes = 2               // timbres seguidos que no llegan al navegador del asesor
	ghostFor     = 2 * time.Minute // cuánto se le descarta antes de volver a probar
	doubtFor     = 5 * time.Minute // cuánto se prefiere esperar a otro antes que timbrarle solo a él
)

type ghost struct {
	strikes int
	at      time.Time // último timbre que no le llegó
}

// agentBoard es la vista de los asesores con las dos trampas de Bird corregidas: el que quedó «en llamada»
// sin tener ninguna y el «disponible» cuyo navegador no está conectado a la voz.
type agentBoard struct {
	api        API
	stuckAfter time.Duration

	mu       sync.Mutex // nunca se retiene durante una consulta a Bird
	at       time.Time
	loading  chan struct{} // lectura en curso; se cierra al terminar
	value    presence
	ghosts   map[string]*ghost
	alerted  map[string]time.Time // asesor → estado ya avisado (updatedAt)
	repaired map[string]time.Time // asesor → estado que ya se intentó corregir (updatedAt)
	states   map[string]seenState
	counted  map[string]time.Time // timbres ya contados: el margen de reloj los trae repetidos
}

func newAgentBoard(api API, stuckAfter time.Duration) *agentBoard {
	return &agentBoard{
		api: api, stuckAfter: stuckAfter, value: free,
		ghosts: map[string]*ghost{}, alerted: map[string]time.Time{}, repaired: map[string]time.Time{}, counted: map[string]time.Time{},
		states: map[string]seenState{},
	}
}

// state da la presencia con una caché corta; si otra llamada ya la está leyendo, espera esa misma lectura
// (agentsRead como mucho). Si Bird no responde se supone que hay alguien libre: es mejor timbrar de más que despedir a un paciente por un fallo.
func (b *agentBoard) state(ctx context.Context) presence {
	b.mu.Lock()
	if !b.at.IsZero() && time.Since(b.at) < agentsTTL {
		defer b.mu.Unlock()
		return b.value
	}
	if wait := b.loading; wait != nil {
		b.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.value
	}
	done := make(chan struct{})
	b.loading = done
	b.mu.Unlock()

	rctx, cancel := context.WithTimeout(ctx, agentsRead)
	defer cancel()
	agents, err := b.api.ListAgents(rctx)
	var inCall map[string]bool
	b.noteStates(agents)
	if err == nil && b.anyLongCall(agents) {
		inCall = b.agentsInCall(rctx, agents)
		for i := range agents {
			if b.stuck(agents[i], inCall) {
				b.repair(ctx, &agents[i])
			}
		}
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	defer close(done)
	b.loading, b.at = nil, time.Now()
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("voz entrante: estado de los asesores", "error", err)
		}
		b.value = free
		return free
	}
	b.value = b.evaluate(agents, inCall)
	return b.value
}

func (b *agentBoard) invalidate() {
	b.mu.Lock()
	b.at = time.Time{}
	b.mu.Unlock()
}

func (b *agentBoard) longCall(a Agent) bool {
	return a.Availability.Activity == "in-call" &&
		(time.Since(a.Availability.UpdatedAt) >= b.stuckAfter || time.Since(b.states[a.ID].seen) >= b.stuckAfter)
}

// seenState es el estado de un asesor y cuándo lo vio el bot por primera vez: el reloj del servidor puede ir
// atrasado respecto al de Bird. Solo lo toca quien tiene la lectura en curso.
type seenState struct{ updated, seen time.Time }

func (b *agentBoard) noteStates(agents []Agent) {
	for _, a := range agents {
		if !b.states[a.ID].updated.Equal(a.Availability.UpdatedAt) || b.states[a.ID].seen.IsZero() {
			b.states[a.ID] = seenState{a.Availability.UpdatedAt, time.Now()}
		}
	}
}

func (b *agentBoard) anyLongCall(agents []Agent) bool {
	for _, a := range agents {
		if b.longCall(a) {
			return true
		}
	}
	return false
}

// stuck dice si figura «en llamada» sin tener ninguna abierta.
func (b *agentBoard) stuck(a Agent, inCall map[string]bool) bool {
	open, known := inCall[a.ID]
	return known && !open && b.longCall(a)
}

// repair devuelve al asesor trabado el estado que él mismo había elegido (Bird lo conserva). Pasa cuando un timbre
// termina sin respuesta y Bird no lo libera: hasta que cambia de estado a mano no le entra ninguna llamada.
// Autorizado por el dueño el 2026-12-14. Un intento por cada vez que se traba; si falla, queda el aviso de alertStuck.
func (b *agentBoard) repair(ctx context.Context, a *Agent) {
	since := a.Availability.UpdatedAt
	if b.repaired[a.ID].Equal(since) { // solo toca este mapa quien tiene la lectura en curso
		return
	}
	b.repaired[a.ID] = since
	ctx, cancel := context.WithTimeout(ctx, agentsRead)
	defer cancel()
	cur, err := b.api.GetAvailability(ctx, a.ID)
	if err != nil {
		slog.Warn("voz entrante: estado del asesor trabado", "asesor", a.Name, "error", err)
		return
	}
	if cur.Activity != "in-call" || !cur.UpdatedAt.Equal(since) { // ya cambió solo
		a.Availability = cur
		return
	}
	if cur.LastActivitySet == "" || cur.LastActivitySet == "in-call" || cur.LastStatusSet == "" {
		return // no se sabe qué había elegido
	}
	if err := b.api.SetAvailability(ctx, a.ID, cur.LastStatusSet, cur.LastActivitySet); err != nil {
		slog.Warn("voz entrante: no se pudo liberar al asesor trabado", "asesor", a.Name, "error", err)
		return
	}
	a.Availability.Activity = cur.LastActivitySet
	slog.Info("voz entrante: asesor trabado «en llamada» liberado", "asesor", a.Name, "estado", cur.LastActivitySet)
}

// maxCall es la llamada más larga que se espera: si las conferencias leídas llegan hasta ahí, un asesor que no
// aparece en ninguna no está hablando.
const maxCall = 3 * time.Hour

// callerWait es cuánto antes que el asesor pudo entrar el paciente: la conferencia nace con él.
const callerWait = 30 * time.Minute

// agentsInCall dice de cada asesor si tiene una llamada abierta. Falta el asesor del que no se puede saber (no se
// pudo leer, o la lista no llega hasta cuando empezó su llamada): nadie se da por trabado a ciegas.
func (b *agentBoard) agentsInCall(ctx context.Context, agents []Agent) map[string]bool {
	confs, err := b.api.ListConferences(ctx)
	if err != nil {
		return nil
	}
	out := map[string]bool{}
	oldest := time.Now()
	for _, c := range confs {
		if c.CreatedAt.Before(oldest) {
			oldest = c.CreatedAt
		}
	}
	for _, a := range agents {
		from := a.Availability.UpdatedAt.Add(-callerWait)
		if limit := time.Now().Add(-maxCall); from.Before(limit) {
			from = limit
		}
		if len(confs) < conferencesPage || oldest.Before(from) {
			out[a.ID] = false
		}
	}
	for _, c := range confs {
		if c.Status == "ended" {
			continue
		}
		for _, p := range c.Participants {
			if p.Type == "agent" && p.Status != "ended" {
				out[p.Identifier.Agent.ID] = true
			}
		}
	}
	return out
}

func (b *agentBoard) evaluate(agents []Agent, inCall map[string]bool) presence {
	value := nobody
	doubtful := false // disponible, pero el último timbre no le llegó
	for _, a := range agents {
		switch a.Availability.Activity {
		case "available":
			switch g, now := b.ghosts[a.ID], time.Now(); {
			case g == nil || now.Sub(g.at) >= doubtFor:
				value = free
			case g.strikes < ghostStrikes || now.Sub(g.at) >= ghostFor:
				doubtful = true
			}
		case "in-call":
			if b.stuck(a, inCall) {
				b.alertStuck(a)
				continue
			}
			if value == nobody {
				value = busy
			}
		}
	}
	// Con otro asesor atendiendo se espera a ese: timbrarle al que no está conectado ocupa el turno 30 segundos.
	if value == nobody && doubtful {
		return free
	}
	return value
}

// alertStuck avisa una vez del asesor que figura «en llamada» sin ninguna abierta.
func (b *agentBoard) alertStuck(a Agent) {
	since := a.Availability.UpdatedAt
	if b.alerted[a.ID].Equal(since) {
		return
	}
	b.alerted[a.ID] = since
	slog.Error("voz entrante: asesor trabado «en llamada» sin ninguna llamada; no le entran llamadas hasta que pase a Ausente y vuelva a Disponible",
		"asesor", a.Name, "desde", since.Local().Format("02/01 15:04"))
}

// noteLegs mira a quiénes les llegó de verdad el timbre de este intento. Uno sin llegar al navegador: se prefiere
// esperar a otro asesor que esté atendiendo. Dos seguidos: figura disponible sin estar conectado y deja de contar.
func (b *agentBoard) noteLegs(ctx context.Context, channelID string, since time.Time) {
	calls, err := b.api.ListCalls(ctx, channelID)
	if err != nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, at := range b.counted {
		if time.Since(at) > 10*time.Minute {
			delete(b.counted, id)
		}
	}
	for _, k := range calls {
		// Margen por la diferencia de reloj entre Bird y el servidor.
		if k.Type != "webrtc" || k.Direction != "outgoing" || k.CreatedAt.Before(since.Add(-2*time.Minute)) {
			continue
		}
		if _, done := b.counted[k.ID]; done || k.EndedAt == nil {
			continue
		}
		b.counted[k.ID] = time.Now()
		id := agentIDFromLeg(k.To)
		if k.RingingAt != nil || k.Status == "completed" {
			delete(b.ghosts, id)
			continue
		}
		if k.Status != "no-answer" {
			continue
		}
		g := b.ghosts[id]
		if g == nil {
			g = &ghost{}
			b.ghosts[id] = g
		}
		g.strikes++
		g.at = time.Now()
	}
}
