package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/ivr"
	"github.com/neuro-bot/neuro-bot/internal/notifications"
	"github.com/neuro-bot/neuro-bot/internal/telnyx"
)

// ivrOff es el IVR apagado: IVR_PROVIDER=telnyx con la configuración a medias. Nunca cae a Bird en
// silencio (el dueño sacó el IVR de Bird a propósito).
type ivrOff struct{}

func (ivrOff) PlaceCall(string, map[string]string) (string, error) {
	return "", bird.ErrIVRNotificationsDisabled
}

// telnyxEngineFromConfig arma el motor del IVR por Telnyx, o nil si el proveedor no es Telnyx o
// falta configuración (en ese caso, un solo error en el arranque, sin valores).
func telnyxEngineFromConfig(cfg *config.Config, guard ivr.Guard) (*ivr.Engine, *telnyx.Client) {
	if cfg.IVRProvider != config.IVRProviderTelnyx {
		return nil, nil
	}
	if !cfg.TelnyxConfigured() {
		slog.Error("IVR_PROVIDER=telnyx pero falta TELNYX_API_KEY, TELNYX_PUBLIC_KEY, TELNYX_CONNECTION_ID o TELNYX_FROM_NUMBER: IVR apagado")
		return nil, nil
	}
	client := telnyx.NewClient(cfg.TelnyxBaseURL, cfg.TelnyxAPIKey, nil)
	engine := ivr.NewEngine(client, guard, ivr.Config{
		ConnectionID:  cfg.TelnyxConnectionID,
		From:          cfg.TelnyxFromNumber,
		Voice:         cfg.TelnyxVoice,
		MaxConcurrent: cfg.TelnyxMaxConcurrent,

		DetectVoicemail: cfg.TelnyxVoicemailDetection,
	})
	return engine, client
}

// voiceCallerFor elige quién hace la llamada IVR y el valor de ivr_provider en /health.
func voiceCallerFor(cfg *config.Config, birdClient *bird.Client, engine *ivr.Engine) (notifications.VoiceCaller, string) {
	if cfg.IVRProvider != config.IVRProviderTelnyx {
		return birdClient, config.IVRProviderBird
	}
	if !cfg.TelnyxConfigured() || engine == nil {
		return ivrOff{}, "off"
	}
	return engine, config.IVRProviderTelnyx
}

// runRecordingJobs reintenta cada 10 min las grabaciones sin copia local y aplica la retención al
// arrancar y cada 24 h.
func runRecordingJobs(ctx context.Context, rs *ivr.RecordingService) {
	retention := func() {
		if err := rs.ApplyRetention(ctx, time.Now()); err != nil && ctx.Err() == nil {
			slog.Error("telnyx: retención de grabaciones", "error", err)
		}
	}
	retention()
	retry := time.NewTicker(10 * time.Minute)
	daily := time.NewTicker(24 * time.Hour)
	defer retry.Stop()
	defer daily.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-retry.C:
			if err := rs.RetryDownloads(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("telnyx: reintento de grabaciones", "error", err)
			}
		case <-daily.C:
			retention()
		}
	}
}
