package statemachine

import (
	"encoding/json"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/session"
)

// Título de botón escrito = pulsarlo (pedido del dueño, 2026-11-30). Un número que no recibe
// interactivos (Meta 131026: números de empresa, como el canal de pruebas de Néctar) o un paciente
// que escribe lo que ve en el botón contestaba «Sí, soy yo» y el paso lo contaba como intento
// fallido. La máquina recuerda los botones del último mensaje con botones y el paso donde se
// mostraron; en ese paso, un texto igual a un título (sin mayúsculas, tildes ni puntuación final)
// llega al handler como la pulsación, con el mismo contrato de un postback de Bird o Néctar.

// CtxShownButtons guarda los botones mostrados: {"state": paso, "buttons": {título normalizado: payload}}.
const CtxShownButtons = "_shown_buttons"

type shownButtons struct {
	State   string            `json:"state"`
	Buttons map[string]string `json:"buttons"`
}

// typedButtonAsPostback traduce msg si su texto es el título de un botón mostrado en el paso actual.
func typedButtonAsPostback(sess *session.Session, msg bird.InboundMessage) bird.InboundMessage {
	if msg.IsPostback || strings.TrimSpace(msg.Text) == "" {
		return msg
	}
	raw := sess.GetContext(CtxShownButtons)
	if raw == "" {
		return msg
	}
	var shown shownButtons
	if json.Unmarshal([]byte(raw), &shown) != nil || shown.State != sess.CurrentState {
		return msg
	}
	payload, ok := shown.Buttons[normalizeButtonTitle(msg.Text)]
	if !ok || payload == "" {
		return msg
	}
	msg.MessageType = "postback"
	msg.IsPostback = true
	msg.PostbackPayload = payload
	msg.Text = payload
	return msg
}

// rememberShownButtons anota en el resultado los botones del último mensaje con botones del turno,
// o los borra si el turno lleva a otro paso sin botones nuevos.
func rememberShownButtons(sess *session.Session, result *StateResult) {
	var last *ButtonMessage
	for _, m := range result.Messages {
		if b, ok := m.(*ButtonMessage); ok {
			last = b
		}
	}
	if last == nil {
		if result.NextState != sess.CurrentState && sess.GetContext(CtxShownButtons) != "" {
			result.WithClearCtx(CtxShownButtons)
		}
		return
	}
	shown := shownButtons{State: result.NextState, Buttons: make(map[string]string, len(last.Buttons))}
	for _, b := range last.Buttons {
		if t := normalizeButtonTitle(b.Text); t != "" && b.Payload != "" {
			shown.Buttons[t] = b.Payload
		}
	}
	data, err := json.Marshal(shown)
	if err != nil {
		return
	}
	result.WithContext(CtxShownButtons, string(data))
}

// normalizeButtonTitle deja un título o lo escrito comparable: minúsculas, sin tildes, espacios
// colapsados y sin la puntuación final.
func normalizeButtonTitle(s string) string {
	repl := strings.NewReplacer("á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u", "ü", "u")
	s = repl.Replace(strings.ToLower(s))
	s = strings.Join(strings.Fields(s), " ")
	return strings.TrimRight(s, ".,;:!¡?¿ ")
}
