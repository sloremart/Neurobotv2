package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// Consolidación de órdenes EMG/NC de Fisiatría (docs/DISENO-CONSOLIDACION-EMG-CITAS.md).
// Se llega aquí cuando la orden trae SOLO CUPS dependientes/NC del bloque de Fisiatría (G2/G3) sin EMG
// (G1) — detectado por services.IsFisiatriaDependentOnly en confirmOCRResultHandler.

// Lo leído de la 1.ª orden mientras se lee la de la EMG: sus CUPS y los nombres que no se pudieron leer. Siguen
// guardados si la de EMG queda en duda, para que otra foto reemplace solo esa orden; VALIDATE_OCR los borra al
// resolverla y no pasan a otra orden ni a otro trámite. ctxEmgOrderDoubted dice que la orden de EMG ya quedó una vez
// sin resolver: si la foto que sigue es de otra orden, no se une a la primera (otherOrderAfterDoubt).
const (
	ctxEmgDepCups      = "emg_dep_cups_json"
	ctxEmgDepUnread    = "emg_dep_unread_names"
	ctxEmgOrderDoubted = "emg_order_doubted"
)

var emgDepKeys = []string{ctxEmgDepCups, ctxEmgDepUnread, ctxEmgOrderDoubted}

// ctxEmgFirstOrderLeft son los renglones de la primera orden (JSON de CUPS) que quedaron sin agendar porque el paciente
// mandó otra en vez de la de EMG: para el aviso de «¿Es correcto?» y el resumen del asesor. Dura hasta que otra hoja los
// traiga, un asesor escriba los CUPS o empiece otro trámite.
const ctxEmgFirstOrderLeft = "emg_first_order_left"

// firstOrderLeftNotice es el aviso al paciente, delante de «¿Es correcto?».
const firstOrderLeftNotice = "⚠️ Lo de tu orden anterior que no esté en esta lista *no quedará agendado*"

// firstOrderNotice es el aviso de lo que quedó de la primera orden, según si en la lista ya está la EMG; "" sin nada.
func firstOrderNotice(left, cups []services.CUPSEntry) string {
	if len(left) == 0 {
		return ""
	}
	if slices.ContainsFunc(cups, func(c services.CUPSEntry) bool {
		return slices.Contains(services.FisiatriaEmgCodes(), utils.BaseCupCode(c.Code))
	}) {
		return firstOrderLeftNotice + ". Si lo necesitas, escribe *asesor*.\n\n"
	}
	return firstOrderLeftNotice + ": para eso hace falta la orden de la *electromiografía (EMG)*.\n\n"
}

// readingEmgOrder dice si la orden en curso es la de EMG, con lo de la 1.ª guardado.
func readingEmgOrder(sess *session.Session) bool {
	return sess != nil && sess.GetContext(ctxEmgDepCups) != ""
}

// otherOrderAfterDoubt dice si, tras una duda en la orden de EMG, el paciente mandó otra orden: la foto no trae nada
// del bloque de la EMG, ni por código ni por nombre. Unida a la primera pediría otra vez la EMG y no se agendaría.
func otherOrderAfterDoubt(sess *session.Session, read []services.CUPSEntry) bool {
	return readingEmgOrder(sess) && sess.GetContext(ctxEmgOrderDoubted) != "" && sess.GetContext(ctxOrderFileRead) != "" && !mayBringEmg(read)
}

// mayBringEmg dice si lo que leyó la foto (sin lo de la primera orden) trae algo del bloque de la EMG, o puede traerlo.
func mayBringEmg(read []services.CUPSEntry) bool {
	return slices.ContainsFunc(read, func(c services.CUPSEntry) bool {
		return !c.FirstOrder && services.MayBeEmgBlock(c.Code, c.Name)
	})
}

// savedCups son los CUPS guardados en esa clave.
func savedCups(sess *session.Session, key string) []services.CUPSEntry {
	var cups []services.CUPSEntry
	_ = json.Unmarshal([]byte(sess.GetContext(key)), &cups)
	return cups
}

// firstOrderLeftLine nombra para el asesor lo que quedó de la primera orden.
func firstOrderLeftLine(sess *session.Session) string {
	var names []string
	for _, c := range savedCups(sess, ctxEmgFirstOrderLeft) {
		names = append(names, fmt.Sprintf("%s (%s x%d)", oneLine(c.Name), c.Code, max(c.Quantity, 1)))
	}
	return strings.Join(names, "; ")
}

