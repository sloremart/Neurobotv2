package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/repository"
	"github.com/neuro-bot/neuro-bot/internal/repository/local"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// RegisterMedicalOrderHandlers registra los handlers de Orden Médica y OCR (Fase 8).
// apptSvc habilita la consolidación de órdenes EMG/NC (puede ser nil: en ese caso, ante una orden
// dependiente-sola, el flujo pide la orden de la EMG en lugar de consolidar).
// medRepo se usa para bloquear órdenes de inyección/infusión cuando el paciente no tiene
// autorización en medication_pending (evita que el flujo de orden eluda la validación de medicamentos).
func RegisterMedicalOrderHandlers(m *sm.Machine, ocrSvc *services.OCRService, procedureRepo repository.ProcedureRepository, birdClient *bird.Client, wlRepo WaitingListCreator, apptSvc *services.AppointmentService, medRepo *local.MedicationPendingRepo, cfg *config.Config) {
	m.Register(sm.StateAskMedicalOrder, askMedicalOrderHandler(wlRepo, ocrSvc, birdClient, cfg))
	m.Register(sm.StateSelectWaitingList, selectWaitingListHandler(wlRepo))
	sm.RegisterReturnMenu(sm.StateSelectWaitingList, waitingListReturnOptions)
	m.Register(sm.StateUploadMedicalOrder, uploadMedicalOrderHandlerFor(m, ocrSvc, birdClient, cfg))
	// La segunda lectura del código la hace el OCR; sin él (nil) se salta ese paso.
	var cupsReader CupsCodeReader
	if ocrSvc != nil {
		cupsReader = ocrSvc
	}
	var medications medicationFinder // un *MedicationPendingRepo nil no debe pasar por presente
	if medRepo != nil {
		medications = medRepo
	}
	m.Register(sm.StateValidateOCR, validateOCRHandler(procedureRepo, cupsReader, medications))
	m.Register(sm.StateConfirmOCRResult, confirmOCRResultHandler(procedureRepo, birdClient, cfg))
	m.Register(sm.StateOCRFailed, ocrFailedHandler(birdClient, cfg))
	m.Register(sm.StateAskManualCups, askManualCupsHandler(procedureRepo))
	m.Register(sm.StateSelectProcedure, selectProcedureHandler())
	sm.RegisterReturnMenu(sm.StateSelectProcedure, procedureReturnOptions)
	sm.RegisterResolveGuard(sm.StateSelectProcedure, sm.ResolveGuardPendingReturn)

	// Retorno del agente de Néctar en los pasos de la orden médica: escribe los CUPS que leyó de
	// la orden y el comando de CUPS del asesor (el de `/bot cups`) los inyecta en VALIDATE_OCR.
	// Ningún paso sabría leer ese texto: lo mandaría de nuevo a escalar.
	for _, step := range []string{
		sm.StateAskMedicalOrder, sm.StateUploadMedicalOrder, sm.StateValidateOCR,
		sm.StateOCRFailed, sm.StateConfirmOCRResult, sm.StateAskManualCups,
	} {
		sm.RegisterReturnInput(step, agentCupsReturnInput(procedureRepo))
		sm.RegisterResumeLabel(step, agentCupsResumeLabel)
		// Sin los CUPS leídos de la orden el flujo no sigue: queda esperando el retorno del agente.
		sm.RegisterResolveGuard(step, sm.ResolveGuardPendingReturn)
	}
	// Reintentar la subida de la foto (`/bot resume UPLOAD_MEDICAL_ORDER`): no lleva dato.
	askOrderAgain := sm.ReturnOption{
		Label: "Pedir de nuevo la foto de la orden", Value: "pedir_orden",
		Target: sm.StateUploadMedicalOrder, NoInput: true,
	}
	askEmgOrderAgain := sm.ReturnOption{
		Label: "Pedir de nuevo la foto de la orden de EMG", Value: "pedir_orden_emg",
		Target: sm.StateUploadEmgOrder, NoInput: true,
	}
	for _, step := range []string{sm.StateUploadMedicalOrder, sm.StateOCRFailed} {
		sm.RegisterStaticReturnMenu(step, askOrderAgain)
	}
	// Con la duda en la orden de EMG va primero la foto de esa misma orden, que conserva lo leído de la primera; si el
	// paciente tiene otra, se empieza de nuevo con ella.
	askOtherOrder := sm.ReturnOption{
		Label: "Pedir la foto de OTRA orden, no la de EMG (descarta lo leído hasta ahora)", Value: "pedir_orden",
		Target: sm.StateUploadMedicalOrder, NoInput: true, Clear: emgDepKeys,
	}
	sm.RegisterReturnMenu(sm.StateValidateOCR, func(sess *session.Session) []sm.ReturnOption {
		if readingEmgOrder(sess) {
			return []sm.ReturnOption{askEmgOrderAgain, askOtherOrder}
		}
		return []sm.ReturnOption{askOrderAgain}
	})
	// ASK_MEDICAL_ORDER con PARTICULAR pregunta antes si tiene orden (E6): el agente contesta «Sí»
	// por el paciente. «No tengo orden» no se le ofrece: escala a un agente (particular sin orden)
	// y lo devolvería a la cola.
	sm.RegisterReturnMenu(sm.StateAskMedicalOrder, func(sess *session.Session) []sm.ReturnOption {
		if sess == nil || sess.GetContext("entity_category") != "PARTICULAR" {
			return []sm.ReturnOption{askOrderAgain}
		}
		return []sm.ReturnOption{askOrderAgain, noInputPayloadOption("Sí, tiene orden médica", "has_order_yes")}
	})
	// En la confirmación de lo leído, el agente también contesta los botones del paciente.
	sm.RegisterStaticReturnMenu(sm.StateConfirmOCRResult,
		askOrderAgain,
		noInputPayloadOption("Los procedimientos leídos son correctos", "ocr_correct"),
		noInputPayloadOption("Los procedimientos leídos están mal", "ocr_incorrect"),
	)

	// Consolidación EMG/NC entre órdenes separadas.
	m.Register(sm.StateCheckEmgConsolidation, checkEmgConsolidationHandler(apptSvc))
	m.Register(sm.StateConfirmConsolidate, confirmConsolidateHandler(apptSvc))
	sm.RegisterStaticReturnMenu(sm.StateConfirmConsolidate,
		payloadOption("Sí, unir con la cita existente", "consolidate_yes"),
		payloadOption("No, agendar aparte", "consolidate_no"),
	)
	m.Register(sm.StateAskEmgOrder, askEmgOrderHandler())
	sm.RegisterStaticReturnMenu(sm.StateAskEmgOrder,
		payloadOption("Tiene la orden de electromiografía", "emg_order_yes"),
		payloadOption("No tiene la orden", "emg_order_no"),
	)
	m.Register(sm.StateUploadEmgOrder, uploadEmgOrderHandler(ocrSvc, birdClient, cfg))
	// Los CUPS escritos aquí son los de la orden de EMG: en Néctar el comando de CUPS los suma a
	// los dependientes de la 1ª orden (emg_dep_cups_json) si los hay, como el handler con la foto (C5).
	emgCups := agentCupsReturnInput(procedureRepo)
	emgCups.Label = "CUPS de la orden de electromiografía (si ya se leyeron dependientes de la 1ª orden, se suman)"
	sm.RegisterReturnInput(sm.StateUploadEmgOrder, emgCups)
	sm.RegisterResumeLabel(sm.StateUploadEmgOrder, agentCupsResumeLabel)
	sm.RegisterResolveGuard(sm.StateUploadEmgOrder, sm.ResolveGuardPendingReturn)
	sm.RegisterStaticReturnMenu(sm.StateUploadEmgOrder, askEmgOrderAgain)
}

// agentCupsPattern es el `patron` del campo de CUPS (V23): tokens `codigo` o `codigo:cantidad`
// con cantidad de 1 a services.MaxCupsQuantity (100), para que la consola de Néctar corte una
// cantidad mayor antes de enviar. Es más estricto que ParseAgentCups (rechaza una cantidad 0 o no
// numérica, que el bot leería como 1): el asesor la corrige; nunca deja pasar lo que el bot rechaza.
const agentCupsPattern = `^[\s,;]*[^\s:,;]+(:(100|[1-9][0-9]?))?([\s,;]+[^\s:,;]+(:(100|[1-9][0-9]?))?)*[\s,;]*$`

// agentCupsReturnInput es el campo de CUPS que el agente de Néctar llena en los pasos de la orden.
// Validate lee con services.ParseAgentCups, la MISMA gramática del comando `/bot cups`, para que
// un dato que el campo acepta nunca sea uno que el comando rechaza.
func agentCupsReturnInput(procRepo repository.ProcedureRepository) sm.ReturnInput {
	return sm.ReturnInput{
		Kind:     sm.InputKindText,
		Label:    "CUPS leídos de la orden (código[:cantidad], separados por espacio)",
		Help:     fmt.Sprintf("Formato: 883141 o 883141:2, separados por espacio. Cantidad de 1 a %d por CUPS.", services.MaxCupsQuantity),
		Required: true,
		Pattern:  agentCupsPattern,
		Command:  sm.ReturnCommandCups,
		Validate: func(_ *session.Session, value string) sm.InputRejection {
			cups := services.ParseAgentCups(value)
			if len(cups) == 0 {
				return sm.Reject(services.AgentCupsNoCodesProblem)
			}
			// Mismo tope que VALIDATE_OCR: rechazada aquí, el agente la corrige en el formulario en
			// vez de que el bot se la vuelva a escalar.
			if problem := services.AgentCupsQuantityProblem(cups); problem != "" {
				return sm.Reject(problem)
			}
			ctx, cancel := context.WithTimeout(context.Background(), agentCupsLookupTimeout)
			defer cancel()
			if problem := services.AgentVideoHoursProblem(ctx, procRepo, cups); problem != "" {
				return sm.Reject(problem)
			}
			if procRepo != nil {
				if problem := services.AgentUnknownCupsProblem(ctx, procRepo, cups); problem != "" {
					return sm.Reject(problem)
				}
			}
			return sm.InputRejection{}
		},
	}
}

// agentCupsLookupTimeout acota la lectura del catálogo al validar el campo de CUPS del asesor,
// que no recibe ctx.
const agentCupsLookupTimeout = 5 * time.Second

// agentCupsReplaceOrderInput es el campo de CUPS de los pasos donde la orden ya está agrupada
// (SEARCH_SLOTS, CHECK_SPECIAL_CUPS): lo escrito vuelve a VALIDATE_OCR y REEMPLAZA la orden entera,
// así que se borra todo lo que pertenecía a sus grupos (procedureGroupContextKeys) y el agente lo
// lee en la ayuda del campo.
func agentCupsReplaceOrderInput(procRepo repository.ProcedureRepository) sm.ReturnInput {
	in := agentCupsReturnInput(procRepo)
	in.Help = "Lo escrito reemplaza la orden completa, procedimientos pendientes incluidos."
	in.Clear = slices.Clone(procedureGroupContextKeys)
	return in
}

// ocrRetryButtons builds the retry/escalation buttons for OCR errors.
// Only includes "Hablar con agente" if agents are available.
func ocrRetryButtons(birdClient *bird.Client, sess *session.Session, cfg *config.Config) []sm.Button {
	buttons := []sm.Button{
		{Text: "Enviar de nuevo", Payload: "retry_photo"},
	}
	if birdClient != nil && agentsAvailable(birdClient, cfg, sess) {
		buttons = append(buttons, sm.Button{Text: "Hablar con agente", Payload: sm.EscalateAgentPayload})
	}
	return buttons
}

// ocrFailureMessage devuelve un mensaje ACCIONABLE según la causa del fallo del OCR (§5e.2). El OCR
// reporta la causa en OCRResult.Error (imagen_borrosa / no_table_detected / formato_no_soportado); para
// esas se da una instrucción concreta. La mayoría de fallos llegan con causa vacía → mensaje genérico
// pero con consejos (buena luz, enfoque, que se vea la tabla de códigos) para subir la tasa de reintento útil.
func ocrFailureMessage(errReason string) string {
	switch errReason {
	case "imagen_borrosa":
		return "La foto se ve *borrosa* 📷. Tómala de nuevo con buena luz y enfoque, que el texto se lea claro.\n\n¿Qué deseas hacer?"
	case "no_table_detected":
		return "No encontré la *tabla de procedimientos* en la imagen. Fotografía la parte de la orden donde están los *códigos/CUPS*.\n\n¿Qué deseas hacer?"
	case "formato_no_soportado":
		return "Ese formato no puedo leerlo. Envía una *foto (JPG)* o un *PDF* de tu orden médica.\n\n¿Qué deseas hacer?"
	case "ocr_timeout":
		return "La lectura de tu orden tardó demasiado ⏳. Si la tienes en *PDF*, envíala así; si es foto, que se vea *toda la tabla de procedimientos* con buena luz.\n\n¿Qué deseas hacer?"
	default: // incluye ocr_error
		return "No pudimos leer los procedimientos de tu orden.\n\nConsejo: si la tienes en *PDF*, envíala así; si es foto, con *buena luz*, *enfocada* y con la *tabla de códigos* completa.\n\n¿Qué deseas hacer?"
	}
}

