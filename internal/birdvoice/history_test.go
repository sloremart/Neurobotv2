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
	calls, err := NewClient(srv.URL, "ws", "k", "", "").CallsSince(context.Background(), "ch", since)
	if err != nil || len(calls) != 2 || calls[0].ParentID != "p" || calls[0].Price.Amount != "0.01" || len(pages) != 2 {
		t.Errorf("%+v %v %q", calls, err, pages)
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
