package statemachine

import (
	"encoding/json"

	"github.com/neuro-bot/neuro-bot/internal/session"
)

// UnattendedWait es la espera de un caso que se pasó a una persona y que ningún asesor tomó: el asistente lo sabe
// cuando el paciente vuelve con él.
type UnattendedWait struct {
	// Minutes es lo que esperó; 0 = no se sabe.
	Minutes int `json:"minutes,omitempty"`
	// Note es la nota que se le dejó al asesor.
	Note string `json:"note,omitempty"`
}

// UnattendedWaitOf es la espera de la sesión que se acaba de retomar, con la nota de su escalación.
func UnattendedWaitOf(sess *session.Session, note string) UnattendedWait {
	w := UnattendedWait{Note: note}
	if sess.EscalatedAt != nil && sess.ResumedAt != nil {
		w.Minutes = max(0, int(sess.ResumedAt.Sub(*sess.EscalatedAt).Minutes()))
	}
	return w
}

// Encode es el valor de CtxAIAgentUnattended.
func (w UnattendedWait) Encode() string {
	data, err := json.Marshal(w)
	if err != nil {
		return "{}"
	}
	return string(data)
}

// LastUnattendedWait lee la espera sin respuesta de la sesión; ok=false si no hubo.
func LastUnattendedWait(sess *session.Session) (UnattendedWait, bool) {
	var w UnattendedWait
	raw := sess.GetContext(CtxAIAgentUnattended)
	if raw == "" || json.Unmarshal([]byte(raw), &w) != nil {
		return UnattendedWait{}, false
	}
	return w, true
}
