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
		switch {
		case isFinal(ev.ClientState):
			e.hangup(ev.CallControlID)
		case ev.ClientState == noticeClientState:
			e.onNoticeEnded(ev)
		}
	case evDetection:
		e.onDetection(ev)
	case evGreetingEnded:
		e.onGreetingEnded(ev)
	case "call.hangup":
		e.onHangup(ev)
	case "call.dtmf.received":
		e.onKeyHeard(ev)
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
	c.stage = stagePausing
	if e.waitsVerdict() {
		c.verdictTimer = time.AfterFunc(e.cfg.VerdictWait, func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.verdictWaitOver = true
			e.maybeSpeak(c)
		})
	}
	if e.cfg.AnswerPause <= 0 {
		c.pauseDone = true
		e.maybeSpeak(c)
		return
	}
	c.waitTimer = time.AfterFunc(e.cfg.AnswerPause, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.pauseDone = true
		e.maybeSpeak(c)
	})
}

// waitsVerdict dice si al contestar se calla hasta el veredicto (o VerdictWait).
func (e *Engine) waitsVerdict() bool {
	return e.cfg.DetectVoicemail && e.cfg.VerdictWait > 0
}

// maybeSpeak empieza a hablar cuando ya pasó la pausa y, con detección, ya se sabe que es una persona o
// se agotó VerdictWait: el aviso no suena mientras el detector escucha. Un buzón detectado en la pausa
// ya salió de stagePausing (startVoicemail); uno sabido antes de contestar va directo al tono. Se llama
// con c.mu tomado.
func (e *Engine) maybeSpeak(c *call) {
	if c.stage != stagePausing {
		return
	}
	if c.machine { // buzón sabido antes de «contestada»: ni aviso ni espera, el tono
		e.startVoicemail(c)
		return
	}
	if !c.pauseDone {
		return
	}
	if e.waitsVerdict() && !c.human && !c.verdictWaitOver {
		return
	}
	stopTimer(c.verdictTimer)
	e.afterPause(c)
}

