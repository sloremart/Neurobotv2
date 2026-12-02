package ivr

import (
	"context"
	"encoding/base64"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/neuro-bot/neuro-bot/internal/notifications"
	"github.com/neuro-bot/neuro-bot/internal/telnyx"
)

// stateFinal marca el speak del resultado: su call.speak.ended cuelga la llamada.
const stateFinal = `{"s":"final"}`

var finalClientState = base64.StdEncoding.EncodeToString([]byte(stateFinal))

func isFinal(clientState string) bool {
	b, err := base64.StdEncoding.DecodeString(clientState)
	return err == nil && string(b) == stateFinal
}

// process atiende un evento de Telnyx.
func (e *Engine) process(ev telnyx.Event) {
	switch ev.Type {
	case "call.answered":
		e.onAnswered(ev)
	case "call.gather.ended":
		e.onGatherEnded(ev)
	case "call.speak.ended":
		if isFinal(ev.ClientState) {
			e.hangup(ev.CallControlID)
		}
	case "call.hangup":
		e.onHangup(ev)
	case "call.recording.saved":
		if e.recordings != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			e.recordings.OnRecordingSaved(ctx, ev.CallControlID, e.appointmentOf(ev.CallControlID), ev)
		}
	}
}

func (e *Engine) onAnswered(ev telnyx.Event) {
	c := e.get(ev.CallControlID)
	if c == nil {
		// Reinicio a mitad de llamada: sin el recordatorio no hay qué decir.
		e.hangup(ev.CallControlID)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stage != stageRinging {
		return
	}
	c.answeredAt = time.Now()
	c.stage, c.tries = stageMenu, 1
	e.gather(c.id, openingText(c.greet))
	trace(c.apptID, "ivr_answered", c.id)
	answered := c.answeredAt
	go e.track(c.id, notifications.CallDetails{AnsweredAt: &answered})
}

// digitOf devuelve la tecla del evento; "" si fue silencio o no vino una tecla válida.
func digitOf(ev telnyx.Event) string {
	if ev.Status != "valid" {
		return ""
	}
	return strings.TrimSpace(ev.Digits)
}

func (e *Engine) onGatherEnded(ev telnyx.Event) {
	if ev.Status == "call_hangup" || ev.Status == "cancelled" {
		return // el colgado lo cierra call.hangup
	}
	d := digitOf(ev)
	c := e.get(ev.CallControlID)
	if c == nil {
		// Reinicio a mitad de llamada: la tecla se atiende igual, sin el recordatorio.
		switch d {
		case "1":
			c = e.adopt(ev.CallControlID, stageMenu)
		case "2":
			c = e.adopt(ev.CallControlID, stageMenu)
		default:
			e.hangup(ev.CallControlID)
			return
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	switch c.stage {
	case stageMenu:
		switch d {
		case "1":
			e.startApply(c, "1")
		case "2":
			c.stage, c.tries = stageConfirmCancel, 1
			e.gather(c.id, ConfirmCancelText)
		default:
			if c.tries < 2 {
				c.tries = 2
				e.gather(c.id, MenuText)
				return
			}
			e.startApply(c, "")
		}
	case stageConfirmCancel:
		switch d {
		case "2":
			e.startApply(c, "2")
		case "1":
			e.startApply(c, "1")
		default:
			if c.tries < 2 {
				c.tries = 2
				e.gather(c.id, ConfirmCancelText)
				return
			}
			e.startApply(c, "") // nunca se cancela sin el segundo 2
		}
	default:
		// Ya aplicando o terminada: un gather tardío o repetido no hace nada.
	}
}

// startApply aplica la respuesta fuera del candado (SIESA puede tardar) y dice el resultado. Se llama
// con c.mu tomado.
func (e *Engine) startApply(c *call, keys string) {
	c.stage = stageApplying
	id, apptID := c.id, c.apptID
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		done := make(chan struct{})
		waitTimer := time.AfterFunc(e.cfg.WaitTextAfter, func() {
			select {
			case <-done:
			default:
				e.speak(id, WaitText, "")
			}
		})
		outcome := notifications.VoiceError
		if e.applier != nil {
			outcome = e.applier.HandleVoiceGatherResult(id, keys)
		}
		close(done)
		waitTimer.Stop()

		e.speak(id, outcomeText(outcome), finalClientState)
		if outcome == notifications.VoiceNoKey {
			trace(apptID, "ivr_no_key", id)
		}
		c.mu.Lock()
		c.stage = stageFinal
		c.mu.Unlock()
		if keys != "" {
			e.track(id, notifications.CallDetails{Keys: keys})
		}
		slog.Info("telnyx: respuesta del IVR aplicada", "call_id", id, "keys", keys, "outcome", outcome)
	}()
}

func outcomeText(o notifications.VoiceOutcome) string {
	switch o {
	case notifications.VoiceConfirmed:
		return ConfirmedText
	case notifications.VoiceCancelled:
		return CancelledText
	case notifications.VoiceNoKey:
		return NoKeyText
	default:
		return ErrorText
	}
}

func (e *Engine) onHangup(ev telnyx.Event) {
	c := e.remove(ev.CallControlID)
	d := notifications.CallDetails{HangupCause: ev.HangupCause}
	if c != nil {
		if c.holdTimer != nil {
			c.holdTimer.Stop()
		}
		c.slotOnce.Do(func() { <-e.slots })
		c.mu.Lock()
		if !c.answeredAt.IsZero() {
			secs := int(time.Since(c.answeredAt).Seconds())
			d.DurationSec = &secs
		}
		c.mu.Unlock()
	}
	if e.applier != nil {
		e.applier.HandleVoiceCallCompleted(ev.CallControlID)
	}
	e.track(ev.CallControlID, d)
}

// Comandos a Telnyx: un fallo solo se registra. Contra una llamada ya colgada Telnyx responde 422 y
// no hay nada que hacer; el cliente ya reintentó los 5xx una vez.

func (e *Engine) gather(id, text string) {
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	err := e.api.GatherUsingSpeak(ctx, id, telnyx.GatherRequest{
		Payload: text, Voice: e.cfg.Voice, CommandID: uuid.NewString(), TimeoutMillis: gatherTimeoutMs,
	})
	if err != nil {
		slog.Warn("telnyx: gather", "call_id", id, "error", err)
	}
}

func (e *Engine) speak(id, text, clientState string) {
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	if err := e.api.Speak(ctx, id, text, e.cfg.Voice, clientState, uuid.NewString()); err != nil {
		slog.Debug("telnyx: speak", "call_id", id, "error", err)
	}
}

func (e *Engine) hangup(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	if err := e.api.Hangup(ctx, id, uuid.NewString()); err != nil {
		slog.Debug("telnyx: hangup", "call_id", id, "error", err)
	}
}