// ASK_MEDICAL_ORDER (automático) — pide foto de la orden y transiciona a UPLOAD.
// Para pacientes PARTICULAR: primero pregunta si tienen orden médica.
// Si sí → sube foto y flujo normal. Si no → escala a agente y registra en lista de espera.
func askMedicalOrderHandler(wlRepo WaitingListCreator, ocrSvc *services.OCRService, birdClient *bird.Client, cfg *config.Config) sm.StateHandler {
	return withFreshOrderURL(func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (res *sm.StateResult, err error) {
		// El stash que NO se pudo leer debe borrarse de la BD, no solo del mapa en memoria: la sesión se
		// recarga de BD en el mensaje siguiente y la URL rota volvería, reintentándose para siempre
		// (auditoría ciclo 133: el mismo stash falló dos veces en sess:7cbdfb83 sin foto nueva en medio).
		// Como el camino de fallo sigue hacia abajo y tiene varios returns, el borrado se engancha aquí.
		clearStash := false
		defer func() {
			if clearStash && res != nil {
				res.ClearCtx = append(res.ClearCtx, sm.StashKeysToClear()...)
			}
		}()

		// Flujo "Aplicar medicamentos": reutiliza la identificación/registro de agendar, pero NO pide
		// orden — al llegar aquí desvía a la validación SANITAS + canal/escalación (único punto de
		// intercepción, así no hay que tocar cada ruteo del flujo de agendar).
		if sess.GetContext("medication_flow") == "1" {
			// El paciente ya está identificado: desde aquí, si hace falta una persona, es del equipo de medicamentos.
			return sm.NewResult(sm.StateMedicationCheckSanitas).WithContext(sm.CtxMedicationCase, "1"), nil
		}
		// Desde aquí es una orden corriente: un trámite de medicamentos anterior ya no decide el equipo.
		defer func() {
			if res != nil {
				res.ClearCtx = append(res.ClearCtx, sm.CtxMedicationCase)
			}
		}()

		// Antes de pedir la orden: si el paciente ya tiene citas ACTIVAS en lista de espera, ofrecerle
		// elegir una de ellas (retoma en la búsqueda de slots con los datos guardados) o seguir como
		// cita nueva. Si no tiene ninguna, no se pregunta nada y continúa el flujo normal.
		if wlRepo != nil && sess.GetContext("wl_offer_done") == "" {
			if entries, err := wlRepo.GetActiveByPatient(ctx, sess.GetContext("patient_id")); err == nil && len(entries) > 0 {
				return buildWaitingListSelection(entries), nil
			}
		}

		// Orden GUARDADA antes de llegar aquí (stash, §8.1 #1): usarla directamente, sin re-pedir la foto.
		// Un solo intento: el stash se limpia SIEMPRE; si el OCR falla se cae al flujo normal (pedir foto).
		if pages := sm.StashedOrderURLs(sess); len(pages) > 0 && ocrSvc != nil {
			stashRes, stashErr := processStashedOrder(ctx, sess, ocrSvc, birdClient, pages, cfg)
			if stashErr == nil && stashRes != nil && (stashRes.NextState == sm.StateValidateOCR || stashRes.NextState == sm.StateEscalateToAgent) {
				stashRes.ClearCtx = append(stashRes.ClearCtx, sm.StashKeysToClear()...)
				stashRes.WithEvent("stashed_order_used", map[string]interface{}{"pages": len(pages)})
				observability.Emit(observability.TraceSession(sess.ID), "agendar", "stashed_order_used",
					observability.EmitOpts{Phone: sess.PhoneNumber, Attrs: map[string]interface{}{"n": len(pages)}})
				return stashRes, nil
			}
			// No se pudo leer la orden guardada → limpiar (memoria + BD vía clearStash) y pedirla como
			// siempre. El borrado en memoria evita que el resto de ESTA pasada la vuelva a ver.
			clearStash = true
			for _, k := range sm.StashKeysToClear() {
				sess.SetContext(k, "")
			}
			observability.Emit(observability.TraceSession(sess.ID), "agendar", "stashed_order_failed",
				observability.EmitOpts{Phone: sess.PhoneNumber, Attrs: map[string]interface{}{"n": len(pages)}})
		}

		// Pacientes PARTICULAR: preguntar si tienen orden antes de pedir foto
		if sess.GetContext("entity_category") == "PARTICULAR" {
			// Primera entrada (auto-chain): mostrar botones y detener la cadena
			if sess.GetContext("_prompted_has_order") == "" {
				return sm.NewResult(sess.CurrentState).
					WithContext("_prompted_has_order", "1").
					WithButtons(
						"¿Cuentas con una *orden médica* para este procedimiento?",
						sm.Button{Text: "Sí, tengo orden", Payload: "has_order_yes"},
						sm.Button{Text: "No tengo orden", Payload: "has_order_no"},
					), nil
			}

			question := "¿Cuentas con una *orden médica* para este procedimiento?"
			if sentLink(msg) {
				question = orderLinkAskText + "\n\n" + question
				msg.Text = "[el paciente envió un enlace]" // el enlace no va a los eventos
			}
			result, selected := sm.ValidateButtonResponse(sess, msg, "has_order_yes", "has_order_no")
			if result != nil {
				// Reintentos agotados: el paciente recibe el aviso de la escalación, no la pregunta otra vez.
				if result.NextState == sm.StateEscalateToAgent {
					return result, nil
				}
				result.Messages = []sm.OutboundMessage{&sm.ButtonMessage{
					Text: question,
					Buttons: []sm.Button{
						{Text: "Sí, tengo orden", Payload: "has_order_yes"},
						{Text: "No tengo orden", Payload: "has_order_no"},
					},
				}}
				return result, nil
			}

			switch selected {
			case "has_order_yes":
				return sm.NewResult(sm.StateUploadMedicalOrder).
					WithClearCtx("_prompted_has_order").
					WithText("Envía una *foto clara* o *PDF* de tu orden médica.\n\nAsegúrate de que:\n- Se vean bien los procedimientos\n- La foto no esté borrosa\n- Se lea el texto").
					WithEvent("order_method_selected", map[string]interface{}{"method": "photo"}).
					WithEvent("order_photo_requested", nil), nil

			case "has_order_no":
				// Registrar en lista de espera (sin cups, pendiente de agente)
				waitingListID := ""
				if wlRepo != nil {
					age, _ := strconv.Atoi(sess.GetContext("patient_age"))
					gender := sess.GetContext("patient_gender")
					if gender == "" {
						gender = "M" // default requerido por NOT NULL
					}
					entry := &domain.WaitingListEntry{
						ID:             uuid.New().String(),
						PhoneNumber:    waitingListPhone(sess),
						PatientID:      sess.GetContext("patient_id"),
						PatientDoc:     sess.GetContext("patient_doc"),
						PatientName:    sess.GetContext("patient_name"),
						PatientAge:     age,
						PatientGender:  gender,
						PatientEntity:  sess.GetContext("patient_entity"),
						ContractCode:   sess.GetContext("patient_contract"),
						CupsCode:       "PARTICULAR",
						CupsName:       "Consulta PARTICULAR - Sin orden médica",
						ProceduresJSON: "[]",
						Espacios:       1,
						Status:         "pending_agent",
						CreatedAt:      time.Now(),
						ExpiresAt:      time.Now().AddDate(0, 0, 30),
					}
					if err := wlRepo.Create(ctx, entry); err != nil {
						// No bloquear el flujo si falla el registro
						slog.Warn("particular_no_order: failed to create wl entry",
							"phone", utils.MaskPhone(sess.PhoneNumber), "error", err)
					} else {
						waitingListID = entry.ID
					}
				}

				res := sm.NewResult(sm.StateEscalateToAgent).
					WithClearCtx("_prompted_has_order").
					WithEscalationText("Entendido.", "En un momento uno de nuestros asesores se comunicará contigo para brindarte la atención que necesitas.").
					WithContext(sm.CtxEscalationReason, sm.EscalationReasonParticularNoOrder).
					WithEvent("particular_no_order_escalated", nil)
				if waitingListID != "" {
					// El agente ve a qué entrada de la lista de espera quedó atado el paciente.
					res.WithContext(sm.CtxEscalationWaitingListID, waitingListID)
				}
				return res, nil
			}
		}

		// Resto de entidades: proceder directamente a subir foto
		return sm.NewResult(sm.StateUploadMedicalOrder).
			WithText("Envía una *foto clara* o *PDF* de tu orden médica.\n\nAsegúrate de que:\n- Se vean bien los procedimientos\n- La foto no esté borrosa\n- Se lea el texto").
			WithEvent("order_method_selected", map[string]interface{}{"method": "photo"}).
			WithEvent("order_photo_requested", nil), nil
	})
}

func boolTo1(b bool) string {
	if b {
		return "1"
	}
	return ""
}

// buildWaitingListSelection arma la lista para que el paciente elija una cita ya en espera o "nueva".
func buildWaitingListSelection(entries []domain.WaitingListEntry) *sm.StateResult {
	rows := make([]sm.ListRow, 0, len(entries)+1)
	shown := make([]waitingListShown, 0, len(entries))
	for i, e := range entries {
		if i >= 9 { // límite de filas de lista en WhatsApp (dejamos 1 para "cita nueva")
			break
		}
		shown = append(shown, waitingListShown{ID: e.ID, Name: e.CupsName})
		rows = append(rows, sm.ListRow{
			ID:          e.ID,
			Title:       truncate(e.CupsName, 24),
			Description: "En espera desde " + e.CreatedAt.Format("2006-01-02"),
		})
	}
	rows = append(rows, sm.ListRow{ID: "wl_new", Title: "➕ Es una cita nueva"})
	shownJSON, _ := json.Marshal(shown)
	return sm.NewResult(sm.StateSelectWaitingList).
		WithContext(ctxWaitingListShown, string(shownJSON)).
		WithList(
			"Tienes procedimientos en *lista de espera*. ¿Deseas agendar uno de estos ahora o es una *cita nueva*?",
			"Ver opciones",
			sm.ListSection{Title: "En lista de espera", Rows: rows},
		).
		WithEvent("waiting_list_offered", map[string]interface{}{"count": len(entries)})
}

// ctxWaitingListShown guarda las citas en espera que se le mostraron al paciente (id y nombre), para
// que el asesor de Néctar pueda elegir una por él en el menú de retorno del paso.
const ctxWaitingListShown = "wl_offer_shown_json"

type waitingListShown struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// waitingListReturnOptions es el menú del asesor en SELECT_WAITING_LIST: agendar por el paciente una
// de las citas en espera que vio (el mismo id que el botón de la lista) o seguir con una cita nueva.
func waitingListReturnOptions(sess *session.Session) []sm.ReturnOption {
	var shown []waitingListShown
	if sess != nil {
		_ = json.Unmarshal([]byte(sess.GetContext(ctxWaitingListShown)), &shown)
	}
	opts := make([]sm.ReturnOption, 0, len(shown)+1)
	for _, e := range shown {
		if e.ID == "" || e.ID == "wl_new" {
			continue
		}
		opts = append(opts, payloadOption("Agendar de la lista de espera: "+e.Name, e.ID))
	}
	return append(opts, payloadOption("Es una cita nueva (seguir con la orden médica)", "wl_new"))
}

// waitingListShownEntries lee las citas en espera que se le mostraron al paciente en la lista.
func waitingListShownEntries(sess *session.Session) []waitingListShown {
	var shown []waitingListShown
	_ = json.Unmarshal([]byte(sess.GetContext(ctxWaitingListShown)), &shown)
	return shown
}

// waitingListChoiceByRow traduce el número de fila escrito («2») al id de esa cita; la fila que
// sigue a la última es «cita nueva». Cualquier otro texto se devuelve igual.
func waitingListChoiceByRow(shown []waitingListShown, text string) string {
	n, err := strconv.Atoi(text)
	switch {
	case err != nil || n < 1:
		return text
	case n <= len(shown):
		return shown[n-1].ID
	case n == len(shown)+1:
		return "wl_new"
	}
	return text
}

// waitingListChoiceShown indica si la elección es una de las citas mostradas. Una sesión sin la
// lista guardada (anterior a ctxWaitingListShown) solo confía en el postback, como antes.
func waitingListChoiceShown(shown []waitingListShown, choice string, isPostback bool) bool {
	if len(shown) == 0 {
		return isPostback
	}
	for _, e := range shown {
		if e.ID == choice {
			return true
		}
	}
	return false
}

// waitingListRetry cuenta el reintento y repite la lista vigente; si ya no hay citas en espera
// activas, sigue con la orden nueva sin aviso.
func waitingListRetry(ctx context.Context, sess *session.Session, wlRepo WaitingListCreator) *sm.StateResult {
	var entries []domain.WaitingListEntry
	if wlRepo != nil {
		entries, _ = wlRepo.GetActiveByPatient(ctx, sess.GetContext("patient_id"))
	}
	if len(entries) == 0 {
		return sm.NewResult(sm.StateAskMedicalOrder).WithContext("wl_offer_done", "1")
	}
	r := sm.RetryOrEscalate(sess, sm.SelectOptionText)
	if r.NextState != sess.CurrentState {
		return r // escalación: conserva su aviso
	}
	list := buildWaitingListSelection(entries)
	r.Messages = list.Messages
	for k, v := range list.UpdateCtx {
		r.WithContext(k, v)
	}
	return r
}

// SELECT_WAITING_LIST (interactivo) — el paciente elige una cita ya en lista de espera (retoma la
// búsqueda de slots con los datos guardados) o "cita nueva" (sigue al flujo de subir la orden).
func selectWaitingListHandler(wlRepo WaitingListCreator) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		choice := strings.TrimSpace(msg.Text)
		if msg.IsPostback {
			choice = msg.PostbackPayload
		}

		// Retorno sin dato del agente de Néctar: `__resume__` no es una entrada de la lista. Se le
		// vuelve a mostrar la lista vigente; si ya no hay entradas activas, sigue con la orden nueva.
		if sm.IsAgentResumeTurn(sess) && sm.IsReservedKeyword(choice) {
			if wlRepo != nil {
				if entries, err := wlRepo.GetActiveByPatient(ctx, sess.GetContext("patient_id")); err == nil && len(entries) > 0 {
					r := buildWaitingListSelection(entries)
					r.Events = nil
					return r.WithEvent("agent_resume_reprompt", map[string]interface{}{"state": sess.CurrentState}), nil
				}
			}
			return sm.NewResult(sm.StateAskMedicalOrder).
				WithContext("wl_offer_done", "1"), nil
		}

		// Lo escrito a mano no es un id de entrada (E5): el número de fila elige esa cita (la fila
		// siguiente a la última es «cita nueva»); cualquier otro texto, o un postback que no se le
		// mostró, repite la lista y cuenta el reintento.
		shown := waitingListShownEntries(sess)
		if !msg.IsPostback && choice != "" && choice != "wl_new" {
			choice = waitingListChoiceByRow(shown, choice)
		}
		if choice != "" && choice != "wl_new" && !waitingListChoiceShown(shown, choice, msg.IsPostback) {
			return waitingListRetry(ctx, sess, wlRepo), nil
		}

		// "Cita nueva" (o sin selección clara) → seguir al flujo normal de subir la orden.
		if choice == "" || choice == "wl_new" {
			return sm.NewResult(sm.StateAskMedicalOrder).
				WithContext("wl_offer_done", "1").
				WithEvent("waiting_list_new_chosen", nil), nil
		}

		entry, err := wlRepo.FindByID(ctx, choice)
		if err != nil || entry == nil {
			// Si no se pudo cargar, continuar con la orden nueva; el error no se propaga a la FSM.
			res := sm.NewResult(sm.StateAskMedicalOrder).
				WithContext("wl_offer_done", "1").
				WithText("No pude cargar esa cita en espera. Continuemos con tu orden médica.")
			return res, nil //nolint:nilerr // manejado re-preguntando, no se propaga
		}

		// Cargar la cita al contexto (mismo mapeo que el flujo de notificación proactiva) y retomar en
		// la búsqueda de slots. waiting_list_entry_id → createAppointmentHandler la marca 'scheduled'.
		// from_waiting_list=1 → si no hay slots, no se re-registra (ya existe).
		r := sm.NewResult(sm.StateSearchSlots).
			WithContext("cups_code", entry.CupsCode).
			WithContext("cups_name", entry.CupsName).
			WithContext("espacios", strconv.Itoa(entry.Espacios)).
			WithContext("is_contrasted", boolTo1(entry.IsContrasted)).
			WithContext("is_sedated", boolTo1(entry.IsSedated)).
			WithContext("procedure_type", entry.ProcedureType).
			WithContext("procedures_json", entry.ProceduresJSON).
			WithContext("total_procedures", "1").
			WithContext("current_procedure_idx", "0").
			WithContext("patient_contract", entry.ContractCode).
			WithContext("waiting_list_entry_id", entry.ID).
			WithContext("from_waiting_list", "1").
			WithContext("wl_offer_done", "1").
			WithText("Vamos a buscar horarios disponibles para *"+entry.CupsName+"*...").
			WithEvent("waiting_list_selected", map[string]interface{}{"entry_id": entry.ID, "cups_code": entry.CupsCode})

		if entry.PreferredDoctorDoc != "" {
			r.WithContext("preferred_doctor_doc", entry.PreferredDoctorDoc)
		}
		if entry.GfrCreatinine > 0 {
			r.WithContext("gfr_creatinine", fmt.Sprintf("%.2f", entry.GfrCreatinine)).
				WithContext("gfr_height_cm", strconv.Itoa(entry.GfrHeightCm)).
				WithContext("gfr_weight_kg", fmt.Sprintf("%.1f", entry.GfrWeightKg)).
				WithContext("gfr_disease_type", entry.GfrDiseaseType).
				WithContext("gfr_calculated", fmt.Sprintf("%.1f", entry.GfrCalculated))
		}
		if entry.IsPregnant {
			r.WithContext("is_pregnant", "1")
		}
		if entry.BabyWeightCat != "" {
			r.WithContext("baby_weight_cat", entry.BabyWeightCat)
		}
		return r, nil
	}
}

