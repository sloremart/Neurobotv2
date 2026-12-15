// Package llmtest ofrece un cliente de modelo falso para pruebas.
package llmtest

import (
	"context"
	"errors"
	"sync"

	"github.com/neuro-bot/neuro-bot/internal/llm"
)

// Fake devuelve Responses en orden y guarda lo pedido en Requests.
type Fake struct {
	Responses []llm.Response
	Err       error
	Requests  []llm.Request

	mu sync.Mutex
	n  int
}

// Complete devuelve la siguiente respuesta preparada y guarda la petición.
func (f *Fake) Complete(_ context.Context, req llm.Request) (llm.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Requests = append(f.Requests, req)
	if f.Err != nil {
		return llm.Response{}, f.Err
	}
	if f.n >= len(f.Responses) {
		return llm.Response{}, errors.New("llmtest: sin más respuestas preparadas")
	}
	r := f.Responses[f.n]
	f.n++
	return r, nil
}
