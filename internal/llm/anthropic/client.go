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
	apiVersion     = "2023-06-01"
	maxRespBytes   = 4 << 20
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

type message struct {
	Role    string  `json:"role"`
	Content []block `json:"content"`
}

type toolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type apiRequest struct {
	Model     string    `json:"model"`
	MaxTokens int       `json:"max_tokens"`
	System    string    `json:"system,omitempty"`
	Messages  []message `json:"messages"`
	Tools     []toolDef `json:"tools,omitempty"`
}

type apiResponse struct {
	Content    []block `json:"content"`
	StopReason string  `json:"stop_reason"`
	Usage      struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

func buildRequest(req llm.Request) apiRequest {
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 1024
	}
	out := apiRequest{Model: req.Model, MaxTokens: maxTokens, System: req.System, Messages: []message{}}
	for _, m := range req.Messages {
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
		out.Messages = append(out.Messages, message{Role: m.Role, Content: blocks})
	}
	for _, t := range req.Tools {
		out.Tools = append(out.Tools, toolDef{Name: t.Name, Description: t.Description, InputSchema: t.Schema})
	}
	return out
}

// Complete hace un POST a /v1/messages. Sin reintentos propios: 5xx, 429, red y plazo
// devuelven llm.ErrUnavailable. Nunca registra la clave ni el contenido.
func (c *Client) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	body, err := json.Marshal(buildRequest(req))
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
	out := llm.Response{StopReason: ar.StopReason, Usage: llm.Usage{InputTokens: ar.Usage.InputTokens, OutputTokens: ar.Usage.OutputTokens}}
	var texts []string
	for _, b := range ar.Content {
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
