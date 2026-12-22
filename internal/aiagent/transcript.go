package aiagent

import (
	"encoding/json"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Topes de la transcripción guardada en CtxAIAgentTranscript.
const (
	maxTranscriptEntries = 20
	maxTranscriptRunes   = 1000
	// maxNoteRunes es el tope de la nota de la duda de la orden que ve el asistente.
	maxNoteRunes = 600
	// maxAnswerPairs son las respuestas del paciente que viajan a la persona sin resumen del modelo.
	maxAnswerPairs = 3
)

// Quién dijo cada cosa en la transcripción.
const (
	rolePatient   = "paciente"
	roleBot       = "bot"
	roleAssistant = "asistente"
	// roleSystem son las notas del bot para el asistente (p. ej. una devolución rechazada).
	roleSystem = "sistema"
	// roleBlocked es un texto del modelo que el guard no dejó salir: solo va a la bitácora
	// (ai_agent_messages), nunca a la transcripción ni al paciente.
	roleBlocked = "bloqueado"
)

// entry es un mensaje de la transcripción.
type entry struct {
	Role string `json:"r"`
	Text string `json:"t"`
}

// transcript es la conversación con el asistente: sobrevive a un reinicio del bot porque vive en
// el contexto de la sesión.
type transcript []entry

// loadTranscript lee la transcripción de la sesión; sin clave o con un JSON roto, vacía.
func loadTranscript(sess *session.Session) transcript {
	return loadTranscriptRaw(sess.GetContext(sm.CtxAIAgentTranscript))
}

func loadTranscriptRaw(raw string) transcript {
	if raw == "" {
		return nil
	}
	var tr transcript
	if err := json.Unmarshal([]byte(raw), &tr); err != nil {
		return nil
	}
	return tr
}

// add devuelve la transcripción con el mensaje al final (recortado a maxTranscriptRunes), sin pasar
// de maxTranscriptEntries. Un texto vacío no entra.
func (t transcript) add(role, text string) transcript {
	text = strings.TrimSpace(text)
	if text == "" {
		return t
	}
	if r := []rune(text); len(r) > maxTranscriptRunes {
		text = string(r[:maxTranscriptRunes])
	}
	out := append(append(transcript(nil), t...), entry{Role: role, Text: text})
	if len(out) > maxTranscriptEntries {
		out = out[len(out)-maxTranscriptEntries:]
	}
	return out
}

// patientAnswers son las últimas preguntas del asistente con lo que contestó el paciente, en una línea para
// la persona; "" si no hubo ninguna.
func patientAnswers(t transcript) string {
	var pairs []string
	for i := 1; i < len(t); i++ {
		if t[i].Role == rolePatient && t[i-1].Role == roleAssistant {
			pairs = append(pairs, oneLine(t[i-1].Text)+" «"+oneLine(t[i].Text)+"»")
		}
	}
	text := strings.Join(pairs[max(0, len(pairs)-maxAnswerPairs):], "; ")
	if r := []rune(text); len(r) > maxSummaryRunes {
		text = string(r[len(r)-maxSummaryRunes:]) // lo último contestado es lo que importa
	}
	return text
}

// encode es la transcripción como se guarda en la sesión.
func (t transcript) encode() string {
	data, err := json.Marshal(t)
	if err != nil {
		return "[]"
	}
	return string(data)
}

// render es la transcripción como texto para el modelo, una línea por mensaje. Los saltos de línea
// de cada mensaje se pliegan en « / »: un mensaje nunca abre otra línea, así que el paciente no puede
// escribir una línea «sistema:» o «asistente:» que el modelo lea como de otro.
func (t transcript) render() string {
	var b strings.Builder
	for _, e := range t {
		b.WriteString(e.Role)
		b.WriteString(": ")
		b.WriteString(oneLine(e.Text))
		b.WriteString("\n")
	}
	return b.String()
}

// oneLine pliega cada tramo de saltos de línea (\n, \r, \v, \f, NEL, U+2028, U+2029) en « / ».
func oneLine(text string) string {
	var parts []string
	for _, f := range strings.FieldsFunc(text, isLineBreak) {
		if f = strings.TrimSpace(f); f != "" {
			parts = append(parts, f)
		}
	}
	return strings.Join(parts, " / ")
}

func isLineBreak(r rune) bool {
	switch r {
	case '\n', '\r', '\v', '\f', '\u0085', '\u2028', '\u2029':
		return true
	}
	return false
}
