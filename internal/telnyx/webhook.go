package telnyx

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// webhookTolerance: igual que el SDK oficial de Telnyx (±5 min).
const webhookTolerance = 5 * time.Minute

// VerifyWebhook comprueba la firma Ed25519 de Telnyx: se firma "{telnyx-timestamp}|{cuerpo crudo}" con
// la llave de la cuenta. Rechaza timestamps a más de 5 min (repetición).
func VerifyWebhook(body []byte, h http.Header, publicKeyB64 string, now time.Time) error {
	sigB64, ts := h.Get("telnyx-signature-ed25519"), h.Get("telnyx-timestamp")
	if sigB64 == "" || ts == "" {
		return errors.New("telnyx: faltan los encabezados de firma")
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return errors.New("telnyx: timestamp inválido")
	}
	if d := now.Sub(time.Unix(sec, 0)); d > webhookTolerance || d < -webhookTolerance {
		return errors.New("telnyx: timestamp fuera de tolerancia")
	}
	pub, err := base64.StdEncoding.DecodeString(publicKeyB64)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return errors.New("telnyx: llave pública inválida")
	}
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("telnyx: firma ilegible")
	}
	msg := make([]byte, 0, len(ts)+1+len(body))
	msg = append(msg, ts...)
	msg = append(msg, '|')
	msg = append(msg, body...)
	if !ed25519.Verify(ed25519.PublicKey(pub), msg, sig) {
		return errors.New("telnyx: firma inválida")
	}
	return nil
}

// Event es lo que el IVR usa de un webhook de Call Control. ClientState queda en base64, tal cual.
type Event struct {
	ID, Type, CallControlID, ClientState string
	Digits, Status, HangupCause          string
	Result                               string // veredicto de la detección de buzón
	// Diagnóstico del colgado ("" = Telnyx no lo informó): quién colgó (caller = nosotros, callee = el paciente), código
	// del operador, y paquetes y calidad del audio que llegó del paciente (también llegan paquetes en silencio).
	HangupSource, SIPCode, AudioPackets, AudioMOS string
	RecordingID, RecordingMP3URL                  string
	DurationMillis                                int64
	OccurredAt                                    time.Time
}

// ParseEvent lee el sobre {data:{event_type,id,occurred_at,payload}}.
func ParseEvent(body []byte) (Event, error) {
	var env struct {
		Data struct {
			EventType  string    `json:"event_type"`
			ID         string    `json:"id"`
			OccurredAt time.Time `json:"occurred_at"`
			Payload    struct {
				CallControlID string `json:"call_control_id"`
				ClientState   string `json:"client_state"`
				Digits        string `json:"digits"`
				Status        string `json:"status"`
				Result        string `json:"result"`
				HangupCause   string `json:"hangup_cause"`
				HangupSource  string `json:"hangup_source"`
				// Solo diagnóstico: sin tipo fijo, para que un cambio de Telnyx no tumbe el aviso del colgado.
				SIPCode       json.RawMessage `json:"sip_hangup_cause"`
				Quality       json.RawMessage `json:"call_quality_stats"`
				RecordingID   string          `json:"recording_id"`
				RecordingURLs struct {
					MP3 string `json:"mp3"`
				} `json:"recording_urls"`
				RecordingStartedAt time.Time `json:"recording_started_at"`
				RecordingEndedAt   time.Time `json:"recording_ended_at"`
			} `json:"payload"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return Event{}, err
	}
	p := env.Data.Payload
	ev := Event{
		ID: env.Data.ID, Type: env.Data.EventType, OccurredAt: env.Data.OccurredAt,
		CallControlID: p.CallControlID, ClientState: p.ClientState, Digits: p.Digits, Status: p.Status, Result: p.Result,
		HangupCause: p.HangupCause, RecordingID: p.RecordingID, RecordingMP3URL: p.RecordingURLs.MP3,
	}
	var q struct {
		Inbound struct {
			MOS     json.RawMessage `json:"mos"`
			Packets json.RawMessage `json:"packet_count"`
		} `json:"inbound"`
	}
	_ = json.Unmarshal(p.Quality, &q) // ilegible o ausente = sin datos
	ev.HangupSource, ev.SIPCode = p.HangupSource, scalar(p.SIPCode)
	ev.AudioPackets, ev.AudioMOS = scalar(q.Inbound.Packets), scalar(q.Inbound.MOS)
	if !p.RecordingStartedAt.IsZero() && p.RecordingEndedAt.After(p.RecordingStartedAt) {
		ev.DurationMillis = p.RecordingEndedAt.Sub(p.RecordingStartedAt).Milliseconds()
	}
	return ev, nil
}

// scalar devuelve como texto un número o una cadena JSON corta; "" para lo demás.
func scalar(raw json.RawMessage) string {
	s := strings.Trim(string(raw), `"`)
	if s == "null" || len(s) > 20 || strings.ContainsAny(s, "{[") {
		return ""
	}
	return s
}
