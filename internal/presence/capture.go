package presence

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/neuro-bot/neuro-bot/internal/birdvoice"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

const (
	// passTimeout acota una pasada: la siguiente arranca a los 60 s.
	passTimeout = 50 * time.Second
	// purgeFromHour es la hora desde la que corre la purga diaria.
	purgeFromHour = 3
	// missingRaw es el crudo de la fila que cierra a un asesor que ya no viene en la lista.
	missingRaw = "missing"
	// maxRawRunes y maxAgentIDRunes son los largos de las columnas raw_status y agent_id.
	maxRawRunes     = 80
	maxAgentIDRunes = 64
)

// NectarSource es la lectura de asesores de Néctar.
type NectarSource interface {
	GetAgents(ctx context.Context) ([]nectar.ReportAgent, error)
}

// BirdSource es la lectura de asesores de Bird.
type BirdSource interface {
	ListAgents(ctx context.Context) ([]birdvoice.Agent, error)
}

// ShiftConfig son las ventanas de turno de cada canal (las usa la captura del turno).
type ShiftConfig struct {
	Chats, Calls func(time.Time) bool
	Disabled     bool
}

// Config son los parámetros de la captura.
type Config struct {
	// Every es el período entre pasadas.
	Every time.Duration
	// GapAfter es el silencio desde el último latido a partir del cual se registra un hueco.
	GapAfter time.Duration
	// Retention es cuánto se conserva el historial; cero no purga.
	Retention time.Duration
	Shift     ShiftConfig
}

// Capture lee la presencia de los asesores cada minuto y escribe solo los cambios.
type Capture struct {
	nectar NectarSource
	bird   BirdSource
	store  Store
	cfg    Config

	// Estado de Run, única goroutine que llama a RunOnce: no necesita candado.
	nectarOff   bool
	warnedEmpty map[Platform]bool
	warnedRead  map[Platform]bool
	warnedBadID map[Platform]bool
	lastPurge   string
	// lastShiftKey es el último día+hora cuyas ventanas del turno se guardaron bien.
	lastShiftKey string
}

// New crea la captura. Una fuente nil no se lee.
func New(n NectarSource, b BirdSource, store Store, cfg Config) *Capture {
	return &Capture{nectar: n, bird: b, store: store, cfg: cfg, warnedEmpty: map[Platform]bool{}, warnedRead: map[Platform]bool{}, warnedBadID: map[Platform]bool{}}
}

// Run corre una pasada por cada tic de Every hasta que ctx se cancela.
func (c *Capture) Run(ctx context.Context) {
	every := c.cfg.Every
	if every <= 0 {
		every = time.Minute
	}
	tick := func() {
		utils.RunPass(ctx, "presencia", passTimeout, func(passCtx context.Context) { c.RunOnce(passCtx, time.Now()) })
	}
	tick()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick()
		}
	}
}

// RunOnce hace una pasada con la hora now.
func (c *Capture) RunOnce(ctx context.Context, now time.Time) {
	if c.nectar != nil && !c.nectarOff {
		c.passNectar(ctx, now)
	}
	if c.bird != nil {
		c.passBird(ctx, now)
	}
	c.saveShift(ctx, now)
	c.purgeDaily(ctx, now)
}

func (c *Capture) passNectar(ctx context.Context, now time.Time) {
	agents, err := c.nectar.GetAgents(nectar.WithoutDownCount(ctx))
	if err != nil {
		if errors.Is(err, nectar.ErrAccountKeyRequired) {
			c.nectarOff = true
			slog.Error("presencia: Néctar exige la clave de cuenta; la captura de Néctar se detiene")
			return
		}
		c.warnRead(Nectar, err)
		return
	}
	c.warnedRead[Nectar] = false
	if !c.nonEmpty(Nectar, len(agents)) {
		return
	}
	rs := make([]Reading, 0, len(agents))
	for _, a := range agents {
		status := NectarStatus(a.Presence, a.CanReceive)
		if !a.Active {
			status = StatusOffline
		}
		rs = append(rs, Reading{
			AgentID: strconv.FormatInt(a.ID, 10),
			Name:    a.Name,
			Email:   NormalizeEmail(a.Email),
			Active:  a.Active,
			Status:  status,
			Raw:     NectarRaw(a.Presence, a.CanReceive),
		})
	}
	c.record(ctx, Nectar, now, rs, false)
}

func (c *Capture) passBird(ctx context.Context, now time.Time) {
	agents, err := c.bird.ListAgents(ctx)
	if err != nil {
		c.warnRead(Bird, err)
		return
	}
	c.warnedRead[Bird] = false
	if !c.nonEmpty(Bird, len(agents)) {
		return
	}
	rs := make([]Reading, 0, len(agents))
	for _, a := range agents {
		status := a.Availability.Status
		if status == "" {
			status = a.Availability.LastStatusSet
		}
		r := Reading{
			AgentID: a.ID,
			Name:    a.Name,
			Active:  true,
			Status:  BirdStatus(status, a.Availability.Activity),
			Raw:     status + "/" + a.Availability.Activity,
		}
		if len(a.Emails) > 0 {
			r.Email = NormalizeEmail(a.Emails[0])
		}
		if t := a.Availability.UpdatedAt; !t.IsZero() {
			r.PlatformChangedAt = &t
		}
		rs = append(rs, r)
	}
	c.record(ctx, Bird, now, rs, true)
}

