package birdvoice

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// clock es una hora del horario de Bird (24:00 = fin del día).
type clock struct {
	Hour   int `json:"hour"`
	Minute int `json:"minute"`
}

func (c clock) minutes() int { return c.Hour*60 + c.Minute }

// Hours es un horario de atención de Bird («Horario neurodx»): el mismo que consulta el flujo.
type Hours struct {
	Timezone string `json:"timezone"`
	Weekly   map[string]struct {
		From clock `json:"from"`
		To   clock `json:"to"`
	} `json:"weeklySchedule"`
	Holidays []struct {
		Day   int `json:"day"`
		Month int `json:"month"`
		Year  int `json:"year"` // 0 = todos los años
	} `json:"holidays"`

	loc *time.Location
}

// validate rechaza un horario ilegible: aplicarlo cerraría (o abriría) las llamadas sin que nadie lo pidiera.
func (h *Hours) validate() error {
	loc, err := time.LoadLocation(h.Timezone)
	if err != nil || h.Timezone == "" {
		return fmt.Errorf("zona horaria %q desconocida", h.Timezone)
	}
	h.loc = loc
	if len(h.Weekly) == 0 {
		return errors.New("sin ningún día")
	}
	for day, w := range h.Weekly {
		if w.From.minutes() < 0 || w.To.minutes() > 24*60 || w.From.minutes() >= w.To.minutes() {
			return fmt.Errorf("horas inválidas el %s", day)
		}
	}
	return nil
}

// Open dice si atiende en ese instante (fin exclusivo; un festivo cierra el día).
func (h *Hours) Open(t time.Time) bool {
	t = t.In(h.loc)
	for _, f := range h.Holidays {
		if f.Day == t.Day() && f.Month == int(t.Month()) && (f.Year == 0 || f.Year == t.Year()) {
			return false
		}
	}
	w, ok := h.Weekly[strings.ToLower(t.Weekday().String())]
	m := t.Hour()*60 + t.Minute()
	return ok && m >= w.From.minutes() && m < w.To.minutes()
}

// HoursReader lee el horario de Bird (Client).
type HoursReader interface {
	BusinessHours(ctx context.Context) (Hours, error)
}

// Schedule guarda en memoria el horario de Bird y lo refresca cada cierto tiempo: una llamada nunca espera
// esa consulta. Si Bird no responde sigue el último bueno; antes del primero rige fallback (el del bot).
type Schedule struct {
	src      HoursReader
	every    time.Duration
	fallback func(time.Time) bool

	mu  sync.RWMutex
	cur *Hours
}

// NewSchedule arma el horario; every ≤ 0 = 5 minutos.
func NewSchedule(src HoursReader, every time.Duration, fallback func(time.Time) bool) *Schedule {
	if every <= 0 {
		every = 5 * time.Minute
	}
	return &Schedule{src: src, every: every, fallback: fallback}
}

// Open dice si está abierto con la copia en memoria.
func (s *Schedule) Open(t time.Time) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cur == nil {
		return s.fallback(t)
	}
	return s.cur.Open(t)
}

// Refresh lee el horario una vez.
func (s *Schedule) Refresh(ctx context.Context) error {
	h, err := s.src.BusinessHours(ctx)
	if err == nil {
		err = h.validate()
	}
	if err != nil {
		return fmt.Errorf("horario de Bird: %w", err)
	}
	s.mu.Lock()
	s.cur = &h
	s.mu.Unlock()
	return nil
}

// Run refresca hasta que termine ctx. La primera lectura la hace quien arranca (Refresh), antes de atender.
func (s *Schedule) Run(ctx context.Context) {
	t := time.NewTicker(s.every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.Refresh(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("voz entrante: sigue el último horario bueno", "error", err)
			}
		}
	}
}
