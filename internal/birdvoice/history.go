package birdvoice

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Historial: lo que Bird guarda de las llamadas ya hechas, para las métricas. Nada de esto lo usa el motor.

const (
	historyPages = 400                    // tope de páginas por lectura (30 días son unas 130)
	historyPause = 200 * time.Millisecond // entre páginas: el historial no le quita cupo a la atención
)

// Recording es una grabación de Bird. URL solo viene al pedirla por su id y vence a los minutos.
type Recording struct {
	ID        string    `json:"id"`
	CallID    string    `json:"sourceId"`
	ChannelID string    `json:"channelId"`
	Status    string    `json:"status"` // available | failed
	Duration  int       `json:"duration"`
	CreatedAt time.Time `json:"createdAt"`
	URL       string    `json:"url"`
}

// listSince recorre un listado de Bird, de lo más nuevo a lo más viejo, hasta pasar since. Incompleto = error: una
// lectura a medias haría pasar por cierto lo que falta.
func listSince[T any](ctx context.Context, c *Client, op, path string, since time.Time, at func(T) time.Time) ([]T, error) {
	var all []T
	token := ""
	for page := 0; page < historyPages; page++ {
		if page > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(historyPause):
			}
		}
		var out struct {
			Results       []T    `json:"results"`
			NextPageToken string `json:"nextPageToken"`
		}
		p := path
		if token != "" {
			p += "&pageToken=" + url.QueryEscape(token)
		}
		if err := c.do(ctx, op, http.MethodGet, p, nil, &out); err != nil {
			return nil, err
		}
		for _, r := range out.Results {
			if !at(r).Before(since) {
				all = append(all, r)
			}
		}
		token = out.NextPageToken
		if token == "" || len(out.Results) == 0 || at(out.Results[len(out.Results)-1]).Before(since) {
			return all, nil
		}
	}
	return nil, fmt.Errorf("bird voice: %s: más de %d páginas", op, historyPages)
}

// CallsSince da todas las patas de un canal desde since.
func (c *Client) CallsSince(ctx context.Context, channelID string, since time.Time) ([]Call, error) {
	return listSince(ctx, c, "calls since", "channels/"+url.PathEscape(channelID)+"/calls?limit=100", since,
		func(k Call) time.Time { return k.CreatedAt })
}

// ConferencesSince da las conferencias de la cuenta desde since, con sus participantes aunque ya terminaran.
func (c *Client) ConferencesSince(ctx context.Context, since time.Time) ([]Conference, error) {
	return listSince(ctx, c, "conferences since", "conferences?limit=100", since,
		func(k Conference) time.Time { return k.CreatedAt })
}

// RecordingsSince da las grabaciones de la cuenta desde since.
func (c *Client) RecordingsSince(ctx context.Context, since time.Time) ([]Recording, error) {
	return listSince(ctx, c, "recordings since", "recordings?limit=100", since,
		func(r Recording) time.Time { return r.CreatedAt })
}

// DownloadRecording baja el audio a w, como mucho maxBytes.
func (c *Client) DownloadRecording(ctx context.Context, id string, maxBytes int64, w io.Writer) (int64, error) {
	var rec Recording
	if err := c.do(ctx, "get recording", http.MethodGet, "recordings/"+url.PathEscape(id), nil, &rec); err != nil {
		return 0, err
	}
	if !strings.HasPrefix(rec.URL, "https://") && !strings.HasPrefix(c.base, "http://127.0.0.1") {
		return 0, errors.New("bird voice: grabación sin enlace")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rec.URL, nil)
	if err != nil {
		return 0, errors.New("bird voice: enlace de grabación ilegible")
	}
	resp, err := c.files.Do(req) // sin la clave de Bird: el enlace ya viene firmado
	if err != nil {
		return 0, errors.New("bird voice: descarga de grabación cortada") // el error trae el enlace firmado
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, &StatusError{Op: "download recording", Code: resp.StatusCode}
	}
	n, err := io.Copy(w, io.LimitReader(resp.Body, maxBytes+1))
	switch {
	case err != nil:
		return n, errors.New("bird voice: descarga de grabación cortada")
	case n > maxBytes:
		return n, fmt.Errorf("bird voice: grabación de más de %d bytes", maxBytes)
	case n == 0:
		return 0, errors.New("bird voice: grabación vacía")
	}
	return n, nil
}
