package statemachine

// OutboundMessage es la interfaz para todos los tipos de mensajes salientes
type OutboundMessage interface {
	Type() string
}

// CtxLastBotMsg es la clave de contexto de sesión donde se guarda el último texto que el bot le
// envió al paciente. Sirve de contexto conversacional para la capa de recuperación IA.
const CtxLastBotMsg = "last_bot_msg"

// LastBotMsgMaxRunes es el tope (en runas) con que el worker guarda CtxLastBotMsg. Un texto que
// llega al tope está recortado: no se reenvía tal cual (HelpWordInterceptor).
const LastBotMsgMaxRunes = 600

// OutboundText devuelve el texto visible de un mensaje saliente (para historial/contexto). "" si el
// tipo no tiene texto legible.
func OutboundText(m OutboundMessage) string {
	switch v := m.(type) {
	case *TextMessage:
		return v.Text
	case *ButtonMessage:
		return v.Text
	case *ListMessage:
		return v.Body
	default:
		return ""
	}
}

// TextMessage es un mensaje de texto simple
type TextMessage struct {
	Text string
	// AgentPromise es la frase final de Text que promete un agente («Te voy a comunicar con…»),
	// puesta por WithEscalationText. Si la escalación se desvía, WithoutConnectionNotice la quita y
	// deja el resto. Vacía = el texto no promete nada.
	AgentPromise string
	// Author es quien firma el texto ante Néctar: "" (el bot de menús, lo de siempre) o
	// AuthorAssistant (el asistente virtual con IA). Los demás tipos de mensaje no lo llevan.
	Author string
	// UnsignedText es lo que sale en lugar de Text si Néctar apagó el asistente y hay que enviarlo sin firma
	// (sin la presentación «soy el asistente»). Vacía = Text.
	UnsignedText string
	// Presents: el texto lleva la presentación del asistente; el worker anota que el paciente ya la leyó
	// (CtxAIAgentPresented) solo si el envío sale.
	Presents bool
}

// AuthorAssistant marca un texto escrito por el asistente virtual (`"author":"assistant"` en Néctar).
const AuthorAssistant = "assistant"

func (m *TextMessage) Type() string { return "text" }

// Button representa un botón postback (máx 3 por mensaje)
type Button struct {
	Text    string
	Payload string
}

// ButtonMessage es un mensaje con botones interactivos
type ButtonMessage struct {
	Text    string
	Buttons []Button
}

func (m *ButtonMessage) Type() string { return "interactive_buttons" }

// ListSection es una sección de una lista interactiva
type ListSection struct {
	Title string
	Rows  []ListRow
}

// ListRow es una fila dentro de una sección de lista
type ListRow struct {
	ID          string
	Title       string
	Description string
}

// ListMessage es un mensaje con lista interactiva
type ListMessage struct {
	Body     string
	Title    string
	Sections []ListSection
}

func (m *ListMessage) Type() string { return "interactive_list" }