// UPLOAD_MEDICAL_ORDER (interactivo) — espera imagen, procesa OCR
//
//nolint:unparam // deuda previa (envoltorio de pruebas): el cambio solo añade cfg a la firma
func uploadMedicalOrderHandler(ocrSvc *services.OCRService, birdClient *bird.Client, cfg *config.Config) sm.StateHandler {
	return uploadMedicalOrderHandlerFor(nil, ocrSvc, birdClient, cfg)
}

// uploadMedicalOrderHandlerFor es uploadMedicalOrderHandler con la máquina, para saber si el asistente
// virtual atendería «Hablar con agente» (m nil = sin asistente, como siempre).
func uploadMedicalOrderHandlerFor(m *sm.Machine, ocrSvc *services.OCRService, birdClient *bird.Client, cfg *config.Config) sm.StateHandler {
	return withFreshOrderURL(func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		switch msg.MessageType {
		case "image", "document":
			mediaURL := msg.ImageURL
			if msg.MessageType == "document" {
				mediaURL = msg.DocumentURL
			}
			if mediaURL == "" {
				return sm.NewResult(sess.CurrentState).
					WithText("No pudimos obtener el archivo. Por favor envía otra foto o PDF."), nil
			}
			res, err := processOrderMedia(ctx, sess, ocrSvc, birdClient, mediaURL, cfg)
			if err != nil {
				return res, err
			}
			return capFailedOrderReads(sess, res), nil

		default:
			// (el resto del switch sigue abajo)
			// «Hablar con agente» con el asistente virtual: se escala aunque no haya asesores, porque
			// sin ellos entra el asistente (y con ellos el paciente elige).
			if msg.IsPostback && msg.PostbackPayload == sm.EscalateAgentPayload &&
				aiAgentTakesAskedEscalation(ctx, m, sess, sm.EscalationReasonOCRAskedForAgent) {
				return ocrAskedForAgentResult(), nil
			}
			return uploadNonMedia(sess, birdClient, msg, cfg) //nolint:contextcheck // el cliente de mensajería no toma ctx (patrón existente: HasAvailableAgents)
		}
	})
}

// maxFailedOrderReads es cuántas lecturas fallidas SEGUIDAS de la orden aguanta una sesión antes de
// pasarla a un agente. Cada lectura son una o dos llamadas al LLM, y sin tope un paciente atascado
// (o un número que manda en bucle archivos sin procedimientos) recibía «Enviar de nuevo» sin fin.
const maxFailedOrderReads = 3

// ocrLastAttemptWarning se añade al mensaje de la penúltima lectura fallida: la siguiente escala a un asesor.
const ocrLastAttemptWarning = "\n\n⚠️ Si en el próximo intento tampoco logramos leerla, te comunicaremos con un asesor."

// withWarningBeforeQuestion pone el aviso (que empieza con un párrafo nuevo) antes del último
// párrafo del texto cuando ese párrafo es una pregunta (termina en «?»); si no, al final.
func withWarningBeforeQuestion(text, warning string) string {
	i := strings.LastIndex(text, "\n\n")
	if i < 0 || !strings.HasSuffix(strings.TrimSpace(text), "?") {
		return text + warning
	}
	return text[:i] + warning + text[i:]
}

// ocrRejectedAttrs son los datos del evento ocr_rejected (el paciente dijo que lo leído está mal): solo
// conteos y de dónde salió la lectura, sin nombres ni códigos.
func ocrRejectedAttrs(sess *session.Session) map[string]interface{} {
	var cups []services.CUPSEntry
	_ = json.Unmarshal([]byte(sess.GetContext("ocr_cups_json")), &cups)
	skipped, _ := strconv.Atoi(sess.GetContext("ocr_skipped_count"))
	count := func(key string) int {
		var list []cupsCorrection
		_ = json.Unmarshal([]byte(sess.GetContext(key)), &list)
		return len(list)
	}
	source := sess.GetContext(ctxOCRSource)
	if source == "" {
		source = services.OCRSourceVision
	}
	return map[string]interface{}{
		"cups_count": len(cups), "skipped_count": skipped,
		"corrected_count": count(ctxCupsCorrections), "name_assigned_count": count(ctxCupsNameAssignments),
		"source": source,
	}
}

// ocrSourceLabel dice si la lectura salió de la capa de texto del PDF o de la visión.
func ocrSourceLabel(r *services.OCRResult) string {
	if r.Source != "" {
		return r.Source
	}
	return services.OCRSourceVision
}

// ocrUnreadEscalationText es el aviso al paciente cuando la orden no se pudo leer y pasa a un agente.
const (
	ocrUnreadEscalationText = "No pudimos leer el código (CUPS) de tu orden."
	ocrUnreadPromise        = "Te comunico con un agente para ayudarte a agendar tu cita."
)

// failedOrderReads es el contador de lecturas fallidas seguidas de la sesión (CtxOCRFailedReads).
func failedOrderReads(sess *session.Session) int {
	n, _ := strconv.Atoi(sess.GetContext(sm.CtxOCRFailedReads))
	return n
}

// capFailedOrderReads cuenta la lectura fallida que devolvió processOrderMedia (las salidas que
// ofrecen «Enviar de nuevo»: error, tiempo agotado, lectura sin éxito o sin procedimientos; todas
// dejan CtxOCRFailureCause) y, a la maxFailedOrderReads-ésima, escala en vez de ofrecer otro intento.
// Toda escalación borra el contador (escalationExit): si el agente pide la foto otra vez, el paciente
// vuelve a tener sus intentos. Una lectura buena lo borra en processOrderMedia. Lo usan el paso de subida y
// el de la orden de la EMG (UPLOAD_EMG_ORDER, que borra el contador con su lectura buena); la orden
// guardada es un intento único que, si falla, pide la foto como siempre.
func capFailedOrderReads(sess *session.Session, res *sm.StateResult) *sm.StateResult {
	if res == nil || res.NextState != sess.CurrentState || res.UpdateCtx[sm.CtxOCRFailureCause] == "" {
		return res
	}
	noteFailedReading(sess, res)
	n := failedOrderReads(sess) + 1
	if n < maxFailedOrderReads {
		if n == maxFailedOrderReads-1 {
			// Aviso antes del último intento: va en el texto del primer mensaje con botones, ANTES
			// de la pregunta final («¿Qué deseas hacer?»), para que el mensaje termine en ella; los
			// botones no cambian.
			for _, m := range res.Messages {
				if bm, ok := m.(*sm.ButtonMessage); ok {
					bm.Text = withWarningBeforeQuestion(bm.Text, ocrLastAttemptWarning)
					break
				}
			}
		}
		return res.WithContext(sm.CtxOCRFailedReads, strconv.Itoa(n))
	}
	cause := res.UpdateCtx[sm.CtxOCRFailureCause]
	observability.Emit(observability.TraceSession(sess.ID), "agendar", "ocr_failed_reads_cap",
		observability.EmitOpts{Phone: sess.PhoneNumber, Reason: cause, Attrs: map[string]interface{}{"n": n}})
	esc := sm.NewResult(sm.StateEscalateToAgent).
		WithEscalationText(ocrUnreadEscalationText, ocrUnreadPromise).
		WithContext(sm.CtxEscalationReason, sm.EscalationReasonOCRFailedReads).
		WithContext(sm.CtxOCRFailureCause, cause).
		WithEvent("ocr_failed_reads_cap", map[string]interface{}{"reads": n, "cause": cause})
	// Los eventos de la lectura fallida (ocr_error, ocr_failed…) se conservan.
	esc.Events = append(res.Events, esc.Events...)
	if reading, ok := res.UpdateCtx[sm.CtxOrderReading]; ok {
		esc.WithContext(sm.CtxOrderReading, reading)
	}
	return esc
}

// noteFailedReading anota la lectura fallida según su causa. Un error del servicio o el tiempo agotado no
// dicen nada de la orden: no se anotan.
func noteFailedReading(sess *session.Session, res *sm.StateResult) {
	switch res.UpdateCtx[sm.CtxOCRFailureCause] {
	case "ocr_error", "ocr_timeout":
	case sm.OCRFailureNoProcedures, "no_table_detected":
		sm.NoteOrderReading(sess, res, sm.OrderNoProcedures)
	default:
		sm.NoteOrderReading(sess, res, sm.OrderUnreadable)
	}
}

// minBudgetForExtraPage es lo que debe quedarle al mensaje para intentar OTRA hoja del stash. El
// presupuesto de UN análisis es de 75s dentro de los 2 min del mensaje: sin esta guarda, una orden de
// varias hojas podría consumir el mensaje entero y tumbar la persistencia posterior (mismo modo de
// fallo que el bug de presupuesto OCR de 2026-07-27).
const minBudgetForExtraPage = 25 * time.Second

// budgetAllowsExtraPage indica si al mensaje le queda tiempo para un análisis más.
func budgetAllowsExtraPage(ctx context.Context) bool {
	dl, ok := ctx.Deadline()
	return !ok || time.Until(dl) > minBudgetForExtraPage
}

// processStashedOrder consume la orden GUARDADA, que puede tener varias hojas: el paciente manda una
// orden de dos o tres páginas como varias fotos seguidas antes de llegar al paso de la orden (auditoría
// ciclo 133). La primera hoja decide el siguiente paso (mismo camino de siempre) y las demás se fusionan
// con el mismo mecanismo que las páginas adicionales del paso "¿Es correcto?" (mergeCupsJSON, dedupe por
// código). Una hoja ilegible NO tumba la orden: se registra y se sigue con las que sí se leyeron.
func processStashedOrder(ctx context.Context, sess *session.Session, ocrSvc *services.OCRService, birdClient *bird.Client, pages []string, cfg *config.Config) (*sm.StateResult, error) {
	res, err := processOrderMedia(ctx, sess, ocrSvc, birdClient, pages[0], cfg)
	if err != nil || res == nil || res.NextState != sm.StateValidateOCR {
		return res, err
	}

	for _, url := range pages[1:] {
		if !budgetAllowsExtraPage(ctx) {
			slog.Warn("stash_extra_page_skipped_budget", "session_id", sess.ID, "phone", utils.MaskPhone(sess.PhoneNumber))
			break
		}
		ocrRes, ocrErr := ocrSvc.AnalyzeDocument(ctx, url)
		if ocrErr != nil || ocrRes == nil || !ocrRes.Success || len(ocrRes.Cups) == 0 {
			observability.Emit(observability.TraceSession(sess.ID), "agendar", "ocr_append_failed",
				observability.EmitOpts{Phone: sess.PhoneNumber})
			continue
		}
		merged, added := mergeCupsJSON(res.UpdateCtx["ocr_cups_json"], ocrRes.Cups)
		res.WithContext("ocr_cups_json", merged)
		// Con CUPS de varias hojas no se sabe de cuál salió cada uno: sin segunda lectura del código.
		delete(res.UpdateCtx, ctxOCROrderURL)
		observability.Emit(observability.TraceSession(sess.ID), "agendar", "ocr_page_appended",
			observability.EmitOpts{Phone: sess.PhoneNumber, Attrs: map[string]interface{}{"n": added}})
	}
	return res, nil
}

// emptyReadingData describe una lectura sin procedimientos: la causa y qué archivo era.
func emptyReadingData(r *services.OCRResult) map[string]interface{} {
	return map[string]interface{}{"error": r.Error, "file_type": r.FileType, "file_bytes": r.FileBytes}
}

