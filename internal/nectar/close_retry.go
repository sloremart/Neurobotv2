package nectar

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/observability"
)

// closeRetryWaits son las esperas antes de cada reintento de un cierre: cubren un límite de peticiones
// (segundos) y un reinicio de Néctar (minutos).
var closeRetryWaits = []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute, 5 * time.Minute}

// closeAttemptTimeout acota la comprobación de uso y el envío de cada reintento.
const closeAttemptTimeout = 30 * time.Second

// ConversationInUse dice si alguien usa la conversación de esa clave de sesión ("nectar:<id>").
type ConversationInUse func(ctx context.Context, key string) (bool, error)

// CloseRetrier reintenta en segundo plano los cierres que Néctar no aceptó por un fallo pasajero (corte,
// 5xx o 429); sin él la conversación quedaría abierta en Néctar para siempre. Antes de cada reintento mira
// si la conversación volvió a usarse: cerrar tarde la de un paciente que escribió la cortaría. Los
// reintentos viven en memoria: el apagado del bot los pierde.
type CloseRetrier struct {
	ctx   context.Context //nolint:containedctx // vida del proceso: los reintentos sobreviven al turno que cerró
	inUse ConversationInUse
	waits []time.Duration

	mu      sync.Mutex
	pending map[int64]struct{}
}

// NewCloseRetrier arma el reintento; ctx es el del proceso.
func NewCloseRetrier(ctx context.Context, inUse ConversationInUse) *CloseRetrier {
	return &CloseRetrier{ctx: ctx, inUse: inUse, waits: closeRetryWaits, pending: map[int64]struct{}{}}
}

// Schedule programa los reintentos del cierre que falló con err. No hace nada si el fallo no es pasajero
// (incluido el 404: ya no era nuestra) o si esa conversación ya tiene uno en marcha.
func (r *CloseRetrier) Schedule(conversationID int64, err error, closeConv func(context.Context, int64) error) {
	if !RetryableSend(err) || !r.claim(conversationID) {
		return
	}
	go func() {
		defer r.release(conversationID)
		defer func() {
			if p := recover(); p != nil {
				slog.Error("nectar: panic reintentando un cierre", "conversation_id", conversationID, "panic", p)
			}
		}()
		r.run(conversationID, err, closeConv)
	}()
}

func (r *CloseRetrier) run(id int64, err error, closeConv func(context.Context, int64) error) {
	for i, wait := range r.waits {
		// Hasta un 50 % más al azar: los que fallaron juntos no vuelven juntos.
		wait = max(wait, RetryAfter(err))
		wait += rand.N(wait/2 + 1) //nolint:gosec // reparto, no secreto
		select {
		case <-r.ctx.Done():
			return
		case <-time.After(wait):
		}
		retry := false
		if retry, err = r.attempt(id, err, closeConv); !retry {
			if err != nil {
				r.giveUp(id, i+1, err)
			}
			return
		}
	}
	r.giveUp(id, len(r.waits), err)
}

// attempt hace un reintento. retry=false termina: cerrada, en uso (err nil) o fallo definitivo (err).
func (r *CloseRetrier) attempt(id int64, last error, closeConv func(context.Context, int64) error) (retry bool, err error) {
	ctx, cancel := context.WithTimeout(WithoutDownCount(r.ctx), closeAttemptTimeout)
	defer cancel()
	used, err := r.inUse(ctx, fmt.Sprintf("nectar:%d", id))
	if err != nil {
		slog.Warn("nectar: no se pudo comprobar si la conversación está en uso; no se cierra en este intento",
			"conversation_id", id, "error", err)
		return true, last
	}
	if used {
		slog.Info("nectar: cierre pendiente descartado, la conversación volvió a usarse", "conversation_id", id)
		return false, nil
	}
	err = closeConv(ctx, id)
	if err == nil || errors.Is(err, ErrNotMine) {
		slog.Info("nectar: conversación cerrada al reintentar", "conversation_id", id)
		return false, nil
	}
	return RetryableSend(err), err
}

func (r *CloseRetrier) giveUp(id int64, attempts int, err error) {
	if r.ctx.Err() != nil {
		return // apagado del bot
	}
	slog.Warn("nectar: la conversación queda abierta en Néctar, el cierre no salió",
		"conversation_id", id, "retries", attempts, "error", err)
	observability.Emit(fmt.Sprintf("nectar:%d", id), "infra", "nectar_close_undelivered",
		observability.EmitOpts{Attrs: map[string]interface{}{"conversation_id": id, "retries": attempts}})
}

func (r *CloseRetrier) claim(id int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.pending[id]; ok {
		return false
	}
	r.pending[id] = struct{}{}
	return true
}

func (r *CloseRetrier) release(id int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.pending, id)
}
