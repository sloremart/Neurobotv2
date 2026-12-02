package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	localrepo "github.com/neuro-bot/neuro-bot/internal/repository/local"
)

// IVR por Telnyx: la constancia de las llamadas y sus grabaciones se consulta por la API interna.

type fakeIVRCalls struct {
	calls []localrepo.CallRecord
	days  []localrepo.CallDaySummary
}

func (f fakeIVRCalls) ListCalls(context.Context, time.Time, time.Time, string, string, int) ([]localrepo.CallRecord, error) {
	return f.calls, nil
}

func (f fakeIVRCalls) DailySummary(context.Context, time.Time, time.Time) ([]localrepo.CallDaySummary, error) {
	return f.days, nil
}

type fakeIVRRecs struct {
	local string
	row   *localrepo.IVRRecording
	fresh string
}

func (f fakeIVRRecs) LocalFile(context.Context, string) (string, bool, error) {
	return f.local, f.local != "", nil
}

func (f fakeIVRRecs) Recording(context.Context, string) (*localrepo.IVRRecording, error) {
	return f.row, nil
}

func (f fakeIVRRecs) FreshURL(context.Context, string) (string, error) { return f.fresh, nil }

func TestIVRCalls_RangeAndMask(t *testing.T) {
	h := NewIVRHandler(fakeIVRCalls{calls: []localrepo.CallRecord{{CallID: "v3:a", Phone: "+573001234567", Result: "confirmed"}}}, fakeIVRRecs{})

	rec := httptest.NewRecorder()
	h.HandleCalls(rec, httptest.NewRequest(http.MethodGet, "/api/internal/ivr/calls?from=2026-01-01&to=2026-04-04", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("93 días: status %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.HandleCalls(rec, httptest.NewRequest(http.MethodGet, "/api/internal/ivr/calls?from=2026-12-01&to=2026-12-02", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "3001234567") {
		t.Fatalf("el teléfono sale enmascarado: %s", rec.Body.String())
	}
	var body struct {
		Calls []map[string]interface{} `json:"calls"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Calls) != 1 || body.Calls[0]["result"] != "confirmed" {
		t.Fatalf("cuerpo: %s %v", rec.Body.String(), err)
	}

	rec = httptest.NewRecorder()
	h.HandleSummary(rec, httptest.NewRequest(http.MethodGet, "/api/internal/ivr/calls/summary?from=2026-12-01&to=2026-12-02", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("summary: %d", rec.Code)
	}
}

func TestIVRRecording_ServesLocalOr302Or404(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rec.mp3")
	if err := os.WriteFile(path, []byte("ID3audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	serve := func(h *IVRHandler) *httptest.ResponseRecorder {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/internal/ivr/recordings/{call_id}", h.HandleRecording)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/internal/ivr/recordings/v3:abc", nil))
		return rec
	}

	rec := serve(NewIVRHandler(fakeIVRCalls{}, fakeIVRRecs{local: path}))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "audio/mpeg" || rec.Body.String() != "ID3audio" {
		t.Fatalf("local: %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}

	rec = serve(NewIVRHandler(fakeIVRCalls{}, fakeIVRRecs{row: &localrepo.IVRRecording{TelnyxRecordingID: "rec-1"}, fresh: "https://s3.example/rec.mp3"}))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "https://s3.example/rec.mp3" {
		t.Fatalf("Telnyx: %d %q", rec.Code, rec.Header().Get("Location"))
	}

	deleted := time.Now()
	rec = serve(NewIVRHandler(fakeIVRCalls{}, fakeIVRRecs{row: &localrepo.IVRRecording{TelnyxRecordingID: "rec-1", TelnyxDeletedAt: &deleted}}))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("borrada en los dos lados: %d", rec.Code)
	}
	rec = serve(NewIVRHandler(fakeIVRCalls{}, fakeIVRRecs{}))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("sin grabación: %d", rec.Code)
	}
}