// processOrderMedia corre el OCR sobre una imagen/PDF de orden médica y decide el siguiente paso.
// Extraído de uploadMedicalOrderHandler SIN cambios de lógica para poder reutilizarlo con la orden
// GUARDADA del primer mensaje (stash, §8.1 #1): mismo código para foto recién enviada o guardada.
//
//nolint:unparam // deuda previa (el error ya era siempre nil): el cambio solo añade cfg a la firma
func processOrderMedia(ctx context.Context, sess *session.Session, ocrSvc *services.OCRService, birdClient *bird.Client, mediaURL string, cfg *config.Config) (*sm.StateResult, error) {
	ocrResult, err := ocrSvc.AnalyzeDocument(ctx, mediaURL)
	if err != nil {
		eventType := "ocr_error"
		if errors.Is(err, context.DeadlineExceeded) {
			eventType = "ocr_timeout"
		}
		msg := ocrFailureMessage(eventType)
		observability.Emit(observability.TraceSession(sess.ID), "agendar", "ocr_failed",
			observability.EmitOpts{Phone: sess.PhoneNumber, Reason: eventType})
		return sm.NewResult(sess.CurrentState).
			WithButtons(msg, ocrRetryButtons(birdClient, sess, cfg)...). //nolint:contextcheck // el cliente de mensajería no toma ctx (patrón existente: HasAvailableAgents)
			WithContext(sm.CtxOCRFailureCause, eventType).
			WithEvent(eventType, map[string]interface{}{"error": err.Error()}), nil
	}

	if !ocrResult.Success || len(ocrResult.Cups) == 0 {
		cause := ocrResult.Error
		if cause == "" {
			cause = sm.OCRFailureNoProcedures
		}
		return sm.NewResult(sess.CurrentState).
			WithButtons(
				ocrFailureMessage(ocrResult.Error),
				ocrRetryButtons(birdClient, sess, cfg)..., //nolint:contextcheck // el cliente de mensajería no toma ctx (patrón existente: HasAvailableAgents)
			).
			WithContext(sm.CtxOCRFailureCause, cause).
			WithEvent("ocr_failed", emptyReadingData(ocrResult)), nil
	}

	// GUARDA (el CÓDIGO CUPS es prioridad para agendar): un CUP sin código NO debe llegar al gate de
	// cobertura, que lo interpretaría como "sin convenio" y mandaría a particular. Los que traen el
	// nombre siguen a VALIDATE_OCR, que les asigna el código por nombre o los pasa a un agente
	// (cups_name_assign.go); si no queda ninguno con código ni nombre, se escala aquí.
	readable := make([]services.CUPSEntry, 0, len(ocrResult.Cups))
	for _, c := range ocrResult.Cups {
		if strings.TrimSpace(c.Code) != "" || strings.TrimSpace(c.Name) != "" {
			readable = append(readable, c)
		}
	}
	if len(readable) == 0 {
		observability.Emit(observability.TraceSession(sess.ID), "agendar", "ocr_no_cups_code",
			observability.EmitOpts{Phone: sess.PhoneNumber})
		return sm.NoteOrderReading(sess, sm.NewResult(sm.StateEscalateToAgent).
			WithEscalationText(ocrUnreadEscalationText, ocrUnreadPromise).
			WithContext(sm.CtxEscalationReason, sm.EscalationReasonOCRNoCode).
			WithClearCtx(sm.CtxOCRFailureCause, sm.CtxOCRUnreadNames).
			WithClearCtx(emgDepKeys...).
			WithEvent("ocr_no_cups_code", map[string]interface{}{"cups_count": len(ocrResult.Cups)}), sm.OrderNoCode), nil
	}
	ocrResult.Cups = readable

	// OCR exitoso — guardar CUPS en contexto
	cupsJSON, _ := json.Marshal(ocrResult.Cups)

	r := sm.NewResult(sm.StateValidateOCR).
		WithContext("ocr_cups_json", string(cupsJSON)).
		WithContext(ctxOCROrderURL, mediaURL). // para la segunda lectura del código en VALIDATE_OCR
		WithContext(ctxOrderFileRead, "1").
		WithContext(ctxOCRSource, ocrSourceLabel(ocrResult)).
		// Orden nueva: las correcciones y asignaciones de la anterior no son suyas (las anota VALIDATE_OCR).
		WithClearCtx(sm.CtxOCRFailureCause, sm.CtxOCRUnreadNames, ctxOCRPendingLines, sm.CtxOCRFailedReads, ctxCupsCorrections, ctxCupsNameAssignments).
		WithClearCtx(emgDepKeys...).
		WithEvent("ocr_success", map[string]interface{}{"cups_count": len(ocrResult.Cups)})
	observability.Emit(observability.TraceSession(sess.ID), "agendar", "ocr_ok",
		observability.EmitOpts{Phone: sess.PhoneNumber, Attrs: map[string]interface{}{"n": len(ocrResult.Cups)}})

	// Guardar documento extraído para verificación posterior
	if ocrResult.Document != "" {
		r.WithContext("ocr_document", ocrResult.Document)
	}

	return r, nil
}

// ocrAskedForAgentResult es la escalación del botón «Hablar con agente» de la orden.
func ocrAskedForAgentResult() *sm.StateResult {
	return sm.NewResult(sm.StateEscalateToAgent).
		WithEscalationText("", "Te voy a comunicar con uno de nuestros agentes para que pueda ayudarte con tu orden médica.").
		WithContext(sm.CtxEscalationReason, sm.EscalationReasonOCRAskedForAgent).
		WithContext(sm.CtxPatientAskedForAgent, "1").
		WithEvent("ocr_escalate_to_agent", nil)
}

// uploadNonMedia maneja texto/postbacks en UPLOAD_MEDICAL_ORDER (extraído del default del switch,
// sin cambios de lógica).
func uploadNonMedia(sess *session.Session, birdClient *bird.Client, msg bird.InboundMessage, cfg *config.Config) (*sm.StateResult, error) {
	// Texto u otro tipo de mensaje
	if msg.IsPostback {
		switch msg.PostbackPayload {
		case "retry_photo":
			return sm.NewResult(sess.CurrentState).
				WithText("Envía otra foto o PDF de tu orden médica."), nil
		case sm.EscalateAgentPayload:
			// Re-check agent availability (button may have been shown before agents went offline)
			if birdClient != nil && !agentsAvailable(birdClient, cfg, sess) {
				return sm.NewResult(sess.CurrentState).
					WithButtons(
						"En este momento no hay agentes disponibles. ¿Qué deseas hacer?",
						sm.Button{Text: "Enviar de nuevo", Payload: "retry_photo"},
					).
					WithEvent("agent_unavailable_at_escalation", nil), nil
			}
			return ocrAskedForAgentResult(), nil
		}
	}

	text := "Estoy esperando una *foto o PDF* de tu orden médica. Por favor envía el archivo."
	if sentLink(msg) {
		text = orderLinkText
	}
	return sm.RetryOrEscalate(sess, text), nil
}

// Aviso de cada paso que espera la orden cuando el paciente manda un enlace en vez del archivo.
const (
	orderLinkText = "No puedo abrir enlaces. Descarga o comparte tu orden médica como *PDF*, o tómale una *foto*, " +
		"y envía el archivo en este mismo chat."
	orderLinkEmgText = "No puedo abrir enlaces. Descarga o comparte la orden de la electromiografía como *PDF*, " +
		"o tómale una *foto*, y envía el archivo en este mismo chat."
	orderLinkAskText = "No puedo abrir enlaces. Si tienes tu orden, descárgala como *PDF* o tómale una *foto*, " +
		"oprime *Sí, tengo orden* y envía el archivo en este mismo chat."
)

// sentLink dice si el paciente escribió un enlace (no un botón).
func sentLink(msg bird.InboundMessage) bool {
	return !msg.IsPostback && utils.ContainsLink(msg.Text)
}

// orderUnprocessableEscalationText es el aviso al paciente cuando VALIDATE_OCR pasa la orden a un
// agente porque lo leído no se puede agendar tal cual.
// orderUnprocessablePromise es su promesa de agente (WithEscalationText la marca para los desvíos).
const (
	orderUnprocessableEscalationText = "No pudimos procesar los procedimientos de tu orden médica."
	orderUnprocessablePromise        = "Te voy a comunicar con un agente para que pueda ayudarte."
	// specialStudiesEscalationText: la orden trae más de un estudio especial, o un EEG o un estudio de
	// sueño con cantidad mayor que 1 (las dos reglas junto al tope B-10).
	specialStudiesEscalationText = "Tu orden necesita que un asesor coordine la cita de estos estudios."
	specialStudiesPromise        = "Te comunicaremos con un agente para programar tu cita."
)

// orderNoValidCupsEscalationText es el aviso cuando la orden se quedó sin ningún procedimiento que
// el bot pueda agendar (cups_none).
// orderNoValidCupsPromise es su promesa (marcada: si no hay asesores, el desvío la quita; revisión final I2).
const (
	// No dice «no se pueden agendar por este medio»: casi siempre es que no reconocimos el código
	// (conversación 683, una resonancia que sí se agenda).
	orderNoValidCupsEscalationText = "Revisamos tu orden y no logramos reconocer automáticamente los procedimientos que trae."
	orderNoValidCupsPromise        = "Un asesor la revisará contigo en un momento."
)

// omittedCodesNote son los códigos omitidos con su porqué (omitted_codes.go); nil si no hay.
func omittedCodesNote(omitted []omittedCode) []string {
	var items []string
	for _, o := range omitted {
		if item := strings.TrimSpace(o.code) + " (" + o.why() + ")"; !slices.Contains(items, item) {
			items = append(items, item)
		}
	}
	if len(items) == 0 {
		return nil
	}
	return []string{"Códigos omitidos: " + strings.Join(items, ", ") + "."}
}

// diagnosisCodesNote son los códigos de diagnóstico que la lectura tomó por procedimientos (orden 683).
func diagnosisCodesNote(dxCodes []string) []string {
	if len(dxCodes) == 0 {
		return nil
	}
	return []string{"Se ignoró " + strings.Join(dxCodes, ", ") + ": es un código de diagnóstico, no un procedimiento."}
}

// noValidCupsNote es la nota para el asesor cuando la orden se quedó sin ningún CUPS agendable:
// los códigos omitidos y los nombres que no se pudieron leer o asignar.
func noValidCupsNote(omitted []omittedCode, unreadNames []string) string {
	parts := append([]string{"La orden no trae ningún procedimiento que el bot pueda agendar."}, omittedCodesNote(omitted)...)
	if len(unreadNames) > 0 {
		parts = append(parts, "Nombres no leídos: "+strings.Join(unreadNames, "; ")+".")
	}
	return strings.Join(parts, " ")
}

// isMedicationApplicationProcedure devuelve true cuando el nombre del procedimiento corresponde
// a un tipo de aplicación de medicamento (inyección, infusión, infiltración). Estas órdenes deben
// pasar por el flujo de medication_pending con autorización vigente, no por el flujo de orden médica.
func isMedicationApplicationProcedure(name string) bool {
	upper := strings.ToUpper(name)
	keywords := []string{"INYECCI", "INFUSI", "INFILTRACI"}
	for _, kw := range keywords {
		if strings.Contains(upper, kw) {
			return true
		}
	}
	return false
}

// onlyMedicationApplications dice si cada línea leída es, por su nombre, la aplicación de un medicamento, salvo los
// diagnósticos que la lectura tomó por procedimientos. La inyección de un medio de contraste es parte de un examen.
func onlyMedicationApplications(readNames, diagnoses []string) bool {
	found := false
	for _, name := range readNames {
		switch {
		case isMedicationApplicationProcedure(name) && !mentionsContrastMedium(name):
			found = true
		case !slices.Contains(diagnoses, strings.TrimSpace(name)):
			return false
		}
	}
	return found
}

// mentionsContrastMedium dice si el nombre habla de un medio de contraste.
func mentionsContrastMedium(name string) bool {
	folded := services.FoldText(name)
	return strings.Contains(folded, "CONTRAST") || strings.Contains(folded, "GADOLIN")
}

// medicationFinder busca el medicamento autorizado de un paciente (local.MedicationPendingRepo).
type medicationFinder interface {
	FindByDocument(ctx context.Context, document string) (*local.MedicationPendingRecord, error)
}

// medicationRedirectResult lleva la orden al flujo de medicamentos.
func medicationRedirectResult() *sm.StateResult {
	return sm.NewResult(sm.StateMedicationCheckExcel).
		WithContext(sm.CtxMedicationCase, "1").
		WithText("🔄 Detectamos que tu orden corresponde a la *aplicación de un medicamento*. " +
			"Vamos a continuar por el proceso de medicamentos para recopilar la información necesaria.")
}

// orderNamesPatientMedication dice si la orden es solo del medicamento que el paciente tiene en el listado: cada
// línea leída trae una palabra propia de él (principio activo o marca), salvo los diagnósticos que la lectura tomó
// por procedimientos. Con cualquier otra línea no: ese otro estudio se perdería. Sin listado, sin registro o con
// error, tampoco.
func orderNamesPatientMedication(ctx context.Context, sess *session.Session, medRepo medicationFinder, readNames, diagnoses []string) bool {
	if medRepo == nil || len(readNames) == 0 {
		return false
	}
	rec, err := medRepo.FindByDocument(ctx, sess.GetContext("patient_doc"))
	if err != nil || rec == nil {
		return false
	}
	var own []string
	for _, word := range strings.Fields(services.FoldText(rec.Medicamento + " " + rec.NombreComercial)) {
		if len(word) >= 5 && !medicationCommonWords[word] {
			own = append(own, word)
		}
	}
	named := false
	for _, name := range readNames {
		if slices.ContainsFunc(strings.Fields(services.FoldText(name)), func(w string) bool { return slices.Contains(own, w) }) {
			named = true
		} else if !slices.Contains(diagnoses, strings.TrimSpace(name)) {
			return false
		}
	}
	return named
}

// medicationCommonWords son palabras de presentación, que no identifican un medicamento.
var medicationCommonWords = map[string]bool{
	"SOLUCION": true, "INYECTABLE": true, "POLVO": true, "AMPOLLA": true, "AMPOLLAS": true, "JERINGA": true,
	"PRELLENADA": true, "UNIDADES": true, "UNIDAD": true, "FRASCO": true, "ACIDO": true, "SODICO": true,
	"SODICA": true, "SODIO": true, "DOSIS": true, "LIOFILIZADO": true, "CONCENTRADO": true, "INFUSION": true,
	"TOXINA": true, "FACTOR": true, "HUMANA": true, "HUMANO": true, "CLORURO": true, "SULFATO": true,
	"TABLETA": true, "TABLETAS": true, "CAPSULA": true, "SUSPENSION": true,
}

// readOrderLines son los renglones de la orden leída (código, nombre, cantidad y el parecido de otra hoja) sin
// mayúsculas, tildes ni espacios de más, para saber si dos lecturas dicen lo mismo.
func readOrderLines(sess *session.Session) []string {
	var cups []services.CUPSEntry
	_ = json.Unmarshal([]byte(sess.GetContext("ocr_cups_json")), &cups)
	lines := make([]string, 0, len(cups))
	for _, c := range cups {
		lines = append(lines, fmt.Sprintf("%s|%s|%d|%s", foldSpaces(c.Code), foldSpaces(c.Name), max(c.Quantity, 1), foldSpaces(c.ReadDoubtWith)))
	}
	return lines
}

// shownOrderLines son los de readOrderLines y los pendientes: todo lo que el paciente vio en «¿Es correcto?».
func shownOrderLines(sess *session.Session) []string {
	lines := readOrderLines(sess)
	for _, l := range pendingLinesOf(sess) {
		lines = append(lines, "pendiente|"+foldSpaces(l.Code)+"|"+foldSpaces(l.Name))
	}
	return lines
}

func foldSpaces(text string) string {
	return strings.Join(strings.Fields(services.FoldText(text)), " ")
}

// noteValidatedOrder anota para el asistente qué pasó con la orden leída (sm.OrderReading), o lo borra si
// sirvió. Un «no es correcto» del paciente se conserva hasta que confirme: si no, cada lectura nueva lo
// borraría y nunca se sabría que lleva dos.
func noteValidatedOrder(sess *session.Session, res *sm.StateResult, onlyDiagnosis, codesMisread bool) {
	reason := res.UpdateCtx[sm.CtxEscalationReason]
	switch reason {
	case sm.EscalationReasonOCRNoCode, sm.EscalationReasonNoValidCups, sm.EscalationReasonCupsPossibleMisread:
		if sess.GetContext(ctxOrderFileRead) == "" {
			return // no se leyó ningún archivo en esta pasada
		}
	}
	note := func(result sm.OrderReadingResult) { sm.NoteOrderReading(sess, res, result, readOrderLines(sess)...) }
	switch reason {
	case sm.EscalationReasonOCRNoCode:
		if onlyDiagnosis {
			note(sm.OrderOnlyDiagnosis)
			return
		}
		note(sm.OrderNoCode)
	case sm.EscalationReasonNoValidCups:
		if codesMisread {
			note(sm.OrderCodeMisread)
			return
		}
		note(sm.OrderNotHandled)
	case sm.EscalationReasonCupsPossibleMisread:
		note(sm.OrderDoubtful)
	default:
		if last, ok := sm.LastOrderReading(sess); ok && last.Result != sm.OrderRejected {
			res.WithClearCtx(sm.CtxOrderReading)
		}
	}
}