// orderJSONForAgent es lo leído de la orden como lo ve el asesor de Bird, sin el dato interno de la unión (ReadAs).
func orderJSONForAgent(sess *session.Session) string {
	cups := savedCups(sess, "ocr_cups_json")
	if len(cups) == 0 {
		return sess.GetContext("ocr_cups_json")
	}
	raw, _ := json.Marshal(withoutReadAs(cups))
	return string(raw)
}

// withoutReadAs quita de los CUPS lo que solo sirve para unir las órdenes.
func withoutReadAs(cups []services.CUPSEntry) []services.CUPSEntry {
	for i := range cups {
		cups[i].ReadAs = ""
	}
	return cups
}

// askEmgOrderPrompt arma el prompt "¿tienes la orden de la EMG?".
func askEmgOrderPrompt() *sm.StateResult {
	return sm.NewResult(sm.StateAskEmgOrder).
		WithButtons(
			"Estos procedimientos (neuroconducción / onda F / reflejo H) se realizan *junto con una electromiografía (EMG)*, que no vino en esta orden.\n\n¿Tienes también la *orden de la electromiografía*?",
			sm.Button{Text: "Sí, la tengo", Payload: "emg_order_yes"},
			sm.Button{Text: "No la tengo", Payload: "emg_order_no"},
		)
}

// CHECK_EMG_CONSOLIDATION (auto): busca una cita EMG futura pendiente del paciente. Si existe, ofrece
// consolidar (agregar estos CUPS a esa cita); si no, pregunta si tiene la orden de la EMG.
func checkEmgConsolidationHandler(apptSvc *services.AppointmentService) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, _ bird.InboundMessage) (*sm.StateResult, error) {
		patientID := sess.GetContext("patient_id")
		if apptSvc == nil || patientID == "" {
			return askEmgOrderPrompt(), nil
		}
		appt, err := apptSvc.FindPendingEmgAppointment(ctx, patientID, services.FisiatriaEmgCodes())
		if err != nil {
			slog.Warn("emg_consolidation: find pending emg appointment", "error", err)
			return askEmgOrderPrompt(), nil
		}
		if appt == nil {
			return askEmgOrderPrompt(), nil
		}
		return sm.NewResult(sm.StateConfirmConsolidate).
			WithContext("consolidate_appt_id", appt.ID).
			WithButtons(
				fmt.Sprintf("Ya tienes una cita el *%s* que incluye tu *electromiografía*.\n\nEstos procedimientos se realizan en esa misma sesión, así que los agregaremos a *esa cita* (no necesitas una aparte). ¿Confirmas?", emgConsolidationDate(appt.Date)),
				sm.Button{Text: "Sí, agregar", Payload: "consolidate_yes"},
				sm.Button{Text: "No", Payload: "consolidate_no"},
			).
			WithEvent("emg_consolidation_offer", map[string]interface{}{"appt_id": appt.ID}), nil
	}
}

