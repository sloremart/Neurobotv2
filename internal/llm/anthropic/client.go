// Package anthropic implementa llm.Client sobre la API Messages (HTTP directo, sin SDK).
package anthropic

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/llm"
)

const (
	defaultBaseURL = "https://api.anthropic.com"
	// apiVersion: 2026-10-21 quita temperature/top_p/top_k (este cliente no los manda), rechaza un
	// document en un turno del asistente y citations en un turno del usuario (no los construye) y
	// cambia campos de la Admin API (no se usa). Ver shared/api-version-migration.md de la guía.
	apiVersion   = "2026-10-21"
	maxRespBytes = 4 << 20
)

// Client es el adaptador de la API Messages de Anthropic.
type Client struct {
	apiKey  string
	baseURL string
	http    *http.Client
}

// Option configura el cliente.
type Option func(*Client)

// WithBaseURL cambia la URL base (pruebas).
func WithBaseURL(u string) Option { return func(c *Client) { c.baseURL = strings.TrimRight(u, "/") } }

// WithHTTPClient cambia el cliente HTTP.
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.http = h } }

// New crea el cliente; el plazo real lo pone el ctx de cada llamada.
func New(apiKey string, opts ...Option) *Client {
	c := &Client{apiKey: apiKey, baseURL: defaultBaseURL, http: &http.Client{Timeout: 30 * time.Second}}
	for _, o := range opts {
		o(c)
	}
	return c
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Source    *imageSource    `json:"source,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

type imageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

// message lleva los bloques ya codificados: así el turno del asistente puede volver tal como llegó.
type message struct {
	Role    string            `json:"role"`
	Content []json.RawMessage `json:"content"`
}

type toolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

// systemBlock es un bloque del sistema; el último lleva la marca de la caché.
type systemBlock struct {
	Type         string        `json:"type"`
	Text         string        `json:"text"`
	CacheControl *cacheControl `json:"cache_control,omitempty"`
}

type cacheControl struct {
	Type string `json:"type"`
}

type outputConfig struct {
	Effort string `json:"effort"`
}

// apiRequest no manda thinking (el modelo piensa por defecto, adaptativo) ni temperature/top_p.
type apiRequest struct {
	Model        string        `json:"model"`
	MaxTokens    int           `json:"max_tokens"`
	System       []systemBlock `json:"system,omitempty"`
	Messages     []message     `json:"messages"`
	Tools        []toolDef     `json:"tools,omitempty"`
	OutputConfig *outputConfig `json:"output_config,omitempty"`
}

type apiResponse struct {
	Content    []json.RawMessage `json:"content"`
	StopReason string            `json:"stop_reason"`
	Usage      struct {
		InputTokens              int `json:"input_tokens"`
		OutputTokens             int `json:"output_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	} `json:"usage"`
}

