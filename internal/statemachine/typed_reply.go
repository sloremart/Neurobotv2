package statemachine

import (
	"encoding/json"
	"strings"
	"unicode"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/session"
)

// Título de botón o de fila de lista escrito = elegirlo (pedido del dueño, 2026-11-30; las listas,
// P1 de las pruebas del flujo completo). Un número que no recibe interactivos (Meta 131026: números
// de empresa, como el canal de pruebas de Néctar) o un paciente que escribe lo que ve contestaba
// «Sí, soy yo» y el paso lo contaba como intento fallido. La máquina recuerda las opciones del
// ÚLTIMO mensaje interactivo (botones o lista) y el paso donde se mostraron; en ese paso, un texto
// igual a un título (sin mayúsculas, tildes, emojis ni puntuación final) llega al handler como la
// pulsación, con el mismo contrato de un postback de Bird o Néctar. Dos opciones con el mismo
// título normalizado son ambiguas: ninguna se elige por texto.

// CtxShownButtons guarda las opciones mostradas: {"state": paso, "buttons": {título normalizado: payload}}.
const CtxShownButtons = "_shown_buttons"

type shownButtons struct {
	State   string            `json:"state"`
	Buttons map[string]string `json:"buttons"`
}

// typedReplyAsPostback traduce msg si su texto es el título de una opción mostrada en el paso actual.
func typedReplyAsPostback(sess *session.Session, msg bird.InboundMessage) bird.InboundMessage {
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
	payload, ok := shown.Buttons[NormalizeButtonTitle(msg.Text)]
	if !ok || payload == "" {
		return msg
	}
	msg.MessageType = "postback"
	msg.IsPostback = true
	msg.PostbackPayload = payload
	msg.Text = payload
	return msg
}

// ShownButtonTitle es el título normalizado de la opción mostrada con ese payload en el último mensaje
// interactivo, o "" si no se conoce (un botón de un mensaje más viejo).
func ShownButtonTitle(sess *session.Session, payload string) string {
	var shown shownButtons
	if payload == "" || json.Unmarshal([]byte(sess.GetContext(CtxShownButtons)), &shown) != nil {
		return ""
	}
	title := ""
	for t, p := range shown.Buttons {
		// Dos títulos con el mismo payload: el menor, para que no dependa del orden del mapa.
		if p == payload && (title == "" || t < title) {
			title = t
		}
	}
	return title
}

// rememberShownReplies anota en el resultado las opciones del último mensaje interactivo del turno
// (botones o filas de lista), o las borra si el turno lleva a otro paso sin opciones nuevas.
func rememberShownReplies(sess *session.Session, result *StateResult) {
	var options [][2]string // {título, payload}
	found := false
	for _, m := range result.Messages {
		switch v := m.(type) {
		case *ButtonMessage:
			found, options = true, options[:0]
			for _, b := range v.Buttons {
				options = append(options, [2]string{b.Text, b.Payload})
			}
		case *ListMessage:
			found, options = true, options[:0]
			for _, sec := range v.Sections {
				for _, r := range sec.Rows {
					options = append(options, [2]string{r.Title, r.ID})
				}
			}
		}
	}
	if !found {
		// Al entrar al asistente se conservan: puede llegar la pulsación de un botón de ese mensaje.
		if result.NextState != sess.CurrentState && result.NextState != StateAIAgent && sess.GetContext(CtxShownButtons) != "" {
			result.WithClearCtx(CtxShownButtons)
		}
		return
	}
	shown := shownButtons{State: result.NextState, Buttons: make(map[string]string, len(options))}
	ambiguous := make(map[string]bool)
	for _, o := range options {
		t := NormalizeButtonTitle(o[0])
		if t == "" || o[1] == "" || ambiguous[t] {
			continue
		}
		if _, dup := shown.Buttons[t]; dup {
			delete(shown.Buttons, t)
			ambiguous[t] = true
			continue
		}
		shown.Buttons[t] = o[1]
	}
	data, err := json.Marshal(shown)
	if err != nil {
		return
	}
	result.WithContext(CtxShownButtons, string(data))
}

// NormalizeButtonTitle deja un título o lo escrito comparable: minúsculas, sin tildes ni emojis,
// espacios colapsados y sin la puntuación final.
func NormalizeButtonTitle(s string) string {
	repl := strings.NewReplacer("á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u", "ü", "u")
	s = repl.Replace(strings.ToLower(s))
	// Los emojis y símbolos decorativos («💉 Aplicar medicamentos») no se escriben: fuera.
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.So, r) || unicode.Is(unicode.Sk, r) || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || r == '‍' || r == '️' {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	// Puntuación al final y signos de apertura al principio («¿Es correcto?»).
	return strings.TrimLeft(strings.TrimRight(s, ".,;:!¡?¿ "), "¿¡ ")
}