// afterPause empieza a hablar: el aviso mientras llega el veredicto, o todo de una sin detección. Se
// llama con c.mu tomado.
func (e *Engine) afterPause(c *call) {
	if e.cfg.DetectVoicemail {
		e.startDetecting(c)
		return
	}
	e.startMenu(c, openingText(c.notice, c.greet))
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
		if ended, ok := e.endedInfo(ev.CallControlID); ok {
			e.lateKey(ev.CallControlID, ended, d)
			return
		}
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
			if c.tries < 2 && e.canRepeat(c) {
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
			if c.tries < 2 && e.canRepeat(c) {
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

// canRepeat dice si aún cabe repetir dentro del minuto (RepeatCutoff desde que contestó). Una
// llamada adoptada tras un reinicio no sabe cuándo contestó: no repite. Se llama con c.mu tomado.
func (e *Engine) canRepeat(c *call) bool {
	return !c.answeredAt.IsZero() && time.Since(c.answeredAt) < e.cfg.RepeatCutoff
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

		e.speak(id, outcomeText(outcome, keys), finalClientState)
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

func outcomeText(o notifications.VoiceOutcome, keys string) string {
	if o == notifications.VoiceTestCall {
		// Llamada de prueba (test-voice-call): no toca citas, pero oye lo que oiría el paciente.
		switch keys {
		case "1":
			return ConfirmedText
		case "2":
			return CancelledText
		default:
			return NoKeyText
		}
	}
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

// onKeyHeard cuenta las teclas que oyó Telnyx, valgan o no para el menú: si oye y el menú no, la falla es nuestra.
func (e *Engine) onKeyHeard(ev telnyx.Event) {
	if c := e.get(ev.CallControlID); c != nil {
		c.mu.Lock()
		c.keysHeard++
		c.mu.Unlock()
	}
}

// traceHangup deja en la traza de la cita por qué terminó la llamada. Lo que Telnyx no informa no se pone.
func traceHangup(apptID, verdict string, keysHeard int, ev telnyx.Event) {
	attrs := map[string]interface{}{"keys_heard": keysHeard}
	for k, v := range map[string]string{
		"hangup_source": ev.HangupSource, "hangup_cause": ev.HangupCause, "sip_code": ev.SIPCode,
		"audio_packets": ev.AudioPackets, "audio_mos": ev.AudioMOS, "detection": verdict,
	} {
		if v != "" {
			attrs[k] = v
		}
	}
	slog.Info("telnyx: llamada terminada", "call_id", ev.CallControlID, "appointment_id", apptID, "detail", attrs)
	traceAttrs(apptID, "ivr_hangup", ev.CallControlID, attrs)
}

// onHangup libera el cupo y, tras la gracia, cierra la llamada: «no contestada» si nadie aplicó una
// respuesta, y el registro con la causa y la duración. La gracia cubre una tecla que llega después
// del colgado (Telnyx no ordena los avisos) y un colgado que llega antes de RegisterCallID.
func (e *Engine) onHangup(ev telnyx.Event) {
	id := ev.CallControlID
	c := e.remove(id)
	d := notifications.CallDetails{HangupCause: ev.HangupCause}
	applying := false
	if c != nil {
		if c.holdTimer != nil {
			c.holdTimer.Stop()
		}
		c.slotOnce.Do(func() { <-e.slots })
		c.mu.Lock()
		stopTimer(c.waitTimer)
		stopTimer(c.verdictTimer)
		if (c.stage == stagePausing || c.stage == stageDetecting) && !c.answeredAt.IsZero() {
			// Colgó antes del recordatorio: contestó, aunque no se alcanzó a registrar.
			answered := c.answeredAt
			d.AnsweredAt = &answered
		}
		applying = c.stage == stageApplying || c.stage == stageFinal
		if !c.answeredAt.IsZero() {
			secs := int(time.Since(c.answeredAt).Seconds())
			d.DurationSec = &secs
		}
		apptID, verdict, keys := c.apptID, c.verdict, c.keysHeard
		c.mu.Unlock()
		traceHangup(apptID, verdict, keys, ev)
	}
	pc := &pendingCompletion{details: d}
	e.mu.Lock()
	if old, ok := e.pendingDone[id]; ok {
		old.timer.Stop()
	}
	e.pendingDone[id] = pc
	pc.timer = time.AfterFunc(e.cfg.CompletedGrace, func() {
		e.mu.Lock()
		if e.pendingDone[id] == pc {
			delete(e.pendingDone, id)
		}
		e.mu.Unlock()
		if !applying && e.applier != nil {
			e.applier.HandleVoiceCallCompleted(id)
		}
		e.track(id, pc.details)
	})
	e.mu.Unlock()
}

// lateKey atiende una tecla que llegó después del colgado. Vale un 1, o el segundo 2 si la llamada
// estaba en la pregunta de confirmación; un primer 2 o cualquier otra cosa no hacen nada (el cierre
// sigue su gracia). No hay a quién decirle el resultado.
func (e *Engine) lateKey(id string, ended endedCall, d string) {
	var keys string
	switch {
	case ended.stage != stageMenu && ended.stage != stageConfirmCancel:
		return // ya se aplicó una respuesta
	case d == "1":
		keys = "1"
	case d == "2" && ended.stage == stageConfirmCancel:
		keys = "2"
	default:
		return
	}
	e.mu.Lock()
	pc := e.pendingDone[id]
	stopped := pc != nil && pc.timer.Stop()
	if stopped {
		delete(e.pendingDone, id)
	}
	e.ended[id] = endedCall{apptID: ended.apptID, stage: stageApplying, at: ended.at}
	e.mu.Unlock()
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		outcome := notifications.VoiceError
		if e.applier != nil {
			outcome = e.applier.HandleVoiceGatherResult(id, keys)
		}
		details := notifications.CallDetails{Keys: keys}
		if stopped {
			details.HangupCause, details.DurationSec = pc.details.HangupCause, pc.details.DurationSec
		}
		e.track(id, details)
		slog.Info("telnyx: tecla tras el colgado aplicada", "call_id", id, "keys", keys, "outcome", outcome)
	}()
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
