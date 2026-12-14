package api

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/telnyx"
)

type fakeTelnyxEngine struct {
	mu  sync.Mutex
	evs []telnyx.Event
}

func (f *fakeTelnyxEngine) HandleEvent(ev telnyx.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.evs = append(f.evs, ev)
}

func (f *fakeTelnyxEngine) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.evs)
}

func telnyxRequest(t *testing.T, priv ed25519.PrivateKey, body []byte, ts time.Time) *http.Request {
	t.Helper()
	stamp := strconv.FormatInt(ts.Unix(), 10)
	sig := ed25519.Sign(priv, append([]byte(stamp+"|"), body...))
	r := httptest.NewRequest(http.MethodPost, "/api/webhooks/telnyx/voice", bytes.NewReader(body))
	r.Header.Set("telnyx-signature-ed25519", base64.StdEncoding.EncodeToString(sig))
	r.Header.Set("telnyx-timestamp", stamp)
	return r
}

// IVR por Telnyx: el webhook de la llamada solo acepta eventos firmados por la cuenta.
func TestTelnyxHandler_ValidSignature(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Unix(1_800_000_000, 0)
	eng := &fakeTelnyxEngine{}
	h := NewTelnyxHandler(base64.StdEncoding.EncodeToString(pub), eng, func() time.Time { return now })

	body := []byte(`{"data":{"event_type":"call.answered","id":"e1","payload":{"call_control_id":"v3:abc"}}}`)
	rec := httptest.NewRecorder()
	h.HandleVoice(rec, telnyxRequest(t, priv, body, now))
	if rec.Code != http.StatusOK || eng.count() != 1 || eng.evs[0].CallControlID != "v3:abc" {
		t.Fatalf("status=%d eventos=%d", rec.Code, eng.count())
	}

	// JSON roto con firma válida: 200 (que Telnyx no reintente) y nada al motor.
	rec = httptest.NewRecorder()
	h.HandleVoice(rec, telnyxRequest(t, priv, []byte(`{roto`), now))
	if rec.Code != http.StatusOK || eng.count() != 1 {
		t.Fatalf("JSON roto: status=%d eventos=%d", rec.Code, eng.count())
	}
}

func TestTelnyxHandler_BadOrStaleSignature(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Unix(1_800_000_000, 0)
	eng := &fakeTelnyxEngine{}
	h := NewTelnyxHandler(base64.StdEncoding.EncodeToString(pub), eng, func() time.Time { return now })
	body := []byte(`{"data":{"event_type":"call.answered","id":"e1","payload":{"call_control_id":"v3:abc"}}}`)

	for name, r := range map[string]*http.Request{
		"otra llave":     telnyxRequest(t, other, body, now),
		"repetición":     telnyxRequest(t, priv, body, now.Add(-10*time.Minute)),
		"sin encabezado": httptest.NewRequest(http.MethodPost, "/api/webhooks/telnyx/voice", bytes.NewReader(body)),
	} {
		rec := httptest.NewRecorder()
		h.HandleVoice(rec, r)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, quiero 401", name, rec.Code)
		}
	}
	if eng.count() != 0 {
		t.Fatalf("nada llega al motor: %d", eng.count())
	}
}