// CONFIRM_CONSOLIDATE (interactivo): confirma agregar los CUPS a la cita EMG existente.
func confirmConsolidateHandler(apptSvc *services.AppointmentService) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		result, selected := sm.ValidateButtonResponse(sess, msg, "consolidate_yes", "consolidate_no")
		if result != nil {
			// Reintentos agotados: el paciente recibe el aviso de la escalación, no la pregunta otra vez.
			if result.NextState == sm.StateEscalateToAgent {
				return result, nil
			}
			result.Messages = []sm.OutboundMessage{&sm.ButtonMessage{
				Text: "¿Confirmas agregar estos procedimientos a tu cita existente?",
				Buttons: []sm.Button{
					{Text: "Sí, agregar", Payload: "consolidate_yes"},
					{Text: "No", Payload: "consolidate_no"},
				},
			}}
			return result, nil
		}

		switch selected {
		case "consolidate_no":
			// No quiere agregar a esa cita → ofrecer subir la orden de la EMG.
			return askEmgOrderPrompt(), nil

		case "consolidate_yes":
			if apptSvc == nil {
				return escalateEmg("No pudimos agregar los procedimientos automáticamente."), nil
			}
			apptID := sess.GetContext("consolidate_appt_id")
			appt, _, err := apptSvc.FindBlockByAppointmentID(ctx, apptID)
			if err != nil || appt == nil {
				//nolint:nilerr // se maneja escalando a agente, no se propaga el error a la FSM.
				return escalateEmg("No pude cargar tu cita."), nil
			}
			var newCups []services.CUPSEntry
			if uerr := json.Unmarshal([]byte(sess.GetContext("ocr_cups_json")), &newCups); uerr != nil || len(newCups) == 0 {
				//nolint:nilerr // se maneja escalando a agente, no se propaga el error a la FSM.
				return escalateEmg("No pudimos procesar los procedimientos."), nil
			}
			res, err := apptSvc.ConsolidateIntoAppointment(ctx, appt, newCups, sess.GetContext("patient_contract"))
			if err != nil {
				// H145: tope mensual MRC alcanzado — regla ABSOLUTA: no se agrega consumo. Al
				// paciente NO se le habla de límites: solo que por ahora no hay disponibilidad y
				// que su cita original sigue intacta. El motivo real queda en el flow_event.
				if errors.Is(err, services.ErrMRCLimitReached) {
					observability.Emit(observability.TraceSession(sess.ID), "agendar", "mrc_limit_blocked",
						observability.EmitOpts{Phone: sess.PhoneNumber, Reason: "emg_consolidation"})
					return buildAutoCloseResult("Por ahora no hay disponibilidad para agregar estos procedimientos a tu cita. Tu cita original se mantiene sin cambios. Puedes intentarlo de nuevo más adelante.").
						WithEvent("mrc_limit_blocked", map[string]interface{}{"appt_id": apptID, "source": "emg_consolidation"}), nil
				}
				slog.Warn("emg_consolidation: consolidate failed", "appt_id", apptID, "error", err)
				return escalateEmg("No pudimos agregar los procedimientos a tu cita."), nil
			}
			if res.NeedsReschedule {
				// Defensivo: con orden dependiente-sola el bloque no crece; si pasa, reprogramación manual.
				return escalateEmg("Tu cita necesita reprogramarse para incluir estos procedimientos."), nil
			}
			return buildAutoCloseResult(fmt.Sprintf("Listo ✅ Agregamos estos procedimientos a tu cita del *%s*. Se realizarán en la misma sesión — no necesitas otra cita.", emgConsolidationDate(appt.Date))).
				WithEvent("emg_consolidated", map[string]interface{}{"appt_id": apptID, "added": res.AddedCups}), nil
		}
		return sm.NewResult(sess.CurrentState), nil
	}
}

// ASK_EMG_ORDER (interactivo): ¿tiene la orden de la EMG? Sí → subirla; No → avisar y cerrar.
func askEmgOrderHandler() sm.StateHandler {
	return func(_ context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		result, selected := sm.ValidateButtonResponse(sess, msg, "emg_order_yes", "emg_order_no")
		if result != nil {
			// Reintentos agotados: el paciente recibe el aviso de la escalación, no la pregunta otra vez.
			if result.NextState == sm.StateEscalateToAgent {
				return result, nil
			}
			result.Messages = []sm.OutboundMessage{&sm.ButtonMessage{
				Text: "¿Tienes también la *orden de la electromiografía (EMG)*?",
				Buttons: []sm.Button{
					{Text: "Sí, la tengo", Payload: "emg_order_yes"},
					{Text: "No la tengo", Payload: "emg_order_no"},
				},
			}}
			return result, nil
		}

		switch selected {
		case "emg_order_yes":
			// Guardar los dependientes de la 1ª orden para fusionarlos con la EMG de la 2ª.
			return sm.NewResult(sm.StateUploadEmgOrder).
				WithContext(ctxEmgDepCups, sess.GetContext("ocr_cups_json")).
				WithContext(ctxEmgDepUnread, sess.GetContext(sm.CtxOCRUnreadNames)).
				WithClearCtx(ctxEmgOrderDoubted).
				WithText("Perfecto. Envía una *foto clara* o *PDF* de la orden de la *electromiografía*."), nil
		case "emg_order_no":
			return buildAutoCloseResult("Para agendar estos procedimientos necesitas primero la *orden de la electromiografía (EMG)*. Cuando la tengas, escríbenos y agendamos todo junto.").
				WithEvent("emg_order_missing", nil), nil
		}
		return sm.NewResult(sess.CurrentState), nil
	}
}