// VALIDATE_OCR (automático) — muestra resultados del OCR con verificación de documento
func validateOCRHandler(procedureRepo repository.ProcedureRepository, cupsReader CupsCodeReader, medRepo medicationFinder) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, _ bird.InboundMessage) (res *sm.StateResult, _ error) {
		// La URL de la orden es solo de ESTA validación (cups_resolve.go): se borra en toda salida.
		// Las correcciones y las asignaciones por nombre se anotan, o se borran, una vez validada la lista.
		var corrections, assignments []cupsCorrection
		// unreadNames: los procedimientos sin código que no se asignaron (con duda o descartados). Quedan
		// para el agente en CtxOCRUnreadNames en toda salida, también si la orden escala por otro motivo.
		var unreadNames []string
		// doubtCandidates: los códigos candidatos de las dudas de la cascada (los mismos de la nota del
		// agente). La duda del modificador no los da: exige dos procedimientos y leer_orden decide solo uno.
		var doubtCandidates []string
		// pending: los renglones en duda de esta pasada (order_partial.go).
		var pending []pendingLine
		// otherOrder: esta foto es de otra orden y se separó de la primera, que esperaba la EMG. firstOrderLeft: lo de la
		// primera que no está en lo validado, por esta foto o por una anterior de la misma orden.
		var otherOrder bool
		var firstOrderLeft []services.CUPSEntry
		validated := false
		// onlyDiagnosis: todos los códigos de la orden eran de diagnóstico.
		onlyDiagnosis := false
		// Códigos descartados: reales (Neuro no los atiende), fuera del catálogo pero iguales a uno
		// activo con dos cifras trocadas (pudieron leerse mal) y ajenos del todo.
		var realCodes, swappedCodes, foreignCodes int
		// notProvidedNotice: el paciente lee que un servicio de su orden no se realiza (notProvidedService);
		// va antes de lo que sigue, sea cual sea la salida.
		var notProvidedNotice string
		defer func() {
			// La foto y los candidatos de la duda para el asistente virtual (leer_orden): solo en memoria
			// y solo si la orden va a una persona por posible mala lectura. La escalación los copia si el
			// asistente toma el caso.
			delete(sess.Context, sm.CtxAIAgentOrderURLTurn)
			delete(sess.Context, sm.CtxAIAgentOrderCandidatesTurn)
			if res == nil {
				return
			}
			if res.NextState == sm.StateEscalateToAgent &&
				res.UpdateCtx[sm.CtxEscalationReason] == sm.EscalationReasonCupsPossibleMisread {
				if url := sess.GetContext(ctxOCROrderURL); url != "" {
					sess.SetContext(sm.CtxAIAgentOrderURLTurn, url)
				}
				if raw, merr := json.Marshal(doubtCandidates); merr == nil && len(doubtCandidates) > 0 {
					sess.SetContext(sm.CtxAIAgentOrderCandidatesTurn, string(raw))
				}
			}
			res.WithClearCtx(ctxOCROrderURL, ctxOrderFileRead)
			// Lo de la 1.ª orden solo sigue guardado si la foto de la EMG quedó en duda. Los CUPS que escribió un
			// asesor reemplazan la orden.
			if res.NextState != sm.StateEscalateToAgent || sess.GetContext(ctxOrderFileRead) == "" {
				res.WithClearCtx(emgDepKeys...)
			} else if readingEmgOrder(sess) {
				res.WithContext(ctxEmgOrderDoubted, "1")
			}
			switch {
			case res.NextState == sm.StateEscalateToAgent && sess.GetContext(ctxOrderFileRead) != "": // nada se dio por bueno
			case len(firstOrderLeft) > 0:
				raw, _ := json.Marshal(firstOrderLeft)
				res.WithContext(ctxEmgFirstOrderLeft, string(raw))
				if otherOrder {
					res.WithEvent("emg_first_order_left", map[string]interface{}{"cups": len(firstOrderLeft)})
				}
			case sess.GetContext(ctxEmgFirstOrderLeft) != "":
				res.WithClearCtx(ctxEmgFirstOrderLeft)
			}
			noteValidatedOrder(sess, res, onlyDiagnosis, swappedCodes > 0 && realCodes+foreignCodes == 0)
			if notProvidedNotice != "" {
				res.Messages = append([]sm.OutboundMessage{&sm.TextMessage{Text: notProvidedNotice}}, res.Messages...)
			}
			if !validated {
				return
			}
			if len(unreadNames) > 0 {
				res.WithContext(sm.CtxOCRUnreadNames, strings.Join(uniqueNames(unreadNames), "; "))
			} else if sess.GetContext(sm.CtxOCRUnreadNames) != "" {
				res.WithClearCtx(sm.CtxOCRUnreadNames)
			}
			for key, list := range map[string][]cupsCorrection{ctxCupsCorrections: corrections, ctxCupsNameAssignments: assignments} {
				if raw, merr := json.Marshal(list); merr == nil && len(list) > 0 {
					res.WithContext(key, string(raw))
				} else {
					res.WithClearCtx(key)
				}
			}
		}()

		var cups []services.CUPSEntry
		if err := json.Unmarshal([]byte(sess.GetContext("ocr_cups_json")), &cups); err != nil {
			return sm.NewResult(sm.StateEscalateToAgent).
				WithEscalationText("No pudimos procesar los datos de tu orden.", "Te voy a comunicar con un agente para que pueda ayudarte.").
				WithContext(sm.CtxEscalationReason, sm.EscalationReasonOCRInvalidJSON).
				WithEvent("ocr_parse_error", map[string]interface{}{"error": err.Error()}), nil
		}

		for i := range cups {
			cups[i].ReadAs = cups[i].ReadKey()
		}
		// Tras una duda en la orden de EMG, una foto de otra orden sigue sola: sin lo de la primera.
		otherOrder = otherOrderAfterDoubt(sess, cups)
		if otherOrder {
			cups = slices.DeleteFunc(cups, func(c services.CUPSEntry) bool { return c.FirstOrder })
		}

		readNames := make([]string, 0, len(cups)) // los de la orden: más abajo pasan a ser los del catálogo
		for _, c := range cups {
			readNames = append(readNames, c.Name)
		}

		// Validar CUPS contra la BD — filtrar inactivos, enriquecer nombres.
		// Si el código tiene sufijo numérico (ej "891509-16"), busca el código base interno.
		// Un código que no está en el catálogo, o con otra especialidad, pasa por la resolución
		// (cups_resolve.go): se corrige, se deja en duda para un agente o se descarta como siempre.
		var skipped, doubts []string
		var omitted []omittedCode // los códigos de skipped con su porqué, para la nota
		var fresh []cupsCorrection
		resolver := newCupsResolver(procedureRepo, cupsReader, sess, cups)
		trace := observability.TraceSession(sess.ID)

		// Sin código: asignación por nombre (cups_name_assign.go). Nunca llega a la cobertura un CUPS sin
		// código. Con candidatos pero sin asignación segura es duda para un agente; sin ningún candidato
		// se descarta como siempre (como el paso 4 de H5) y queda anotado en CtxOCRUnreadNames.
		var unreadNotes, discardNotes, dxCodes, dxNames []string
		defer func() {
			// Cada lectura decide el equipo de nuevo: una orden solo de aplicaciones que no se pudo desviar (una duda,
			// sin código) es del de medicamentos, y otra orden quita la marca de la anterior.
			switch {
			case res == nil || res.UpdateCtx[sm.CtxMedicationCase] != "": // el desvío ya la puso
			case res.NextState == sm.StateEscalateToAgent && onlyMedicationApplications(readNames, dxNames):
				res.WithContext(sm.CtxMedicationCase, "1")
			default:
				res.WithClearCtx(sm.CtxMedicationCase)
			}
		}()
		var freshAssigned []cupsCorrection
		withCode := make([]services.CUPSEntry, 0, len(cups))
		for _, cup := range cups {
			// Un código con forma de diagnóstico CIE-10 (M518) salió de la impresión diagnóstica, no de
			// la tabla de procedimientos (orden 683): se quita y el procedimiento va por su nombre, como
			// una orden sin código. Si el catálogo tiene ese código tal cual, se respeta.
			fromDiagnosis := false
			if utils.IsDiagnosisCode(cup.Code) {
				if proc, _, inactive, _ := findActiveProcedure(ctx, procedureRepo, strings.TrimSpace(cup.Code)); proc == nil && inactive == nil {
					// Sin el código: un diagnóstico es dato de salud, no va a la traza.
					observability.Emit(trace, "agendar", "cups_codigo_diagnostico", observability.EmitOpts{Phone: sess.PhoneNumber})
					dxCodes = append(dxCodes, strings.TrimSpace(cup.Code))
					cup.Code, fromDiagnosis = "", true
				}
			}
			// Un «código» de menos de seis cifras que el catálogo no tiene es una mala lectura: también va por su
			// nombre. Los cortos del catálogo son reales, y sin nombre no hay qué buscar.
			shortCode := ""
			if shortCupsCode.MatchString(strings.TrimSpace(cup.Code)) && strings.TrimSpace(cup.Name) != "" {
				if proc, _, inactive, err := findActiveProcedure(ctx, procedureRepo, strings.TrimSpace(cup.Code)); proc == nil && inactive == nil && err == nil {
					shortCode, cup.Code = strings.TrimSpace(cup.Code), ""
				}
			}
			if strings.TrimSpace(cup.Code) != "" {
				withCode = append(withCode, cup)
				continue
			}
			name := strings.TrimSpace(cup.Name)
			if name == "" {
				continue
			}
			if cup.ReadDoubtWith != "" {
				unreadNames = append(unreadNames, name)
				doubts = append(doubts, cupsReadDoubtNote(name, cup.ReadDoubtWith))
				pending = append(pending, pendingLine{Name: name, holdsOrder: true})
				continue
			}
			r := resolver.assignByName(ctx, cup)
			if r.Code == "" {
				unreadNames = append(unreadNames, name)
				if shortCode != "" {
					omitted = append(omitted, omittedCode{shortCode, func() string { return omittedShort }})
				}
				if len(r.Candidates) == 0 {
					skipped = append(skipped, name)
					discardNotes = append(discardNotes, cupsNameDoubtNote(name, nil))
					if fromDiagnosis {
						dxNames = append(dxNames, name)
					}
				} else {
					unreadNotes = append(unreadNotes, cupsNameDoubtNote(name, r.Candidates))
					line := pendingLine{Name: name, holdsOrder: holdsBySedation(cup)}
					for _, c := range r.Candidates {
						line.Candidates = append(line.Candidates, c.Code)
					}
					pending = append(pending, line)
				}
				continue
			}
			observability.Emit(trace, "agendar", "cups_asignado_nombre", observability.EmitOpts{
				Phone: sess.PhoneNumber, Reason: r.Via, Attrs: map[string]interface{}{"usado": r.Code},
			})
			freshAssigned = append(freshAssigned, cupsCorrection{Used: r.Code, Via: r.Via, Name: name})
			cup.Code, cup.OrderName = r.Code, name
			withCode = append(withCode, cup)
		}
		onlyDiagnosis = len(cups) > 0 && len(dxCodes) == len(cups)
		// Medición: ¿las órdenes de video traen la duración? Se lee aquí porque más abajo el nombre de la orden
		// pasa a ser el del catálogo; por eso, si se revalida, vale el primer evento de la sesión. Sin nombre es
		// lo que escribió un asesor, no una orden leída.
		for _, cup := range withCode {
			if services.IsVideo(cup.Code) && strings.TrimSpace(cup.Name) != "" {
				hours, hoursSource := services.VideoHours(cup)
				observability.Emit(trace, "agendar", "video_hours_read", observability.EmitOpts{
					Phone: sess.PhoneNumber, Reason: "video_" + hoursSource, Attrs: map[string]interface{}{"hours": hours},
				})
			}
		}
		// Un video con duración clara sigue como 891901-N, y el mismo video en dos fotos queda en una línea.
		cups = services.NormalizeVideoEntries(withCode)

		valid := cups[:0]
		var validReads []services.CUPSEntry       // lo que quedó en valid, con el nombre que traía la orden
		conflicts := map[int]services.CUPSEntry{} // su posición en doubts: la sugerencia espera a tener la orden entera
		for _, cup := range cups {
			readName := cup.Name
			// Un servicio que Neuro no presta se quita de la orden antes de cualquier lectura o resolución.
			if msg, ok := notProvidedService(cup); ok {
				notProvidedNotice = msg
				observability.Emit(trace, "agendar", "servicio_no_prestado", observability.EmitOpts{
					Phone: sess.PhoneNumber, Attrs: map[string]interface{}{"cups": services.SpecialBase(cup.Code)},
				})
				continue
			}
			if cup.Code != "" {
				// Todo EEG se valida y se graba con su código base: la fila base manda (casilla, asunto y
				// médicos), aunque exista una fila «-1» activa o se lea «891402PED». El nombre no se toca aquí.
				// Un estudio de sueño, solo con su casilla: sin ella sigue tal cual se leyó hasta el asesor.
				catalogCode := services.CatalogCode(cup.Code)
				switch {
				case services.IsEEG(cup.Code), services.IsSleepStudy(cup.Code) && services.SpecialStudyBookable(ctx, procedureRepo, cup.Code):
					cup.Code = catalogCode
				case services.IsSleepStudy(cup.Code):
					catalogCode = cup.Code
				}
				proc, code, inactive, lookupErr := findActiveProcedure(ctx, procedureRepo, catalogCode)
				exists := proc != nil || inactive != nil

				// Un estudio especial (EEG, sueño, video) inactivo o fuera del catálogo no se omite ni
				// pasa por la segunda lectura: se conserva tal cual leído y CHECK_SPECIAL_CUPS lo manda
				// al asesor. Uno activo sigue el camino de siempre.
				if proc == nil && services.IsSpecialStudy(cup.Code) {
					valid = append(valid, cup)
					continue
				}

				// Modificador pegado al código (el OCR lee «8903640100» por «890364»): si el código no
				// existe en el catálogo y su base de 6 dígitos es un CUPS ACTIVO, se valida como la base.
				// La cantidad no cambia. Si la base no está activa, sigue como antes.
				if proc == nil && !exists {
					if base, ok := utils.StripConcatenatedModifier(strings.TrimSpace(cup.Code)); ok {
						if bp, bcode, _, _ := findActiveProcedure(ctx, procedureRepo, base); bp != nil {
							// Si la base ya está en la orden no se suma otra vez (ni se duplica la cantidad):
							// es duda para un agente, como una corrección que repite un código.
							if resolver.inOrder[bcode] {
								doubts = append(doubts, cupsDoubtNote(cup, []domain.Procedure{*bp}))
								pending = append(pending, pendingLine{Name: cup.Name, Code: cup.Code, holdsOrder: true})
								continue
							}
							// El evento solo cuando la base se aplica (no cuando queda en duda).
							observability.Emit(trace, "agendar", "cups_modificador_quitado", observability.EmitOpts{
								Phone: sess.PhoneNumber, Attrs: map[string]interface{}{"leido": cup.Code, "base": base},
							})
							resolver.inOrder[bcode] = true
							cup.Code = bcode
							proc, code = bp, bcode
						}
					}
				}

				// Un código real del catálogo que no está activo: Neuro no lo agenda. Se descarta como
				// siempre, sin resolución (sus hermanos a un dígito son otros estudios reales).
				if proc == nil && inactive != nil {
					realCodes++
					skipped = append(skipped, code)
					omitted = append(omitted, omittedCode{code, func() string { return resolver.inactiveWhy(ctx, cup, inactive, lookupErr) }})
					continue
				}

				// Validación cruzada de especialidad: si el nombre que leyó el OCR menciona
				// una especialidad claramente distinta a la del catálogo, es un error de dígito
				// del OCR (ej: 890382 Otorrino leído como 890364 Fisiatría).
				mismatch := proc != nil && ocrSpecialtyMismatch(cup.Name, proc.Name)
				if mismatch {
					slog.Warn("validate_ocr_specialty_mismatch",
						"cups_code", code,
						"ocr_name", cup.Name,
						"catalog_name", proc.Name,
					)
				}

				if proc == nil || mismatch {
					r := resolver.resolve(ctx, cup, proc)
					switch {
					case r.proc != nil:
						observability.Emit(trace, "agendar", "cups_corregido", observability.EmitOpts{
							Phone: sess.PhoneNumber, Reason: r.via,
							Attrs: map[string]interface{}{"leido": cup.Code, "usado": r.proc.Code},
						})
						fresh = append(fresh, cupsCorrection{Read: cup.Code, Used: r.proc.Code, Via: r.via, Name: cup.Name})
						proc, code = r.proc, r.proc.Code
					case r.doubt:
						codes := make([]string, 0, len(r.candidates))
						for _, c := range r.candidates {
							codes = append(codes, c.Code)
						}
						observability.Emit(trace, "agendar", "cups_duda", observability.EmitOpts{
							Phone: sess.PhoneNumber, Attrs: map[string]interface{}{"leido": cup.Code, "candidatos": codes},
						})
						if mismatch {
							doubts = append(doubts, cupsMismatchNote(cup, proc, r.candidates))
						} else {
							doubts = append(doubts, cupsDoubtNote(cup, r.candidates))
						}
						doubtCandidates = append(doubtCandidates, codes...)
						pending = append(pending, pendingLine{Name: cup.Name, Code: cup.Code, Candidates: codes, holdsOrder: holdsBySedation(cup)})
						continue
					default:
						switch {
						case exists:
							realCodes++
						case resolver.looksLikeActiveCode(ctx, cup.Name, code):
							swappedCodes++
						default:
							foreignCodes++
						}
						skipped = append(skipped, code)
						omitted = append(omitted, omittedCode{code, func() string { return unusableWhy(cup, proc, lookupErr) + resolver.twinHint(ctx, cup) }})
						continue
					}
				} else if cup.OrderName == "" && services.CupsNamesConflict(cup.Name, proc.Name) {
					// Guarda: el nombre leído CONTRADICE el del catálogo de su código (SIMPLE frente a
					// CONTRASTE, primera vez frente a control, lado, región…), o menciona el contraste de
					// una forma que no se entiende. Solo una contradicción explícita: un nombre abreviado
					// o que no dice nada no escala.
					reason, note := "contradiccion", cupsConflictNote(cup, proc.Name)
					if services.ContrastUnclear(cup.Name) {
						reason, note = "contraste_dudoso", cupsContrastUnclearNote(cup, proc.Name)
					} else {
						conflicts[len(doubts)] = cup
					}
					observability.Emit(trace, "agendar", "cups_duda", observability.EmitOpts{
						Phone: sess.PhoneNumber, Reason: reason,
						Attrs: map[string]interface{}{"leido": cup.Code},
					})
					doubts = append(doubts, note)
					pending = append(pending, pendingLine{Name: cup.Name, Code: cup.Code, Candidates: []string{code}, holdsOrder: holdsBySedation(cup)})
					continue
				}

				// Polisomnografía y titulación de CPAP difieren en un dígito: si lo leído no va con el código,
				// lo decide un asesor. También para lo asignado por nombre.
				if services.IsSleepStudy(code) && sleepReadConflict(cup, code, proc.Name) &&
					services.SpecialStudyBookable(ctx, procedureRepo, code) {
					observability.Emit(trace, "agendar", "cups_duda", observability.EmitOpts{
						Phone: sess.PhoneNumber, Reason: "sueno_cpap", Attrs: map[string]interface{}{"leido": code},
					})
					doubts = append(doubts, sleepConflictNote(cup, code))
					pending = append(pending, pendingLine{Name: cup.Name, Code: cup.Code, holdsOrder: true})
					continue
				}

				// El video conserva sus horas; de la fila base toma lo demás.
				if !services.IsVideo(code) || services.VideoCodeHours(cup.Code) == 0 {
					cup.Code = code
				}
				cup.Name = proc.Name
				if services.IsVideo(cup.Code) {
					cup.Name = services.VideoName(proc.Name, services.VideoCodeHours(cup.Code))
				}
			}
			valid = append(valid, cup)
			validReads = append(validReads, services.CUPSEntry{Code: cup.Code, Name: readName})
		}
		for i, cup := range conflicts {
			doubts[i] += resolver.twinHint(ctx, cup)
		}
		cups = valid
		corrections = keptCorrections(sess, ctxCupsCorrections, fresh, cups)
		assignments = keptCorrections(sess, ctxCupsNameAssignments, freshAssigned, cups)
		validated = true
		if sess.GetContext(ctxOrderFileRead) != "" {
			firstOrderLeft = savedCups(sess, ctxEmgFirstOrderLeft)
			if otherOrder {
				firstOrderLeft = append(firstOrderLeft, savedCups(sess, ctxEmgDepCups)...)
			}
			firstOrderLeft = services.LinesStillMissing(firstOrderLeft, cups)
		}
		// Lo que quedó sin leer en las hojas anteriores sigue contando, salga por donde salga la orden, hasta que otra
		// hoja lo traiga bien. Los CUPS que escribe un asesor reemplazan la orden.
		var carried []pendingLine
		if sess.GetContext(ctxOrderFileRead) != "" && !otherOrder {
			var solved []pendingLine
			carried, solved = splitSolvedLines(pendingLinesOf(sess), validReads)
			unreadNames = append(withPendingLines(keptUnreadNames(sess, solved), carried), unreadNames...)
		}
		lines := mergePendingLines(carried, pending)

		// Solo quedaba el servicio no prestado y nada más omitido, en duda o sin leer: se cierra sin asesor
		// (el aviso va en el propio cierre). Si hay otros, siguen su camino de siempre con el aviso delante.
		if notProvidedNotice != "" && len(cups) == 0 && len(skipped) == 0 && len(doubts) == 0 &&
			len(unreadNames) == 0 && len(dxCodes) == 0 {
			res = buildAutoCloseResult(notProvidedNotice)
			notProvidedNotice = ""
			return res, nil
		}

		// Tope de cantidad (B-10): VALIDATE_OCR es el embudo de toda orden leída (foto, orden guardada,
		// páginas añadidas, orden de EMG, comandos del agente), así que se mira aquí, antes del
		// resumen y de agendar. No se recorta: el agente ve qué CUPS y qué cantidad trajo la orden.
		var overQuantity []string
		for _, cup := range cups {
			if cup.Quantity > services.MaxCupsQuantity {
				overQuantity = append(overQuantity, fmt.Sprintf("%s (cantidad %d)", cup.Code, cup.Quantity))
			}
		}
		if len(overQuantity) > 0 {
			observability.Emit(observability.TraceSession(sess.ID), "agendar", "cups_quantity_out_of_range",
				observability.EmitOpts{Phone: sess.PhoneNumber, Attrs: map[string]interface{}{"cups": overQuantity}})
			return sm.NewResult(sm.StateEscalateToAgent).
				WithEscalationText(orderUnprocessableEscalationText, orderUnprocessablePromise).
				WithContext(sm.CtxEscalationReason, sm.EscalationReasonQuantityOutOfRange).
				WithContext("escalation_note", fmt.Sprintf(
					"La orden trae una cantidad mayor que %d, que el bot no agenda: %s. Verifica la orden y devuelve los CUPS con la cantidad correcta.",
					services.MaxCupsQuantity, strings.Join(overQuantity, ", "))).
				WithEvent("cups_quantity_out_of_range", map[string]interface{}{"cups": overQuantity}), nil
		}

		// Estudios especiales (junto al tope B-10, para que también los vean la búsqueda manual y la
		// preselección): más de uno distinto por código base, o un EEG (o un estudio de sueño con su
		// casilla) con cantidad mayor que 1, los coordina un asesor. No se adivina si dos EEG son dos estudios o un error de lectura.
		// El mismo EEG en dos líneas (891402 y 891402-1 quedan los dos en 891402) suma como su cantidad.
		// Dos videos de distinta duración, o uno con y otro sin ella, también son más de uno.
		var specialCodes, overOne, countedOrder []string
		overOneStudy := "un EEG"
		distinctSpecials := map[string]bool{}
		countedQuantity := map[string]int{}
		// Dos duraciones de video son dos estudios solo si el bot agenda videos; si no, el video va igual al
		// asesor y el resto de la orden sigue.
		videoOn := services.SpecialStudyBookable(ctx, procedureRepo, services.VideoCode(services.BookableVideoHours()[0]))
		for _, cup := range cups {
			if !services.IsSpecialStudy(cup.Code) {
				continue
			}
			specialCodes = append(specialCodes, cup.Code)
			base := services.SpecialBase(cup.Code)
			distinct := base
			if videoOn && services.VideoCodeHours(cup.Code) > 0 {
				distinct = cup.Code
			}
			distinctSpecials[distinct] = true
			sleep := services.IsSleepStudy(cup.Code) && services.SpecialStudyBookable(ctx, procedureRepo, cup.Code)
			if sleep {
				overOneStudy = "«" + cup.Name + "»"
			}
			if sleep || services.IsEEG(cup.Code) {
				if _, seen := countedQuantity[base]; !seen {
					countedOrder = append(countedOrder, base)
				}
				countedQuantity[base] += max(cup.Quantity, 1)
			}
		}
		for _, base := range countedOrder {
			if countedQuantity[base] > 1 {
				overOne = append(overOne, fmt.Sprintf("%s (cantidad %d)", base, countedQuantity[base]))
			}
		}
		if len(distinctSpecials) > 1 {
			observability.Emit(trace, "agendar", "special_studies_multiple",
				observability.EmitOpts{Phone: sess.PhoneNumber, Attrs: map[string]interface{}{"cups": specialCodes}})
			return sm.NewResult(sm.StateEscalateToAgent).
				WithEscalationText(specialStudiesEscalationText, specialStudiesPromise).
				WithContext(sm.CtxEscalationReason, sm.EscalationReasonSpecialStudiesMultiple).
				WithContext("escalation_note", fmt.Sprintf(
					"La orden trae más de un estudio especial, que el bot no agenda juntos: %s. Coordina las citas con el paciente.",
					strings.Join(specialCodes, ", "))).
				WithEvent("special_studies_multiple", map[string]interface{}{"cups": specialCodes}), nil
		}
		if len(overOne) > 0 {
			observability.Emit(trace, "agendar", "eeg_quantity_over_one",
				observability.EmitOpts{Phone: sess.PhoneNumber, Attrs: map[string]interface{}{"cups": overOne}})
			return sm.NewResult(sm.StateEscalateToAgent).
				WithEscalationText(specialStudiesEscalationText, specialStudiesPromise).
				WithContext(sm.CtxEscalationReason, sm.EscalationReasonEEGQuantity).
				WithContext("escalation_note", fmt.Sprintf(
					"La orden trae %s con cantidad mayor que 1: %s. Verifica en la orden si son dos estudios o un error de lectura.",
					overOneStudy, strings.Join(overOne, ", "))).
				WithEvent("eeg_quantity_over_one", map[string]interface{}{"cups": overOne}), nil
		}

		// Un medicamento rara vez trae un CUPS que el bot reconozca: antes de rendirse, si no quedó nada que
		// agendar y la orden es solo del medicamento que este paciente tiene en el listado, sigue por ese flujo.
		if len(cups) == 0 && orderNamesPatientMedication(ctx, sess, medRepo, readNames, dxNames) {
			observability.Emit(trace, "agendar", "medication_order_redirected",
				observability.EmitOpts{Phone: sess.PhoneNumber, Reason: "medicamento_sin_codigo"})
			return medicationRedirectResult().
				WithEvent("medication_order_redirected", map[string]interface{}{"reason": "medicamento_sin_codigo"}), nil
		}

		// Lo mismo si todo lo leído son aplicaciones de medicamento por su nombre y solo falló el código (ausente o
		// desconocido): el flujo de medicamentos comprueba la autorización y elige el código. Con una duda de lectura o un
		// código real, no.
		if medRepo != nil && len(cups) == 0 && len(doubts) == 0 && realCodes == 0 &&
			onlyMedicationApplications(readNames, dxNames) {
			observability.Emit(trace, "agendar", "medication_order_redirected",
				observability.EmitOpts{Phone: sess.PhoneNumber, Reason: "aplicacion_por_nombre"})
			return medicationRedirectResult().
				WithEvent("medication_order_redirected", map[string]interface{}{"reason": "aplicacion_por_nombre"}), nil
		}

		// Con algo entendido, los renglones en duda no detienen el resto: el paciente ve cuáles quedaron fuera.
		// Los de las hojas anteriores se miran otra vez con lo que trajo esta.
		carriedNotes := pendingNotes(carried)
		switch {
		case len(lines) > 0 && canLeavePending(cups, lines):
			observability.Emit(trace, "agendar", "ocr_partial_order", observability.EmitOpts{
				Phone: sess.PhoneNumber, Attrs: map[string]interface{}{"n": len(cups), "pending": len(lines)},
			})
			unreadNotes, doubts = nil, nil
			unreadNames = withPendingLines(unreadNames, lines)
		case len(doubts) == 0:
			unreadNotes = append(unreadNotes, carriedNotes...)
		default:
			doubts = append(doubts, carriedNotes...)
		}

		// Procedimientos sin código con candidatos que no se pudieron asignar: un agente los lee de la
		// orden. El nombre es lo único que tiene de ellos; la nota trae además los candidatos y las otras
		// dudas, con los omitidos primero: el asistente solo ve el comienzo. Si la orden se quedó sin ningún
		// CUPS por los descartados, escala como siempre la orden sin código.
		if len(unreadNotes) > 0 || len(cups) == 0 && len(unreadNames) > 0 {
			observability.Emit(trace, "agendar", "ocr_no_cups_code",
				observability.EmitOpts{Phone: sess.PhoneNumber, Attrs: map[string]interface{}{"n": len(unreadNames)}})
			return sm.NewResult(sm.StateEscalateToAgent).
				WithEscalationText(ocrUnreadEscalationText, ocrUnreadPromise).
				WithContext(sm.CtxEscalationReason, sm.EscalationReasonOCRNoCode).
				WithContext("escalation_note", strings.Join(slices.Concat(omittedCodesNote(omitted), unreadNotes, discardNotes, doubts,
					diagnosisCodesNote(dxCodes)), " ")).
				WithEvent("ocr_no_cups_code", map[string]interface{}{"unassigned": len(unreadNames)}), nil
		}

		// Duda de lectura (cups_resolve.go): un agente revisa la orden con lo leído y los candidatos.
		if len(doubts) > 0 {
			return sm.NewResult(sm.StateEscalateToAgent).
				WithEscalationText(orderUnprocessableEscalationText, orderUnprocessablePromise).
				WithContext(sm.CtxEscalationReason, sm.EscalationReasonCupsPossibleMisread).
				WithContext("escalation_note", strings.Join(doubts, " ")).
				WithEvent("cups_possible_misread", map[string]interface{}{"doubts": len(doubts)}), nil
		}

		// Redirección a flujo de medicamentos: si la orden contiene un procedimiento de
		// inyección/infusión/infiltración, se redirige siempre a StateMedicationCheckExcel.
		// Ese estado valida la autorización y, si es válida, conduce al paciente por el
		// cuestionario clínico completo (fecha, dosis, frecuencia, síntomas, historia, orden).
		// Esto evita que el flujo de orden médica eluda tanto la validación de autorización
		// como la recopilación de datos clínicos obligatorios.
		// Va DESPUÉS del tope de cantidad, de lo sin código y de las dudas de lectura: una orden con
		// una duda llega primero al agente (si no, se perdería en el flujo de medicamentos). Respecto
		// del bloqueo SANITAS conserva el orden de main (la redirección va antes).
		if medRepo != nil {
			for _, cup := range cups {
				if isMedicationApplicationProcedure(cup.Name) {
					observability.Emit(observability.TraceSession(sess.ID), "agendar", "medication_order_redirected",
						observability.EmitOpts{
							Phone:  sess.PhoneNumber,
							Reason: "orden_es_aplicacion_medicamento",
							Attrs:  map[string]interface{}{"cups_code": cup.Code, "cups_name": cup.Name},
						})
					return medicationRedirectResult().
						WithEvent("medication_order_redirected", map[string]interface{}{
							"cups_code": cup.Code,
							"cups_name": cup.Name,
						}), nil
				}
			}
		}

		// Bloqueos SANITAS: por regla de negocio el bot NO agenda bloqueos (053101–053115, 048101) a
		// pacientes SANITAS (contratos 4/5/6/7). Si la orden trae un bloqueo —aunque venga con otros
		// procedimientos agendables— TODA la orden se deriva a un agente para gestión manual.
		if services.IsSanitasContract(sess.GetContext("patient_contract")) {
			for _, cup := range cups {
				if services.IsBloqueoCups(cup.Code) {
					observability.Emit(observability.TraceSession(sess.ID), "agendar", "bloqueo_sanitas_escalated",
						observability.EmitOpts{
							Phone:  sess.PhoneNumber,
							Reason: "bloqueo_sanitas",
							Attrs:  map[string]interface{}{"cups_code": cup.Code},
						})
					return sm.NewResult(sm.StateEscalateToAgent).
						WithEscalationText("Tu orden incluye un *bloqueo*, que se agenda directamente con un asesor.", "Te comunico con un agente para gestionar tu cita.").
						WithContext(sm.CtxEscalationReason, sm.EscalationReasonSanitasBlock).
						WithEvent("bloqueo_sanitas_escalated", map[string]interface{}{"cups_code": cup.Code}), nil
				}
			}
		}

		if len(cups) == 0 {
			observability.Emit(observability.TraceSession(sess.ID), "agendar", "cups_none",
				observability.EmitOpts{Phone: sess.PhoneNumber})
			return sm.NewResult(sm.StateEscalateToAgent).
				WithEscalationText(orderNoValidCupsEscalationText, orderNoValidCupsPromise).
				WithContext(sm.CtxEscalationReason, sm.EscalationReasonNoValidCups).
				WithContext("escalation_note", noValidCupsNote(omitted, unreadNames)).
				WithEvent("ocr_no_valid_cups", map[string]interface{}{"skipped": skipped}), nil
		}

		// Re-serializar con datos enriquecidos. La orden ya es una sola.
		for i := range cups {
			cups[i].FirstOrder = false
		}
		cupsJSON, _ := json.Marshal(cups)

		// ocr_skipped_count acompaña a ocr_cups_json (lo leído ya validado): es de la ORDEN, no de un
		// grupo, y el retorno sin dato del agente lo necesita para repetir la misma nota.
		confirm := sm.NewResult(sm.StateConfirmOCRResult).
			WithContext("ocr_cups_json", string(cupsJSON)).
			WithContext("ocr_skipped_count", strconv.Itoa(len(skipped)))
		if len(lines) > 0 {
			raw, _ := json.Marshal(lines)
			confirm.WithContext(ctxOCRPendingLines, string(raw))
		} else {
			confirm.WithClearCtx(ctxOCRPendingLines)
		}
		confirm.Messages = append(confirm.Messages, ocrSummaryMessages(firstOrderNotice(firstOrderLeft, cups), cups, len(skipped), lines...)...)
		return confirm, nil
	}
}