// warnRead avisa del fallo de lectura una sola vez por racha de fallos.
func (c *Capture) warnRead(p Platform, err error) {
	if c.warnedRead[p] {
		return
	}
	c.warnedRead[p] = true
	slog.Warn("presencia: lectura fallida; no se avisa de nuevo hasta que una lectura salga bien", "platform", p, "error", err)
}

// nonEmpty dice si la lista sirve: una vacía cuenta como lectura fallida (un 200 vacío no debe
// desactivar el directorio entero) y avisa una sola vez hasta que vuelva una lista con asesores.
func (c *Capture) nonEmpty(p Platform, n int) bool {
	if n > 0 {
		c.warnedEmpty[p] = false
		return true
	}
	if !c.warnedEmpty[p] {
		c.warnedEmpty[p] = true
		slog.Warn("presencia: la plataforma devolvió una lista vacía de asesores; se trata como lectura fallida", "platform", p)
	}
	return false
}

// record escribe lo que cambió de una lectura buena de la plataforma, en este orden: las filas
// distintas de lo último guardado, el directorio de Bird, el hueco si lo hubo y, al final, el latido.
// El hueco va después de lo demás: si una escritura falla, el latido no avanza y la pasada siguiente
// lo recalcula sin haber dejado un hueco solapado.
func (c *Capture) record(ctx context.Context, p Platform, now time.Time, rs []Reading, directory bool) {
	rs = c.sanitize(p, rs)
	if len(rs) == 0 {
		return
	}
	// write corre una escritura con su propio ctx de fila.
	write := func(what string, fn func(context.Context) error) bool {
		rowCtx, cancel := utils.RowContext(ctx)
		defer cancel()
		if err := fn(rowCtx); err != nil {
			slog.Error("presencia: escritura fallida", "what", what, "platform", p, "error", err)
			return false
		}
		return true
	}

	var last *time.Time
	var prev map[string]Status
	if !write("latido", func(rc context.Context) (err error) { last, err = c.store.Heartbeat(rc, p); return }) ||
		!write("último estado", func(rc context.Context) (err error) { prev, err = c.store.LastStatuses(rc, p); return }) {
		return
	}
	gap := last != nil && now.Sub(*last) > c.cfg.GapAfter

	var changes []Reading
	seen := make(map[string]bool, len(rs))
	for _, r := range rs {
		seen[r.AgentID] = true
		if old, ok := prev[r.AgentID]; gap || !ok || old != r.Status {
			changes = append(changes, r)
		}
	}
	// Quien estaba con un estado y ya no viene se cierra con UNA fila unknown/missing.
	var gone []string
	for id, st := range prev {
		if !seen[id] && st != StatusUnknown {
			gone = append(gone, id)
		}
	}
	sort.Strings(gone)
	for _, id := range gone {
		changes = append(changes, Reading{AgentID: id, Status: StatusUnknown, Raw: missingRaw})
	}
	if len(changes) > 0 && !write("cambios", func(rc context.Context) error { return c.store.SaveChanges(rc, p, now, changes) }) {
		return
	}
	if directory && !write("directorio de Bird", func(rc context.Context) error { return c.store.SaveBirdAgents(rc, now, rs) }) {
		return
	}
	if gap && !write("hueco", func(rc context.Context) error { return c.store.SaveGap(rc, p, *last, now) }) {
		return
	}
	write("latido", func(rc context.Context) error { return c.store.SetHeartbeat(rc, p, now) })
}

// sanitize deja las lecturas que caben en la tabla: recorta el crudo a maxRawRunes y omite las de
// un AgentID vacío o de más de maxAgentIDRunes (un Warn por plataforma hasta que todas vuelvan a caber).
func (c *Capture) sanitize(p Platform, rs []Reading) []Reading {
	out := make([]Reading, 0, len(rs))
	skipped := 0
	for _, r := range rs {
		if n := utf8.RuneCountInString(r.AgentID); n == 0 || n > maxAgentIDRunes {
			skipped++
			continue
		}
		if runes := []rune(r.Raw); len(runes) > maxRawRunes {
			r.Raw = string(runes[:maxRawRunes])
		}
		out = append(out, r)
	}
	switch {
	case skipped == 0:
		c.warnedBadID[p] = false
	case !c.warnedBadID[p]:
		c.warnedBadID[p] = true
		slog.Warn("presencia: se omiten asesores con identificador vacío o demasiado largo", "platform", p, "count", skipped)
	}
	return out
}

// purgeDaily borra lo anterior a la retención una vez por día, en el primer tic desde las 03:00.
func (c *Capture) purgeDaily(ctx context.Context, now time.Time) {
	if c.cfg.Retention <= 0 || now.Hour() < purgeFromHour {
		return
	}
	day := now.Format("2006-01-02")
	if c.lastPurge == day {
		return
	}
	rowCtx, cancel := utils.RowContext(ctx)
	defer cancel()
	if err := c.store.Purge(rowCtx, now.Add(-c.cfg.Retention)); err != nil {
		slog.Error("presencia: no se pudo purgar el historial", "error", err)
		return
	}
	c.lastPurge = day
}
