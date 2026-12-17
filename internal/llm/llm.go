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
	// Effort es el nivel de razonamiento (low|medium|high|xhigh|max); vacío = el del modelo.
	Effort string
}

// Message es un turno; Role es "user" o "assistant".
type Message struct {
	Role        string
	Text        string
	Images      []Image
	ToolCalls   []ToolCall
	ToolResults []ToolResult
	// Raw son los bloques del turno del asistente tal como los devolvió el proveedor (Response.Raw).
	// Si vienen, el adaptador los reenvía sin cambios en lugar de Text y ToolCalls: así vuelven los
	// bloques de pensamiento con su firma, como pide el proveedor en el bucle de herramientas.
	Raw []json.RawMessage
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
	// Raw son los bloques de contenido tal como llegaron (opacos): se devuelven en Message.Raw.
	Raw []json.RawMessage
}

// Motivos de parada que el llamador debe atender antes de usar el texto.
const (
	// StopRefusal: el modelo (o un clasificador) declinó; el contenido puede venir vacío o a medias.
	StopRefusal = "refusal"
	// StopMaxTokens: se acabó el tope de tokens; el texto o los argumentos pueden venir cortados.
	StopMaxTokens = "max_tokens"
)

// Usage cuenta los tokens consumidos. InputTokens es solo la entrada a precio completo (sin la
// caché); CacheWriteTokens son los escritos en la caché y CacheReadTokens los leídos de ella.
type Usage struct {
	InputTokens, OutputTokens         int
	CacheWriteTokens, CacheReadTokens int
}