// ocrSummaryMessages es la pregunta de CONFIRM_OCR_RESULT: los procedimientos leídos de la orden
// (con su cantidad), cuántos se omitieron por no estar disponibles y los botones. Si todo cabe en el
// cuerpo de un mensaje con botones (maxButtonBodyRunes) va en uno solo, como siempre; si no, la lista
// COMPLETA sale antes en texto (en varios si pasa de maxTextRunes) y los botones llevan solo el aviso
// de omitidos y la pregunta: el paciente confirma lo que vio entero.
// notice es el aviso de la primera orden (firstOrderNotice), o "".
// pending son los renglones que no se entendieron: van junto a la pregunta, nunca en silencio.
func ocrSummaryMessages(notice string, cups []services.CUPSEntry, skipped int, pending ...pendingLine) []sm.OutboundMessage {
	header := "Detectamos los siguientes procedimientos en tu orden:\n\n"
	question := notice + pendingNotice(pending) + "¿Es correcto?"
	if skipped > 0 {
		question = fmt.Sprintf("⚠️ %d procedimiento(s) de tu orden no están disponibles y fueron omitidos.\n\n", skipped) + question
	}
	lines := make([]string, 0, len(cups))
	for i, cup := range cups {
		line := fmt.Sprintf("%d. *%s*", i+1, cup.Name)
		if cup.OrderName != "" {
			// Asignado por nombre: el paciente ve también cómo lo decía su orden.
			line += fmt.Sprintf(" (en tu orden: «%s»)", truncate(oneLine(cup.OrderName), maxOrderNameRunes))
		}
		qty := cup.Quantity
		if qty < 1 {
			qty = 1
		}
		if qty > 1 {
			line += fmt.Sprintf(" — Cantidad: *%d*", qty)
		}
		lines = append(lines, line+"\n")
	}
	items := strings.Join(lines, "")
	if body := header + items + "\n" + question; utf8.RuneCountInString(body) <= maxButtonBodyRunes {
		return []sm.OutboundMessage{&sm.ButtonMessage{Text: body, Buttons: ocrConfirmButtons()}}
	}
	var msgs []sm.OutboundMessage
	for _, chunk := range splitTextByLines(append([]string{header}, lines...), maxTextRunes) {
		msgs = append(msgs, &sm.TextMessage{Text: strings.TrimRight(chunk, "\n")})
	}
	return append(msgs, &sm.ButtonMessage{Text: question, Buttons: ocrConfirmButtons()})
}

