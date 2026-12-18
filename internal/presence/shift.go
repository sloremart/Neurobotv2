package presence

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// Canales de las ventanas del turno.
const (
	shiftChannelChats = "chats"
	shiftChannelCalls = "calls"
)

// DayWindows recorre el día de day minuto a minuto (en su zona) y junta los minutos abiertos
// seguidos en ventanas ["HH:MM","HH:MM"]. El fin es el primer minuto cerrado; si sigue abierto
// a las 23:59 es "24:00". Un día sin ventanas da [] (no nil) para que el JSON sea [].
func DayWindows(day time.Time, open func(time.Time) bool) [][2]string {
	y, m, d := day.Date()
	out := [][2]string{}
	from := ""
	for i := 0; i < 24*60; i++ {
		// Se construye por hora de reloj y no sumando duraciones, para no desfasar un día con cambio de hora.
		t := time.Date(y, m, d, i/60, i%60, 0, 0, day.Location())
		isOpen := open(t)
		switch {
		case isOpen && from == "":
			from = t.Format("15:04")
		case !isOpen && from != "":
			out = append(out, [2]string{from, t.Format("15:04")})
			from = ""
		}
	}
	if from != "" {
		out = append(out, [2]string{from, "24:00"})
	}
	return out
}

// saveShift guarda las ventanas de hoy de cada canal, una vez por hora local (y en la primera
// pasada tras arrancar). Un fallo se loguea y se reintenta en la pasada siguiente; nunca afecta
// la captura de presencia.
func (c *Capture) saveShift(ctx context.Context, now time.Time) {
	sh := c.cfg.Shift
	if sh.Disabled || (sh.Chats == nil && sh.Calls == nil) {
		return
	}
	key := fmt.Sprintf("%s %02d", now.Format("2006-01-02"), now.Hour())
	if c.lastShiftKey == key {
		return
	}
	ok := true
	for _, ch := range []struct {
		name string
		open func(time.Time) bool
	}{{shiftChannelChats, sh.Chats}, {shiftChannelCalls, sh.Calls}} {
		if ch.open == nil {
			continue
		}
		windows := DayWindows(now, ch.open)
		rowCtx, cancel := utils.RowContext(ctx)
		_, err := c.store.SaveShiftWindows(rowCtx, now, ch.name, windows, now)
		cancel()
		if err != nil {
			ok = false
			slog.Warn("presencia: no se pudieron guardar las ventanas del turno", "channel", ch.name, "error", err)
		}
	}
	if ok {
		c.lastShiftKey = key
	}
}
