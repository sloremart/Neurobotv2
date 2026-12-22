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
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// DUDAS DE LA ORDEN (spec, «Dudas de la orden»; regla cambiada por el dueño el 2026-12-15): el
// asistente decide el código de la orden SOLO si se cumplen TODAS las condiciones, y lo decide este
// código, no el modelo (que solo puede pedir leer_orden y nunca ve el código):
//
//  1. Motivo cups_posible_mala_lectura (los demás motivos de la orden van a una persona con los
//     candidatos que dejó VALIDATE_OCR en escalation_note).
//  2. La foto de la orden de esa validación (CtxAIAgentOrderURL, que la escalación copia al entrar).
//  3. Un solo procedimiento con código en la lectura guardada (ocr_cups_json): con varios no se sabe
//     cuál es el dudoso ni se puede devolver la orden entera por el campo de CUPS sin tocar los demás.
//  4. El paso de origen recibe los CUPS por el campo del asesor (ReturnCommandCups).
//  5. El nombre leído sin diagnóstico escrito (nunca se asigna, ronda 8).
//  6. Los candidatos de la duda (CtxAIAgentOrderCandidates: los códigos que VALIDATE_OCR puso en la
//     nota del agente). Sin ellos no hay entre qué elegir.
//
// Las condiciones 1-6 son gratis y van antes de la segunda lectura (de pago). Después:
//
//  7. La segunda lectura (otro proveedor) segura y con código.
//  8. Ese código es uno de los candidatos (el código de OpenAI que falló nunca lo es).
//  9. Las reglas del catálogo de hoy sobre ESE código: activo, sin contradicción con el nombre leído,
//     misma especialidad, y el nombre leído es el MISMO procedimiento que el del catálogo
//     (CompareCupsNames igual, el criterio con que VALIDATE_OCR corrige; solo por prefijo es duda).
//
// Entonces devuelve al bot ese código por el campo de CUPS (el mismo camino del asesor: el worker
// aplica los validadores, p. ej. AgentCupsQuantityProblem) con la cantidad leída. Si no, pasa a una
// persona.

// orderEntry es un procedimiento de la lectura guardada (services.CUPSEntry, sin importar services).
type orderEntry struct {
	Code          string `json:"cups_code"`
	Name          string `json:"cups_name"`
	Quantity      int    `json:"quantity"`
	ReadDoubtWith string `json:"read_doubt_with,omitempty"`
}

// orderPhotoAgainText es lo que el asistente le dice al paciente cuando la segunda lectura no salió
// segura y lo devuelve al bot a pedir otra foto (el bot la pide enseguida: aquí va solo el porqué).
const orderPhotoAgainText = "No logré leer con seguridad el código de tu orden; necesito una foto más clara y completa."

// ocrCupsKey es la lectura de la orden que VALIDATE_OCR validaba al escalar (la de OpenAI).
const ocrCupsKey = "ocr_cups_json"

// readOrder atiende leer_orden: decide el código, pide otra foto (askOrderPhotoAgain) o pasa el caso
// a una persona. Es terminal.
func (a *Agent) readOrder(ctx context.Context, st *stay) *sm.StateResult {
	start := time.Now()
	entry, cause := a.decideOrderCode(ctx, st)
	if cause != "" {
		a.logAction(ctx, st, actionReadOrder, cause, "", sinceMs(start))
		if cause == "order_not_confident" {
			if r := a.askOrderPhotoAgain(ctx, st); r != nil {
				return r
			}
		}
		return a.handOff(ctx, st, cause, outcomePerson, "")
	}
	code := entry.Code
	value := code
	if entry.Quantity > 0 {
		value += ":" + strconv.Itoa(entry.Quantity)
	}
	values, err := json.Marshal(map[string]string{sm.InputFieldKey: value})
	if err != nil {
		return a.handOff(ctx, st, "order_return_failed", outcomeError, "")
	}
	if err := a.ports.ReturnToBot(ctx, st.sess, sm.ReturnResume, values); err != nil {
		a.logAction(ctx, st, actionReadOrder, "error", "", sinceMs(start))
		if errors.Is(err, ErrNotMine) {
			return a.takeover(ctx, st)
		}
		slog.Warn("ai agent: return with the decided code failed", "session_id", st.sess.ID, "error", err)
		return a.handOff(ctx, st, "return_failed", outcomeError, "")
	}
	a.logAction(ctx, st, actionReadOrder, "decided", code, sinceMs(start))
	// Sin diagnóstico escrito (condición 5), el código no lleva dato de salud del paciente. «cups» es
	// la clave permitida de la traza para códigos CUPS.
	observability.Emit(observability.TraceSession(st.sess.ID), "asistente", "code_decided",
		observability.EmitOpts{Phone: st.sess.PhoneNumber, Attrs: map[string]interface{}{"cups": code}})
	return a.returned(ctx, st, sm.ReturnResume)
}

