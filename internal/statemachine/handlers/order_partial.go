package handlers

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
)

// ORDEN PARCIAL (decisión del dueño, 2026-12-28): un renglón en duda ya no detiene los procedimientos que sí se
// entendieron. El paciente ve en «¿Es correcto?» cuáles quedaron fuera y qué hacer con ellos (otra foto, que se
// suma a la orden, o «asesor»), y el asesor los ve en su resumen. Sigue yendo entera al asesor si el renglón cambia
// cómo se agenda el resto (canLeavePending).

// ctxOCRPendingLines guarda los renglones de la orden que no se entendieron (JSON []pendingLine), hasta que el
// paciente confirme o mande otra orden.
const ctxOCRPendingLines = "ocr_pending_lines"

// maxPendingShown es cuántos renglones pendientes se nombran al paciente: con los demás, solo cuántos son.
const maxPendingShown = 5

// pendingLine es un renglón que no se entendió: lo leído y los códigos que pudo ser.
type pendingLine struct {
	Name       string   `json:"nombre,omitempty"`
	Code       string   `json:"leido,omitempty"`
	Candidates []string `json:"candidatos,omitempty"`
	holdsOrder bool     // puede ser otro procedimiento de la misma orden: no se deja para después
}

// label es cómo se nombra el renglón.
func (l pendingLine) label() string {
	if name := oneLine(l.Name); name != "" {
		return truncate(name, maxOrderNameRunes)
	}
	return "código " + l.Code
}

// canLeavePending dice si lo entendido se puede agendar sin los renglones en duda.
func canLeavePending(cups []services.CUPSEntry, pending []pendingLine) bool {
	if len(cups) == 0 || slices.ContainsFunc(cups, func(c services.CUPSEntry) bool { return isMedicationApplicationProcedure(c.Name) }) {
		return false
	}
	return !slices.ContainsFunc(pending, func(l pendingLine) bool {
		// Puede ser uno que ya está en la lista: con otra cantidad, u otro contraste.
		return l.holdsOrder || l.matchesAny(cups) || services.LineHoldsWholeOrder(l.Name, append([]string{l.Code}, l.Candidates...))
	})
}

// matchesAny dice si el renglón puede ser uno de esos procedimientos. No se miran sus candidatos: son amplios (toda
// resonancia lo es de una resonancia) y el renglón desaparecería sin que nadie lo vea.
func (l pendingLine) matchesAny(cups []services.CUPSEntry) bool {
	return slices.ContainsFunc(cups, func(c services.CUPSEntry) bool {
		if l.Code != "" && services.CatalogCode(l.Code) == services.CatalogCode(c.Code) {
			return true
		}
		return services.MayBeSameStudy(l.Name, c.Name)
	})
}

func pendingLinesOf(sess *session.Session) []pendingLine {
	var lines []pendingLine
	_ = json.Unmarshal([]byte(sess.GetContext(ctxOCRPendingLines)), &lines)
	return lines
}

// mergePendingLines junta los pendientes de las hojas anteriores con los de esta, sin repetir y sin los que esta
// hoja ya trajo bien (cups).
func mergePendingLines(prev, fresh []pendingLine, cups []services.CUPSEntry) []pendingLine {
	var out []pendingLine
	seen := map[string]bool{}
	for _, l := range append(slices.Clone(prev), fresh...) {
		key := services.CupsNameKey(l.Name) + "|" + l.Code
		if !seen[key] && !l.matchesAny(cups) {
			seen[key] = true
			out = append(out, l)
		}
	}
	return out
}

// withPendingLines suma los pendientes a los nombres que ve el asesor, con el código leído si lo había.
func withPendingLines(names []string, lines []pendingLine) []string {
	for _, l := range lines {
		text := oneLine(l.Name)
		if l.Code != "" {
			text = strings.TrimSpace(fmt.Sprintf("%s (se leyó %s)", text, l.Code))
		}
		if !slices.Contains(names, text) {
			names = append(names, text)
		}
	}
	return names
}

// pendingNotice es el aviso al paciente, delante de «¿Es correcto?».
func pendingNotice(lines []pendingLine) string {
	if len(lines) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("⚠️ No pudimos leer bien esto de tu orden y *no quedará agendado* por ahora:\n")
	for _, l := range lines[:min(len(lines), maxPendingShown)] {
		b.WriteString("• " + l.label() + "\n")
	}
	if extra := len(lines) - maxPendingShown; extra > 0 {
		fmt.Fprintf(&b, "• y %d más\n", extra)
	}
	b.WriteString("Puedes enviar aquí otra foto más clara, o escribir *asesor* para que una persona lo revise.\n\nSobre la lista de arriba: ")
	return b.String()
}
