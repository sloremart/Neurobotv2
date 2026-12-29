package handlers

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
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
	if len(cups) == 0 || slices.ContainsFunc(cups, func(c services.CUPSEntry) bool {
		return isMedicationApplicationProcedure(c.Name) || services.IsBloqueoCups(c.Code)
	}) {
		return false
	}
	return !slices.ContainsFunc(pending, func(l pendingLine) bool {
		// Puede ser uno que ya está en la lista: con otra cantidad, u otro contraste.
		return l.holdsOrder || l.matchesAny(cups) || services.LineHoldsWholeOrder(l.Name, append([]string{l.Code}, l.Candidates...))
	})
}

// matchesAny dice si el renglón puede ser uno de esos procedimientos, o va en la misma cita. No se miran sus candidatos: son amplios (toda
// resonancia lo es de una resonancia) y casi toda orden iría al asesor.
func (l pendingLine) matchesAny(cups []services.CUPSEntry) bool {
	return slices.ContainsFunc(cups, func(c services.CUPSEntry) bool {
		if l.Code != "" && services.CatalogCode(l.Code) == services.CatalogCode(c.Code) {
			return true
		}
		return services.MayBeSameStudy(l.Name, c.Name) || services.BookedTogether(l.Name, c.Name)
	})
}

func pendingLinesOf(sess *session.Session) []pendingLine {
	var lines []pendingLine
	_ = json.Unmarshal([]byte(sess.GetContext(ctxOCRPendingLines)), &lines)
	return lines
}

// mergePendingLines junta los pendientes de las hojas anteriores con los de esta, sin repetir.
func mergePendingLines(carried, fresh []pendingLine) []pendingLine {
	var out []pendingLine
	seen := map[string]bool{}
	for _, l := range slices.Concat(carried, fresh) {
		if key := services.CupsNameKey(l.Name) + "|" + l.Code; !seen[key] {
			seen[key] = true
			out = append(out, l)
		}
	}
	return out
}

// splitSolvedLines separa los pendientes que siguen de los que esta hoja ya trajo bien. Solo lo está el que dice lo
// mismo que algo válido, sin contar un contraste que no se entendía: parecerse no basta («RODILLA IZQUIERDA» no la
// resuelve «RODILLA DERECHA»), porque entonces se perdería sin que nadie lo vea. La foto más clara suele nombrarlo de
// otra forma: también vale si trajo uno de sus códigos candidatos y es el mismo estudio (SameStudyRead).
func splitSolvedLines(prev []pendingLine, validReads []services.CUPSEntry) (carried, solved []pendingLine) {
	used := make([]bool, len(validReads)) // una lectura más clara resuelve un solo renglón
	for _, l := range prev {
		if slices.ContainsFunc(validReads, func(read services.CUPSEntry) bool {
			return services.CompareUncodedReadings(services.CUPSEntry{Name: l.Name}, services.CUPSEntry{Name: read.Name}) != services.CupsNamesDiffer
		}) {
			solved = append(solved, l)
			continue
		}
		clearer := -1
		for i, read := range validReads {
			if !used[i] && l.hasCandidate(read.Code) && services.SameStudyRead(l.Name, read.Name) {
				clearer = i
				break
			}
		}
		if clearer >= 0 {
			used[clearer] = true
			solved = append(solved, l)
			continue
		}
		carried = append(carried, l)
	}
	return carried, solved
}

func (l pendingLine) hasCandidate(code string) bool {
	return slices.ContainsFunc(l.Candidates, func(c string) bool { return services.CatalogCode(c) == services.CatalogCode(code) })
}

// listedName es un nombre como va en CtxOCRUnreadNames, que separa con «; »: sin ese signo dentro.
func listedName(name string) string { return oneLine(strings.ReplaceAll(name, ";", ",")) }

// keptUnreadNames son los nombres sin leer que la sesión ya tenía de esta orden, menos los resueltos.
func keptUnreadNames(sess *session.Session, solved []pendingLine) []string {
	gone := withPendingLines(nil, solved)
	var kept []string
	for _, name := range strings.Split(sess.GetContext(sm.CtxOCRUnreadNames), "; ") {
		if name != "" && !slices.Contains(gone, oneLine(name)) {
			kept = append(kept, name)
		}
	}
	return kept
}

// pendingNotes es la nota del asesor para los pendientes de hojas anteriores.
func pendingNotes(lines []pendingLine) []string {
	notes := make([]string, 0, len(lines))
	for _, text := range withPendingLines(nil, lines) {
		notes = append(notes, fmt.Sprintf("RENGLÓN POR REVISAR: otra hoja de la orden dice «%s» y no se pudo leer bien.", text))
	}
	return notes
}

// holdsBySedation dice si el renglón pide sedación u otra cosa que obliga a mirar la orden entera, aunque no esté en
// su nombre.
func holdsBySedation(cup services.CUPSEntry) bool {
	return cup.IsSedated || services.LineHoldsWholeOrder(cup.Observations, nil)
}

// withPendingLines suma los pendientes a los nombres que ve el asesor, con el código leído si lo había.
func withPendingLines(names []string, lines []pendingLine) []string {
	for _, l := range lines {
		text := listedName(l.Name)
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
	b.WriteString("Puedes enviar aquí otra foto más clara, o escribir *asesor* si prefieres pedir ayuda con eso.\n\nSobre la lista de arriba: ")
	return b.String()
}

// uniqueNames quita los nombres repetidos sin cambiar el orden: la hoja nueva puede traer otra vez uno ya anotado.
func uniqueNames(names []string) []string {
	var out []string
	for _, n := range names {
		n = listedName(n)
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}
