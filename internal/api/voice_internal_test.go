package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestVoiceRecordingHandler(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.mp3")
	if err := os.WriteFile(path, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /r/{recording_id}", VoiceRecordingHandler(func(_ context.Context, id string) (string, error) {
		switch id {
		case "r1":
			return path, nil
		case "roto":
			return "", errors.New("bd")
		}
		return "", nil
	}))
	get := func(id, rng string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/r/"+id, nil)
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	if w := get("r1", ""); w.Code != 200 || w.Header().Get("Content-Type") != "audio/mpeg" || w.Body.Len() != 10 {
		t.Errorf("%d %s", w.Code, w.Header())
	}
	if w := get("r1", "bytes=2-4"); w.Code != http.StatusPartialContent || w.Body.String() != "234" {
		t.Errorf("adelantar el audio: %d %q", w.Code, w.Body)
	}
	if a, b := get("x", "").Code, get("roto", "").Code; a != 404 || b != 500 {
		t.Errorf("%d %d", a, b)
	}
}
