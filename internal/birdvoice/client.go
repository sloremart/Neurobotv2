// Package birdvoice atiende las llamadas ENTRANTES de Bird Voice sin el flujo de Bird (que se cobra por
// llamada): el bot contesta, lleva la fila por orden de llegada y le pide a Bird que haga timbrar la cola
// de asesores. Spec: docs/superpowers/specs/2026-12-14-voz-bird-sin-flujo-design.md.
package birdvoice

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Call es una llamada (pata) de un canal de voz.
type Call struct {
	ID        string     `json:"id"`
	Type      string     `json:"type"`      // pstn (paciente) | webrtc (asesor)
	Direction string     `json:"direction"` // incoming | outgoing
	Status    string     `json:"status"`
	From      string     `json:"from"` // el teléfono de quien llama: nunca a un log
	To        string     `json:"to"`
	CreatedAt time.Time  `json:"createdAt"`
	RingingAt *time.Time `json:"ringingAt"`
	EndedAt   *time.Time `json:"endedAt"`
	// AnsweredAt, ParentID y Price solo las usan las métricas. ParentID: en una saliente, la pata del asesor.
	AnsweredAt *time.Time `json:"answeredAt"`
	ParentID   string     `json:"parentId"`
	Price      struct {
		Amount   string `json:"amount"`
		Currency string `json:"currencyCode"`
	} `json:"price"`
	CallFlow json.RawMessage `json:"callFlow"`
	// HangupSource: "caller" = colgó el paciente; "api" = la colgó una orden (Hangup u Offer).
	HangupSource string `json:"hangupSource"`
}

// HasCallFlow dice si alguien (el flujo de Bird o este bot) ya le dio órdenes a la llamada.
func (c Call) HasCallFlow() bool {
	s := strings.TrimSpace(string(c.CallFlow))
	return s != "" && s != "null" && s != "{}"
}

// Participant es una pata dentro de la conferencia.
type Participant struct {
	ID         string `json:"id"`
	Type       string `json:"type"` // contact | agent
	Status     string `json:"status"`
	Identifier struct {
		Agent struct {
			ID string `json:"id"`
		} `json:"agent"`
	} `json:"identifier"`
}

// Conference agrupa al paciente y a los asesores de una llamada. Su id es también el del feed item.
type Conference struct {
	ID           string          `json:"id"`
	ChannelID    string          `json:"channelId"`
	Status       string          `json:"status"`
	Connected    bool            `json:"connected"`
	FlowRun      json.RawMessage `json:"flowRun"`
	Participants []Participant   `json:"participants"`
	CreatedAt    time.Time       `json:"createdAt"`
	WaitingMusic string          `json:"waitingMusic"` // ya puesta: sigue sola tras cada mensaje
}

// agentOnIt dice si un asesor tiene una pata abierta (hablando o timbrando).
func (c Conference) agentOnIt() bool {
	for _, p := range c.Participants {
		if p.Type == "agent" && p.Status != "ended" {
			return true
		}
	}
	return false
}

// ByFlow dice si la llamada la atiende el flujo de Bird.
func (c Conference) ByFlow() bool {
	s := strings.TrimSpace(string(c.FlowRun))
	return s != "" && s != "null" && s != "{}"
}

// Agent es un asesor de Bird y su estado.
type Agent struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Emails []string `json:"userEmails"`

	Availability Availability `json:"availability"`
}

// Availability es el estado de un asesor: el de ahora y el último que él eligió.
type Availability struct {
	Status          string    `json:"status"`   // active | away | out-of-office (el de ahora)
	Activity        string    `json:"activity"` // available | in-call | not-available
	LastActivitySet string    `json:"lastActivitySet"`
	LastStatusSet   string    `json:"lastStatusSet"` // active | away | out-of-office
	UpdatedAt       time.Time `json:"updatedAt"`
}