func buildRequest(req llm.Request) (apiRequest, error) {
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 1024
	}
	out := apiRequest{Model: req.Model, MaxTokens: maxTokens, Messages: []message{}}
	if req.System != "" {
		// Orden de la caché: tools → system → messages. La marca en el último bloque del sistema
		// cachea herramientas y sistema juntos; un prefijo bajo el mínimo del modelo no se cachea y
		// no cuesta nada (cache_creation_input_tokens = 0).
		out.System = []systemBlock{{Type: "text", Text: req.System, CacheControl: &cacheControl{Type: "ephemeral"}}}
	}
	if req.Effort != "" {
		out.OutputConfig = &outputConfig{Effort: req.Effort}
	}
	for _, m := range req.Messages {
		if m.Role == "assistant" && len(m.Raw) > 0 {
			// Turno del asistente tal como llegó: los bloques de pensamiento (y su firma) vuelven
			// sin cambios, como pide la API en el bucle de herramientas.
			out.Messages = append(out.Messages, message{Role: m.Role, Content: m.Raw})
			continue
		}
		var blocks []block
		// tool_result debe ir primero en el mensaje de usuario.
		for _, tr := range m.ToolResults {
			blocks = append(blocks, block{Type: "tool_result", ToolUseID: tr.CallID, Content: tr.Content, IsError: tr.IsError})
		}
		for _, im := range m.Images {
			blocks = append(blocks, block{Type: "image", Source: &imageSource{
				Type: "base64", MediaType: im.MediaType, Data: base64.StdEncoding.EncodeToString(im.Data),
			}})
		}
		if m.Text != "" {
			blocks = append(blocks, block{Type: "text", Text: m.Text})
		}
		for _, tc := range m.ToolCalls {
			in := tc.Args
			if len(in) == 0 {
				in = json.RawMessage(`{}`)
			}
			blocks = append(blocks, block{Type: "tool_use", ID: tc.ID, Name: tc.Name, Input: in})
		}
		if len(blocks) == 0 {
			continue
		}
		content := make([]json.RawMessage, 0, len(blocks))
		for _, b := range blocks {
			raw, err := json.Marshal(b)
			if err != nil {
				return apiRequest{}, err
			}
			content = append(content, raw)
		}
		out.Messages = append(out.Messages, message{Role: m.Role, Content: content})
	}
	for _, t := range req.Tools {
		out.Tools = append(out.Tools, toolDef{Name: t.Name, Description: t.Description, InputSchema: t.Schema})
	}
	return out, nil
}

// encodeRequest codifica sin escapar <, > y & (los bloques devueltos conservan sus bytes).
func encodeRequest(req llm.Request) ([]byte, error) {
	ar, err := buildRequest(req)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(ar); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Complete hace un POST a /v1/messages. Sin reintentos propios: 5xx, 429, red y plazo
// devuelven llm.ErrUnavailable. Nunca registra la clave ni el contenido.
func (c *Client) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	body, err := encodeRequest(req)
	if err != nil {
		return llm.Response{}, fmt.Errorf("anthropic: codificar petición: %w", err)
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return llm.Response{}, fmt.Errorf("anthropic: crear petición: %w", err)
	}
	hr.Header.Set("x-api-key", c.apiKey)
	hr.Header.Set("anthropic-version", apiVersion)
	hr.Header.Set("content-type", "application/json")

	resp, err := c.http.Do(hr)
	if err != nil {
		// Los errores de url.Error no incluyen cabeceras; aun así no se envuelve el texto.
		return llm.Response{}, fmt.Errorf("%w: transporte", llm.ErrUnavailable)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes))
	if err != nil {
		return llm.Response{}, fmt.Errorf("%w: lectura", llm.ErrUnavailable)
	}
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
		return llm.Response{}, fmt.Errorf("%w: HTTP %d", llm.ErrUnavailable, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return llm.Response{}, fmt.Errorf("anthropic: HTTP %d", resp.StatusCode)
	}
	var ar apiResponse
	if err := json.Unmarshal(raw, &ar); err != nil {
		return llm.Response{}, errors.New("anthropic: respuesta ilegible")
	}
	out := llm.Response{StopReason: ar.StopReason, Raw: ar.Content, Usage: llm.Usage{
		InputTokens: ar.Usage.InputTokens, OutputTokens: ar.Usage.OutputTokens,
		CacheWriteTokens: ar.Usage.CacheCreationInputTokens, CacheReadTokens: ar.Usage.CacheReadInputTokens,
	}}
	var texts []string
	for _, raw := range ar.Content {
		// Solo se leen texto y tool_use; los demás bloques (pensamiento) siguen opacos en Raw.
		var b struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		}
		if err := json.Unmarshal(raw, &b); err != nil {
			return llm.Response{}, errors.New("anthropic: respuesta ilegible")
		}
		switch b.Type {
		case "text":
			texts = append(texts, b.Text)
		case "tool_use":
			out.ToolCalls = append(out.ToolCalls, llm.ToolCall{ID: b.ID, Name: b.Name, Args: b.Input})
		}
	}
	out.Text = strings.Join(texts, "")
	return out, nil
}
