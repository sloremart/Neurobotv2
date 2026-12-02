package telnyx

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"strconv"
	"testing"
	"time"
)

func signed(t *testing.T, priv ed25519.PrivateKey, body []byte, ts time.Time) http.Header {
	t.Helper()
	stamp := strconv.FormatInt(ts.Unix(), 10)
	sig := ed25519.Sign(priv, append([]byte(stamp+"|"), body...))
	h := http.Header{}
	h.Set("telnyx-signature-ed25519", base64.StdEncoding.EncodeToString(sig))
	h.Set("telnyx-timestamp", stamp)
	return h
}

func TestVerifyWebhook(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	now := time.Unix(1_800_000_000, 0)
	body := []byte(`{"data":{"event_type":"call.answered"}}`)

	if err := VerifyWebhook(body, signed(t, priv, body, now), pubB64, now); err != nil {
		t.Fatalf("firma válida: %v", err)
	}
	if err := VerifyWebhook([]byte(`{"data":{}}`), signed(t, priv, body, now), pubB64, now); err == nil {
		t.Fatal("cuerpo alterado debe fallar")
	}
	if err := VerifyWebhook(body, signed(t, priv, body, now.Add(-6*time.Minute)), pubB64, now); err == nil {
		t.Fatal("timestamp de hace 6 min debe fallar")
	}
	if err := VerifyWebhook(body, http.Header{}, pubB64, now); err == nil {
		t.Fatal("sin encabezados debe fallar")
	}
	if err := VerifyWebhook(body, signed(t, priv, body, now), "no-es-base64", now); err == nil {
		t.Fatal("llave pública inválida debe fallar")
	}
}

func TestParseEvent(t *testing.T) {
	ev, err := ParseEvent([]byte(`{"data":{"record_type":"event","event_type":"call.answered","id":"e1",
		"occurred_at":"2026-12-02T13:00:05.521992Z","payload":{"call_control_id":"v3:abc","client_state":"eyJ9"}}}`))
	if err != nil || ev.Type != "call.answered" || ev.ID != "e1" || ev.CallControlID != "v3:abc" || ev.ClientState != "eyJ9" || ev.OccurredAt.IsZero() {
		t.Fatalf("answered: %+v %v", ev, err)
	}
	ev, _ = ParseEvent([]byte(`{"data":{"event_type":"call.gather.ended","id":"e2","payload":{"call_control_id":"v3:abc","digits":"1","status":"valid"}}}`))
	if ev.Digits != "1" || ev.Status != "valid" {
		t.Fatalf("gather: %+v", ev)
	}
	ev, _ = ParseEvent([]byte(`{"data":{"event_type":"call.hangup","id":"e3","payload":{"call_control_id":"v3:abc","hangup_cause":"normal_clearing"}}}`))
	if ev.HangupCause != "normal_clearing" {
		t.Fatalf("hangup: %+v", ev)
	}
	ev, _ = ParseEvent([]byte(`{"data":{"event_type":"call.recording.saved","id":"e4","payload":{"call_control_id":"v3:abc",
		"recording_id":"rec-1","recording_urls":{"mp3":"https://s3.example/rec.mp3"},
		"recording_started_at":"2026-12-02T13:00:05Z","recording_ended_at":"2026-12-02T13:00:50Z"}}}`))
	if ev.RecordingID != "rec-1" || ev.RecordingMP3URL != "https://s3.example/rec.mp3" || ev.DurationMillis != 45000 {
		t.Fatalf("recording: %+v", ev)
	}
	if _, err := ParseEvent([]byte(`no json`)); err == nil {
		t.Fatal("JSON roto debe fallar")
	}
}