// splitTextByLines junta las líneas en textos de a lo sumo limit caracteres, sin partir ninguna (una
// línea más larga que limit, que no da la lista de la orden, se parte en trozos de limit).
func splitTextByLines(lines []string, limit int) []string {
	var chunks []string
	var cur strings.Builder
	curLen := 0
	flush := func() {
		if curLen > 0 {
			chunks = append(chunks, cur.String())
			cur.Reset()
			curLen = 0
		}
	}
	for _, line := range lines {
		for r := []rune(line); len(r) > 0; {
			n := min(len(r), limit)
			if curLen+n > limit {
				flush()
			}
			cur.WriteString(string(r[:n]))
			curLen += n
			r = r[n:]
		}
	}
	flush()
	return chunks
}

// maxButtonBodyRunes es el largo máximo del cuerpo de un mensaje con botones de WhatsApp.
const maxButtonBodyRunes = 1024

// maxTextRunes es el largo máximo de un mensaje de texto de WhatsApp.
const maxTextRunes = 4096

// maxOrderNameRunes acota el nombre de la orden que se muestra junto al del catálogo.
const maxOrderNameRunes = 60

// CONFIRM_OCR_RESULT (interactivo) — usuario confirma o corrige
func confirmOCRResultHandler(procedureRepo repository.ProcedureRepository, birdClient *bird.Client, cfg *config.Config) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		result, selected := sm.ValidateButtonResponse(sess, msg, "ocr_correct", "ocr_incorrect")
		if result != nil {
			// Al agotar los reintentos se deja el aviso de escalación (E3); solo el reintento repite la pregunta.
			if result.NextState == sm.StateEscalateToAgent {
				return result, nil
			}
			result.Messages = []sm.OutboundMessage{&sm.ButtonMessage{Text: "¿Es correcto?", Buttons: ocrConfirmButtons()}}
			// En el retorno sin dato del agente, «¿Es correcto?» solo no dice qué: se repite lo leído.
			if sm.IsAgentResumeTurn(sess) {
				var cups []services.CUPSEntry
				if err := json.Unmarshal([]byte(sess.GetContext("ocr_cups_json")), &cups); err == nil && len(cups) > 0 {
					skipped, _ := strconv.Atoi(sess.GetContext("ocr_skipped_count"))
					result.Messages = ocrSummaryMessages(firstOrderNotice(savedCups(sess, ctxEmgFirstOrderLeft), cups), cups, skipped, pendingLinesOf(sess)...)
				}
			}
			return result, nil
		}

		switch selected {
		case "ocr_correct":
			var cups []services.CUPSEntry
			if err := json.Unmarshal([]byte(sess.GetContext("ocr_cups_json")), &cups); err != nil {
				return sm.NewResult(sm.StateEscalateToAgent).
					WithEscalationText("No pudimos procesar tu orden.", "Te voy a comunicar con un agente para que pueda ayudarte.").
					WithContext(sm.CtxEscalationReason, sm.EscalationReasonOCRInvalidJSON).
					WithEvent("ocr_parse_error", map[string]interface{}{"error": err.Error()}), nil
			}

			// Consolidación EMG/NC (Fisiatría): si la orden trae SOLO dependientes/NC (sin EMG), no se
			// agenda una cita independiente — se intenta consolidar con la cita EMG del paciente o pedir
			// la orden de la EMG (docs/DISENO-CONSOLIDACION-EMG-CITAS.md).
			if services.IsFisiatriaDependentOnly(cups) {
				return sm.NewResult(sm.StateCheckEmgConsolidation).
					WithClearCtx(sm.CtxOCRFailedReads, sm.CtxOrderReading).
					WithEvent("emg_dependent_only_detected", map[string]interface{}{"cups": len(cups)}), nil
			}

			cups = withoutReadAs(cups)

			// Agrupar por servicio usando reglas institucionales desde BD
			// (Fisiatría EMG/NC + Resonancia magnética con reglas de espacios y combinaciones)
			groups, err := services.GroupByServiceFromDB(ctx, cups, procedureRepo)
			if err != nil || len(groups) == 0 {
				// Fallback: cada CUPS es un grupo individual
				groups = make([]services.CUPSGroup, len(cups))
				for i, c := range cups {
					groups[i] = services.CUPSGroup{
						ServiceType: "General",
						Cups:        []services.CUPSEntry{c},
						Espacios:    c.Quantity,
					}
				}
			}

			// Separar grupos con múltiples CUPS en grupos individuales.
			// Excepciones (se mantienen juntos en una sola cita):
			//   - Fisiatría: EMG + NC van en la misma agenda
			//   - Resonancia: combinaciones (ej. abdomen+pelvis) van en la misma cita
			//   - Radiografía: todas las Rx van en una sola cita
			//   - Tomografía: todos los TAC van en una sola cita
			//   - Ecografía: todas las ecografías van en una sola cita
			//   - Neurología: ya separado por applyNeurologiaRules
			var splitGroups []services.CUPSGroup
			for _, g := range groups {
				isFisiatria := strings.EqualFold(g.ServiceType, "Fisiatria") || strings.EqualFold(g.ServiceType, "Fisiatría")
				isResonancia := strings.EqualFold(g.ServiceType, "Resonancia")
				isRadiografia := strings.EqualFold(g.ServiceType, "Radiografia") || strings.EqualFold(g.ServiceType, "Radiografía")
				isTomografia := strings.EqualFold(g.ServiceType, "Tomografia") || strings.EqualFold(g.ServiceType, "Tomografía")
				isEcografia := strings.EqualFold(g.ServiceType, "Ecografia") || strings.EqualFold(g.ServiceType, "Ecografía")
				isNeurologia := strings.EqualFold(g.ServiceType, "Neurologia") || strings.EqualFold(g.ServiceType, "Neurología")
				if isFisiatria || isResonancia || isRadiografia || isTomografia || isEcografia || isNeurologia || len(g.Cups) <= 1 {
					splitGroups = append(splitGroups, g)
					continue
				}
				// Grupos de otros servicios con múltiples CUPS → una cita por CUPS
				for _, c := range g.Cups {
					espacios := c.Quantity
					if espacios < 1 {
						espacios = 1
					}
					splitGroups = append(splitGroups, services.CUPSGroup{
						ServiceType: g.ServiceType,
						Cups:        []services.CUPSEntry{c},
						Espacios:    espacios,
					})
				}
			}
			groups = splitGroups

			// Guard: if all groups ended up empty after split, escalate
			if len(groups) == 0 {
				return sm.NewResult(sm.StateEscalateToAgent).
					WithEscalationText("No pudimos identificar procedimientos válidos en tu orden.", "Te comunicaremos con un agente.").
					WithContext(sm.CtxEscalationReason, sm.EscalationReasonEmptyGrouping).
					WithEvent("ocr_no_valid_cups", nil), nil
			}

			groupsJSON, _ := json.Marshal(groups)

			// La orden quedó confirmada: los añadidos que fallaron no cuentan para la siguiente.
			r := sm.NewResult(sm.StateCheckSpecialCups).
				WithClearCtx(sm.CtxOCRFailedReads, sm.CtxOrderReading, ctxOCRPendingLines).
				WithContext("procedures_json", string(groupsJSON)).
				WithContext("total_procedures", fmt.Sprintf("%d", len(groups))).
				WithContext("current_procedure_idx", "0")

			if len(groups) > 1 {
				summaryText := fmt.Sprintf("Tu orden tiene *%d grupos de procedimientos*:\n\n", len(groups))
				for i, g := range groups {
					cupNames := make([]string, len(g.Cups))
					for j, c := range g.Cups {
						cupNames[j] = c.Name
					}
					summaryText += fmt.Sprintf("%d. %s (%s)\n", i+1, g.ServiceType, strings.Join(cupNames, ", "))
				}
				summaryText += "\nProcesaremos cada grupo por separado."
				r.WithText(summaryText)
			}

			// Cargar primer grupo como CUPS actual
			firstGroup := groups[0]
			if len(firstGroup.Cups) == 0 {
				return sm.NewResult(sm.StateEscalateToAgent).
					WithEscalationText("No pudimos identificar procedimientos válidos en tu orden.", "Te comunicaremos con un agente.").
					WithContext(sm.CtxEscalationReason, sm.EscalationReasonEmptyGrouping).
					WithEvent("ocr_empty_cups_group", nil), nil
			}

			// Para grupos con múltiples CUPS (Fisiatría, Resonancia), guardar códigos alternativos
			// para que la búsqueda de slots pueda probar con cualquiera del grupo.
			cupsForSearch := firstGroup.Cups[0]
			if len(firstGroup.Cups) > 1 {
				alternativeCodes := make([]string, 0, len(firstGroup.Cups)-1)
				for i, c := range firstGroup.Cups {
					if i == 0 {
						continue // El primero ya está en cups_code
					}
					alternativeCodes = append(alternativeCodes, c.Code)
				}
				if len(alternativeCodes) > 0 {
					r.WithContext("alternative_cups_codes", strings.Join(alternativeCodes, ","))
				}
			}

			r.WithContext("cups_code", cupsForSearch.Code).
				WithContext("cups_name", cupsForSearch.Name).
				WithContext("espacios", fmt.Sprintf("%d", firstGroup.Espacios))

			// Propagar is_sedated y is_contrasted del primer grupo si algún CUPS lo tiene
			for _, c := range firstGroup.Cups {
				if c.IsSedated {
					r.WithContext("ocr_is_sedated", "1")
					break
				}
			}
			for _, c := range firstGroup.Cups {
				if c.IsContrasted {
					r.WithContext("ocr_is_contrasted", "1")
					break
				}
			}

			return r.WithEvent("ocr_validated", map[string]interface{}{"groups": len(groups)}), nil

		case "ocr_incorrect":
			return sm.NoteOrderReading(sess, sm.NewResult(sm.StateUploadMedicalOrder).
				WithButtons(
					"Entendido. ¿Qué deseas hacer?",
					ocrRetryButtons(birdClient, sess, cfg)..., //nolint:contextcheck // el cliente de mensajería no toma ctx (patrón existente: HasAvailableAgents)
				).
				WithClearCtx("ocr_cups_json", "ocr_skipped_count", ctxOCRSource, ctxOCRPendingLines, sm.CtxOCRUnreadNames).
				WithEvent("ocr_rejected", ocrRejectedAttrs(sess)), sm.OrderRejected, shownOrderLines(sess)...), nil
		}

		return nil, fmt.Errorf("unreachable: selected=%s", selected)
	}
}

