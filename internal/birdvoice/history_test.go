package birdvoice

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClient_CallsSincePagesUntilTheDate(t *testing.T) {
	since := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	var pages []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := r.URL.Query().Get("pageToken")
		pages = append(pages, tok)
		switch tok {
		case "":
			_, _ = fmt.Fprint(w, `{"results":[{"id":"c3","createdAt":"2026-12-14T10:00:00Z","parentId":"p","price":{"amount":"0.01","currencyCode":"EUR"}}],"nextPageToken":"a b"}`)
		case "a b":
			_, _ = fmt.Fprint(w, `{"results":[{"id":"c2","createdAt":"2026-12-14T09:00:00Z"},{"id":"c1","createdAt":"2026-12-14T07:00:00Z"}],"nextPageToken":"z"}`)
		default:
			t.Errorf("siguió leyendo lo viejo: %q", tok)
		}
	}))
	defer srv.Close()
	var sw Sweep
	calls, err := NewClient(srv.URL, "ws", "k", "", "").CallsSince(context.Background(), "ch", since, &sw)
	if err != nil || len(calls) != 2 || calls[0].ParentID != "p" || calls[0].Price.Amount != "0.01" || len(pages) != 2 || !sw.Done {
		t.Errorf("%+v %v %q %+v", calls, err, pages, sw)
	}
}

func TestClient_DownloadRecording(t *testing.T) {
	var srv *httptest.Server
	audio := strings.Repeat("x", 100)
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/workspaces/ws/recordings/r1":
			_, _ = fmt.Fprintf(w, `{"id":"r1","url":"%s/s3?X-Amz-Signature=secreta"}`, srv.URL)
		case "/s3":
			if r.Header.Get("Authorization") != "" {
				t.Error("la clave de Bird salió hacia el almacenamiento")
			}
			_, _ = fmt.Fprint(w, audio)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c, ctx := NewClient(srv.URL, "ws", "k", "", ""), context.Background()
	var b bytes.Buffer
	if n, err := c.DownloadRecording(ctx, "r1", 100, &b); err != nil || n != 100 || b.String() != audio {
		t.Errorf("%d %v", n, err)
	}
	if _, err := c.DownloadRecording(ctx, "r1", 99, &b); err == nil {
		t.Error("un audio cortado pasaría por completo")
	}
	audio = ""
	if _, err := c.DownloadRecording(ctx, "r1", 99, &b); err == nil {
		t.Error("un audio vacío pasaría por completo")
	}
	if _, err := c.DownloadRecording(ctx, "otro", 99, &b); err == nil || strings.Contains(err.Error(), "secreta") {
		t.Errorf("%v", err)
	}
}

// Un 429 corta la lectura sin perder lo leído: devuelve lo que alcanzó y la lectura se retoma en la página siguiente,
// sin repetir las anteriores ni insistir (la clave es la misma de la atención en vivo).
func TestClient_SweepStopsOnRateLimitAndResumes(t *testing.T) {
	since := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	var pages []string
	limited := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := r.URL.Query().Get("pageToken")
		pages = append(pages, tok)
		switch {
		case tok == "":
			_, _ = fmt.Fprint(w, `{"results":[{"id":"c3","createdAt":"2026-12-14T10:00:00Z"}],"nextPageToken":"p2"}`)
		case tok == "p2" && limited:
			limited = false
			w.WriteHeader(http.StatusTooManyRequests)
		case tok == "p2":
			_, _ = fmt.Fprint(w, `{"results":[{"id":"c2","createdAt":"2026-12-14T09:00:00Z"}]}`)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "ws", "k", "", "")
	sw := Sweep{}
	got, err := c.CallsSince(context.Background(), "ch", since, &sw)
	if !IsRateLimited(err) || len(got) != 1 || got[0].ID != "c3" || sw.Done || sw.Token != "p2" {
		t.Fatalf("primera: %+v %v %+v", got, err, sw)
	}
	more, err := c.CallsSince(context.Background(), "ch", since, &sw)
	if err != nil || len(more) != 1 || more[0].ID != "c2" || !sw.Done || strings.Join(pages, ",") != ",p2,p2" {
		t.Errorf("retomada: %+v %v %+v %q", more, err, sw, pages)
	}
}

// Poniéndose al día (Wait) espera antes de CADA página, también la primera de una lectura retomada.
func TestClient_SweepWaitsBeforeEveryPage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"results":[]}`)
	}))
	defer srv.Close()
	sw := Sweep{Wait: 50 * time.Millisecond}
	start := time.Now()
	if _, err := NewClient(srv.URL, "ws", "k", "", "").RecordingsSince(context.Background(), time.Now(), &sw); err != nil || !sw.Done {
		t.Fatal(err)
	}
	if time.Since(start) < sw.Wait {
		t.Error("la primera página salió sin esperar")
	}
}

// El cliente lee el cupo que Bird informa (RateLimit, RateLimit-Policy; Retry-After en un 429): con poco cupo
// quien hace trabajo de fondo debe parar. El cupo es de la organización, compartido con la atención en vivo.
func TestClient_RateLow(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
		code    int
		low     bool
	}{
		{"sin cabeceras", nil, 200, false},
		{"holgado", map[string]string{"RateLimit": "r=50;t=10", "RateLimit-Policy": `"default";q=100;w=60`}, 200, false},
		{"20 % o menos", map[string]string{"RateLimit": `"default";r=20;t=10`, "RateLimit-Policy": `"default";q=100;w=60`}, 200, true},
		{"sin política, r ≤ 5", map[string]string{"RateLimit": "r=5;t=3"}, 200, true},
		{"429 con Retry-After", map[string]string{"Retry-After": "30"}, 429, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.code)
				_, _ = fmt.Fprint(w, `{"results":[]}`)
			}))
			defer srv.Close()
			c := NewClient(srv.URL, "ws", "k", "", "")
			_, _ = c.RecordingsSince(context.Background(), time.Now(), &Sweep{})
			if c.RateLow() != tc.low {
				t.Errorf("RateLow=%v", c.RateLow())
			}
		})
	}
}
