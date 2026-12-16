package aiagent

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/observability"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// DUDAS DE LA ORDEN (spec, «Dudas de la orden»): el asistente decide el código de la orden SOLO si se
// cumplen TODAS las condiciones, y lo decide este código, no el modelo (que solo puede pedir
// leer_orden y nunca ve el código):
//
//  1. Motivo cups_posible_mala_lectura (los demás motivos de la orden van a una persona con los
//     candidatos que dejó VALIDATE_OCR en escalation_note).
//  2. La foto de la orden de esa validación (CtxAIAgentOrderURL, que la escalación copia al entrar).
//  3. Un solo procedimiento con código en la lectura guardada (ocr_cups_json): con varios no se sabe
//     cuál es el dudoso ni se puede devolver la orden entera por el campo de CUPS sin tocar los demás.
//  4. El paso de origen recibe los CUPS por el campo del asesor (ReturnCommandCups).
//  5. El nombre leído sin diagnóstico escrito (nunca se asigna, ronda 8).
//  6. Las reglas del catálogo de hoy sobre ESE código: activo, sin contradicción con el nombre leído,
//     misma especialidad. Van antes de la segunda lectura: si fallan, ninguna lectura las cambia y no
//     se paga la llamada.
//  7. La segunda lectura (otro proveedor) segura y con el MISMO código que la lectura de OpenAI.
//
// Entonces devuelve al bot por el campo de CUPS (el mismo camino del asesor: el worker aplica los
// validadores, p. ej. AgentCupsQuantityProblem) con la cantidad leída. Si no, pasa a una persona.

// orderEntry es un procedimiento de la lectura guardada (services.CUPSEntry, sin importar services).
type orderEntry struct {
	Code          string `json:"cups_code"`
	Name          string `json:"cups_name"`
	Quantity      int    `json:"quantity"`
	ReadDoubtWith string `json:"read_doubt_with,omitempty"`
}

// ocrCupsKey es la lectura de la orden que VALIDATE_OCR validaba al escalar (la de OpenAI).
const ocrCupsKey = "ocr_cups_json"

// readOrder atiende leer_orden: decide el código o pasa el caso a una persona. Es terminal.
func (a *Agent) readOrder(ctx context.Context, st *stay) *sm.StateResult {
	start := time.Now()
	entry, cause := a.decideOrderCode(ctx, st)
	if cause != "" {
		a.logAction(ctx, st, actionReadOrder, cause, sinceMs(start))
		return a.handOff(ctx, st, cause, outcomePerson, "")
	}
	code := strings.TrimSpace(entry.Code)
	value := code
	if entry.Quantity > 0 {
		value += ":" + strconv.Itoa(entry.Quantity)
	}
	values, err := json.Marshal(map[string]string{sm.InputFieldKey: value})
	if err != nil {
		return a.handOff(ctx, st, "order_return_failed", outcomeError, "")
	}
	if err := a.ports.ReturnToBot(ctx, st.sess, sm.ReturnResume, values); err != nil {
		a.logAction(ctx, st, actionReadOrder, "error", sinceMs(start))
		if errors.Is(err, ErrNotMine) {
			return a.takeover(ctx, st)
		}
		slog.Warn("ai agent: return with the decided code failed", "session_id", st.sess.ID, "error", err)
		return a.handOff(ctx, st, "return_failed", outcomeError, "")
	}
	a.logAction(ctx, st, actionReadOrder, "decided", sinceMs(start))
	// Sin diagnóstico escrito (condición 5), el código no lleva dato de salud del paciente. «cups» es
	// la clave permitida de la traza para códigos CUPS.
	observability.Emit(observability.TraceSession(st.sess.ID), "asistente", "code_decided",
		observability.EmitOpts{Phone: st.sess.PhoneNumber, Attrs: map[string]interface{}{"cups": code}})
	return a.returned(ctx, st, sm.ReturnResume)
}

// decideOrderCode comprueba las condiciones en orden y devuelve el procedimiento decidido, o la causa
// (sin datos del paciente) por la que el caso va a una persona.
func (a *Agent) decideOrderCode(ctx context.Context, st *stay) (orderEntry, string) {
	sess := st.sess
	if st.reason != sm.EscalationReasonCupsPossibleMisread {
		return orderEntry{}, "order_not_decidable"
	}
	orderURL := sess.GetContext(sm.CtxAIAgentOrderURL)
	if orderURL == "" {
		return orderEntry{}, "order_no_url"
	}
	var entries []orderEntry
	if err := json.Unmarshal([]byte(sess.GetContext(ocrCupsKey)), &entries); err != nil ||
		len(entries) != 1 || strings.TrimSpace(entries[0].Code) == "" || entries[0].ReadDoubtWith != "" {
		return orderEntry{}, "order_not_one_procedure"
	}
	entry := entries[0]
	name := strings.TrimSpace(entry.Name)
	switch {
	case name == "":
		return orderEntry{}, "order_no_name"
	case sm.ReturnInputCommand(st.step) != sm.ReturnCommandCups:
		return orderEntry{}, "order_no_cups_field"
	case a.ports.HasDiagnosisMarker(name):
		return orderEntry{}, "order_diagnosis_written"
	}
	code := strings.TrimSpace(entry.Code)
	catalogName, active, err := a.ports.ActiveProcedureName(ctx, code)
	if err != nil {
		slog.Warn("ai agent: catalog lookup failed", "session_id", sess.ID, "error", err)
	}
	switch {
	case err != nil || !active:
		return orderEntry{}, "order_not_active"
	case a.ports.NamesConflict(name, catalogName):
		return orderEntry{}, "order_names_conflict"
	case a.ports.OtherSpecialty(name, catalogName):
		return orderEntry{}, "order_other_specialty"
	}
	reading, err := a.ports.ReadOrderCode(ctx, orderURL, name)
	switch {
	case err != nil:
		slog.Warn("ai agent: second order reading failed", "session_id", sess.ID, "error", err)
		return orderEntry{}, "order_read_failed"
	case !reading.Confident:
		return orderEntry{}, "order_not_confident"
	case strings.TrimSpace(reading.Code) != code:
		return orderEntry{}, "order_different_code"
	}
	return entry, ""
}
