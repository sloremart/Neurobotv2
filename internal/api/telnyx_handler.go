package api

import (
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/telnyx"
)

// TelnyxEventHandler recibe los eventos de la llamada (ivr.Engine).
type TelnyxEventHandler interface {
	HandleEvent(ev telnyx.Event)
}

// TelnyxHandler atiende POST /api/webhooks/telnyx/voice: verifica la firma Ed25519 de la cuenta y
// pasa el evento al motor del IVR, que lo procesa aparte (se responde de inmediato).
type TelnyxHandler struct {
	publicKey string
	engine    TelnyxEventHandler
	now       func() time.Time
}

// NewTelnyxHandler arma el handler; now nil = time.Now.
func NewTelnyxHandler(publicKey string, engine TelnyxEventHandler, now func() time.Time) *TelnyxHandler {
	if now == nil {
		now = time.Now
	}
	return &TelnyxHandler{publicKey: publicKey, engine: engine, now: now}
}

// HandleVoice verifica y entrega el evento. Firma mala → 401. Un cuerpo ilegible con firma válida se
// acusa con 200 (reintentarlo no lo arreglaría) y queda en el log.
func (h *TelnyxHandler) HandleVoice(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}
	if err := telnyx.VerifyWebhook(body, r.Header, h.publicKey, h.now()); err != nil {
		slog.Warn("telnyx webhook: firma rechazada", "error", err)
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	ev, err := telnyx.ParseEvent(body)
	if err != nil {
		slog.Warn("telnyx webhook: evento ilegible", "error", err, "body_len", len(body))
		w.WriteHeader(http.StatusOK)
		return
	}
	h.engine.HandleEvent(ev)
	w.WriteHeader(http.StatusOK)
}
