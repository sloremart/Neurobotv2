// Package llm define un cliente de modelo intercambiable (sin SDK de proveedor).
package llm

import (
	"context"
	"encoding/json"
	"errors"
)

// ErrUnavailable indica un fallo transitorio del proveedor: 5xx, 429, red o plazo.
var ErrUnavailable = errors.New("llm: proveedor no disponible")

// Client llama a un modelo con herramientas.
type Client interface {
	Complete(ctx context.Context, req Request) (Response, error)
}

// Request es una petición al modelo.
type Request struct {
	Model, System string
	Messages      []Message
	Tools         []Tool
	MaxTokens     int
}

// Message es un turno; Role es "user" o "assistant".
type Message struct {
	Role        string
	Text        string
	Images      []Image
	ToolCalls   []ToolCall
	ToolResults []ToolResult
}

// Image es una imagen adjunta en bytes.
type Image struct {
	MediaType string
	Data      []byte
}

// Tool declara una herramienta con su esquema JSON.
type Tool struct {
	Name, Description string
	Schema            json.RawMessage
}

// ToolCall es una herramienta pedida por el modelo.
type ToolCall struct {
	ID, Name string
	Args     json.RawMessage
}

// ToolResult es el resultado de una herramienta, devuelto al modelo.
type ToolResult struct {
	CallID, Content string
	IsError         bool
}

// Response es la respuesta del modelo.
type Response struct {
	Text       string
	ToolCalls  []ToolCall
	StopReason string
	Usage      Usage
}

// Usage cuenta los tokens consumidos.
type Usage struct{ InputTokens, OutputTokens int }
