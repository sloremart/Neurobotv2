// Package telnyx es el transporte hacia Telnyx Call Control (Voice API v2): marcar, comandos de la
// llamada, grabaciones y verificación de webhooks. No decide nada del negocio: eso es de internal/ivr.
// Diseño: docs/superpowers/specs/2026-12-02-ivr-telnyx-design.md.
package telnyx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrCallLimit indica que Telnyx rechazó la llamada por el límite de llamadas simultáneas de la cuenta (403 D1).
var ErrCallLimit = errors.New("telnyx: límite de llamadas simultáneas")

// APIError es una respuesta de error de Telnyx. Code es el primer errors[].code del cuerpo.
type APIError struct {
	Status int
	Code   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("telnyx: HTTP %d (code %q)", e.Status, e.Code)
}

// Is hace que un 403 D1 cuente como ErrCallLimit.
func (e *APIError) Is(target error) bool {
	return target == ErrCallLimit && e.Status == http.StatusForbidden && e.Code == "D1"
}

// Client habla con la API v2 de Telnyx.
type Client struct {
	baseURL string
	apiKey  string
	hc      *http.Client
}

// NewClient arma el cliente. hc nil = cliente con 15 s de plazo que no sigue redirecciones (un 3xx
// nunca lleva la llave a otro anfitrión).
func NewClient(baseURL, apiKey string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{
			Timeout:       15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	return &Client{baseURL: strings.TrimRight(baseURL, "/"), apiKey: apiKey, hc: hc}
}

// DialRequest son los datos de POST /v2/calls que usa el IVR.
type DialRequest struct {
	ConnectionID, To, From, ClientState, CommandID string
	TimeoutSecs, TimeLimitSecs                     int
	Record                                         bool
	// DetectMachine pide la detección avanzada de buzón (Premium AMD; se cobra por llamada).
	DetectMachine bool
}

// Dial crea la llamada saliente y devuelve su call_control_id.
func (c *Client) Dial(ctx context.Context, r DialRequest) (string, error) {
	body := map[string]interface{}{
		"connection_id": r.ConnectionID,
		"to":            r.To,
		"from":          r.From,
	}
	setIf(body, "client_state", r.ClientState)
	setIf(body, "command_id", r.CommandID)
	if r.TimeoutSecs > 0 {
		body["timeout_secs"] = r.TimeoutSecs
	}
	if r.TimeLimitSecs > 0 {
		body["time_limit_secs"] = r.TimeLimitSecs
	}
	if r.Record {
		body["record"] = "record-from-answer"
		body["record_format"] = "mp3"
		body["record_channels"] = "single"
	}
	if r.DetectMachine {
		body["answering_machine_detection"] = "premium"
		// El plazo cubre también la espera del tono; el veredicto llega apenas lo hay.
		body["answering_machine_detection_config"] = map[string]interface{}{"total_analysis_time_millis": 30000}
	}
	var out struct {
		Data struct {
			CallControlID string `json:"call_control_id"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodPost, "/v2/calls", body, &out); err != nil {
		return "", err
	}
	if out.Data.CallControlID == "" {
		return "", errors.New("telnyx: respuesta sin call_control_id")
	}
	return out.Data.CallControlID, nil
}

// GatherRequest es el texto que se habla mientras se espera UNA tecla. El bot decide qué hacer con
// cualquier tecla (valid_digits = todas), así no depende de cómo Telnyx trata una tecla inválida.
type GatherRequest struct {
	Payload, Voice, ClientState, CommandID string
	TimeoutMillis                          int
}

// GatherUsingSpeak habla el texto y recoge una tecla.
func (c *Client) GatherUsingSpeak(ctx context.Context, callControlID string, g GatherRequest) error {
	body := map[string]interface{}{
		"payload":           g.Payload,
		"voice":             g.Voice,
		"valid_digits":      "0123456789*#",
		"minimum_digits":    1,
		"maximum_digits":    1,
		"maximum_tries":     1,
		"timeout_millis":    g.TimeoutMillis,
		"terminating_digit": "",
	}
	setIf(body, "client_state", g.ClientState)
	setIf(body, "command_id", g.CommandID)
	return c.do(ctx, http.MethodPost, actionPath(callControlID, "gather_using_speak"), body, nil)
}

// Speak habla un texto (se encola tras lo que esté sonando).
func (c *Client) Speak(ctx context.Context, callControlID, payload, voice, clientState, commandID string) error {
	body := map[string]interface{}{"payload": payload, "voice": voice}
	setIf(body, "client_state", clientState)
	setIf(body, "command_id", commandID)
	return c.do(ctx, http.MethodPost, actionPath(callControlID, "speak"), body, nil)
}

// GatherStop corta la recolección en curso y lo que esté diciendo.
func (c *Client) GatherStop(ctx context.Context, callControlID, commandID string) error {
	body := map[string]interface{}{}
	setIf(body, "command_id", commandID)
	return c.do(ctx, http.MethodPost, actionPath(callControlID, "gather_stop"), body, nil)
}

// Hangup cuelga la llamada.
func (c *Client) Hangup(ctx context.Context, callControlID, commandID string) error {
	body := map[string]interface{}{}
	setIf(body, "command_id", commandID)
	return c.do(ctx, http.MethodPost, actionPath(callControlID, "hangup"), body, nil)
}

// Recording es lo que el IVR usa de una grabación de Telnyx.
type Recording struct {
	ID             string
	MP3URL         string
	DurationMillis int64
}

// GetRecording lee una grabación; su enlace de descarga es temporal: se pide justo antes de bajar.
func (c *Client) GetRecording(ctx context.Context, id string) (Recording, error) {
	var out struct {
		Data struct {
			ID             string `json:"id"`
			DurationMillis int64  `json:"duration_millis"`
			DownloadURLs   struct {
				MP3 string `json:"mp3"`
			} `json:"download_urls"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/v2/recordings/"+url.PathEscape(id), nil, &out); err != nil {
		return Recording{}, err
	}
	return Recording{ID: out.Data.ID, MP3URL: out.Data.DownloadURLs.MP3, DurationMillis: out.Data.DurationMillis}, nil
}

// DeleteRecording borra para siempre la grabación en Telnyx.
func (c *Client) DeleteRecording(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v2/recordings/"+url.PathEscape(id), nil, nil)
}

// Download baja el audio de un enlace firmado (S3) a w, sin la llave de API, solo por https y con tope.
func (c *Client) Download(ctx context.Context, rawURL string, maxBytes int64, w io.Writer) (int64, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return 0, fmt.Errorf("telnyx: enlace de descarga no válido")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, &APIError{Status: resp.StatusCode}
	}
	n, err := io.Copy(w, io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return n, err
	}
	if n > maxBytes {
		return n, fmt.Errorf("telnyx: la grabación pasa el tope de %d bytes", maxBytes)
	}
	return n, nil
}

func actionPath(callControlID, action string) string {
	return "/v2/calls/" + url.PathEscape(callControlID) + "/actions/" + action
}

func setIf(m map[string]interface{}, key, value string) {
	if value != "" {
		m[key] = value
	}
}

// do manda la petición; ante 5xx o error de transporte reintenta UNA vez de inmediato con el mismo
// cuerpo (y por tanto el mismo command_id, que Telnyx deduplica). Un 4xx no se reintenta.
func (c *Client) do(ctx context.Context, method, path string, body, out interface{}) error {
	var payload []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = b
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		retry, err := c.once(ctx, method, path, payload, out)
		if err == nil {
			return nil
		}
		lastErr = err
		if !retry || ctx.Err() != nil {
			break
		}
	}
	return lastErr
}

func (c *Client) once(ctx context.Context, method, path string, payload []byte, out interface{}) (retry bool, err error) {
	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rd)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return true, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 500 {
		return true, &APIError{Status: resp.StatusCode, Code: firstErrorCode(raw)}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, &APIError{Status: resp.StatusCode, Code: firstErrorCode(raw)}
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return false, fmt.Errorf("telnyx: respuesta ilegible: %w", err)
		}
	}
	return false, nil
}

func firstErrorCode(raw []byte) string {
	var e struct {
		Errors []struct {
			Code string `json:"code"`
		} `json:"errors"`
	}
	if json.Unmarshal(raw, &e) == nil && len(e.Errors) > 0 {
		return e.Errors[0].Code
	}
	return ""
}