// OCR_FAILED (automático) — error en OCR, redirige
func ocrFailedHandler(birdClient *bird.Client, cfg *config.Config) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		return sm.NewResult(sm.StateUploadMedicalOrder).
			WithButtons(
				"No pudimos procesar tu orden médica. ¿Qué deseas hacer?",
				ocrRetryButtons(birdClient, sess, cfg)..., //nolint:contextcheck // el cliente de mensajería no toma ctx (patrón existente: HasAvailableAgents)
			).
			WithEvent("ocr_failed_redirect", nil), nil
	}
}

// manualCupsQuestion es la pregunta de ASK_MANUAL_CUPS que repite el retorno sin dato del agente
// de Néctar («Buscar de nuevo»). Los pasos que llevan aquí la hacen con su propio texto.
const manualCupsQuestion = "Escribe el *nombre del procedimiento* que necesitas.\n\nEjemplo: \"Electromiografía\", \"Resonancia\", \"Potenciales evocados\""

// ASK_MANUAL_CUPS (interactivo) — usuario escribe nombre del procedimiento
func askManualCupsHandler(procedureRepo repository.ProcedureRepository) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		input := strings.TrimSpace(msg.Text)

		// El retorno sin dato del agente de Néctar (`__resume__`, p. ej. «Buscar de nuevo») no es un
		// nombre de procedimiento: se trata como entrada vacía y el paso re-pregunta sin buscarlo.
		if sm.IsAgentResumeTurn(sess) && sm.IsReservedKeyword(input) {
			input = ""
		}

		if len(input) < 3 {
			retryResult := sm.ValidateWithRetry(sess, input, func(s string) bool { return len(s) >= 3 },
				sm.ResumeText(sess, "Por favor escribe al menos 3 caracteres del nombre del procedimiento.", manualCupsQuestion))
			return retryResult, nil
		}

		// Buscar en catálogo de CUPS
		procs, err := procedureRepo.SearchByName(ctx, input)
		if err != nil {
			return sm.NewResult(sess.CurrentState).
				WithText("No pudimos buscar procedimientos en este momento. Por favor intenta de nuevo.").
				WithEvent("procedure_search_error", map[string]interface{}{"error": err.Error()}), nil
		}

		// La duración de un video la dice la orden, no el paciente: sus filas con horas no se ofrecen.
		procs = slices.DeleteFunc(procs, func(p domain.Procedure) bool { return services.VideoCodeHours(p.Code) > 0 })

		if len(procs) == 0 {
			return sm.NewResult(sess.CurrentState).
				WithText("No encontramos procedimientos con ese nombre. Intenta con otro término.\n\nEjemplo: \"Electromiografía\", \"Resonancia\", \"Potenciales evocados\"").
				WithEvent("procedure_not_found", map[string]interface{}{"query": utils.MaskLongDigitRuns(input)}), nil
		}

		if len(procs) == 1 {
			// Un solo resultado → auto-seleccionar
			proc := procs[0]
			espacios := proc.RequiredSpaces
			if espacios < 1 {
				espacios = 1
			}

			// Construir procedures_json para evitar contexto stale de sesiones previas
			singleGroup := services.CUPSGroup{
				ServiceType: "General",
				Cups:        []services.CUPSEntry{{Code: proc.Code, Name: proc.Name, Quantity: 1}},
				Espacios:    espacios,
			}
			groupsJSON, _ := json.Marshal([]services.CUPSGroup{singleGroup})

			return sm.NewResult(sm.StateCheckSpecialCups).
				WithContext("cups_code", proc.Code).
				WithContext("cups_name", proc.Name).
				WithContext("espacios", fmt.Sprintf("%d", espacios)).
				WithContext("total_procedures", "1").
				WithContext("current_procedure_idx", "0").
				WithContext("procedures_json", string(groupsJSON)).
				WithClearCtx("ocr_cups_json", "ocr_skipped_count").
				WithText(fmt.Sprintf("Procedimiento seleccionado: *%s*", proc.Name)).
				WithEvent("manual_cups_selected", map[string]interface{}{
					"code": proc.Code,
					"name": proc.Name,
				}), nil
		}

		// Múltiples resultados → mostrar lista
		procsJSON, _ := json.Marshal(procs)

		shown := make([]searchedProcedure, len(procs))
		for i, p := range procs {
			shown[i] = searchedProcedure{ID: p.ID, Code: p.Code, Name: p.Name, ServiceName: p.ServiceName, RequiredSpaces: p.RequiredSpaces}
		}

		return withProcedureList(sm.NewResult(sm.StateSelectProcedure), shown).
			WithContext("search_procedures_json", string(procsJSON)).
			WithEvent("procedure_search_results", map[string]interface{}{"count": len(procs)}), nil
	}
}

// withProcedureList le pone a r la lista de SELECT_PROCEDURE con esos procedimientos. La arman la
// búsqueda y el retorno sin dato del agente, que la vuelve a mostrar.
func withProcedureList(r *sm.StateResult, procs []searchedProcedure) *sm.StateResult {
	rows := make([]sm.ListRow, len(procs))
	for i, p := range procs {
		desc := p.ServiceName
		if desc == "" {
			desc = p.Code
		}
		rows[i] = sm.ListRow{
			ID:          fmt.Sprintf("%d", p.ID),
			Title:       truncate(p.Name, 24),
			Description: truncate(desc, 72),
		}
	}
	return r.WithList(
		fmt.Sprintf("Encontramos *%d procedimientos*.\nSelecciona el correcto:", len(rows)),
		"Ver procedimientos",
		sm.ListSection{Title: "Procedimientos", Rows: rows},
	)
}

// SELECT_PROCEDURE (interactivo) — selección de procedimiento de la lista
func selectProcedureHandler() sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		if !msg.IsPostback {
			// Retorno sin dato del agente de Néctar: se vuelve a mostrar la lista que vio el paciente.
			if sm.IsAgentResumeTurn(sess) {
				if procs, err := searchedProcedures(sess); err == nil && len(procs) > 0 {
					return withProcedureList(sm.NewResult(sess.CurrentState), procs).
						WithEvent("agent_resume_reprompt", map[string]interface{}{"state": sess.CurrentState}), nil
				}
			}
			result := sm.RetryOrEscalate(sess, "Por favor selecciona un procedimiento de la lista, o escribe otro nombre para buscar de nuevo.")
			if result.NextState == sm.StateEscalateToAgent {
				return result, nil
			}
			return sm.NewResult(sm.StateAskManualCups).
				WithText("Por favor selecciona un procedimiento de la lista, o escribe otro nombre para buscar de nuevo."), nil
		}

		selectedID := msg.PostbackPayload

		// Buscar el procedimiento seleccionado
		procs, err := searchedProcedures(sess)
		if err != nil {
			return sm.NewResult(sm.StateAskManualCups).
				WithText("No pudimos cargar los procedimientos. Por favor escribe el nombre de nuevo.").
				WithClearCtx("search_procedures_json"), nil
		}

		var selected *searchedProcedure
		for i, p := range procs {
			if fmt.Sprintf("%d", p.ID) == selectedID {
				selected = &procs[i]
				break
			}
		}

		if selected == nil {
			result := sm.RetryOrEscalate(sess, "Procedimiento no encontrado. Escribe el nombre de nuevo.")
			if result.NextState == sm.StateEscalateToAgent {
				return result, nil
			}
			return sm.NewResult(sm.StateAskManualCups).
				WithText("Procedimiento no encontrado. Escribe el nombre de nuevo.").
				WithClearCtx("search_procedures_json"), nil
		}

		espacios := selected.RequiredSpaces
		if espacios < 1 {
			espacios = 1
		}

		// Construir procedures_json para evitar contexto stale de sesiones previas
		singleGroup := services.CUPSGroup{
			ServiceType: "General",
			Cups:        []services.CUPSEntry{{Code: selected.Code, Name: selected.Name, Quantity: 1}},
			Espacios:    espacios,
		}
		groupsJSON, _ := json.Marshal([]services.CUPSGroup{singleGroup})

		return sm.NewResult(sm.StateCheckSpecialCups).
			WithContext("cups_code", selected.Code).
			WithContext("cups_name", selected.Name).
			WithContext("espacios", fmt.Sprintf("%d", espacios)).
			WithContext("total_procedures", "1").
			WithContext("current_procedure_idx", "0").
			WithContext("procedures_json", string(groupsJSON)).
			WithClearCtx("search_procedures_json", "ocr_cups_json", "ocr_skipped_count").
			WithText(fmt.Sprintf("Procedimiento seleccionado: *%s*", selected.Name)).
			WithEvent("manual_cups_selected", map[string]interface{}{
				"code": selected.Code,
				"name": selected.Name,
			}), nil
	}
}

// searchedProcedure es un resultado de la búsqueda manual tal como se guarda en
// search_procedures_json.
type searchedProcedure struct {
	ID             int    `json:"ID"`
	Code           string `json:"Code"`
	Name           string `json:"Name"`
	ServiceName    string `json:"ServiceName"`
	RequiredSpaces int    `json:"RequiredSpaces"`
}

// searchedProcedures lee los resultados de la búsqueda que se le mostraron al paciente.
func searchedProcedures(sess *session.Session) ([]searchedProcedure, error) {
	var procs []searchedProcedure
	err := json.Unmarshal([]byte(sess.GetContext("search_procedures_json")), &procs)
	return procs, err
}

// procedureReturnOptions son los procedimientos de la lista que vio el paciente, más buscar de
// nuevo (la salida cuando la lista no está). El Data es el ID de la fila, que
// selectProcedureHandler solo acepta como postback (llega así, Tarea 5); un ID que ya no está en la
// sesión deja el token desconocido.
func procedureReturnOptions(sess *session.Session) []sm.ReturnOption {
	searchAgain := sm.ReturnOption{
		Label: "Buscar de nuevo", Value: "buscar_procedimiento", Target: sm.StateAskManualCups, NoInput: true,
	}
	if sess == nil {
		return []sm.ReturnOption{searchAgain}
	}
	procs, err := searchedProcedures(sess)
	if err != nil {
		return []sm.ReturnOption{searchAgain}
	}
	options := make([]sm.ReturnOption, 0, len(procs)+1)
	for _, p := range procs {
		id := strconv.Itoa(p.ID)
		options = append(options, sm.ReturnOption{Label: p.Code + " — " + p.Name, Value: "proc_" + id, Data: id})
	}
	return append(options, searchAgain)
}

// ocrSpecialtyMismatch es la validación cruzada de especialidad (services.OCRSpecialtyMismatch, que
// también usa el asistente virtual con IA al decidir un código de la orden).
func ocrSpecialtyMismatch(ocrName, catalogName string) bool {
	return services.OCRSpecialtyMismatch(ocrName, catalogName)
}
