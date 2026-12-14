package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/birdvoice"
)

// InboundCallHandler recibe los avisos de llamada entrante (birdvoice.Engine).
type InboundCallHandler interface {
	HandleEvent(ev birdvoice.Event)
}

// BirdInboundHandler atiende POST /api/webhooks/bird/voice-inbound: verifica la firma de Bird y pasa el
// aviso al motor, que lo procesa aparte (se responde de inmediato).
type BirdInboundHandler struct {
	secret string
	engine InboundCallHandler
}

// NewBirdInboundHandler arma el handler; sin secreto rechaza todo.
func NewBirdInboundHandler(secret string, engine InboundCallHandler) *BirdInboundHandler {
	return &BirdInboundHandler{secret: secret, engine: engine}
}

// Handle verifica y entrega el aviso. Firma mala → 401; cuerpo ilegible con firma válida → 200 (reintentarlo
// no lo arreglaría).
func (h *BirdInboundHandler) Handle(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}
	if h.secret == "" || !bird.VerifySignatureWithKey(h.secret, r.Header.Get("MessageBird-Signature"),
		r.Header.Get("MessageBird-Request-Timestamp"), reconstructFullURL(r), body) {
		slog.Warn("voz entrante: firma rechazada")
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	var in struct {
		Event   string `json:"event"`
		Payload struct {
			ID        string    `json:"id"`
			ChannelID string    `json:"channelId"`
			Type      string    `json:"type"`
			Direction string    `json:"direction"`
			Status    string    `json:"status"`
			CreatedAt time.Time `json:"createdAt"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		slog.Warn("voz entrante: aviso ilegible", "body_len", len(body))
		w.WriteHeader(http.StatusOK)
		return
	}
	p := in.Payload
	h.engine.HandleEvent(birdvoice.Event{
		CallID: p.ID, ChannelID: p.ChannelID, Type: p.Type,
		Direction: p.Direction, Status: p.Status, CreatedAt: p.CreatedAt,
	})
	w.WriteHeader(http.StatusOK)
}