// API es lo que el motor necesita de Bird (Client; en las pruebas, un doble).
type API interface {
	Answer(ctx context.Context, channelID, callID string) error
	Hangup(ctx context.Context, channelID, callID string) error
	Offer(ctx context.Context, channelID, callID, text, accepted string, keyWait time.Duration) error
	GetCall(ctx context.Context, channelID, callID string) (Call, error)
	ListCalls(ctx context.Context, channelID string) ([]Call, error)
	ListConferences(ctx context.Context) ([]Conference, error)
	GetConference(ctx context.Context, id string) (Conference, error)
	Say(ctx context.Context, conferenceID, text string) error
	Music(ctx context.Context, conferenceID string) error
	HangupConference(ctx context.Context, conferenceID string) error
	RingQueue(ctx context.Context, channelID, conferenceID string, ringFor time.Duration) error
	ListAgents(ctx context.Context) ([]Agent, error)
	GetAvailability(ctx context.Context, agentID string) (Availability, error)
	SetAvailability(ctx context.Context, agentID, status, activity string) error
}

// StatusError es una respuesta 4xx/5xx de Bird. Sin el cuerpo: puede traer el teléfono del paciente.
type StatusError struct {
	Op   string
	Code int
}

func (e *StatusError) Error() string { return fmt.Sprintf("bird voice: %s: status %d", e.Op, e.Code) }

// Client habla con la API de voz de Bird (workspaces/{ws}/…).
type Client struct {
	http    *http.Client
	files   *http.Client // audios: tardan más que una orden
	base    string
	key     string
	queueID string
	hoursID string

	rate rateGauge
}

// rateGauge guarda el cupo que Bird informa en cada respuesta. El cupo es de la organización (todas sus claves),
// compartido con la atención en vivo: el trabajo de fondo lo mira para no gastarlo (RateLow).
type rateGauge struct {
	mu       sync.Mutex
	low      bool      // la última respuesta dejó poco cupo
	lowUntil time.Time // un 429 pidió esperar hasta aquí (Retry-After)
}

// rateLowShare: poco cupo es lo que queda ≤ 1/5 del de la política; sin política, ≤ rateLowLeft peticiones.
const (
	rateLowShare     = 5
	rateLowLeft      = 5
	rateDefaultRetry = time.Minute // un 429 sin Retry-After legible
)

// RateLow dice si Bird informó poco cupo (o pidió esperar tras un 429): el trabajo de fondo debe parar.
func (c *Client) RateLow() bool {
	c.rate.mu.Lock()
	defer c.rate.mu.Unlock()
	return c.rate.low || time.Now().Before(c.rate.lowUntil)
}

// noteRate lee RateLimit (r = lo que queda), RateLimit-Policy (q = el cupo) y, en un 429, Retry-After.
func (c *Client) noteRate(resp *http.Response) {
	c.rate.mu.Lock()
	defer c.rate.mu.Unlock()
	if resp.StatusCode == http.StatusTooManyRequests {
		wait := rateDefaultRetry
		if sec, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && sec >= 0 {
			wait = time.Duration(sec) * time.Second
		}
		c.rate.lowUntil = time.Now().Add(wait)
	}
	left, ok := rateParam(resp.Header.Get("RateLimit"), "r")
	if !ok {
		return
	}
	if quota, ok := rateParam(resp.Header.Get("RateLimit-Policy"), "q"); ok && quota > 0 {
		c.rate.low = left*rateLowShare <= quota
	} else {
		c.rate.low = left <= rateLowLeft
	}
}

// rateParam saca key=<entero> de una cabecera de cupo («"default";r=20;t=10»).
func rateParam(header, key string) (int, bool) {
	for _, part := range strings.FieldsFunc(header, func(r rune) bool { return r == ';' || r == ',' }) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(part), key+"="); ok {
			n, err := strconv.Atoi(v)
			return n, err == nil
		}
	}
	return 0, false
}

