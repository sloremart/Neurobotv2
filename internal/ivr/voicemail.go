package ivr

import (
	"context"
	"encoding/base64"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/neuro-bot/neuro-bot/internal/notifications"
	"github.com/neuro-bot/neuro-bot/internal/telnyx"
)

// Detección de buzón (Premium AMD de Telnyx, se cobra por llamada). Al contestar solo se oye el aviso
// de grabación, que no lleva datos y cubre la espera del veredicto. Persona (o sin veredicto a tiempo)
// → el recordatorio de siempre. Buzón → se espera el tono y se deja un mensaje corto sin el nombre, la
// hora ni la dirección; la cita se cierra como «no contestada».
const (
	evDetection     = "call.machine.premium.detection.ended"
	evGreetingEnded = "call.machine.premium.greeting.ended"
)

// noticeClientState marca el speak del aviso de grabación: al terminar puede seguir el recordatorio.
var noticeClientState = base64.StdEncoding.EncodeToString([]byte(`{"s":"notice"}`))

// startDetecting dice el aviso y espera el veredicto. Se llama con c.mu tomado.
func (e *Engine) startDetecting(c *call) {
	c.stage = stageDetecting
	e.speak(c.id, c.notice, noticeClientState)
	c.waitTimer = time.AfterFunc(e.cfg.DetectWait, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.detectTimedOut = true
		if c.stage == stageDetecting && c.noticeDone {
			e.startMenu(c, c.greet+" "+MenuText)
		}
	})
	if c.machine {
		e.startVoicemail(c)
	}
}

// startMenu dice el recordatorio y pide la tecla. Se llama con c.mu tomado.
func (e *Engine) startMenu(c *call, text string) {
	stopTimer(c.waitTimer)
	c.stage, c.tries = stageMenu, 1
	e.gather(c.id, text)
	trace(c.apptID, "ivr_answered", c.id)
	answered := c.answeredAt
	go e.track(c.id, notifications.CallDetails{AnsweredAt: &answered})
}

// startVoicemail calla y espera el tono, con plazo. Se llama con c.mu tomado.
func (e *Engine) startVoicemail(c *call) {
	stopTimer(c.waitTimer)
	stopTimer(c.verdictTimer)
	c.stage = stageVoicemail
	trace(c.apptID, "ivr_voicemail", c.id)
	go e.track(c.id, notifications.CallDetails{Voicemail: true})
	c.waitTimer = time.AfterFunc(e.cfg.BeepWait, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.stage == stageVoicemail {
			e.leaveMessage(c)
		}
	})
}

// leaveMessage deja el mensaje corto; al terminar cuelga. Se llama con c.mu tomado.
func (e *Engine) leaveMessage(c *call) {
	stopTimer(c.waitTimer)
	c.stage = stageVoicemailDone
	e.speak(c.id, c.voicemail, finalClientState)
}

func (e *Engine) onNoticeEnded(ev telnyx.Event) {
	c := e.get(ev.CallControlID)
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.noticeDone = true
	if c.stage == stageDetecting && (c.human || c.detectTimedOut) {
		e.startMenu(c, c.greet+" "+MenuText)
	}
}

func (e *Engine) onDetection(ev telnyx.Event) {
	slog.Info("telnyx: detección de buzón", "call_id", ev.CallControlID, "result", ev.Result)
	c := e.get(ev.CallControlID)
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.verdict = ev.Result
	if ev.Result != "machine" && ev.Result != "fax_detected" {
		c.human = true  // también not_sure y silence: ante la duda se atiende a una persona
		e.maybeSpeak(c) // llegó en la pausa: ya se puede hablar
		if c.stage == stageDetecting && c.noticeDone {
			e.startMenu(c, c.greet+" "+MenuText)
		}
		return
	}
	switch c.stage {
	case stageRinging:
		c.machine = true // el aviso de «contestada» viene detrás
	case stagePausing, stageDetecting:
		e.startVoicemail(c)
	case stageMenu:
		e.gatherStop(c.id) // veredicto tardío: el recordatorio ya sonaba
		e.startVoicemail(c)
	default:
		// Ya hubo tecla (es una persona) o el buzón ya se está atendiendo.
	}
}

// onGreetingEnded: sonó el tono del buzón o se agotó su espera. Con el menú en curso no cuenta: el
// tono de una tecla se le parece.
func (e *Engine) onGreetingEnded(ev telnyx.Event) {
	slog.Info("telnyx: fin del saludo del buzón", "call_id", ev.CallControlID, "result", ev.Result)
	c := e.get(ev.CallControlID)
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if (c.stage == stagePausing || c.stage == stageDetecting) && !c.human && ev.Result == "beep_detected" {
		e.startVoicemail(c) // Telnyx omite el veredicto si el tono sonó antes
	}
	if c.stage == stageVoicemail {
		e.leaveMessage(c)
	}
}

func (e *Engine) gatherStop(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	if err := e.api.GatherStop(ctx, id, uuid.NewString()); err != nil {
		slog.Debug("telnyx: gather_stop", "call_id", id, "error", err)
	}
}

func stopTimer(t *time.Timer) {
	if t != nil {
		t.Stop()
	}
}
