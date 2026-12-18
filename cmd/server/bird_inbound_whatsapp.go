package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/repository/local"
	"github.com/neuro-bot/neuro-bot/internal/session"
	"github.com/neuro-bot/neuro-bot/internal/voiceagent"
)

// voiceWhatsAppGap: quien llama otra vez y vuelve a oprimir 1 ya tiene el mensaje; cada plantilla se cobra.
const voiceWhatsAppGap = 10 * time.Minute

// voiceWhatsApp escribe a quien oprimió 1 en una llamada de Bird, con la misma plantilla del agente de voz.
type voiceWhatsApp struct {
	sender    voiceagent.TemplateSender
	store     voiceagent.HandoffStore
	tmpl      bird.TemplateConfig
	forwarded []string
	now       func() time.Time

	mu   sync.Mutex
	last map[string]time.Time
}

// voiceWhatsAppFromConfig arma el envío. nil = no se ofrece la tecla: sin plantilla, sin Néctar (la plantilla solo
// existe allí) o con los avisos de WhatsApp apagados, ofrecerla sería prometer un mensaje que no sale.
func voiceWhatsAppFromConfig(cfg *config.Config, sender voiceagent.TemplateSender, store voiceagent.HandoffStore) *voiceWhatsApp {
	if cfg.VoiceAgentTemplateProjectID == "" || !cfg.NectarBridgeArmed || !cfg.WhatsAppNotificationsEnabled {
		return nil
	}
	if cfg.NectarTemplateNames[cfg.VoiceAgentTemplateProjectID] == "" {
		slog.Error("voz entrante: la plantilla de VOICE_AGENT_TEMPLATE_PROJECT_ID no está en NECTAR_TEMPLATE_NAMES; no se ofrece WhatsApp")
		return nil
	}
	return &voiceWhatsApp{
		sender: sender, store: store,
		tmpl:      bird.TemplateConfig{ProjectID: cfg.VoiceAgentTemplateProjectID, Locale: cfg.VoiceAgentTemplateLocale},
		forwarded: cfg.VoiceAgentForwardedNumbers, now: time.Now, last: map[string]time.Time{},
	}
}

func (w *voiceWhatsApp) mobile(from string) string { return voiceagent.MobilePhone(from, w.forwarded) }

// send envía la plantilla una sola vez: un fallo no se reintenta, porque el mensaje pudo haber salido. Dice qué pasó,
// para las métricas: sent, recent (ya se le escribió), open_chat (ya habla con un asesor), not_sent o in_doubt.
func (w *voiceWhatsApp) send(ctx context.Context, callID, phone string) string {
	log, now := slog.With("call_id", callID), w.now()
	w.mu.Lock()
	for p, at := range w.last {
		if now.Sub(at) >= voiceWhatsAppGap {
			delete(w.last, p)
		}
	}
	_, recent := w.last[phone]
	if !recent {
		w.last[phone] = now
	}
	w.mu.Unlock()
	if recent {
		log.Info("voz entrante: ya se le había escrito hace poco; no se repite")
		return "recent"
	}
	sent, err := w.sender.SendProactiveTemplate(ctx, phone, w.tmpl)
	if errors.Is(err, bird.ErrConversationWithAgent) {
		log.Info("voz entrante: quien oprimió 1 ya conversa con un asesor por WhatsApp; no se le escribe")
		return "open_chat"
	}
	if err != nil {
		status := "in_doubt"
		if nectar.NotSent(err) {
			status = "not_sent" // seguro que no salió: si vuelve a pedirlo, se intenta
			w.mu.Lock()
			delete(w.last, phone)
			w.mu.Unlock()
		}
		log.Error("voz entrante: no salió el WhatsApp a quien oprimió 1", "error_types", voiceagent.ErrorTypes(err))
		return status
	}
	log.Info("voz entrante: WhatsApp enviado a quien oprimió 1")
	if !strings.HasPrefix(sent.Key, "nectar:") {
		return "sent"
	}
	observability.Emit(observability.TraceSession(sent.Key), "voz", "handoff_sent", observability.EmitOpts{Reason: "agendar"})
	if err := w.store.AddHandoff(ctx, local.VoiceHandoff{CallID: callID, Key: sent.Key, SentAt: now}); err != nil {
		log.Error("voz entrante: registrar el WhatsApp enviado", "error", err)
	}
	return "sent"
}

// closeUnansweredVoice cierra cada hora en Néctar las conversaciones que abrió una llamada y nadie contestó en 24 h.
func closeUnansweredVoice(ctx context.Context, store voiceagent.HandoffStore, closeConv func(key, conversationID string) error,
	active func(ctx context.Context, phone string) (*session.Session, error), pending func(key string) bool,
) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		pass, cancel := context.WithTimeout(ctx, 2*time.Minute)
		err := voiceagent.CloseUnanswered(pass, store,
			func(key string) error { return closeConv(key, "") },
			func(ctx context.Context, key string) (bool, error) {
				if pending(key) {
					return true, nil
				}
				s, err := active(ctx, key)
				return s != nil, err
			}, time.Now())
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Error("voz entrante: cerrar los WhatsApp de llamadas sin respuesta", "error", err)
		}
	}
}
