// Package dbbreaker es el disyuntor de la base local: cuando las escrituras del webhook fallan
// porque MySQL no responde, deja de mandarle peticiones y prueba de a una hasta que vuelve.
//
// No hace E/S: se alimenta de los resultados REALES de quien escribe (Report). Un ping no sirve
// de señal, porque MySQL lo contesta sin tocar disco aunque las escrituras estén colgadas.
package dbbreaker

import (
	"context"
	"database/sql/driver"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-sql-driver/mysql"
)

const (
	// FailuresToOpen son los fallos seguidos que abren el disyuntor.
	FailuresToOpen = 3
	// TrialEvery es la espera, desde que abrió o desde la última prueba fallida, antes de dejar pasar una prueba.
	TrialEvery = 15 * time.Second
	// TrialTimeout es cuánto se espera el informe de una prueba antes de conceder otra.
	TrialTimeout = 10 * time.Second
)

type state int

const (
	closed state = iota
	open
	halfOpen
)

type change struct {
	open bool
	at   time.Time
}

// Breaker es seguro para uso concurrente. Un *Breaker nil se comporta como cerrado.
type Breaker struct {
	now func() time.Time

	mu        sync.Mutex
	st        state
	failures  int
	waitFrom  time.Time // desde cuándo se cuentan los TrialEvery
	trialAt   time.Time // cuándo se concedió la prueba en curso
	listeners []func(open bool, at time.Time)
	pending   []change

	isOpen atomic.Bool

	deliverMu sync.Mutex // serializa los avisos: salen en el orden en que cambió el estado
}

// New crea un disyuntor cerrado. now nil = time.Now.
func New(now func() time.Time) *Breaker {
	if now == nil {
		now = time.Now
	}
	return &Breaker{now: now}
}

// Open dice si la base se da por caída (abierto o en prueba).
func (b *Breaker) Open() bool {
	return b != nil && b.isOpen.Load()
}

// Allow dice si esta petición puede tocar la base. Abierto, concede una sola prueba cada TrialEvery.
func (b *Breaker) Allow() bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	switch b.st {
	case closed:
		return true
	case open:
		if now.Sub(b.waitFrom) < TrialEvery {
			return false
		}
	case halfOpen:
		if now.Sub(b.trialAt) < TrialTimeout {
			return false
		}
	}
	b.st = halfOpen
	b.trialAt = now
	return true
}

// Success anota que una escritura terminó bien: cierra en cualquier estado.
func (b *Breaker) Success() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.failures = 0
	if b.st != closed {
		b.st = closed
		b.isOpen.Store(false)
		b.pending = append(b.pending, change{false, b.now()})
	}
	b.mu.Unlock()
	b.deliver()
}

// Failure anota que una escritura falló porque la base no responde.
func (b *Breaker) Failure() {
	if b == nil {
		return
	}
	b.mu.Lock()
	now := b.now()
	switch b.st {
	case closed:
		b.failures++
		if b.failures >= FailuresToOpen {
			b.st = open
			b.waitFrom = now
			b.isOpen.Store(true)
			b.pending = append(b.pending, change{true, now})
		}
	case halfOpen:
		b.st = open
		b.waitFrom = now
	case open:
		// Petición vieja que termina mal: no alarga la espera.
	}
	b.mu.Unlock()
	b.deliver()
}

// Report traduce el resultado de una escritura: nil es éxito, un error de base caída es fallo y
// cualquier otro error no dice nada de la base.
func (b *Breaker) Report(err error) {
	switch {
	case err == nil:
		b.Success()
	case IsDown(err):
		b.Failure()
	}
}

// OnChange registra quién quiere saber cuándo abre (true) y cuándo cierra (false). Se llama fuera
// del candado y en orden; no debe bloquear.
func (b *Breaker) OnChange(fn func(open bool, at time.Time)) {
	if b == nil || fn == nil {
		return
	}
	b.mu.Lock()
	b.listeners = append(b.listeners, fn)
	b.mu.Unlock()
}

func (b *Breaker) deliver() {
	b.deliverMu.Lock()
	defer b.deliverMu.Unlock()
	b.mu.Lock()
	changes, listeners := b.pending, b.listeners
	b.pending = nil
	b.mu.Unlock()
	for _, c := range changes {
		for _, fn := range listeners {
			fn(c.open, c.at)
		}
	}
}

// IsDown dice si un error de la base local significa «no responde»: plazo propio vencido,
// conexión rota, red, o los códigos de saturación y bloqueo de MySQL. La cancelación del cliente
// (context.Canceled) y los errores de datos no cuentan.
func IsDown(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, driver.ErrBadConn) ||
		errors.Is(err, mysql.ErrInvalidConn) {
		return true
	}
	var my *mysql.MySQLError
	if errors.As(err, &my) {
		switch my.Number {
		case 1040, 1205, 1213: // too many connections, lock wait timeout, deadlock
			return true
		}
		return false
	}
	var ne net.Error
	return errors.As(err, &ne)
}
