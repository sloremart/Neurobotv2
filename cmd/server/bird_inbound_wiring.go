package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/birdvoice"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/voicelog"
)

// birdInboundFromConfig arma la atención de llamadas entrantes de Bird sin flujo. nil = apagada (el flujo de
// Bird sigue atendiendo): BIRD_INBOUND_ENABLED apagada o configuración a medias (con un error en el log).
func birdInboundFromConfig(cfg *config.Config, wa *voiceWhatsApp, store voicelog.Store) (*birdvoice.Engine, *birdvoice.Schedule, *voicelog.Service) {
	if !cfg.BirdInboundEnabled {
		return nil, nil, nil
	}
	if missing := cfg.BirdInboundMissing(); len(missing) > 0 {
		slog.Error("voz entrante APAGADA: faltan variables; debe atender el flujo de Bird", "missing", strings.Join(missing, ", "))
		return nil, nil, nil
	}
	client := birdvoice.NewClient("https://api.bird.com", cfg.BirdWorkspaceID, cfg.BirdAPIKeyVoice, cfg.BirdInboundQueueID, cfg.BirdInboundHoursID)
	schedule := birdvoice.NewSchedule(client, time.Duration(cfg.BirdInboundHoursRefreshMin)*time.Minute,
		func(t time.Time) bool { return cfg.Hours().Open(t) })
	open := schedule.Open
	if cfg.TestingAlwaysOpen {
		open = func(time.Time) bool { return true }
	}
	opt := birdvoice.Options{
		Channels: cfg.BirdInboundChannelIDs,
		Open:     open,
		Hours:    schedule.Spoken,
		MaxQueue: cfg.BirdInboundMaxQueue,
		MaxWait:  time.Duration(cfg.BirdInboundMaxWaitMin) * time.Minute,
		Announce: time.Duration(cfg.BirdInboundAnnounceSec) * time.Second,
	}
	if wa != nil {
		opt.Mobile = wa.mobile
		opt.WhatsApp = wa.send
	}
	// Los audios se bajan con la línea cerrada (el mismo horario del motor, que sin el de Bird usa el del bot); con
	// TESTING_ALWAYS_OPEN la línea nunca cierra y se bajan a cualquier hora.
	lineOpen := schedule.Open
	if cfg.TestingAlwaysOpen {
		lineOpen = nil
	}
	// Solo se respaldan los audios desde VOICE_AUDIOS_FROM; sin ella (o mal escrita) no se baja ninguno.
	audiosFrom, err := config.ParseVoiceAudiosFrom(cfg.VoiceAudiosFrom)
	if err != nil {
		slog.Warn("métricas de voz: los audios de Bird no se bajan; fije VOICE_AUDIOS_FROM (AAAA-MM-DD)", "error", err)
	}
	calls := voicelog.New(client, store, voicelog.Config{
		Channels: cfg.BirdInboundChannelIDs, Dir: filepath.Join(cfg.IVRRecordingsDir, "bird"),
		AudioDays: cfg.VoiceRecordingLocalDays, AudiosFrom: audiosFrom, HashSecret: cfg.VoiceHashSecret, LineOpen: lineOpen,
	})
	opt.Note = calls.Note
	return birdvoice.NewEngine(client, opt), schedule, calls
}

// runBirdInbound lee el horario antes de atender y lo mantiene al día.
func runBirdInbound(ctx context.Context, e *birdvoice.Engine, s *birdvoice.Schedule) {
	if err := s.Refresh(ctx); err != nil {
		slog.Error("voz entrante: no se pudo leer el horario de Bird al arrancar; rige el del bot hasta leerlo", "error", err)
	}
	e.Start(ctx)
	s.Run(ctx)
}
