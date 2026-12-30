// Package statemachine implementa la máquina de estados conversacional del bot: estados,
// handlers, interceptores, el auto-chain de estados automáticos y la fusión de mensajes salientes.
package statemachine

import "github.com/neuro-bot/neuro-bot/internal/utils"

// Límites CONSERVADORES de WhatsApp para fusionar (los reales: 4096 texto, 1024 body interactivo).
// Si la fusión excedería el tope, se dejan los mensajes separados: mejor 2 envíos que un 131009.
const (
	coalesceTextMax        = 3800
	coalesceInteractiveMax = 950
)

// CoalesceMessages fusiona los mensajes acumulados de UN turno (el auto-chain de machine.go
// concatena "texto de transición" + "prompt del siguiente estado" = 2-3 envíos cobrados por Bird
// con la misma información). Reglas:
//   - Textos consecutivos → un solo texto separado por línea en blanco.
//   - Texto(s) inmediatamente ANTES de botones/lista → se anteponen a su body (el patrón que el
//     saludo ya usaba a mano: greeting.go concatena la bienvenida al body del menú).
//   - Nunca fusiona hacia atrás (nada se pega DESPUÉS de un interactivo) ni interactivo+interactivo.
//   - No muta los mensajes originales.
//   - La firma (TextMessage.Author, el asistente virtual) se conserva: solo se fusionan textos con la
//     misma firma, y un texto firmado no entra en un interactivo (que es del bot de menús).
func CoalesceMessages(msgs []OutboundMessage) []OutboundMessage {
	if len(msgs) < 2 {
		return msgs
	}

	out := make([]OutboundMessage, 0, len(msgs))
	pending := ""       // textos acumulados aún no colocados
	pendingAuthor := "" // su firma (todos la misma)
	presents := false   // alguno lleva la presentación del asistente

	flush := func() {
		if pending != "" {
			out = append(out, &TextMessage{Text: pending, Author: pendingAuthor, Presents: presents})
			pending, pendingAuthor, presents = "", "", false
		}
	}

	for _, m := range msgs {
		switch v := m.(type) {
		case *TextMessage:
			switch {
			case v.UnsignedText != "":
				// Lleva un texto alterno propio: fusionado lo perdería.
				flush()
				out = append(out, m)
			case pending == "":
				pending, pendingAuthor, presents = v.Text, v.Author, v.Presents
			case v.Author == pendingAuthor && len([]rune(pending))+len([]rune(v.Text))+2 <= coalesceTextMax:
				pending += "\n\n" + v.Text
				presents = presents || v.Presents
			default:
				flush()
				pending, pendingAuthor, presents = v.Text, v.Author, v.Presents
			}
		case *ButtonMessage:
			if pending != "" && pendingAuthor == "" && len([]rune(pending))+len([]rune(v.Text))+2 <= coalesceInteractiveMax {
				merged := *v
				merged.Text = pending + "\n\n" + v.Text
				pending = ""
				out = append(out, &merged)
			} else {
				flush()
				out = append(out, m)
			}
		case *ListMessage:
			if pending != "" && pendingAuthor == "" && len([]rune(pending))+len([]rune(v.Body))+2 <= coalesceInteractiveMax {
				merged := *v
				merged.Body = pending + "\n\n" + v.Body
				pending = ""
				out = append(out, &merged)
			} else {
				flush()
				out = append(out, m)
			}
		default:
			flush()
			out = append(out, m)
		}
	}
	flush()
	return out
}

// SplitLongTexts parte los textos que WhatsApp rechazaría por largos (utils.WhatsAppTextMax) en varios
// mensajes seguidos, para que cada uno se envíe y se reintente por su cuenta. Va después de
// CoalesceMessages. No muta los mensajes originales.
func SplitLongTexts(msgs []OutboundMessage) []OutboundMessage {
	out := make([]OutboundMessage, 0, len(msgs))
	for _, m := range msgs {
		t, ok := m.(*TextMessage)
		if !ok {
			out = append(out, m)
			continue
		}
		parts := utils.SplitText(t.Text, utils.WhatsAppTextMax)
		if len(parts) == 1 {
			out = append(out, m)
			continue
		}
		for i, part := range parts {
			out = append(out, &TextMessage{Text: part, Author: t.Author, Presents: t.Presents && i == 0})
		}
	}
	return out
}