// UPLOAD_EMG_ORDER (interactivo): recibe la 2ª foto (orden EMG), corre OCR y FUSIONA sus CUPS con los
// dependientes de la 1ª orden → vuelve a VALIDATE_OCR para agendar UNA sola cita (ya con EMG el bloque
// es válido y sigue el flujo normal).
func uploadEmgOrderHandler(ocrSvc *services.OCRService, birdClient *bird.Client, cfg *config.Config) sm.StateHandler {
	return withFreshOrderURL(func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		switch msg.MessageType {
		case "image", "document":
			mediaURL := msg.ImageURL
			if msg.MessageType == "document" {
				mediaURL = msg.DocumentURL
			}
			if mediaURL == "" {
				return sm.NewResult(sess.CurrentState).
					WithText("No pudimos obtener el archivo. Envía otra foto o PDF de la orden de la EMG."), nil
			}
			ocrResult, err := ocrSvc.AnalyzeDocument(ctx, mediaURL)
			if err != nil || !ocrResult.Success || len(ocrResult.Cups) == 0 {
				// Cuenta para el tope de lecturas fallidas de la orden (B-05), con la causa que guardaría
				// processOrderMedia: a la maxFailedOrderReads-ésima se escala en vez de re-pedir la foto.
				cause := sm.OCRFailureNoProcedures
				var data map[string]interface{}
				if ocrResult != nil {
					data = emptyReadingData(ocrResult)
				}
				switch {
				case errors.Is(err, context.DeadlineExceeded):
					cause = "ocr_timeout"
				case err != nil:
					cause = "ocr_error"
				case ocrResult.Error != "":
					cause = ocrResult.Error
				}
				//nolint:nilerr // el fallo de OCR se maneja re-pidiendo la foto, no se propaga a la FSM.
				return capFailedOrderReads(sess, sm.NewResult(sess.CurrentState).
					WithButtons("No pudimos leer la orden de la EMG. ¿Qué deseas hacer?", ocrRetryButtons(birdClient, sess, cfg)...). //nolint:contextcheck // el cliente de mensajería no toma ctx (patrón existente: HasAvailableAgents)
					WithContext(sm.CtxOCRFailureCause, cause).
					WithEvent("emg_ocr_failed", data)), nil
			}

			// Fusionar EMG (2ª orden) + dependientes (1ª orden).
			mergedJSON, emgN, depN := services.MergeEmgAndDependentCups(ocrResult.Cups, sess.GetContext(ctxEmgDepCups))

			r := sm.NewResult(sm.StateValidateOCR)
			// Lo que no se leyó de una foto anterior de la EMG ya no cuenta: solo lo de la 1.ª orden.
			if unread, ok := sess.Context[ctxEmgDepUnread]; ok {
				r.WithContext(sm.CtxOCRUnreadNames, unread)
			}
			return r.
				WithContext("ocr_cups_json", mergedJSON).
				// Los dependientes llegan validados: lo que no se pueda agendar sale de esta orden.
				WithContext(ctxOCROrderURL, mediaURL).
				WithContext(ctxOrderFileRead, "1").
				WithClearCtx(sm.CtxOCRFailureCause, sm.CtxOCRFailedReads).
				WithEvent("emg_order_merged", map[string]interface{}{"emg_cups": emgN, "dep_cups": depN}), nil

		default:
			if msg.IsPostback && msg.PostbackPayload == sm.EscalateAgentPayload {
				return sm.NewResult(sm.StateEscalateToAgent).
					WithEscalationText("", "En un momento un asesor se comunicará contigo.").
					WithContext(sm.CtxEscalationReason, sm.EscalationReasonEmgAskedForAgent).
					WithContext(sm.CtxPatientAskedForAgent, "1"), nil
			}
			text := "Por favor envía una *foto* o *PDF* de la orden de la electromiografía."
			if sentLink(msg) {
				text = orderLinkEmgText
			}
			return sm.NewResult(sess.CurrentState).WithText(text), nil
		}
	})
}

// escalateEmg construye una escalada a agente con mensaje.
// emgAgentPromise es la promesa de agente de las escalaciones de la consolidación EMG (marcada para los
// desvíos sin asesores).
const emgAgentPromise = "Te comunico con un agente."

func escalateEmg(context string) *sm.StateResult {
	return sm.NewResult(sm.StateEscalateToAgent).
		WithEscalationText(context, emgAgentPromise).
		WithContext(sm.CtxEscalationReason, sm.EscalationReasonEmgConsolidationFailed)
}

// emgConsolidationDate es la fecha de la cita existente como la lee el paciente («Martes 1 de
// Diciembre de 2026»), no en ISO crudo (menor de las pruebas del flujo completo, 2026-11-30).
func emgConsolidationDate(t time.Time) string {
	return utils.FormatFriendlyDate(t)
}
