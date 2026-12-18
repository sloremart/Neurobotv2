package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/repository/local"
)

type fakeVoiceSender struct {
	phones []string
	tmpl   bird.TemplateConfig
	err    error
}

func (s *fakeVoiceSender) SendProactiveTemplate(_ context.Context, phone string, t bird.TemplateConfig) (bird.ProactiveSend, error) {
	s.phones, s.tmpl = append(s.phones, phone), t
	return bird.ProactiveSend{Key: "nectar:7"}, s.err
}

type fakeVoiceStore struct{ rows []local.VoiceHandoff }

func (s *fakeVoiceStore) AddHandoff(_ context.Context, h local.VoiceHandoff) error {
	s.rows = append(s.rows, h)
	return nil
}

func (s *fakeVoiceStore) UnansweredHandoffs(context.Context, time.Time) ([]local.VoiceHandoff, error) {
	return nil, nil
}
func (s *fakeVoiceStore) MarkHandoffClosed(context.Context, int64, time.Time) error { return nil }

func voiceWhatsAppConfig() config.Config {
	return config.Config{
		VoiceAgentTemplateProjectID: "voz", VoiceAgentTemplateLocale: "es-CO", NectarBridgeArmed: true, WhatsAppNotificationsEnabled: true,
		NectarTemplateNames: map[string]string{"voz": "seguir_cita_llamada"},
	}
}

func TestVoiceWhatsAppFromConfig(t *testing.T) {
	ok := voiceWhatsAppConfig()
	if voiceWhatsAppFromConfig(&ok, &fakeVoiceSender{}, &fakeVoiceStore{}) == nil {
		t.Fatal("completa debe ofrecer WhatsApp")
	}
	for name, mod := range map[string]func(*config.Config){
		"sin plantilla":     func(c *config.Config) { c.VoiceAgentTemplateProjectID = "" },
		"sin Néctar":        func(c *config.Config) { c.NectarBridgeArmed = false },
		"avisos apagados":   func(c *config.Config) { c.WhatsAppNotificationsEnabled = false },
		"plantilla sin par": func(c *config.Config) { c.NectarTemplateNames = nil },
	} {
		c := voiceWhatsAppConfig()
		mod(&c)
		if voiceWhatsAppFromConfig(&c, &fakeVoiceSender{}, &fakeVoiceStore{}) != nil {
			t.Errorf("%s: prometería un mensaje que no sale", name)
		}
	}
}

func TestVoiceWhatsApp_SendsOncePerPhone(t *testing.T) {
	cfg, s, st := voiceWhatsAppConfig(), &fakeVoiceSender{}, &fakeVoiceStore{}
	w := voiceWhatsAppFromConfig(&cfg, s, st)
	now := time.Now()
	w.now = func() time.Time { return now }
	if a, b := w.send(context.Background(), "c1", "+573000000000"), w.send(context.Background(), "c2", "+573000000000"); a != "sent" || b != "recent" {
		t.Errorf("para las métricas: %q, %q", a, b)
	}
	if len(s.phones) != 1 || s.tmpl.ProjectID != "voz" || s.tmpl.Locale != "es-CO" || len(st.rows) != 1 || st.rows[0].Key != "nectar:7" || st.rows[0].CallID != "c1" {
		t.Fatalf("envíos %d, filas %+v", len(s.phones), st.rows)
	}
	now = now.Add(voiceWhatsAppGap)
	w.send(context.Background(), "c3", "+573000000000")
	if len(s.phones) != 2 {
		t.Error("pasado el plazo debe volver a escribir")
	}
}

func TestVoiceWhatsApp_FailureKeepsThePhoneOutOfTheLog(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	cfg, st := voiceWhatsAppConfig(), &fakeVoiceStore{}
	s := &fakeVoiceSender{err: fmt.Errorf("a +573000000000: %w", errors.New("no"))}
	if got := voiceWhatsAppFromConfig(&cfg, s, st).send(context.Background(), "c1", "+573000000000"); got != "in_doubt" {
		t.Errorf("para las métricas: %q", got)
	}
	if len(s.phones) != 1 || len(st.rows) != 0 || strings.Contains(buf.String(), "573000") || !strings.Contains(buf.String(), "ERROR") {
		t.Errorf("envíos %d, filas %d, log %s", len(s.phones), len(st.rows), buf.String())
	}
}

func TestVoiceWhatsApp_TriesAgainIfItSurelyWasNotSent(t *testing.T) {
	cfg := voiceWhatsAppConfig()
	s := &fakeVoiceSender{err: &net.OpError{Op: "dial", Err: errors.New("rechazada")}}
	w := voiceWhatsAppFromConfig(&cfg, s, &fakeVoiceStore{})
	if got := w.send(context.Background(), "c1", "+573000000000"); got != "not_sent" {
		t.Errorf("para las métricas: %q", got)
	}
	w.send(context.Background(), "c2", "+573000000000")
	if len(s.phones) != 2 {
		t.Errorf("envíos %d", len(s.phones))
	}
}
