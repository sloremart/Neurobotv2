package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/birdvoice"
)

type inboundSpy struct{ got []birdvoice.Event }

func (s *inboundSpy) HandleEvent(ev birdvoice.Event) { s.got = append(s.got, ev) }

func TestBirdInbound_SignatureAndEvent(t *testing.T) {
	const url = "https://bot.example/api/webhooks/bird/voice-inbound"
	const body = `{"service":"channels","event":"voice.inbound","payload":{"id":"c1","channelId":"ch","type":"pstn","direction":"incoming","status":"starting","createdAt":"2026-12-14T08:01:54.899Z"}}`
	send := func(secret, signKey, b string) (int, []birdvoice.Event) {
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		sum := sha256.Sum256([]byte(b))
		m := hmac.New(sha256.New, []byte(signKey))
		m.Write([]byte(ts + "\n" + url + "\n"))
		m.Write(sum[:])
		r := httptest.NewRequest(http.MethodPost, "/api/webhooks/bird/voice-inbound", strings.NewReader(b))
		r.Host = "bot.example"
		r.Header.Set("MessageBird-Signature", base64.StdEncoding.EncodeToString(m.Sum(nil)))
		r.Header.Set("MessageBird-Request-Timestamp", ts)
		spy, w := &inboundSpy{}, httptest.NewRecorder()
		NewBirdInboundHandler(secret, spy).Handle(w, r)
		return w.Code, spy.got
	}
	code, got := send("s", "s", body)
	if code != 200 || len(got) != 1 || got[0].CallID != "c1" || got[0].ChannelID != "ch" || got[0].Status != "starting" || got[0].CreatedAt.IsZero() {
		t.Errorf("código %d avisos %+v", code, got)
	}
	if code, got = send("s", "otra", body); code != 401 || len(got) != 0 {
		t.Errorf("firma mala: %d %v", code, got)
	}
	if code, got = send("", "", body); code != 401 || len(got) != 0 {
		t.Errorf("sin secreto: %d %v", code, got)
	}
	if code, got = send("s", "s", "{roto"); code != 200 || len(got) != 0 {
		t.Errorf("ilegible: %d %v", code, got)
	}
}