// askOrderPhotoAgain: la segunda lectura no salió segura, así que otra foto puede resolverlo. La
// primera vez que pasa en el paso, el asistente se lo explica al paciente y lo devuelve al bot con la
// salida que pide de nuevo la foto (la que leerá como una orden nueva). Devuelve nil —y el caso va a
// una persona, como antes— si ya pasó una vez en este paso, si la orden ya se leyó dos veces con el mismo
// resultado, si el paso no tiene esa salida o si la
// devolución falla.
func (a *Agent) askOrderPhotoAgain(ctx context.Context, st *stay) *sm.StateResult {
	stays, _ := sm.AIAgentEntryCount(st.sess, st.step)
	if st.firstTurn {
		stays++ // la entrada de este turno aún no está en la sesión
	}
	option := orderPhotoAgainOption(st.sess, st.step)
	last, _ := sm.LastOrderReading(st.sess)
	if stays > 1 || last.Times > 1 || option == "" {
		return nil
	}
	if err := a.ports.ReturnToBot(ctx, st.sess, option, nil); err != nil {
		if errors.Is(err, ErrNotMine) {
			return a.takeover(ctx, st)
		}
		slog.Warn("ai agent: return to ask for the order photo failed", "session_id", st.sess.ID, "error", err)
		return nil
	}
	a.logMessage(ctx, st, roleAssistant, orderPhotoAgainText)
	st.tr = st.tr.add(roleAssistant, orderPhotoAgainText)
	r := a.returned(ctx, st, option)
	r.Messages = append(r.Messages, signed(orderPhotoAgainText))
	return r
}

// orderPhotoAgainOption es el valor de la salida del paso que pide de nuevo la foto de la orden (la
// registra handlers: retoma en UPLOAD_MEDICAL_ORDER sin dato), o "" si el paso no la tiene.
func orderPhotoAgainOption(sess *session.Session, step string) string {
	for _, o := range sm.ReturnOptionsFor(sess, step) {
		if o.Target == sm.StateUploadMedicalOrder && o.NoInput && o.Data == "" && !o.Close {
			return o.Value
		}
	}
	return ""
}

// decideOrderCode comprueba las condiciones en orden y devuelve el procedimiento decidido (con el
// código de la segunda lectura y la cantidad leída), o la causa (sin datos del paciente) por la que el
// caso va a una persona.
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
	candidates := orderCandidates(sess)
	if len(candidates) == 0 {
		return orderEntry{}, "order_no_candidates"
	}
	reading, err := a.ports.ReadOrderCode(ctx, orderURL, name)
	// La lectura se cobra aunque falle o no sea segura: su uso va a la bitácora siempre que se llamó
	// al modelo.
	if reading.Model != "" {
		a.addOrderUsage(ctx, st, reading)
	}
	code := strings.TrimSpace(reading.Code)
	switch {
	case err != nil:
		slog.Warn("ai agent: second order reading failed", "session_id", sess.ID, "error", err)
		return orderEntry{}, "order_read_failed"
	case !reading.Confident || code == "":
		return orderEntry{}, "order_not_confident"
	case !candidates[code]:
		return orderEntry{}, "order_not_candidate"
	}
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
	case !a.ports.SameProcedure(name, catalogName):
		return orderEntry{}, "order_name_not_equal"
	}
	entry.Code = code
	return entry, ""
}

// orderCandidates son los códigos candidatos de la duda (CtxAIAgentOrderCandidates). Un JSON roto es
// como no tenerlos: el caso va a una persona.
func orderCandidates(sess *session.Session) map[string]bool {
	var list []string
	if err := json.Unmarshal([]byte(sess.GetContext(sm.CtxAIAgentOrderCandidates)), &list); err != nil {
		return nil
	}
	set := make(map[string]bool, len(list))
	for _, c := range list {
		if c = strings.TrimSpace(c); c != "" {
			set[c] = true
		}
	}
	return set
}