// NewClient arma el cliente; baseURL sin /workspaces (https://api.bird.com).
func NewClient(baseURL, workspaceID, accessKey, queueID, hoursID string) *Client {
	return &Client{
		http:    &http.Client{Timeout: 10 * time.Second},
		files:   &http.Client{Timeout: 2 * time.Minute},
		base:    strings.TrimRight(baseURL, "/") + "/workspaces/" + url.PathEscape(workspaceID) + "/",
		key:     accessKey,
		queueID: queueID,
		hoursID: hoursID,
	}
}

func (c *Client) do(ctx context.Context, op, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("bird voice: %s: %w", op, err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return fmt.Errorf("bird voice: %s: %w", op, err)
	}
	req.Header.Set("Authorization", "AccessKey "+c.key)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("bird voice: %s: %w", op, err)
	}
	defer func() { _ = resp.Body.Close() }()
	c.noteRate(resp)
	if resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return &StatusError{Op: op, Code: resp.StatusCode}
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out); err != nil {
		return fmt.Errorf("bird voice: %s: respuesta ilegible: %w", op, err)
	}
	return nil
}

func callPath(channelID, callID string) string {
	return "channels/" + url.PathEscape(channelID) + "/calls/" + url.PathEscape(callID)
}

// Answer contesta la llamada.
func (c *Client) Answer(ctx context.Context, channelID, callID string) error {
	return c.do(ctx, "answer", http.MethodPost, callPath(channelID, callID)+"/answer", struct{}{}, nil)
}

// Hangup cuelga la pata del paciente.
func (c *Client) Hangup(ctx context.Context, channelID, callID string) error {
	return c.do(ctx, "hangup", http.MethodPost, callPath(channelID, callID)+"/hangup", struct{}{}, nil)
}

// Offer dice text y espera la tecla 1 durante keyWait; si la oprimen, Bird dice accepted y cuelga. Bird no
// informa la tecla: se sabe porque la llamada termina con HangupSource "api" sin que el bot la haya colgado.
// Otra tecla o ninguna no cambia nada: la llamada sigue en la fila.
func (c *Client) Offer(ctx context.Context, channelID, callID, text, accepted string, keyWait time.Duration) error {
	say := func(t string) map[string]string {
		return map[string]string{"locale": "es-MX", "voice": "female", "text": t}
	}
	pressed := []map[string]string{{"variable": "keys", "operator": "eq", "value": "1"}}
	in := map[string]any{"callFlow": []map[string]any{
		{"command": "gather", "options": map[string]any{
			"input": "dtmf", "maxNumKeys": 1, "timeout": int(keyWait.Seconds()), "retries": 1, "say": say(text), // con 0 Bird no dice el texto
		}},
		{"command": "say", "options": say(accepted), "conditions": pressed},
		{"command": "hangup", "conditions": pressed}, // sin options: Bird lo rechaza
	}}
	return c.do(ctx, "offer", http.MethodPatch, callPath(channelID, callID), in, nil)
}

// GetCall lee una llamada.
func (c *Client) GetCall(ctx context.Context, channelID, callID string) (Call, error) {
	var out Call
	err := c.do(ctx, "get call", http.MethodGet, callPath(channelID, callID), nil, &out)
	return out, err
}

// ListCalls da las llamadas recientes del canal, de la más nueva a la más vieja: las 100 últimas y, si todas
// son de hace poco, más páginas (cada timbre crea una pata por asesor y taparía a quien sigue esperando).
func (c *Client) ListCalls(ctx context.Context, channelID string) ([]Call, error) {
	const maxPages, window = 5, 15 * time.Minute
	var all []Call
	token := ""
	for page := 0; page < maxPages; page++ {
		var out struct {
			Results       []Call `json:"results"`
			NextPageToken string `json:"nextPageToken"`
		}
		path := "channels/" + url.PathEscape(channelID) + "/calls?limit=100"
		if token != "" {
			path += "&pageToken=" + url.QueryEscape(token)
		}
		if err := c.do(ctx, "list calls", http.MethodGet, path, nil, &out); err != nil {
			return all, err
		}
		all = append(all, out.Results...)
		token = out.NextPageToken
		if token == "" || len(out.Results) == 0 || time.Since(out.Results[len(out.Results)-1].CreatedAt) > window {
			break
		}
	}
	return all, nil
}

// conferencesPage es el máximo de conferencias por consulta.
const conferencesPage = 100

// ListConferences da las conferencias más recientes de la cuenta (todos los canales).
func (c *Client) ListConferences(ctx context.Context) ([]Conference, error) {
	var out struct {
		Results []Conference `json:"results"`
	}
	err := c.do(ctx, "list conferences", http.MethodGet, "conferences?limit="+strconv.Itoa(conferencesPage), nil, &out)
	return out.Results, err
}

// GetConference lee una conferencia.
func (c *Client) GetConference(ctx context.Context, id string) (Conference, error) {
	var out Conference
	err := c.do(ctx, "get conference", http.MethodGet, "conferences/"+url.PathEscape(id), nil, &out)
	return out, err
}

// Say dice un texto en la conferencia.
func (c *Client) Say(ctx context.Context, conferenceID, text string) error {
	in := map[string]any{"say": map[string]string{"locale": "es-MX", "voice": "female", "text": text}}
	return c.do(ctx, "say", http.MethodPost, "conferences/"+url.PathEscape(conferenceID)+"/audio-message", in, nil)
}

// Music pone la música de espera.
func (c *Client) Music(ctx context.Context, conferenceID string) error {
	in := map[string]string{"waitingMusic": "music:default"}
	return c.do(ctx, "music", http.MethodPost, "conferences/"+url.PathEscape(conferenceID)+"/waiting-music", in, nil)
}

// HangupConference termina la conferencia entera.
func (c *Client) HangupConference(ctx context.Context, conferenceID string) error {
	return c.do(ctx, "hangup conference", http.MethodPost, "conferences/"+url.PathEscape(conferenceID)+"/hangup", struct{}{}, nil)
}

// RingQueue hace timbrar a la vez a todos los asesores libres de la cola.
func (c *Client) RingQueue(ctx context.Context, channelID, conferenceID string, ringFor time.Duration) error {
	secs := int(ringFor.Seconds())
	in := map[string]any{"queue": map[string]any{"queueId": c.queueID, "ringFor": secs, "ringPerAgent": secs, "rule": "simultaneous"}}
	path := "feeds/" + url.PathEscape("channel:"+channelID) + "/items/" + url.PathEscape(conferenceID) + "/call-routes"
	return c.do(ctx, "ring queue", http.MethodPost, path, in, nil)
}

// ListAgents da los asesores con su estado.
func (c *Client) ListAgents(ctx context.Context) ([]Agent, error) {
	var out struct {
		Results []Agent `json:"results"`
	}
	err := c.do(ctx, "list agents", http.MethodGet, "agents?limit=100", nil, &out)
	return out.Results, err
}

// GetAvailability lee el estado de un asesor.
func (c *Client) GetAvailability(ctx context.Context, agentID string) (Availability, error) {
	var out Availability
	err := c.do(ctx, "get availability", http.MethodGet, "agents/"+url.PathEscape(agentID)+"/availability", nil, &out)
	return out, err
}

// SetAvailability cambia el estado de un asesor.
func (c *Client) SetAvailability(ctx context.Context, agentID, status, activity string) error {
	in := map[string]string{"status": status, "activity": activity}
	return c.do(ctx, "set availability", http.MethodPatch, "agents/"+url.PathEscape(agentID)+"/availability", in, nil)
}

// BusinessHours lee el horario de atención que usa el flujo de Bird.
func (c *Client) BusinessHours(ctx context.Context) (Hours, error) {
	var out Hours
	err := c.do(ctx, "business hours", http.MethodGet, "business-hours/"+url.PathEscape(c.hoursID), nil, &out)
	return out, err
}
