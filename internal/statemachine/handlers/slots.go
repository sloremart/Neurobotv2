package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/repository"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// currentProcQuantity devuelve la cantidad total del procedimiento (grupo) que se está agendando,
// leída de procedures_json + current_procedure_idx. La orden llega con el CUP base y la cantidad
// real (del OCR, notación "(#N)") vive en CUPSEntry.Quantity. Se suma sobre los CUPS del grupo
// (mín. 1). Se usa para que el tope mensual MRC sume la cantidad real de esta orden, no 1.
// mrcMonthFilter arma el filtro de tope mensual MRC para la búsqueda de slots.
//
// H145 (12-ago-2026, reporte de la entidad: se agendó por encima del tope): antes SOLO se activaba
// si el flujo normal había pasado por CHECK_MRC_LIMIT (flag mrc_limit_check) o en reprogramación.
// Los caminos de LISTA DE ESPERA (wl_schedule proactivo y preselección) entran DIRECTO a
// SEARCH_SLOTS sin ese flag → agendaban SIN tope. Regla absoluta del negocio: NINGÚN camino puede
// agendar superado el límite → el filtro se activa SIEMPRE que el paciente sea MRC y la cita
// demande de algún grupo MRC, sin depender de flags de ruta. CheckMRCLimitForMonth es barato para
// no-MRC (corta antes de tocar la BD), así que no hay costo para el resto de pacientes.
//
// Además valida TODOS los grupos MRC que la cita demanda con su cantidad AGREGADA (una cita
// 891509-8 + 891515 demanda 9 de otros_procedimientos; validar solo el CUP "principal" subcontaba).
// En reprogramación excluye del conteo la cita que se mueve (reschedule_appt_id).
func mrcMonthFilter(ctx context.Context, apptSvc *services.AppointmentService, sess *session.Session, code string) func(int, int) (bool, error) {
	if apptSvc == nil {
		return nil
	}
	contract := sess.GetContext("patient_contract")
	if !services.IsMRCPatient(contract) {
		return nil
	}
	demands := currentMRCDemands(sess, code)
	if len(demands) == 0 {
		return nil // la cita no consume de ningún grupo MRC
	}
	rescheduleID := sess.GetContext("reschedule_appt_id")
	return func(year, month int) (bool, error) {
		for _, d := range demands {
			blocked, consumed, err := apptSvc.CheckMRCLimitForMonth(ctx, d.RepCup, contract, d.Quantity, year, month, rescheduleID)
			if err != nil {
				// N-30: fail-open (no bloquear el mes ante un error transitorio) pero loguear.
				// El gate FINAL de createAppointmentHandler re-valida fail-closed antes de crear.
				slog.Warn("mrc_month_filter_error_fail_open", "cups_code", d.RepCup, "year", year, "month", month, "error", err)
				continue
			}
			if blocked {
				// El paciente solo verá "no hay citas" (regla de negocio: no se le habla de topes),
				// pero el descarte SÍ queda registrado. Sin esto el tope trabajaba a ciegas: en la
				// auditoría del 01-sep-2026 no se pudo saber cuánto estaba protegiendo ni si algún
				// camino agendó con el cupo ya cruzado.
				_, limit, _ := services.IsMRCGroupCups(d.RepCup)
				observability.Emit(observability.TraceSession(sess.ID), "agendar", "mrc_month_filtered",
					observability.EmitOpts{
						Phone: sess.PhoneNumber, Reason: d.GroupName,
						Attrs: map[string]interface{}{
							"month":    fmt.Sprintf("%04d-%02d", year, month),
							"consumed": consumed,
							"limit":    limit,
							"qty":      d.Quantity,
						},
					})
				return false, nil
			}
		}
		return true, nil
	}
}

// currentGroupCups devuelve los CUPS del grupo de procedimientos ACTUAL de la sesión. Si
// procedures_json no parsea O viene vacío (contextos legados o degradados), cae al CUP dado —
// defensivo: mejor validar de menos que no validar.
func currentGroupCups(sess *session.Session, fallbackCode string) []services.CUPSEntry {
	var groups []services.CUPSGroup
	if err := json.Unmarshal([]byte(sess.GetContext("procedures_json")), &groups); err == nil {
		idx, _ := strconv.Atoi(sess.GetContext("current_procedure_idx"))
		if idx >= 0 && idx < len(groups) && len(groups[idx].Cups) > 0 {
			return groups[idx].Cups
		}
	}
	return []services.CUPSEntry{{Code: fallbackCode, Quantity: currentProcQuantity(sess)}}
}

// currentMRCDemands calcula la demanda por grupo MRC del grupo de procedimientos ACTUAL.
func currentMRCDemands(sess *session.Session, fallbackCode string) []services.MRCGroupDemand {
	return services.MRCGroupDemands(currentGroupCups(sess, fallbackCode))
}

// mrcGroupNames extrae los nombres de grupo MRC de las demandas de una cita (vacío = la cita no
// consume de ningún grupo con tope).
func mrcGroupNames(demands []services.MRCGroupDemand) []string {
	if len(demands) == 0 {
		return nil
	}
	out := make([]string, 0, len(demands))
	for _, d := range demands {
		out = append(out, d.GroupName)
	}
	return out
}

// sanitasBloqueoInCurrentGroup devuelve el CUP de BLOQUEO presente en el grupo actual si el
// paciente es SANITAS ("" = no aplica). Regla de negocio: los bloqueos SANITAS los agenda un
// AGENTE, jamás el bot. El gate original vivía SOLO en VALIDATE_OCR y los caminos que no pasan
// por ahí (lista de espera proactiva/preselección, reprogramaciones, auto-add tras cancelación
// admin) lo saltaban — validado en prod 13-ago: 4 unidades de bloqueos creadas por el bot bajo
// contratos 5/6 (H146). Igual que con el tope MRC: la regla se aplica en TODOS los caminos.
func sanitasBloqueoInCurrentGroup(sess *session.Session) string {
	if !services.IsSanitasContract(sess.GetContext("patient_contract")) {
		return ""
	}
	for _, c := range currentGroupCups(sess, sess.GetContext("cups_code")) {
		if services.IsBloqueoCups(c.Code) {
			return c.Code
		}
	}
	return ""
}

// changesExistingBooking dice si la búsqueda o la grabación cambian algo que ya existe: una cita que
// se reprograma o una entrada de la lista de espera.
func changesExistingBooking(sess *session.Session) bool {
	return sess.GetContext("reschedule_appt_id") != "" || sess.GetContext("from_waiting_list") == "1"
}

// sanitasBloqueoEscalation arma el resultado estándar de la regla: derivar a un asesor (mismo
// texto que VALIDATE_OCR — hablar de un asesor está bien; de límites/reglas internas, no).
func sanitasBloqueoEscalation(sess *session.Session, cup, source string) *sm.StateResult {
	observability.Emit(observability.TraceSession(sess.ID), "agendar", "bloqueo_sanitas_escalated",
		observability.EmitOpts{
			Phone:  sess.PhoneNumber,
			Reason: "bloqueo_sanitas",
			Attrs:  map[string]interface{}{"cups_code": cup, "source": source},
		})
	return sm.NewResult(sm.StateEscalateToAgent).
		WithEscalationText("Tu orden incluye un *bloqueo*, que se agenda directamente con un asesor.", "Te comunico con un agente para gestionar tu cita.").
		WithContext(sm.CtxEscalationReason, sm.EscalationReasonSanitasBlock).
		WithEvent("bloqueo_sanitas_escalated", map[string]interface{}{"cups_code": cup, "source": source})
}

// mrcFinalGateBlocked es el CANDADO FINAL antes de crear la cita: re-valida el tope MRC contra el
// MES DEL SLOT ELEGIDO. Cubre todo camino del bot que llegue a CREATE_APPOINTMENT (flujo normal,
// lista de espera, reprogramaciones) y el TOCTOU entre mostrar slots y confirmar. A diferencia del
// filtro de búsqueda (fail-open), aquí es FAIL-CLOSED: en la duda no se crea consumo de un grupo
// con tope contractual. Devuelve el nombre del grupo bloqueado ("" = puede crear).
func mrcFinalGateBlocked(ctx context.Context, apptSvc *services.AppointmentService, sess *session.Session, slotDate string) string {
	if apptSvc == nil {
		return ""
	}
	contract := sess.GetContext("patient_contract")
	if !services.IsMRCPatient(contract) {
		return ""
	}
	demands := currentMRCDemands(sess, sess.GetContext("cups_code"))
	if len(demands) == 0 {
		return ""
	}
	dt, err := time.Parse("2006-01-02", slotDate)
	if err != nil {
		slog.Warn("mrc_final_gate_bad_date", "slot_date", slotDate, "error", err)
		return "" // sin fecha parseable no hay mes que validar; el filtro de búsqueda ya actuó
	}
	rescheduleID := sess.GetContext("reschedule_appt_id")
	for _, d := range demands {
		blocked, consumed, err := apptSvc.CheckMRCLimitForMonth(ctx, d.RepCup, contract, d.Quantity, dt.Year(), int(dt.Month()), rescheduleID)
		if err != nil {
			slog.Error("mrc_final_gate_error_fail_closed", "group", d.GroupName, "error", err)
			return d.GroupName
		}
		if blocked {
			_, limit, _ := services.IsMRCGroupCups(d.RepCup)
			slog.Warn("mrc_final_gate_detail", "group", d.GroupName, "consumed", consumed, "limit", limit, "qty", d.Quantity)
			return d.GroupName
		}
	}
	return ""
}

func currentProcQuantity(sess *session.Session) int {
	var groups []services.CUPSGroup
	if err := json.Unmarshal([]byte(sess.GetContext("procedures_json")), &groups); err != nil {
		return 1
	}
	idx, _ := strconv.Atoi(sess.GetContext("current_procedure_idx"))
	if idx < 0 || idx >= len(groups) {
		return 1
	}
	total := 0
	for _, c := range groups[idx].Cups {
		if c.Quantity > 0 {
			total += c.Quantity
		} else {
			total++
		}
	}
	if total < 1 {
		total = 1
	}
	return total
}

// WaitingListCreator is the interface needed by the OFFER_WAITING_LIST handler.
type WaitingListCreator interface {
	Create(ctx context.Context, entry *domain.WaitingListEntry) error
	HasActiveForPatientAndCups(ctx context.Context, patientID, cupsCode string) (bool, error)
	UpdateStatus(ctx context.Context, id, status string) error
	// MarkScheduled sella la entrada 'scheduled' con la cita creada (vínculo permanente del KPI
	// de recuperación de cupos).
	MarkScheduled(ctx context.Context, id, appointmentID string) error
	GetActiveByPatient(ctx context.Context, patientID string) ([]domain.WaitingListEntry, error)
	FindByID(ctx context.Context, id string) (*domain.WaitingListEntry, error)
}

// citaProceduresJSON devuelve SOLO el grupo (la cita) que se está agendando —con TODOS sus CUPS,
// cantidades y espacios— para persistirlo en la entrada de lista de espera. Antes se guardaba el
// procedures_json completo (toda la orden), mezclando varias citas en una sola entrada; ahora cada
// entrada representa fielmente su propia cita. Fallback al valor crudo si no se puede aislar el grupo.
func citaProceduresJSON(sess *session.Session) string {
	raw := sess.GetContext("procedures_json")
	var groups []services.CUPSGroup
	if err := json.Unmarshal([]byte(raw), &groups); err != nil {
		return raw
	}
	idx, _ := strconv.Atoi(sess.GetContext("current_procedure_idx"))
	if idx < 0 || idx >= len(groups) {
		return raw
	}
	group := groups[idx]

	// PARIDAD CON EL AGENDAMIENTO: fijar en cada CUPS la cantidad DEFINITIVA que usaría el flujo
	// normal — la original del OCR (ocr_cups_json) si existe, si no la agrupada. Así, al agendar
	// desde lista de espera (donde ya NO hay OCR), las cantidades quedan idénticas al flujo normal.
	if ocrJSON := sess.GetContext("ocr_cups_json"); ocrJSON != "" {
		var orig []services.CUPSEntry
		if json.Unmarshal([]byte(ocrJSON), &orig) == nil {
			qty := make(map[string]int, len(orig))
			for _, c := range orig {
				if c.Quantity > 0 {
					qty[c.Code] = c.Quantity
				}
			}
			cups := make([]services.CUPSEntry, len(group.Cups))
			copy(cups, group.Cups)
			for i := range cups {
				if oq, ok := qty[cups[i].Code]; ok {
					cups[i].Quantity = oq
				}
			}
			group.Cups = cups
		}
	}

	// Un estudio de sueño se espera como se graba: código base, una vez, un cupo.
	for i, c := range group.Cups {
		if services.IsSleepStudy(c.Code) {
			group.Cups[i].Code, group.Cups[i].Quantity, group.Espacios = services.CatalogCode(c.Code), 1, 1
		}
	}

	b, err := json.Marshal([]services.CUPSGroup{group})
	if err != nil {
		return raw
	}
	return string(b)
}

// waitingCups es el CUPS y los cupos con los que se guarda la espera de la cita actual: los de la sesión y, en un
// estudio de sueño, el código base y un cupo (la cita de un asesor con «-1» o «PED» que se reprograma).
func waitingCups(sess *session.Session) (cupsCode string, espacios int) {
	cupsCode = sess.GetContext("cups_code")
	if services.IsSleepStudy(cupsCode) {
		return services.CatalogCode(cupsCode), 1
	}
	espacios, _ = strconv.Atoi(sess.GetContext("espacios"))
	if espacios == 0 || services.IsVideo(cupsCode) { // un video es un cupo, ocupe los que ocupe la cita vieja
		espacios = 1
	}
	return cupsCode, espacios
}

// citaCupsSet devuelve el conjunto de códigos CUPS de un procedures_json de UNA cita (1 grupo),
// para comparar citas en la deduplicación (mismos CUPS vs superset).
func citaCupsSet(proceduresJSON string) map[string]bool {
	set := map[string]bool{}
	var groups []services.CUPSGroup
	if err := json.Unmarshal([]byte(proceduresJSON), &groups); err != nil {
		return set
	}
	for _, g := range groups {
		for _, c := range g.Cups {
			if c.Code != "" {
				set[c.Code] = true
			}
		}
	}
	return set
}

// effectiveContract devuelve el contrato con el que debe quedar la CITA actual. Para SANITAS MRC (5/6),
// el contrato MRC solo aplica si algún CUP de la cita pertenece a un grupo MRC; si ninguno lo es, se
// degrada a Evento (5→7, 6→4) respetando el régimen. Para el resto, devuelve patient_contract sin cambio.
// Se usa en cobertura, tarifa y ContractCode del agendamiento, para no dejar una cita con contrato MRC
// (y su tope/tarifa) cuando el procedimiento no corresponde al Modelo de Riesgo Compartido.
func effectiveContract(sess *session.Session) string {
	contract := sess.GetContext("patient_contract")
	if !services.IsMRCPatient(contract) {
		return contract
	}
	set := citaCupsSet(citaProceduresJSON(sess))
	if len(set) == 0 { // fallback: el CUP primario en sesión
		if cup := sess.GetContext("cups_code"); cup != "" {
			set[cup] = true
		}
	}
	codes := make([]string, 0, len(set))
	for c := range set {
		codes = append(codes, c)
	}
	return services.EffectiveContractForCups(contract, codes)
}

// isSubset devuelve true si a ⊆ b (todos los CUPS de a están en b). a vacío → false.
func isSubset(a, b map[string]bool) bool {
	if len(a) == 0 {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// waitingListDedup decide qué hacer con una cita NUEVA (newSet = sus CUPS) frente a las citas activas
// del paciente en lista de espera:
//   - duplicate=true  → los CUPS nuevos ya están cubiertos por una entrada activa → NO crear (avisar).
//   - supersedeIDs    → entradas activas cuyos CUPS son subconjunto de la nueva (la orden trae los
//     mismos + al menos un CUPS nuevo en la misma cita) → se expiran y se crea la nueva (renovar).
//     Un video de otra duración también reemplaza al que esperaba.
//
// Entradas viejas sin procedures_json (datos previos) caen al conjunto {cups_code}.
func waitingListDedup(ctx context.Context, wlRepo WaitingListCreator, patientID string, newSet map[string]bool) (duplicate bool, supersedeIDs []string) {
	if wlRepo == nil || len(newSet) == 0 {
		return false, nil
	}
	actives, err := wlRepo.GetActiveByPatient(ctx, patientID)
	if err != nil {
		return false, nil
	}
	for _, e := range actives {
		exSet := citaCupsSet(e.ProceduresJSON)
		if len(exSet) == 0 && e.CupsCode != "" {
			exSet = map[string]bool{e.CupsCode: true}
		}
		if isSubset(newSet, exSet) { // la nueva no aporta CUPS → ya está cubierta
			return true, nil
		}
		// La existente ⊂ la nueva → la nueva la supersede. También un video de otra duración: un
		// paciente espera un solo video, el de su última orden.
		if isSubset(exSet, newSet) || hasVideo(exSet) && hasVideo(newSet) {
			supersedeIDs = append(supersedeIDs, e.ID)
		}
	}
	return false, supersedeIDs
}

// hasVideo dice si entre esos CUPS hay una videotelemetría (que siempre va sola en su cita).
func hasVideo(cups map[string]bool) bool {
	for c := range cups {
		if services.IsVideo(c) {
			return true
		}
	}
	return false
}

// procedureGroupContextKeys son las claves que pertenecen a UN grupo de procedimientos y no pueden
// pasar a otro. Las borra advanceToNextProcedure al seguir con el siguiente grupo, y las borra el
// campo de CUPS del agente en SEARCH_SLOTS y CHECK_SPECIAL_CUPS, donde lo escrito reemplaza la
// orden ya agrupada.
var procedureGroupContextKeys = []string{
	"is_contrasted", "is_sedated", "is_pregnant",
	"gfr_creatinine", "gfr_height_cm", "gfr_weight_kg",
	"gfr_disease_type", "gfr_calculated",
	// Vigencia del examen de creatinina: sin borrarla, el grupo siguiente (aun sin contraste)
	// recibía el aviso de repetir el examen al elegir horario.
	"gfr_exam_date", "gfr_creatinine_limit",
	// Ventana de embarazo de la ecografía obstétrica: sin borrarla, recortaba los cupos del
	// siguiente procedimiento.
	"gestational_min_date", "gestational_max_date",
	"selected_slot_id", "available_slots_json", "slots_after_date", "slots_seen_keys",
	ctxSlotsMorePage, ctxSlotsHasMore,
	"preferred_doctor_doc", "ocr_is_sedated", "ocr_is_contrasted",
	"_prompted_contrast", "_prompted_sedation", "_prompted_pregnancy", "_prompted_weeks",
	"cups_preparation", "cups_video_url", "cups_audio_url", "cups_maps_url",
	"alternative_cups_codes", "created_appointment_id",
	// «Sin convenio» detectado al agendar el horario elegido de ESTE grupo.
	"coverage_from_booking",
	// La entrada de lista de espera pertenece al procedimiento ANTERIOR (el que se quedó sin
	// slots); no debe propagarse al siguiente, o al agendarlo createAppointmentHandler marcaría
	// esa entrada como 'scheduled' por error y la sacaría de la lista. Solo el flujo de
	// notificación (notifications/waiting_list.go) setea esta clave para el CUPS correcto.
	"waiting_list_entry_id",
}

// nextProcedureValue es el token de la salida «seguir con el siguiente procedimiento».
const nextProcedureValue = "siguiente_procedimiento"

// nextProcedureClosingText es el cierre cuando el agente dio por gestionado el último grupo.
const nextProcedureClosingText = "Tu solicitud quedó gestionada por nuestro equipo."

// nextProcedureGroup devuelve el grupo de procedimientos que sigue al actual, si queda uno con
// CUPS. Lo comparten advanceToNextProcedure y la opción del agente, para que el botón solo
// aparezca cuando de verdad hay a dónde seguir.
func nextProcedureGroup(sess *session.Session) (int, services.CUPSGroup, bool) {
	totalProc, _ := strconv.Atoi(sess.GetContext("total_procedures"))
	currentIdx, _ := strconv.Atoi(sess.GetContext("current_procedure_idx"))
	if currentIdx+1 >= totalProc {
		return 0, services.CUPSGroup{}, false
	}
	nextIdx := currentIdx + 1
	var groups []services.CUPSGroup
	if err := json.Unmarshal([]byte(sess.GetContext("procedures_json")), &groups); err != nil {
		return 0, services.CUPSGroup{}, false
	}
	if nextIdx >= len(groups) || len(groups[nextIdx].Cups) == 0 {
		return 0, services.CUPSGroup{}, false
	}
	return nextIdx, groups[nextIdx], true
}

// nextProcedureOption es la salida del agente de Néctar que da por gestionado el procedimiento
// actual (lo agendó él, o no procede) y deja que el bot siga con el siguiente grupo de la orden.
// Sin ella, cerrar el caso perdía los grupos restantes. Solo existe si queda un grupo.
func nextProcedureOption(sess *session.Session) []sm.ReturnOption {
	if sess == nil {
		return nil
	}
	_, next, ok := nextProcedureGroup(sess)
	if !ok {
		return nil
	}
	return []sm.ReturnOption{{
		Label:  "Ya quedó gestionado: seguir con " + next.Cups[0].Name,
		Value:  nextProcedureValue,
		Target: sm.StateAdvanceNextProcedure, NoInput: true,
		// Es una decisión nueva: si el siguiente grupo necesita su propia escalación (estudio del
		// sueño, bloqueo, tope), un `__resume__` haría que el anti-bucle se la tragara.
		FreshTurn: true,
	}}
}

// ADVANCE_NEXT_PROCEDURE (automático) — el agente dejó gestionado el procedimiento actual: se
// sigue con el siguiente grupo o, si ya no queda, se cierra la sesión.
func advanceNextProcedureHandler() sm.StateHandler {
	return func(_ context.Context, sess *session.Session, _ bird.InboundMessage) (*sm.StateResult, error) {
		if next := advanceToNextProcedure(sess); next != nil {
			observability.Emit(observability.TraceSession(sess.ID), "escalacion", "siguiente_procedimiento",
				observability.EmitOpts{Phone: sess.PhoneNumber})
			return next, nil
		}
		return buildAutoCloseResult(nextProcedureClosingText), nil
	}
}

// advanceToNextProcedure checks if there are more procedure groups to process.
// If yes, returns a result that transitions to the next group. If no, returns nil.
func advanceToNextProcedure(sess *session.Session) *sm.StateResult {
	nextIdx, nextGroup, ok := nextProcedureGroup(sess)
	if !ok {
		return nil
	}
	r := sm.NewResult(sm.StateCheckSpecialCups).
		WithChainReset(). // el grupo nuevo repasa los mismos pasos automáticos (R8.4)
		WithText(fmt.Sprintf("Ahora procesaremos el siguiente procedimiento:\n*%s*", nextGroup.Cups[0].Name)).
		WithContext("current_procedure_idx", fmt.Sprintf("%d", nextIdx)).
		WithContext("cups_code", nextGroup.Cups[0].Code).
		WithContext("cups_name", nextGroup.Cups[0].Name).
		WithContext("espacios", fmt.Sprintf("%d", nextGroup.Espacios)).
		WithClearCtx(procedureGroupContextKeys...)

	// Propagate OCR sedation/contrast detection for next group
	for _, c := range nextGroup.Cups {
		if c.IsSedated {
			r.WithContext("ocr_is_sedated", "1")
			break
		}
	}
	for _, c := range nextGroup.Cups {
		if c.IsContrasted {
			r.WithContext("ocr_is_contrasted", "1")
			break
		}
	}
	return r
}

// RegisterSlotHandlers registra los 8 handlers de búsqueda de slots y agendamiento (Fase 10).
func RegisterSlotHandlers(
	m *sm.Machine,
	slotSvc *services.SlotService,
	apptSvc *services.AppointmentService,
	procRepo repository.ProcedureRepository,
	priceRepo repository.PriceRepository,
	entityRepo repository.EntityRepository,
	waitingListRepo WaitingListCreator,
	addrMapper *services.AddressMapper,
	birdClient *bird.Client,
) {
	m.Register(sm.StateSearchSlots, withMedicationCase(searchSlotsHandler(slotSvc, apptSvc, procRepo, priceRepo, entityRepo)))
	// SEARCH_SLOTS es automático y escala de forma determinista: devolverlo tal cual lo re-ejecuta y
	// vuelve a escalar (P1-5). La salida que reanuda lleva los CUPS que el agente escribió (C6), y
	// si el agente ya gestionó este procedimiento, el bot sigue con el siguiente grupo.
	sm.RegisterReturnInput(sm.StateSearchSlots, agentCupsReplaceOrderInput(procRepo))
	sm.RegisterResumeLabel(sm.StateSearchSlots, agentCupsResumeLabel)
	sm.RegisterReturnMenu(sm.StateSearchSlots, nextProcedureOption)
	// Queda una cita por agendar: el candado de Resolver espera la cita.
	sm.RegisterResolveGuard(sm.StateSearchSlots, sm.ResolveGuardPendingAppointment)
	m.Register(sm.StateAdvanceNextProcedure, advanceNextProcedureHandler())
	m.Register(sm.StateCoverageNoConvenio, coverageNoConvenioHandler())
	// Salidas del agente cuando el contrato no cubre el procedimiento: seguir como particular
	// (el payload del botón del paciente), volver al menú principal o corregir la entidad por el
	// flujo CHECK_ENTITY (el `/bot resume CHECK_ENTITY` de Bird, que actualiza la entidad en
	// SIESA), olvidando el contrato ya elegido.
	sm.RegisterStaticReturnMenu(sm.StateCoverageNoConvenio,
		sm.ReturnOption{Label: "Continuar como particular", Value: "cov_particular", Data: "cov_particular"},
		sm.ReturnOption{Label: "Volver al menú", Value: "cov_menu", Target: sm.StateMainMenu},
		sm.ReturnOption{
			Label: "Corregir la entidad con el paciente", Value: "cov_entidad", Target: sm.StateCheckEntity,
			Clear: []string{"patient_contract", "coverage_from_booking"},
		},
	)
	m.Register(sm.StateSlotSearchRetry, slotSearchRetryHandler())
	sm.RegisterStaticReturnMenu(sm.StateSlotSearchRetry,
		payloadOption("Reintentar la búsqueda", "retry"),
		payloadOption("Volver al menú", "menu"),
	)
	m.Register(sm.StateShowSlots, showSlotsHandler(addrMapper))
	sm.RegisterReturnMenu(sm.StateShowSlots, slotReturnOptions)
	m.Register(sm.StateNoSlotsAvailable, noSlotsHandler(waitingListRepo))
	m.Register(sm.StateOfferWaitingList, offerWaitingListHandler(waitingListRepo))
	sm.RegisterStaticReturnMenu(sm.StateOfferWaitingList,
		payloadOption("Agregar a la lista de espera", "wl_yes"),
		payloadOption("No agregar", "wl_no"),
		sm.ReturnOption{Label: "Buscar horarios de nuevo", Value: "buscar_horarios", Target: sm.StateSearchSlots},
	)
	sm.RegisterStaticReturnMenu(sm.StateConfirmBooking,
		payloadOption("Confirmar la reserva", "booking_confirm"),
		payloadOption("Cambiar el horario", "booking_change"),
		sm.ReturnOption{Label: "Buscar horarios de nuevo", Value: "buscar_horarios", Target: sm.StateSearchSlots},
	)
	m.RegisterWithConfig(sm.StateConfirmBooking, sm.HandlerConfig{
		InputType: sm.InputButton,
		Options:   []string{"booking_confirm", "booking_change"},
		RetryPrompt: func(sess *session.Session, result *sm.StateResult) {
			slot := findSelectedSlot(sess)
			if slot == nil {
				result.NextState = sm.StateSearchSlots
				result.Messages = []sm.OutboundMessage{&sm.TextMessage{Text: "Horario no encontrado. Buscando nuevos horarios..."}}
				result.ClearCtx = append(result.ClearCtx, "selected_slot_id", "available_slots_json")
				return
			}
			// El paciente escribió/envió algo que no es un botón (otro tema, un texto o un archivo).
			// Se le recuerda explícitamente que la cita NO está agendada y debe tocar "Confirmar cita".
			summary := "Para tomar tu cita debes tocar uno de los botones 👇\n\n" + buildBookingSummary(sess, slot, addrMapper)
			result.Messages = append(result.Messages, &sm.ButtonMessage{
				Text: summary,
				Buttons: []sm.Button{
					{Text: "Confirmar cita", Payload: "booking_confirm"},
					{Text: "Elegir otro horario", Payload: "booking_change"},
				},
			})
		},
		Handler: confirmBookingHandler(),
	})
	m.Register(sm.StateReconfirmBooking, reconfirmBookingHandler(addrMapper))
	// «No, volver» no lleva a los horarios (N5): en una reprogramación deja la cita actual (aviso
	// de la cita) y en una cita nueva vuelve al resumen con «Confirmar cita»/«Elegir otro horario».
	sm.RegisterReturnMenu(sm.StateReconfirmBooking, func(sess *session.Session) []sm.ReturnOption {
		back := payloadOption("No, volver al resumen de la cita", "reconfirm_no")
		if sess != nil && sess.GetContext("reschedule_appt_id") != "" {
			back = payloadOption("No, mantener la cita actual", "reconfirm_no")
		}
		return []sm.ReturnOption{payloadOption("Sí, confirmar definitivamente", "reconfirm_yes"), back}
	})
	m.Register(sm.StateCreateAppointment, createAppointmentHandler(apptSvc, priceRepo, entityRepo, procRepo, waitingListRepo, slotSvc))
	// CREATE_APPOINTMENT no tiene campo: devolverlo tal cual repetiría la misma creación fallida y
	// la misma escalación, así que esa salida se oculta (P1-5).
	sm.HidePlainResume(sm.StateCreateAppointment)
	sm.RegisterReturnMenu(sm.StateCreateAppointment, nextProcedureOption)
	sm.RegisterResolveGuard(sm.StateCreateAppointment, sm.ResolveGuardPendingAppointment)
	m.Register(sm.StateBookingSuccess, bookingSuccessHandler(addrMapper))
	m.Register(sm.StateBookingFailed, bookingFailedHandler())
}

// isCupCovered indica si el contrato del paciente tiene CONVENIO para el CUP: existe tarifa > 0
// en sis_proc_precios para (manual del contrato, CUP). Precio 0 o no encontrado = SIN convenio
// (regla de negocio confirmada). Usa el mismo origen de precio que el agendamiento (contrato del
// paciente, fix GAP-3). Devuelve error cuando el chequeo no se pudo completar — el caller hace
// fail-open (no bloquear el agendamiento por un fallo técnico).
func isCupCovered(ctx context.Context, priceRepo repository.PriceRepository, entityRepo repository.EntityRepository, sess *session.Session, cup string) (bool, error) {
	// Contrato efectivo: para SANITAS MRC, la cobertura se evalúa con Evento cuando el CUP no es de un
	// grupo MRC (así un CUP no-MRC no se marca "sin convenio" por buscarlo con el manual MRC).
	lookupCode := effectiveContract(sess)
	if lookupCode == "" {
		lookupCode = sess.GetContext("patient_entity")
	}
	return services.CupCoveredByContract(ctx, priceRepo, entityRepo, lookupCode, cup)
}

// anyCupCovered devuelve true si CUALQUIER código del grupo tiene convenio (L1). Solo concluye
// "no cubierto" (false, nil) cuando TODOS se chequearon sin convenio; si algún chequeo falló y
// ninguno resultó cubierto, devuelve el error → el caller hace fail-open (no bloquear por un fallo).
func anyCupCovered(ctx context.Context, priceRepo repository.PriceRepository, entityRepo repository.EntityRepository, sess *session.Session, cups []string) (bool, error) {
	var lastErr error
	for _, cup := range cups {
		covered, err := isCupCovered(ctx, priceRepo, entityRepo, sess, cup)
		if err != nil {
			lastErr = err
			continue
		}
		if covered {
			return true, nil
		}
	}
	return false, lastErr
}

// coverageGateQuestion es la pregunta de COVERAGE_NO_CONVENIO cuando el «sin convenio» se detecta
// antes de mostrar horarios.
func coverageGateQuestion(cupsName string) *sm.ButtonMessage {
	return &sm.ButtonMessage{
		Text: fmt.Sprintf("Tu EPS/contrato *no tiene convenio* para *%s*. Puedes agendarlo como *particular*, que tiene un costo.\n\n¿Cómo deseas continuar?", cupsName),
		Buttons: []sm.Button{
			{Text: "Continuar particular", Payload: "cov_particular"},
			{Text: "Hablar con agente", Payload: "cov_agente"},
		},
	}
}

// coverageBookingQuestion es la pregunta de COVERAGE_NO_CONVENIO cuando el «sin convenio» se
// detecta al agendar el horario elegido (slot, si se conoce): se ofrece particular para ESE horario.
func coverageBookingQuestion(cupsName string, slot *services.AvailableSlot) *sm.ButtonMessage {
	slotWhen := ""
	if slot != nil {
		if d, perr := time.Parse("2006-01-02", slot.Date); perr == nil {
			slotWhen = fmt.Sprintf(" para el *%s a las %s*", d.Format("02/01/2006"), services.FormatTimeSlot(slot.TimeSlot))
		}
	}
	return &sm.ButtonMessage{
		Text: fmt.Sprintf("Tu EPS/contrato *no tiene convenio* para *%s*. Como *particular* tiene un costo.\n\n¿Deseas agendarlo como particular%s?", cupsName, slotWhen),
		Buttons: []sm.Button{
			{Text: "Sí, particular", Payload: "cov_particular"},
			{Text: "Hablar con agente", Payload: "cov_agente"},
		},
	}
}

// coverageNoConvenioQuestion rearma, con la sesión, la pregunta con la que se llegó a
// COVERAGE_NO_CONVENIO (coverage_from_booking dice cuál de las dos fue).
func coverageNoConvenioQuestion(sess *session.Session) *sm.ButtonMessage {
	if sess.GetContext("coverage_from_booking") == "1" {
		return coverageBookingQuestion(coverageCupsName(sess), findSelectedSlot(sess))
	}
	return coverageGateQuestion(coverageCupsName(sess))
}

// coverageCupsName es el procedimiento que nombra la pregunta de COVERAGE_NO_CONVENIO: su nombre,
// o el código si la sesión no lo trae.
func coverageCupsName(sess *session.Session) string {
	if name := sess.GetContext("cups_name"); name != "" {
		return name
	}
	return sess.GetContext("cups_code")
}

// COVERAGE_NO_CONVENIO (interactivo) — el contrato del paciente no cubre el CUP; ofrece continuar
// como particular (que sí tiene tarifa) o escalar a un agente.
func coverageNoConvenioHandler() sm.StateHandler {
	return func(_ context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		result, selected := sm.ValidateButtonResponse(sess, msg, "cov_particular", "cov_agente")
		if result != nil {
			// El reintento (del paciente o el retorno sin dato del agente) repite la pregunta con sus
			// botones, no el «selecciona una opción» suelto (N17). La escalación conserva su aviso.
			if result.NextState == sess.CurrentState {
				result.Messages = []sm.OutboundMessage{coverageNoConvenioQuestion(sess)}
			}
			return result, nil // input inválido (retry) o escalamiento, ya resuelto
		}
		if selected == "cov_agente" {
			observability.Emit(observability.TraceSession(sess.ID), "agendar", "coverage_escalated",
				observability.EmitOpts{Phone: sess.PhoneNumber})
			return sm.NewResult(sm.StateEscalateToAgent).
				WithEscalationText("", "Te comunicamos con un agente para gestionar tu cita.").
				WithContext(sm.CtxEscalationReason, sm.EscalationReasonNoCoverage).
				WithContext(sm.CtxPatientAskedForAgent, "1").
				WithEvent("coverage_escalate_agent", nil), nil
		}
		// cov_particular → cambiar a PARTICULAR (siempre tiene tarifa > 0, así el gate no se re-dispara).
		// Se limpia patient_contract para que lookupContract resuelva el contrato particular al agendar.
		observability.Emit(observability.TraceSession(sess.ID), "agendar", "coverage_particular",
			observability.EmitOpts{Phone: sess.PhoneNumber})

		// Si el "sin convenio" se detectó AL AGENDAR (ya había slot elegido), se CONSERVA ese slot: se
		// agenda el MISMO horario como particular, sin re-buscar (los slots no dependen del contrato).
		// Si el slot ya no está, createAppointmentHandler cae al flujo normal de "horario ya tomado".
		if sess.GetContext("coverage_from_booking") == "1" {
			return sm.NewResult(sm.StateCreateAppointment).
				WithContext("patient_entity", particularEntityCode).
				WithClearCtx("patient_contract", "coverage_from_booking").
				WithText("Perfecto, agendamos como *particular* el horario que elegiste. Un momento...").
				WithEvent("coverage_continue_particular", map[string]interface{}{"keep_slot": true}), nil
		}

		// Desde el gate PREVIO (antes de mostrar slots, sin horario elegido) → re-buscar como particular.
		return sm.NewResult(sm.StateSearchSlots).
			WithContext("patient_entity", particularEntityCode).
			WithClearCtx("patient_contract").
			WithText("Perfecto, continuamos como *particular*. Buscando horarios disponibles...").
			WithEvent("coverage_continue_particular", nil), nil
	}
}

// SEARCH_SLOTS (automático) — busca slots disponibles con todos los filtros.
func searchSlotsHandler(slotSvc *services.SlotService, apptSvc *services.AppointmentService, procRepo repository.ProcedureRepository, priceRepo repository.PriceRepository, entityRepo repository.EntityRepository) sm.StateHandler {
	search := searchSlotsPage(slotSvc, apptSvc, procRepo, priceRepo, entityRepo)
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		page := currentSlotPage(sess)
		result, err := search(ctx, sess, msg, page)
		if result != nil {
			// La marca de «Ver más» sirve a UNA búsqueda; una búsqueda nueva borra además la
			// paginación de la lista anterior (1031: el «Buscar horarios de nuevo» del asesor seguía
			// desde la página vieja y siempre daba «no hay agenda»).
			result.ClearCtx = append(result.ClearCtx, ctxSlotsMorePage)
			if !page.more {
				result.ClearCtx = append(result.ClearCtx, "slots_after_date", "slots_seen_keys")
			}
		}
		return result, err
	}
}

// slotPage dice qué página de horarios pide esta búsqueda.
type slotPage struct {
	more      bool            // la pidió «Ver más»
	afterDate string          // desde ese día (incluido)
	exclude   map[string]bool // horarios ya mostrados en las páginas anteriores
}

// currentSlotPage es la página siguiente solo si la pidió «Ver más» (ctxSlotsMorePage); cualquier otra
// entrada a SEARCH_SLOTS (asesor, reintento, horario tomado) busca desde el principio.
func currentSlotPage(sess *session.Session) slotPage {
	if sess.GetContext(ctxSlotsMorePage) != "1" {
		return slotPage{}
	}
	var seen []string
	_ = json.Unmarshal([]byte(sess.GetContext("slots_seen_keys")), &seen)
	exclude := make(map[string]bool, len(seen))
	for _, k := range seen {
		exclude[k] = true
	}
	return slotPage{more: true, afterDate: sess.GetContext("slots_after_date"), exclude: exclude}
}

func searchSlotsPage(slotSvc *services.SlotService, apptSvc *services.AppointmentService, procRepo repository.ProcedureRepository, priceRepo repository.PriceRepository, entityRepo repository.EntityRepository) func(context.Context, *session.Session, bird.InboundMessage, slotPage) (*sm.StateResult, error) {
	return func(ctx context.Context, sess *session.Session, _ bird.InboundMessage, page slotPage) (*sm.StateResult, error) {
		// GATE BLOQUEOS SANITAS (H146): antes vivía solo en VALIDATE_OCR; los caminos que entran
		// directo aquí (lista de espera, reprogramaciones, auto-add tras cancelación admin) lo
		// saltaban — 4 unidades de bloqueos creadas por el bot bajo 5/6 medidas en prod. La regla
		// es del NEGOCIO, no de la ruta: se valida en la puerta de toda búsqueda.
		if cup := sanitasBloqueoInCurrentGroup(sess); cup != "" {
			return sanitasBloqueoEscalation(sess, cup, "search_slots"), nil
		}
		// GUARDA DE ESTUDIOS ESPECIALES: reprogramaciones y lista de espera entran aquí sin pasar por
		// CHECK_SPECIAL_CUPS. Un especial que el bot no agenda va al asesor en vez de «no hay horarios».
		if r := blockedSpecialResult(ctx, sess, procRepo, "search_slots", changesExistingBooking(sess)); r != nil {
			return r, nil
		}

		cupsCode := sess.GetContext("cups_code")
		if services.IsSleepStudy(cupsCode) {
			cupsCode = services.CatalogCode(cupsCode) // la cita de un asesor con «-1» o «PED» que se reprograma
		}
		alternativeCodes := sess.GetContext("alternative_cups_codes")
		age, _ := strconv.Atoi(sess.GetContext("patient_age"))
		isContrasted := sess.GetContext("is_contrasted") == "1"
		isSedated := sess.GetContext("is_sedated") == "1"
		espacios, _ := strconv.Atoi(sess.GetContext("espacios"))
		if espacios == 0 {
			espacios = 1
		}

		// Ventana gestacional (881436, 881437): fechas calculadas en askGestationalWeeksHandler.
		var gestMinDate, gestMaxDate time.Time
		if minDateStr := sess.GetContext("gestational_min_date"); minDateStr != "" {
			gestMinDate, _ = time.Parse("2006-01-02", minDateStr)
		}
		if maxDateStr := sess.GetContext("gestational_max_date"); maxDateStr != "" {
			gestMaxDate, _ = time.Parse("2006-01-02", maxDateStr)
		}

		// Códigos a probar: primario + alternativos (mismo grupo). La búsqueda de slots los prueba en
		// orden, así que el gate de cobertura debe mirar TODOS, no solo el primario.
		cupsCodesToTry := []string{cupsCode}
		if alternativeCodes != "" {
			cupsCodesToTry = append(cupsCodesToTry, strings.Split(alternativeCodes, ",")...)
		}

		// Gate de cobertura (solo en la primera búsqueda, no en paginación "ver más"): si NINGÚN
		// código del grupo tiene convenio (precio 0 o inexistente en sis_proc_precios), no se busca
		// slot ni se agenda; se ofrece particular o agente. L1: antes solo evaluaba el CUP primario,
		// que en grupos multi-CUP (EMG/NC) suele tener Precio=0 aunque el alternativo SÍ esté cubierto.
		// Fail-OPEN: si el chequeo falla por un error técnico, se continúa normal (no bloquear).
		if !page.more {
			if covered, checkErr := anyCupCovered(ctx, priceRepo, entityRepo, sess, cupsCodesToTry); checkErr == nil && !covered {
				if services.IsSleepStudy(cupsCode) {
					return sleepNoCoverageEscalation(sess, cupsCode, "search_slots"), nil
				}
				q := coverageGateQuestion(coverageCupsName(sess))
				return sm.NewResult(sm.StateCoverageNoConvenio).
					WithButtons(q.Text, q.Buttons...).
					WithEvent("coverage_no_convenio", map[string]interface{}{"cup": cupsCode}), nil
			} else if checkErr != nil {
				slog.Warn("coverage_check_failed_fail_open", "cup", cupsCode, "error", checkErr)
			}
		}

		var slots []services.AvailableSlot
		var err error
		var successfulCupsCode string
		// Lo que la búsqueda decide y el turno siguiente necesita va en el resultado: sess.SetContext no
		// se persiste (revisión final I3: el médico preferido del bloqueo se perdía).
		persist := map[string]string{}

		for _, code := range cupsCodesToTry {
			// Look up procedure details from Antares: address, preparation, video only.
			// Agenda type is determined from SIESA (AsuntoPctos) inside SlotService — not from Antares.
			var address string
			if procRepo != nil {
				proc, _ := procRepo.FindByCode(ctx, services.CatalogCode(code))
				if proc != nil {
					address = proc.Address
					sess.SetContext("cups_maps_url", proc.MapsURL)
					if proc.Preparation != "" {
						sess.SetContext("cups_preparation", proc.Preparation)
					}
					if proc.VideoURL != "" {
						sess.SetContext("cups_video_url", proc.VideoURL)
					}
					if proc.AudioURL != "" {
						sess.SetContext("cups_audio_url", proc.AudioURL)
					}
				}
			}

			// Bloqueo (053105): set preferred doctor from last neurology consultation
			// (890374/890274) if not already set by checkPriorConsultHandler.
			if code == "053105" && apptSvc != nil && sess.GetContext("preferred_doctor_doc") == "" {
				patientID := sess.GetContext("patient_id")
				if patientID != "" {
					lastDoc, err := apptSvc.FindLastDoctorForCups(ctx, patientID, []string{"890374", "890274"})
					if err != nil {
						slog.Warn("bloqueo_last_doctor_lookup_error", "patient_id", patientID, "error", err)
					} else if lastDoc != "" {
						sess.SetContext("preferred_doctor_doc", lastDoc)
						persist["preferred_doctor_doc"] = lastDoc
						slog.Debug("bloqueo_preferred_doctor_set", "patient_id", patientID, "doctor_doc", lastDoc)
					}
				}
			}

			query := services.SlotQuery{
				CupsCode:        code,
				GroupCups:       cupsCodesToTry, // todos los CUPS de la cita: médico + franja se validan para TODOS
				PatientAge:      age,
				IsContrasted:    isContrasted,
				IsSedated:       isSedated,
				Espacios:        espacios,
				PreferredDoctor: sess.GetContext("preferred_doctor_doc"),
				AfterDate:       page.afterDate,
				Exclude:         page.exclude,
				MaxSlots:        slotsPageSize + 1, // uno de más: dice si hay otra página
				ClinicAddress:   address,
				MinDate:         gestMinDate,
				MaxDate:         gestMaxDate,
				ExcludeApptID:   sess.GetContext("reschedule_appt_id"),
			}

			// MRC monthly limit filter (MRC patient + mrcGroup CUPS), incl. reprogramación.
			query.MonthFilter = mrcMonthFilter(ctx, apptSvc, sess, code)

			slots, err = slotSvc.GetAvailableSlots(ctx, query)
			if err == nil && len(slots) > 0 {
				successfulCupsCode = code
				slog.Debug("found_slots_with_alternative_code", "original", cupsCode, "used", code, "slots_found", len(slots))
				break
			}
		}

		// Fallback: if preferred_doctor was set but no slots found, retry without doctor restriction
		if len(slots) == 0 && sess.GetContext("preferred_doctor_doc") != "" {
			slog.Debug("slots_preferred_doctor_fallback", "cups_code", cupsCode, "preferred_doctor", sess.GetContext("preferred_doctor_doc"))
			for _, code := range cupsCodesToTry {
				var address string
				if procRepo != nil {
					proc, _ := procRepo.FindByCode(ctx, services.CatalogCode(code))
					if proc != nil {
						address = proc.Address
					}
				}
				query := services.SlotQuery{
					CupsCode:      code,
					GroupCups:     cupsCodesToTry, // idem: validar médico + franja para todos los CUPS de la cita
					PatientAge:    age,
					IsContrasted:  isContrasted,
					IsSedated:     isSedated,
					Espacios:      espacios,
					AfterDate:     page.afterDate,
					Exclude:       page.exclude,
					MaxSlots:      slotsPageSize + 1,
					ClinicAddress: address,
					MinDate:       gestMinDate,
					MaxDate:       gestMaxDate,
					ExcludeApptID: sess.GetContext("reschedule_appt_id"),
				}
				query.MonthFilter = mrcMonthFilter(ctx, apptSvc, sess, code)
				slots, err = slotSvc.GetAvailableSlots(ctx, query)
				if err == nil && len(slots) > 0 {
					successfulCupsCode = code
					slog.Debug("slots_found_without_preferred_doctor", "cups_code", code, "slots_found", len(slots))
					break
				}
			}
		}

		if err != nil {
			msg := "Hubo un problema al buscar horarios disponibles. ¿Qué deseas hacer?"
			eventType := "slot_search_error"
			if errors.Is(err, context.DeadlineExceeded) {
				msg = "Tardó demasiado buscar horarios. ¿Qué deseas hacer?"
				eventType = "slot_search_timeout"
			}
			return sm.NewResult(sm.StateSlotSearchRetry).
				WithButtons(
					msg,
					sm.Button{Text: "Intentar de nuevo", Payload: "retry"},
					sm.Button{Text: "Volver al menú", Payload: "menu"},
				).
				WithEvent(eventType, map[string]interface{}{"error": err.Error()}), nil
		}

		// «Ver más» sin más horarios (otro paciente tomó los que quedaban): se avisa y se repite la
		// lista que tenía, sin «Ver más»; no es «no hay agenda» ni lista de espera.
		if len(slots) == 0 && page.more {
			var listed []services.AvailableSlot
			if json.Unmarshal([]byte(sess.GetContext("available_slots_json")), &listed) == nil && len(listed) > 0 {
				return sm.NewResult(sm.StateShowSlots).
					WithContextMap(persist).
					WithContext(ctxSlotsHasMore, "0").
					WithText("No hay más horarios disponibles por ahora.\n\n"+slotListText(sess.GetContext("cups_name"), listed, false)).
					WithEvent("more_slots_none", map[string]interface{}{"cups_code": cupsCode}), nil
			}
		}

		if len(slots) == 0 {
			observability.Emit(observability.TraceSession(sess.ID), "agendar", "no_slots",
				observability.EmitOpts{Phone: sess.PhoneNumber, Attrs: map[string]interface{}{"cups": cupsCode}})
			return sm.NewResult(sm.StateNoSlotsAvailable).
				WithContextMap(persist).
				WithEvent("no_slots_found", map[string]interface{}{"cups_code": cupsCode}), nil
		}

		// Update cups_code in session to the one that actually found slots
		if successfulCupsCode != "" && successfulCupsCode != cupsCode {
			sess.SetContext("cups_code", successfulCupsCode)
			persist["cups_code"] = successfulCupsCode
		}

		hasMore := len(slots) > slotsPageSize
		if hasMore {
			slots = slots[:slotsPageSize]
		}
		slotsJSON, _ := json.Marshal(slots)
		cupsName := sess.GetContext("cups_name")

		slog.Debug("search_slots_saving_json", "slots_count", len(slots), "json_length", len(slotsJSON))

		result := sm.NewResult(sm.StateShowSlots).
			WithContextMap(persist).
			WithContext("available_slots_json", string(slotsJSON)).
			WithContext(ctxSlotsHasMore, boolFlag(hasMore)).
			WithText(slotListText(cupsName, slots, hasMore)).
			WithEvent("slots_found", map[string]interface{}{"count": len(slots)})
		observability.Emit(observability.TraceSession(sess.ID), "agendar", "slots_found",
			observability.EmitOpts{Phone: sess.PhoneNumber, Attrs: map[string]interface{}{"count": len(slots)}})

		// Persist procedure metadata so it's available in later turns (confirm/success)
		if prep := sess.GetContext("cups_preparation"); prep != "" {
			result.WithContext("cups_preparation", prep)
		}
		if videoURL := sess.GetContext("cups_video_url"); videoURL != "" {
			result.WithContext("cups_video_url", videoURL)
		}
		if audioURL := sess.GetContext("cups_audio_url"); audioURL != "" {
			result.WithContext("cups_audio_url", audioURL)
		}
		// #16 (auditoría): persistir también cups_maps_url; se lee al confirmar/agendar (FormatAddress)
		// en turnos posteriores y antes no quedaba guardado, así que el enlace al mapa no aparecía.
		if mapsURL := sess.GetContext("cups_maps_url"); mapsURL != "" {
			result.WithContext("cups_maps_url", mapsURL)
		}
		if procType := sess.GetContext("procedure_type"); procType != "" {
			result.WithContext("procedure_type", procType)
		}

		return result, nil
	}
}

// slotListText es la lista numerada de horarios que el paciente ve en SHOW_SLOTS.
func slotListText(cupsName string, slots []services.AvailableSlot, hasMore bool) string {
	var msgText strings.Builder
	fmt.Fprintf(&msgText, "Horarios disponibles para *%s*:\n\n", cupsName)

	for i, slot := range slots {
		optionNum := i + 1
		dateStr := utils.FormatFriendlyDateShortStr(slot.Date)
		fmt.Fprintf(&msgText, "%d. %s a las %s%s\n", optionNum, dateStr, slot.TimeDisplay, slotDoctorInfo(slot))
	}

	if hasMore {
		fmt.Fprintf(&msgText, "\n%d. Ver más horarios\n", len(slots)+1)
		fmt.Fprintf(&msgText, "%d. %s\n", noneFitOptionNumber(len(slots), hasMore), noneFitLabel)
	} else {
		fmt.Fprintf(&msgText, "\n%d. %s\n", noneFitOptionNumber(len(slots), hasMore), noneFitLabel)
	}
	msgText.WriteString("\n💬 Escribe el número de tu opción:")
	return msgText.String()
}

// maxExcludedSlotKeys acota los horarios vistos que se guardan (contexto y excluded_slots de la
// lista de espera): de sobra para las páginas que un paciente recorre con «Ver más».
const maxExcludedSlotKeys = 200

// shownSlotKeys son las claves (slotKey) de los horarios que el paciente vio en esta búsqueda: la
// lista actual y, si llegó con «Ver más» (slots_after_date), las páginas anteriores guardadas en
// slots_seen_keys. En una primera página slots_seen_keys no cuenta (podría quedar de otra búsqueda).
func shownSlotKeys(sess *session.Session, current []services.AvailableSlot) []string {
	var keys []string
	if sess.GetContext("slots_after_date") != "" {
		_ = json.Unmarshal([]byte(sess.GetContext("slots_seen_keys")), &keys)
	}
	for i := range current {
		// La lista repetida tras «Ver más» sin resultados ya está entre las vistas: no se duplica.
		if k := slotKey(&current[i]); !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	if len(keys) > maxExcludedSlotKeys {
		keys = keys[len(keys)-maxExcludedSlotKeys:]
	}
	return keys
}

// encodeSlotKeys guarda una lista de claves de slot en el contexto (arreglo JSON).
func encodeSlotKeys(keys []string) string {
	b, _ := json.Marshal(keys)
	return string(b)
}

// noneFitLabel es la última opción de la lista de horarios: ninguno le sirve al paciente.
const noneFitLabel = "Ninguno me sirve"

// noneFitOptionNumber es el número de «Ninguno me sirve»: siempre la última opción (después de
// «Ver más horarios» cuando se ofrece).
func noneFitOptionNumber(n int, hasMore bool) int {
	if hasMore {
		return n + 2
	}
	return n + 1
}

// waitingListNoneFitQuestion es la pregunta de lista de espera cuando hay horarios pero ninguno le sirve.
func waitingListNoneFitQuestion(cupsName string) string {
	return fmt.Sprintf("¿Quieres que te avisemos si se libera otro horario para *%s*?", cupsName)
}

// slotsPageSize son los horarios de cada página de la lista.
const slotsPageSize = 5

const (
	// ctxSlotsMorePage marca que la próxima búsqueda es la página siguiente (la pone «Ver más»).
	ctxSlotsMorePage = "slots_more_page"
	// ctxSlotsHasMore dice si la lista guardada ofreció «Ver más» ("1"/"0"): la búsqueda pide un horario
	// de más para saberlo, en vez de ofrecerlo siempre que salen 5.
	ctxSlotsHasMore = "slots_has_more"
)

// moreSlotsOffered dice si la lista guardada ofrece «Ver más horarios» como opción N+1. Una lista de
// antes del cambio (sin ctxSlotsHasMore) sigue la regla vieja, la que vio el paciente: con 5, sí.
func moreSlotsOffered(sess *session.Session, n int) bool {
	switch sess.GetContext(ctxSlotsHasMore) {
	case "1":
		return true
	case "0":
		return false
	}
	return n >= slotsPageSize
}

func boolFlag(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// slotDoctorInfo es el « con Dr. X» de una línea de horario; vacío si el horario no trae médico.
func slotDoctorInfo(slot services.AvailableSlot) string {
	if slot.DoctorName == "" {
		return ""
	}
	return fmt.Sprintf(" con Dr. %s", slot.DoctorName)
}

// slotReturnToken es el token de un horario en el menú del agente: identifica EL HORARIO (la misma
// clave que selected_slot_id, slotKey), no su posición en la lista. Lleva la hora legible y un
// hash corto de la clave para quedar dentro de [a-z0-9_].
func slotReturnToken(slot *services.AvailableSlot) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(slotKey(slot)))
	return fmt.Sprintf("slot_%s_%08x", returnTokenPart(slot.TimeSlot), h.Sum32())
}

// returnTokenPart deja un dato de sesión en la forma de token del menú ([a-z0-9_]): minúsculas,
// y cualquier otro carácter como «_».
func returnTokenPart(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			return r
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		}
		return '_'
	}, s)
}

// slotReturnOptions son los horarios que el paciente ve en SHOW_SLOTS, más «ver más» donde él lo
// ve y buscar de nuevo. El token identifica el horario y el Data es su número ACTUAL en la lista
// (lo que el paciente escribiría): el menú se reconstruye con la sesión al volver, así que si ese
// horario ya no está, el token es desconocido, el bot reanuda sin decisión y el paso re-pregunta;
// nunca propone otro horario en su lugar.
func slotReturnOptions(sess *session.Session) []sm.ReturnOption {
	searchAgain := sm.ReturnOption{Label: "Buscar horarios de nuevo", Value: "buscar_horarios", Target: sm.StateSearchSlots}
	if sess == nil {
		return []sm.ReturnOption{searchAgain}
	}
	var slots []services.AvailableSlot
	if err := json.Unmarshal([]byte(sess.GetContext("available_slots_json")), &slots); err != nil {
		return []sm.ReturnOption{searchAgain}
	}
	options := make([]sm.ReturnOption, 0, len(slots)+2)
	for i, slot := range slots {
		n := strconv.Itoa(i + 1)
		options = append(options, sm.ReturnOption{
			Label: utils.FormatFriendlyDateShortStr(slot.Date) + " " + slot.TimeDisplay + slotDoctorInfo(slot),
			Value: slotReturnToken(&slots[i]), Data: n,
		})
	}
	hasMore := moreSlotsOffered(sess, len(slots))
	if hasMore {
		options = append(options, sm.ReturnOption{
			Label: "Ver más horarios", Value: "slot_mas", Data: strconv.Itoa(len(slots) + 1),
		})
	}
	options = append(options, sm.ReturnOption{
		Label: noneFitLabel, Value: "slot_ninguno", Data: strconv.Itoa(noneFitOptionNumber(len(slots), hasMore)),
	})
	return append(options, searchAgain)
}

// SLOT_SEARCH_RETRY (interactivo) — ofrece reintentar búsqueda o volver al menú.
func slotSearchRetryHandler() sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		result, selected := sm.ValidateButtonResponse(sess, msg, "retry", "menu")
		if result != nil {
			if result.NextState == sm.StateEscalateToAgent {
				return result, nil
			}
			result.Messages = []sm.OutboundMessage{&sm.ButtonMessage{
				Text: "Hubo un problema al buscar horarios disponibles. ¿Qué deseas hacer?",
				Buttons: []sm.Button{
					{Text: "Intentar de nuevo", Payload: "retry"},
					{Text: "Volver al menú", Payload: "menu"},
				},
			}}
			return result, nil
		}

		if selected == "retry" {
			return sm.NewResult(sm.StateSearchSlots), nil
		}
		return sm.NewResult(sm.StateMainMenu), nil
	}
}

// SHOW_SLOTS (interactivo) — usuario selecciona un slot de la lista numerada.
func showSlotsHandler(addrMapper *services.AddressMapper) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		input := strings.TrimSpace(msg.Text)

		// Retorno sin dato del agente de Néctar (también el de un horario que ya no está en la
		// sesión): el paciente no escribió nada, se le vuelve a mostrar la lista actual.
		if sm.IsAgentResumeTurn(sess) && sm.IsReservedKeyword(input) {
			var slots []services.AvailableSlot
			if err := json.Unmarshal([]byte(sess.GetContext("available_slots_json")), &slots); err == nil && len(slots) > 0 {
				return sm.NewResult(sess.CurrentState).
					WithText(slotListText(sess.GetContext("cups_name"), slots, moreSlotsOffered(sess, len(slots)))).
					WithEvent("agent_resume_reprompt", map[string]interface{}{"state": sess.CurrentState}), nil
			}
		}

		// Parse number from input
		optionNum, err := strconv.Atoi(input)
		if err != nil || optionNum < 1 {
			// Texto libre: se vuelve a mostrar la lista completa (sin gastar reintento ni escalar).
			var listed []services.AvailableSlot
			if json.Unmarshal([]byte(sess.GetContext("available_slots_json")), &listed) == nil && len(listed) > 0 {
				return sm.NewResult(sess.CurrentState).
					WithText(slotListText(sess.GetContext("cups_name"), listed, moreSlotsOffered(sess, len(listed)))), nil
			}
			return sm.NewResult(sess.CurrentState).
				WithText("Por favor escribe solo el número de tu opción (ejemplo: 1, 2, 3...)"), nil
		}

		// Load available slots
		var slots []services.AvailableSlot
		slotsJSON := sess.GetContext("available_slots_json")
		slog.Debug("show_slots_input", "input", input, "option_num", optionNum, "slots_json_length", len(slotsJSON))

		if err := json.Unmarshal([]byte(slotsJSON), &slots); err != nil {
			preview := slotsJSON
			if len(preview) > 100 {
				preview = preview[:100]
			}
			slog.Error("failed_to_unmarshal_slots", "error", err, "json_preview", preview, "phone", utils.MaskPhone(sess.PhoneNumber))
			return sm.NewResult(sm.StateSlotSearchRetry).
				WithButtons(
					"Hubo un error al cargar los horarios guardados. ¿Qué deseas hacer?",
					sm.Button{Text: "Buscar de nuevo", Payload: "retry"},
					sm.Button{Text: "Volver al menú", Payload: "menu"},
				).
				WithEvent("slots_unmarshal_error", map[string]interface{}{"error": err.Error()}), nil
		}

		slog.Debug("show_slots_parsed", "slots_count", len(slots), "option_num", optionNum)

		// Check if user wants "Ver más"
		// #17 (auditoría): "Ver más" (opción N+1) solo es válida si se ofreció — y solo se ofrece con
		// moreSlotsOffered (el mismo umbral que la lista de SEARCH_SLOTS). Con menos, N+1 es una
		// opción inválida, no "ver más".
		moreOffered := moreSlotsOffered(sess, len(slots))
		if moreOffered && optionNum == len(slots)+1 {
			// La lista actual queda guardada: si ya no hay más, la búsqueda la repite.
			lastSlot := slots[len(slots)-1]
			return sm.NewResult(sm.StateSearchSlots).
				WithContext(ctxSlotsMorePage, "1").
				WithContext("slots_after_date", lastSlot.Date).
				WithContext("slots_seen_keys", encodeSlotKeys(shownSlotKeys(sess, slots))).
				WithEvent("more_slots_requested", nil), nil
		}

		// Validate selection
		maxOption := noneFitOptionNumber(len(slots), moreOffered)
		if optionNum == maxOption {
			// Reprogramación propia con la cita original vigente (Cambio 12b): como sin horarios,
			// no hay lista de espera (una entrada nunca avisaría: la cita futura la marca
			// duplicada); se ofrece Confirmar/Reprogramar/Cancelar.
			if sess.GetContext("reschedule_appt_id") != "" && sess.GetContext("reschedule_skip_cancel") != "1" {
				return rescheduleActiveFallback(sess, "slots_none_fit_reschedule_active"), nil
			}
			return sm.NewResult(sm.StateOfferWaitingList).
				WithButtons(
					waitingListNoneFitQuestion(sess.GetContext("cups_name")),
					sm.Button{Text: "Sí, avisarme", Payload: "wl_yes"},
					sm.Button{Text: "No, gracias", Payload: "wl_no"},
				).
				WithContext("wl_offer_reason", "none_fit").
				WithEvent("slots_none_fit", map[string]interface{}{"cups_code": sess.GetContext("cups_code")}), nil
		}
		if optionNum > maxOption {
			return sm.NewResult(sess.CurrentState).
				WithText(fmt.Sprintf("Opción inválida. Por favor escribe un número entre 1 y %d", maxOption)), nil
		}

		// Get selected slot (convert 1-based to 0-based index)
		selected := slots[optionNum-1]

		// Valid selection → mostrar confirmación (fuente única del copy: buildBookingSummary).
		summary := buildBookingSummary(sess, &selected, addrMapper)

		// Vigencia del examen de creatinina: si el slot elegido queda DESPUÉS del límite (toma + 30
		// días), recordar que deberá repetir el examen. No bloquea (regla de negocio: avisar y permitir).
		if limit := sess.GetContext("gfr_creatinine_limit"); limit != "" {
			if ld, err := time.Parse("2006-01-02", limit); err == nil {
				if sd, err2 := time.Parse("2006-01-02", selected.Date); err2 == nil && sd.After(ld) {
					summary += fmt.Sprintf(
						"\n\n⚠️ *Recuerda:* esta cita (%s) queda *después* de la vigencia de tu examen de creatinina (%s). Deberás llevar un examen *actualizado* (máximo 30 días) el día de la cita.",
						sd.Format("02/01/2006"), ld.Format("02/01/2006"),
					)
				}
			}
		}

		return sm.NewResult(sm.StateConfirmBooking).
			WithContext("selected_slot_id", slotKey(&selected)).
			WithButtons(
				summary,
				sm.Button{Text: "Confirmar cita", Payload: "booking_confirm"},
				sm.Button{Text: "Elegir otro horario", Payload: "booking_change"},
			).
			WithEvent("slot_selected", map[string]interface{}{"time_slot": selected.TimeSlot}), nil
	}
}

// NO_SLOTS_AVAILABLE (automático) — no hay slots, ofrecer lista de espera.
// Cambio 12: reschedule_skip_cancel=="1" (admin cancellation) → auto-add to WL.
// Cambio 12b: reschedule_appt_id set + skip_cancel=="0" → appointment still active, no WL.
func noSlotsHandler(wlRepo WaitingListCreator) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		cupsName := sess.GetContext("cups_name")

		// Viene de elegir una cita ya en lista de espera: la entrada YA existe → no se crea ni se
		// ofrece de nuevo, solo se informa que aún no hay agenda (sigue en espera).
		if sess.GetContext("from_waiting_list") == "1" {
			return buildAutoCloseResult(fmt.Sprintf(
				"Aún no hay horarios disponibles para *%s*.\n\nSigues en nuestra *lista de espera*; te avisaremos por WhatsApp apenas se abra un cupo.", cupsName,
			)).
				WithEvent("no_slots_from_waiting_list", map[string]interface{}{"cups_code": sess.GetContext("cups_code")}), nil
		}

		// Cambio 12: Auto-add to WL when coming from admin cancellation reschedule
		if sess.GetContext("reschedule_skip_cancel") == "1" && wlRepo != nil {
			return autoAddToWaitingList(ctx, sess, wlRepo, cupsName)
		}

		// Cambio 12b: Self-reschedule from active appointment (confirmation/reschedule template).
		// The old appointment is still active → offer Confirmar/Cancelar (not WL).
		if sess.GetContext("reschedule_appt_id") != "" {
			return rescheduleActiveFallback(sess, "no_slots_reschedule_active"), nil
		}

		return sm.NewResult(sm.StateOfferWaitingList).
			WithButtons(
				fmt.Sprintf("No hay horarios disponibles para *%s*.\n\n¿Deseas que te avisemos cuando haya disponibilidad?", cupsName),
				sm.Button{Text: "Sí, avisarme", Payload: "wl_yes"},
				sm.Button{Text: "No, gracias", Payload: "wl_no"},
			).
			WithClearCtx("wl_offer_reason").
			WithEvent("no_slots_available", map[string]interface{}{"cups_code": sess.GetContext("cups_code")}), nil
	}
}

// rescheduleActiveFallback es la salida de una reprogramación propia (Cambio 12b) que no termina
// en un horario: la cita original sigue vigente, así que no se ofrece lista de espera sino
// Confirmar/Reprogramar/Cancelar (NOTIF_RESCHEDULE_FALLBACK). La usan noSlotsHandler y «Ninguno me
// sirve».
func rescheduleActiveFallback(sess *session.Session, event string) *sm.StateResult {
	return sm.NewResult(sm.StateNotifRescheduleFallback).
		WithButtons(
			rescheduleFallbackQuestion(sess.GetContext("cups_name")),
			rescheduleFallbackButtons()...,
		).
		WithEvent(event, map[string]interface{}{
			"cups_code":          sess.GetContext("cups_code"),
			"reschedule_appt_id": sess.GetContext("reschedule_appt_id"),
		})
}

// waitingListPhone es el teléfono que guarda una entrada nueva de lista de espera. En Bird, el de la
// sesión, como siempre. En Néctar la sesión se llama "nectar:<id>", que no sirve para avisar al
// paciente semanas después: se guarda el teléfono del contacto de la conversación (D2); sin él, el
// teléfono de SIESA ya cargado en la sesión; sin ninguno, la clave como hasta ahora, y el envío
// resuelve el teléfono de SIESA al avisar. Es solo el DATO guardado: el flujo no cambia.
func waitingListPhone(sess *session.Session) string {
	if !session.IsNectarSession(sess.PhoneNumber) {
		return sess.PhoneNumber
	}
	if p := session.ContactPhoneOf(sess); p != "" {
		return p
	}
	if p := utils.ParseColombianPhone(sess.GetContext("patient_phone")); p != "" {
		return p
	}
	return sess.PhoneNumber
}

// autoAddToWaitingList adds the patient to the waiting list without asking (cancellation flow).
func autoAddToWaitingList(ctx context.Context, sess *session.Session, wlRepo WaitingListCreator, cupsName string) (*sm.StateResult, error) {
	patientID := sess.GetContext("patient_id")
	cupsCode, espacios := waitingCups(sess)

	// Deduplicación por CONJUNTO de CUPS de la cita (no solo el primario).
	newSet := citaCupsSet(citaProceduresJSON(sess))
	if len(newSet) == 0 {
		newSet = map[string]bool{cupsCode: true}
	}
	dup, supersedeIDs := waitingListDedup(ctx, wlRepo, patientID, newSet)
	if dup {
		dupMsg := "No hay horarios disponibles para *" + cupsName + "*.\n\n" +
			"Ya tienes una inscripción activa en la lista de espera. " +
			"Te avisaremos por WhatsApp cuando haya disponibilidad."
		if next := advanceToNextProcedure(sess); next != nil {
			next.Messages = append([]sm.OutboundMessage{&sm.TextMessage{Text: dupMsg}}, next.Messages...)
			return next.WithEvent("waiting_list_auto_duplicate", map[string]interface{}{
				"cups_code":      cupsCode,
				"patient_id":     patientID,
				"next_procedure": true,
			}), nil
		}
		return buildAutoCloseResult(dupMsg).
			WithEvent("waiting_list_auto_duplicate", map[string]interface{}{
				"cups_code":  cupsCode,
				"patient_id": patientID,
			}), nil
	}
	// La orden trae los mismos CUPS + al menos uno nuevo → expira las citas anteriores superadas.
	for _, id := range supersedeIDs {
		_ = wlRepo.UpdateStatus(ctx, id, "expired")
	}

	age, _ := strconv.Atoi(sess.GetContext("patient_age"))

	entry := &domain.WaitingListEntry{
		ID:             uuid.New().String(),
		PhoneNumber:    waitingListPhone(sess),
		PatientID:      patientID,
		PatientDoc:     sess.GetContext("patient_doc"),
		PatientName:    sess.GetContext("patient_name"),
		PatientAge:     age,
		PatientGender:  sess.GetContext("patient_gender"),
		PatientEntity:  sess.GetContext("patient_entity"),
		ContractCode:   effectiveContract(sess),
		CupsCode:       cupsCode,
		CupsName:       cupsName,
		IsContrasted:   sess.GetContext("is_contrasted") == "1",
		IsSedated:      sess.GetContext("is_sedated") == "1",
		Espacios:       espacios,
		ProceduresJSON: citaProceduresJSON(sess),
		ProcedureType:  sess.GetContext("procedure_type"),
		Status:         "waiting",
		ExpiresAt:      time.Now().AddDate(0, 0, services.WaitingListDays(cupsCode)),
	}

	entry.PreferredDoctorDoc = sess.GetContext("preferred_doctor_doc")

	if err := wlRepo.Create(ctx, entry); err != nil {
		slog.Error("auto_add_wl: create entry", "error", err, "phone", utils.MaskPhone(sess.PhoneNumber))
		return sm.NewResult(sm.StateMainMenu).
			WithText("No hay horarios disponibles para *"+cupsName+"*.\n\n"+
				"No pudimos inscribirte en la lista de espera en este momento. "+
				"Puedes intentarlo nuevamente desde el menú principal.").
			WithEvent("waiting_list_auto_failed", map[string]interface{}{
				"error": err.Error(),
			}), nil
	}
	observability.Emit(observability.TraceWaitingList(entry.ID), "lista_espera", "enrolled",
		observability.EmitOpts{Phone: sess.PhoneNumber, Attrs: map[string]interface{}{
			"cups": cupsCode, "espacios": entry.Espacios, "trigger": "auto",
		}})

	autoMsg := "No hay horarios disponibles para *" + cupsName + "*.\n\n" +
		"Te hemos inscrito automáticamente en la *lista de espera*.\n" +
		"Te avisaremos por WhatsApp cuando haya disponibilidad.\n\n" +
		fmt.Sprintf("La inscripción es válida por %d días.", services.WaitingListDays(cupsCode))

	if next := advanceToNextProcedure(sess); next != nil {
		next.Messages = append([]sm.OutboundMessage{&sm.TextMessage{Text: autoMsg}}, next.Messages...)
		// NO se propaga waiting_list_entry_id al siguiente procedimiento (ver advanceToNextProcedure):
		// es la entrada de ESTE CUPS sin slots, no del que se agendará después.
		return next.
			WithEvent("waiting_list_auto_joined", map[string]interface{}{
				"cups_code":      cupsCode,
				"patient_id":     patientID,
				"entry_id":       entry.ID,
				"next_procedure": true,
			}), nil
	}

	return buildAutoCloseResult(autoMsg).
		WithContext("waiting_list_entry_id", entry.ID).
		WithEvent("waiting_list_auto_joined", map[string]interface{}{
			"cups_code":  cupsCode,
			"patient_id": patientID,
			"entry_id":   entry.ID,
		}), nil
}

// OFFER_WAITING_LIST (interactivo) — usuario decide unirse o no a la lista de espera.
func offerWaitingListHandler(wlRepo WaitingListCreator) sm.StateHandler {
	inner := offerWaitingListStep(wlRepo)
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		res, err := inner(ctx, sess, msg)
		// «wl_offer_reason» (none_fit) solo vale mientras se está en esta oferta: al salir se borra, para
		// que una oferta posterior sin horarios muestre su texto de siempre.
		if res != nil && res.NextState != sm.StateOfferWaitingList {
			res.WithClearCtx("wl_offer_reason")
		}
		return res, err
	}
}

func offerWaitingListStep(wlRepo WaitingListCreator) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		result, selected := sm.ValidateButtonResponse(sess, msg, "wl_yes", "wl_no")
		if result != nil {
			if result.NextState == sm.StateEscalateToAgent {
				return result, nil
			}
			cupsName := sess.GetContext("cups_name")
			question := fmt.Sprintf("No hay horarios disponibles para *%s*.\n\n¿Deseas que te avisemos cuando haya disponibilidad?", cupsName)
			if sess.GetContext("wl_offer_reason") == "none_fit" {
				question = waitingListNoneFitQuestion(cupsName)
			}
			result.Messages = []sm.OutboundMessage{&sm.ButtonMessage{
				Text: question,
				Buttons: []sm.Button{
					{Text: "Sí, avisarme", Payload: "wl_yes"},
					{Text: "No, gracias", Payload: "wl_no"},
				},
			}}
			return result, nil
		}

		switch selected {
		case "wl_yes":
			patientID := sess.GetContext("patient_id")
			cupsCode, espacios := waitingCups(sess)
			cupsName := sess.GetContext("cups_name")

			// Deduplicación por CONJUNTO de CUPS de la cita (mismos → no crear; superset → renovar).
			newSet := citaCupsSet(citaProceduresJSON(sess))
			if len(newSet) == 0 {
				newSet = map[string]bool{cupsCode: true}
			}
			dup, supersedeIDs := waitingListDedup(ctx, wlRepo, patientID, newSet)
			if dup {
				dupMsg := "Ya tienes una inscripción activa en la lista de espera para *" + cupsName + "*.\nTe avisaremos cuando haya disponibilidad."
				if next := advanceToNextProcedure(sess); next != nil {
					next.Messages = append([]sm.OutboundMessage{&sm.TextMessage{Text: dupMsg}}, next.Messages...)
					return next.WithEvent("waiting_list_duplicate", map[string]interface{}{
						"cups_code":      cupsCode,
						"patient_id":     patientID,
						"next_procedure": true,
					}), nil
				}
				return buildAutoCloseResult(dupMsg).
					WithEvent("waiting_list_duplicate", map[string]interface{}{
						"cups_code":  cupsCode,
						"patient_id": patientID,
					}), nil
			}
			// La orden trae los mismos CUPS + al menos uno nuevo → expira las citas anteriores superadas.
			for _, id := range supersedeIDs {
				if wlRepo != nil {
					_ = wlRepo.UpdateStatus(ctx, id, "expired")
				}
			}

			// Crear entry desde session context
			age, _ := strconv.Atoi(sess.GetContext("patient_age"))

			entry := &domain.WaitingListEntry{
				ID:             uuid.New().String(),
				PhoneNumber:    waitingListPhone(sess),
				PatientID:      patientID,
				PatientDoc:     sess.GetContext("patient_doc"),
				PatientName:    sess.GetContext("patient_name"),
				PatientAge:     age,
				PatientGender:  sess.GetContext("patient_gender"),
				PatientEntity:  sess.GetContext("patient_entity"),
				ContractCode:   effectiveContract(sess),
				CupsCode:       cupsCode,
				CupsName:       cupsName,
				IsContrasted:   sess.GetContext("is_contrasted") == "1",
				IsSedated:      sess.GetContext("is_sedated") == "1",
				Espacios:       espacios,
				ProceduresJSON: citaProceduresJSON(sess),
				ProcedureType:  sess.GetContext("procedure_type"),
				Status:         "waiting",
				ExpiresAt:      time.Now().AddDate(0, 0, services.WaitingListDays(cupsCode)),
			}

			// GFR data (si aplica)
			if gfr := sess.GetContext("gfr_creatinine"); gfr != "" {
				entry.GfrCreatinine, _ = strconv.ParseFloat(gfr, 64)
				entry.GfrHeightCm, _ = strconv.Atoi(sess.GetContext("gfr_height_cm"))
				entry.GfrWeightKg, _ = strconv.ParseFloat(sess.GetContext("gfr_weight_kg"), 64)
				entry.GfrDiseaseType = sess.GetContext("gfr_disease_type")
				entry.GfrCalculated, _ = strconv.ParseFloat(sess.GetContext("gfr_calculated"), 64)
			}

			// Extras
			entry.IsPregnant = sess.GetContext("is_pregnant") == "1"
			entry.BabyWeightCat = sess.GetContext("baby_weight_cat")
			entry.PreferredDoctorDoc = sess.GetContext("preferred_doctor_doc")
			// «Ninguno me sirve» (migración 052): los horarios que vio y descartó no deben volver
			// en el aviso; la entrada solo se avisa por OTRO horario. Las demás entradas, sin
			// exclusiones.
			if sess.GetContext("wl_offer_reason") == "none_fit" {
				var shown []services.AvailableSlot
				_ = json.Unmarshal([]byte(sess.GetContext("available_slots_json")), &shown)
				entry.ExcludedSlots = shownSlotKeys(sess, shown)
			}

			// Guardar en BD
			if wlRepo != nil {
				if err := wlRepo.Create(ctx, entry); err != nil {
					return sm.NewResult(sm.StateMainMenu).
						WithText("No pudimos inscribirte en la lista de espera en este momento. "+
							"Puedes intentarlo nuevamente desde el menú principal.").
						WithEvent("waiting_list_creation_failed", map[string]interface{}{
							"error": err.Error(),
						}), nil
				}
			}

			if wlRepo != nil {
				attrs := map[string]interface{}{"cups": cupsCode, "espacios": entry.Espacios, "trigger": "manual"}
				if sess.GetContext("wl_offer_reason") == "none_fit" {
					// Había horarios y ninguno le sirvió: no es una inscripción por falta de cupos.
					attrs["offer_reason"] = "none_fit"
				}
				observability.Emit(observability.TraceWaitingList(entry.ID), "lista_espera", "enrolled",
					observability.EmitOpts{Phone: sess.PhoneNumber, Attrs: attrs})
			}

			wlMsg := "Te hemos inscrito en la *lista de espera*.\n\n" +
				"Te enviaremos un mensaje de WhatsApp cuando haya disponibilidad para *" + cupsName + "*.\n\n" +
				fmt.Sprintf("La inscripción es válida por %d días.", services.WaitingListDays(cupsCode))

			if next := advanceToNextProcedure(sess); next != nil {
				next.Messages = append([]sm.OutboundMessage{&sm.TextMessage{Text: wlMsg}}, next.Messages...)
				// NO se propaga waiting_list_entry_id al siguiente procedimiento (ver advanceToNextProcedure).
				return next.
					WithEvent("waiting_list_joined", map[string]interface{}{
						"cups_code":      cupsCode,
						"patient_id":     patientID,
						"entry_id":       entry.ID,
						"next_procedure": true,
					}), nil
			}

			return buildAutoCloseResult(wlMsg).
				WithContext("waiting_list_entry_id", entry.ID).
				WithEvent("waiting_list_joined", map[string]interface{}{
					"cups_code":  cupsCode,
					"patient_id": patientID,
					"entry_id":   entry.ID,
				}), nil

		case "wl_no":
			if next := advanceToNextProcedure(sess); next != nil {
				return next.WithEvent("waiting_list_declined", map[string]interface{}{
					"cups_code":      sess.GetContext("cups_code"),
					"next_procedure": true,
				}), nil
			}
			return buildAutoCloseResult("Entendido. No te inscribimos en la lista de espera.").
				WithEvent("waiting_list_declined", map[string]interface{}{
					"cups_code": sess.GetContext("cups_code"),
				}), nil
		}

		return nil, fmt.Errorf("unreachable")
	}
}

// CONFIRM_BOOKING — solo lógica de negocio (validación declarativa en RegisterWithConfig).
func confirmBookingHandler() sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		selected := sm.ValidatedPayload(ctx)

		switch selected {
		case "booking_confirm":
			// Reprogramación: se mantiene la SEGUNDA confirmación, porque al confirmar se CANCELA la
			// cita vigente (consecuencia destructiva → el aviso extra se justifica).
			if sess.GetContext("reschedule_appt_id") != "" {
				return reconfirmBookingQuestion(sm.NewResult(sm.StateReconfirmBooking), sess).
					WithEvent("booking_reconfirm_requested", nil), nil
			}
			// Cita NUEVA: un solo toque "Confirmar cita" → crear directamente. La doble confirmación
			// añadía fricción y un punto extra de abandono. Se conserva el evento booking_confirmed.
			return sm.NewResult(sm.StateCreateAppointment).
				WithEvent("booking_confirmed", nil), nil

		case "booking_change":
			// Vuelve a la lista que el paciente tenía abierta (también una página de «Ver más»), sin
			// buscar de nuevo; solo sin lista guardada busca desde el principio (menor de las pruebas
			// del flujo completo, 2026-11-30).
			var listed []services.AvailableSlot
			if json.Unmarshal([]byte(sess.GetContext("available_slots_json")), &listed) == nil && len(listed) > 0 {
				return sm.NewResult(sm.StateShowSlots).
					WithClearCtx("selected_slot_id").
					WithText(slotListText(sess.GetContext("cups_name"), listed, moreSlotsOffered(sess, len(listed)))).
					WithEvent("booking_change_requested", nil), nil
			}
			return sm.NewResult(sm.StateSearchSlots).
				WithClearCtx("selected_slot_id", "available_slots_json", "slots_after_date", "slots_seen_keys").
				WithEvent("booking_change_requested", nil), nil
		}

		return nil, fmt.Errorf("unreachable")
	}
}

// reconfirmBookingQuestion es la pregunta de RECONFIRM_BOOKING, la misma al llegar y en el reintento:
// en una reprogramación repite el aviso de que la cita actual se cancela (menor de las pruebas del
// flujo completo, 2026-11-30: el reintento lo perdía).
func reconfirmBookingQuestion(r *sm.StateResult, sess *session.Session) *sm.StateResult {
	body := "¿Estás seguro de *confirmar* esta cita?"
	if sess.GetContext("reschedule_appt_id") != "" {
		body = "⚠️ Al confirmar, tu cita actual será *cancelada* y se asignará este nuevo horario.\n\n¿Deseas continuar con la reprogramación?"
	}
	return r.WithButtons(
		body,
		sm.Button{Text: "Sí, confirmar", Payload: "reconfirm_yes"},
		sm.Button{Text: "No, volver", Payload: "reconfirm_no"},
	)
}

// RECONFIRM_BOOKING (interactivo) — segunda confirmación antes de crear la cita.
func reconfirmBookingHandler(addrMapper *services.AddressMapper) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		result, selected := sm.ValidateButtonResponse(sess, msg, "reconfirm_yes", "reconfirm_no")
		if result != nil {
			if result.NextState == sm.StateEscalateToAgent {
				return result, nil
			}
			result.Messages = nil
			return reconfirmBookingQuestion(sm.NewResult(sess.CurrentState), sess), nil
		}

		switch selected {
		case "reconfirm_yes":
			slog.Info(
				"reconfirm_yes_received",
				"session_id", sess.ID,
				"phone", utils.MaskPhone(sess.PhoneNumber),
				"selected_slot_id", sess.GetContext("selected_slot_id"),
			)
			return sm.NewResult(sm.StateCreateAppointment).
				WithEvent("booking_confirmed", nil), nil

		case "reconfirm_no":
			// Reschedule: volver al menú principal de notificación
			if sess.GetContext("reschedule_appt_id") != "" {
				r := sm.NewResult(sm.StateNotifPending)
				date, hour, procedure := sess.GetContext("notif_appt_date"), sess.GetContext("notif_appt_time"), sess.GetContext("notif_cups_name")
				// La reprogramación desde «Citas programadas» no trae los datos de una notificación
				// (E2): salen de la cita que se reprogramaba y quedan para los pasos del aviso.
				if date == "" {
					if d, h, p, ok := rescheduledAppointmentFacts(sess); ok {
						date, hour, procedure = d, h, p
						r.WithContext("notif_appt_date", d).
							WithContext("notif_appt_time", h).
							WithContext("notif_cups_name", p)
					}
				}
				return r.WithButtons(
					fmt.Sprintf("Entendido, tu cita actual no será modificada.\n\n📅 *Fecha:* %s\n🕐 *Hora:* %s\n💊 *Procedimiento:* %s\n\n¿Qué deseas hacer?",
						date, hour, procedure),
					sm.Button{Text: "Confirmar cita", Payload: "confirm"},
					sm.Button{Text: "Reprogramar", Payload: "reschedule"},
					sm.Button{Text: "Cancelar cita", Payload: "cancel"},
				).
					WithClearCtx("selected_slot_id", "available_slots_json", "slots_after_date", "slots_seen_keys").
					WithEvent("reschedule_declined_at_reconfirm", nil), nil
			}
			// Cita nueva: volver al resumen con Confirmar/Elegir otro
			slot := findSelectedSlot(sess)
			if slot == nil {
				return sm.NewResult(sm.StateSearchSlots).
					WithText("Horario no encontrado. Buscando nuevos horarios...").
					WithClearCtx("selected_slot_id", "available_slots_json"), nil
			}
			summary := buildBookingSummary(sess, slot, addrMapper)
			return sm.NewResult(sm.StateConfirmBooking).
				WithButtons(
					summary,
					sm.Button{Text: "Confirmar cita", Payload: "booking_confirm"},
					sm.Button{Text: "Elegir otro horario", Payload: "booking_change"},
				), nil
		}

		return nil, fmt.Errorf("unreachable: selected=%s", selected)
	}
}

// CREATE_APPOINTMENT (automático) — crea la cita en la BD externa.
func createAppointmentHandler(apptSvc *services.AppointmentService, priceRepo repository.PriceRepository, entityRepo repository.EntityRepository, procRepo repository.ProcedureRepository, waitingListRepo WaitingListCreator, capacity videoCapacity) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		slog.Info(
			"create_appointment_handler_started",
			"session_id", sess.ID,
			"phone", utils.MaskPhone(sess.PhoneNumber),
			"selected_slot_id", sess.GetContext("selected_slot_id"),
			"available_slots_len", len(sess.GetContext("available_slots_json")),
		)
		slot := findSelectedSlot(sess)
		if slot == nil {
			preview := sess.GetContext("available_slots_json")
			if len(preview) > 200 {
				preview = preview[:200] + "..."
			}
			slog.Warn(
				"create_appointment_slot_not_found",
				"session_id", sess.ID,
				"selected_slot_id", sess.GetContext("selected_slot_id"),
				"available_slots_json_preview", preview,
			)
			return sm.NewResult(sm.StateBookingFailed).
				WithContext("booking_failure_reason", "slot_not_found"), nil
		}

		// CANDADO FINAL BLOQUEOS SANITAS (H146): backstop del gate de búsqueda — si algún camino
		// llegó aquí con un bloqueo bajo contrato SANITAS, se deriva a asesor, jamás se crea.
		if cup := sanitasBloqueoInCurrentGroup(sess); cup != "" {
			slog.Warn("bloqueo_sanitas_final_gate (un camino llegó a crear sin el gate de búsqueda)",
				"session_id", sess.ID, "cups_code", cup,
				"from_waiting_list", sess.GetContext("from_waiting_list"))
			return sanitasBloqueoEscalation(sess, cup, "create_appointment"), nil
		}

		// RED FINAL DE ESTUDIOS ESPECIALES: el único punto que graba. Un especial no permitido (casilla
		// apagada entre la búsqueda y la confirmación, o un camino sin la guarda de búsqueda) no se graba,
		// ni se toca la cita que se reprogramaba.
		if r := blockedSpecialResult(ctx, sess, procRepo, "create_appointment", changesExistingBooking(sess)); r != nil {
			return r, nil
		}

		// CANDADO FINAL MRC (H145): re-validar el tope contra el MES del slot elegido antes de
		// crear. Cubre los caminos que no pasaron por el filtro de búsqueda (lista de espera,
		// entradas directas) y el TOCTOU entre mostrar y confirmar. FAIL-CLOSED.
		// AL PACIENTE NO SE LE HABLA DE LÍMITES (regla de negocio): el bloqueo se enruta al
		// flujo estándar de no-disponibilidad (noSlotsHandler), que ya resuelve cada caso —
		// desde lista de espera → "sigues en espera"; reprogramación → "tu cita original sigue
		// vigente"; flujo normal → ofrece lista de espera. El motivo real queda SOLO en el log
		// WARN y en el flow_event para operación/auditoría.
		if group := mrcFinalGateBlocked(ctx, apptSvc, sess, slot.Date); group != "" {
			slog.Warn("mrc_final_gate_blocked (un camino llegó a crear sin filtro previo o el cupo se agotó en el interín)",
				"session_id", sess.ID, "group", group, "slot_date", slot.Date,
				"from_waiting_list", sess.GetContext("from_waiting_list"),
				"reschedule_appt_id", sess.GetContext("reschedule_appt_id"))
			observability.Emit(observability.TraceSession(sess.ID), "agendar", "mrc_limit_blocked",
				observability.EmitOpts{
					Phone: sess.PhoneNumber, Reason: group,
					Attrs: map[string]interface{}{"slot_date": slot.Date},
				})
			return sm.NewResult(sm.StateNoSlotsAvailable).
				WithEvent("mrc_limit_blocked", map[string]interface{}{"group": group, "slot_date": slot.Date}), nil
		}

		// Build observations
		isContrasted := sess.GetContext("is_contrasted") == "1"
		isSedated := sess.GetContext("is_sedated") == "1"
		observations := buildObservations(isContrasted, isSedated)

		entity := sess.GetContext("patient_entity")

		// Get current procedure group (already processed by grouper)
		proceduresJSON := sess.GetContext("procedures_json")
		var groups []services.CUPSGroup
		if err := json.Unmarshal([]byte(proceduresJSON), &groups); err != nil {
			// Defensive fallback: rebuild from individual context keys
			cupsCode := sess.GetContext("cups_code")
			cupsName := sess.GetContext("cups_name")
			espacios, _ := strconv.Atoi(sess.GetContext("espacios"))
			if espacios == 0 {
				espacios = 1
			}
			if cupsCode != "" {
				slog.Warn(
					"procedures_json_recovered_from_context",
					"session_id", sess.ID,
					"phone", utils.MaskPhone(msg.Phone),
					"cups_code", cupsCode,
					"original_error", err,
				)
				groups = []services.CUPSGroup{{
					ServiceType: "general",
					Cups:        []services.CUPSEntry{{Code: cupsCode, Name: cupsName, Quantity: 1}},
					Espacios:    espacios,
				}}
				// Re-persist so advanceToNextProcedure can find it
				recovered, _ := json.Marshal(groups)
				sess.SetContext("procedures_json", string(recovered))
			} else {
				slog.Error(
					"create_appointment_invalid_procedures_json",
					"session_id", sess.ID,
					"phone", utils.MaskPhone(msg.Phone),
					"error", err,
					"procedures_json_preview", truncate(proceduresJSON, 150),
				)
				return sm.NewResult(sm.StateBookingFailed).
					WithContext("booking_failure_reason", "error").
					WithEvent("appointment_create_error", map[string]interface{}{"error": "invalid procedures_json"}), nil
			}
		}

		currentIdx, _ := strconv.Atoi(sess.GetContext("current_procedure_idx"))
		if currentIdx >= len(groups) {
			return sm.NewResult(sm.StateBookingFailed).
				WithContext("booking_failure_reason", "error").
				WithEvent("appointment_create_error", map[string]interface{}{"error": "invalid procedure index"}), nil
		}

		currentGroup := groups[currentIdx]

		// Build map of original quantities from OCR (optional — absent in manual CUPS path)
		originalQuantities := make(map[string]int)
		if ocrJSON := sess.GetContext("ocr_cups_json"); ocrJSON != "" {
			var originalCups []services.CUPSEntry
			if err := json.Unmarshal([]byte(ocrJSON), &originalCups); err == nil {
				for _, cup := range originalCups {
					originalQuantities[cup.Code] = cup.Quantity
				}
				slog.Debug("OCR original CUPS before grouping", "original_cups", withoutReadAs(originalCups))
			}
		}

		// Build procedures list with ONLY CUPS from current group, but use original quantities
		var anyPricingFailed bool
		var videoCode, sleepCode string // el video o el estudio de sueño del grupo, si lo hay
		procedures := make([]domain.CreateProcedureInput, 0, len(currentGroup.Cups))
		for _, cupEntry := range currentGroup.Cups {
			// Un estudio de sueño se cotiza y se graba con su código base, una vez.
			if services.IsSleepStudy(cupEntry.Code) {
				cupEntry.Code = services.CatalogCode(cupEntry.Code)
				sleepCode = cupEntry.Code
			}
			// El Servicio del procedimiento ya NO se deriva aquí (era el ServiceID Antares, muerto):
			// el repo lo resuelve de forma canónica desde la tabla `servicios` (resolveProcServicio)
			// al insertar. Se deja en 0 (el repo lo ignora y recalcula).
			serviceID := 0

			// Get price from SOAT table based on the patient's CONTRACT manual.
			// GAP-3 (doc dudas §8): el manual debe salir del CONTRATO del paciente
			// (patient_contract, ya resuelto por régimen/municipio), NO de la entidad.
			// FindByCode con un código de contrato numérico devuelve el manual de ESE contrato;
			// con la entidad devolvía el del contrato principal (menor código) → cobraba tarifa
			// de Evento (manual 11) a pacientes MRC (contrato 5/6, manual 8). Fallback a la
			// entidad solo si no hay contrato en la sesión.
			priceLookupCode := entity
			if pc := effectiveContract(sess); pc != "" {
				priceLookupCode = pc
			}
			var unitValue float64
			var pricingFailed bool
			if priceRepo != nil && entityRepo != nil {
				entityData, entityErr := entityRepo.FindByCode(ctx, priceLookupCode)
				if entityErr != nil {
					pricingFailed = true
					slog.Warn(
						"entity_lookup_error_for_price",
						"entity_code", entity,
						"cup_code", cupEntry.Code,
						"error", entityErr,
					)
				} else if entityData == nil {
					pricingFailed = true
					slog.Warn(
						"entity_not_found_for_price",
						"entity_code", entity,
						"cup_code", cupEntry.Code,
					)
				} else {
					// Normalize price type: "1" -> "01"
					priceType := entityData.PriceType
					if len(priceType) == 1 {
						priceType = "0" + priceType
					}
					price, priceErr := priceRepo.FindPrice(ctx, cupEntry.Code, priceType)
					if priceErr != nil {
						pricingFailed = true
						slog.Warn(
							"price_lookup_error",
							"entity_code", entity,
							"price_type", priceType,
							"cup_code", cupEntry.Code,
							"error", priceErr,
						)
					} else if price == nil || *price <= 0 {
						// M6 (auditoría): precio 0 = SIN convenio, igual que nil (misma regla que
						// isCupCovered en el gate de cobertura). Antes solo se chequeaba nil, así que un
						// precio 0 pasaba el gate y persistía cpa.Valor=0 pese a no haber convenio real.
						pricingFailed = true
						slog.Warn(
							"price_not_found_or_zero",
							"entity_code", entity,
							"price_type", priceType,
							"cup_code", cupEntry.Code,
						)
					} else {
						unitValue = *price
					}
					slog.Debug(
						"price_resolved",
						"entity_code", entity,
						"price_lookup_code", priceLookupCode,
						"price_type", priceType,
						"cup_code", cupEntry.Code,
						"unit_value", unitValue,
						"pricing_failed", pricingFailed,
					)
				}
			}
			// Si priceRepo/entityRepo no están inyectados (solo en tests) NO se bloquea: en
			// producción siempre están presentes y "sin convenio" se decide por el lookup real
			// (price == nil / error de tarifa) de arriba, no por la ausencia de los repos.
			if pricingFailed {
				anyPricingFailed = true
			}

			// Use quantity from original OCR if available, otherwise from grouped data
			quantity := cupEntry.Quantity
			if origQty, found := originalQuantities[cupEntry.Code]; found && origQty > 0 {
				quantity = origQty
				slog.Debug(
					"Using original OCR quantity",
					"cup_code", cupEntry.Code,
					"grouped_quantity", cupEntry.Quantity,
					"original_quantity", origQty,
				)
			} else {
				slog.Debug(
					"Using grouped quantity (not found in OCR)",
					"cup_code", cupEntry.Code,
					"grouped_quantity", cupEntry.Quantity,
				)
			}
			if quantity == 0 {
				quantity = 1
			}

			// Un EEG se graba con su código base (la cita de un asesor con «-1» o «PED» que se reprograma,
			// también); el asunto sale de la fila base.
			cupCode := cupEntry.Code
			if services.IsEEG(cupCode) {
				cupCode = services.SpecialBase(cupCode)
			}
			// Un video se graba como 891901-N con cantidad 1: las horas van en el código.
			if services.IsVideo(cupCode) {
				videoCode, quantity = cupCode, 1
			}
			if sleepCode != "" {
				quantity = 1
			}
			procedures = append(procedures, domain.CreateProcedureInput{
				CupCode:   cupCode,
				Quantity:  quantity,
				UnitValue: unitValue,
				ServiceID: serviceID,
			})
		}

		// N-22: precio null = sin convenio (igual que precio 0). El precio sale de (CUP, manual del
		// CONTRATO del paciente) — el mismo que valida el gate de cobertura y el que se guarda en
		// cpa.Valor. Si no se resolvió una tarifa válida para algún CUP, NO se agenda (evita
		// persistir Valor=0): se usa EXACTAMENTE el mismo flujo/mensaje que el gate de cobertura
		// para precio 0 (ofrecer particular o agente), no un mensaje aparte.
		if anyPricingFailed {
			slog.Warn(
				"booking_blocked_no_price",
				"session_id", sess.ID,
				"cups_name", sess.GetContext("cups_name"),
				"entity", entity,
				"contract", sess.GetContext("patient_contract"),
			)
			if sleepCode != "" {
				return sleepNoCoverageEscalation(sess, sleepCode, "create_appointment"), nil
			}
			// Se detectó "sin convenio" AL AGENDAR (ya hay slot elegido). Se conserva ese horario: se
			// ofrece particular PARA EL MISMO slot (no se re-busca). coverage_from_booking lo indica.
			q := coverageBookingQuestion(coverageCupsName(sess), slot)
			return sm.NewResult(sm.StateCoverageNoConvenio).
				WithContext("coverage_from_booking", "1").
				WithButtons(q.Text, q.Buttons...).
				WithEvent("coverage_no_convenio", map[string]interface{}{"cup": sess.GetContext("cups_code"), "from_booking": true}), nil
		}

		// Parse date
		date, _ := time.Parse("2006-01-02", slot.Date)

		slog.Debug(
			"Creating appointment with CUPS from current group only",
			"procedures_count", len(procedures),
			"current_group_service", currentGroup.ServiceType,
			"current_group_cups", currentGroup.Cups,
		)

		doctorID := slot.DoctorSiesaCode
		if doctorID == "" {
			doctorID = slot.DoctorDoc // fallback: cédula si no hay código SIESA
		}

		// Resolve the SIESA subject (asunto) deterministically from the local CUPS catalog.
		// Sedation (patient-declared) overrides to asunto 17. This is the primary source for
		// citas.asunto; the repo only falls back to history if this is left at 0.
		subjectType := 0
		if procRepo != nil {
			for _, p := range procedures {
				a, aerr := procRepo.FindSubjectTypeForCups(ctx, services.CatalogCode(p.CupCode))
				if aerr != nil {
					slog.Warn("find_subject_for_cups_failed", "cup_code", p.CupCode, "error", aerr)
					continue
				}
				if a > 0 {
					subjectType = a
					break
				}
			}
		}
		if sess.GetContext("is_sedated") == "1" {
			subjectType = 17 // SOPORTE SEDACION
		}
		slog.Debug("appointment_subject_resolved", "subject_type", subjectType, "is_sedated", sess.GetContext("is_sedated") == "1")

		input := domain.CreateAppointmentInput{
			Date:         date,
			TimeSlot:     slot.TimeSlot,
			DoctorID:     doctorID,
			PatientID:    sess.GetContext("patient_id"),
			Entity:       entity,
			AgendaID:     slot.AgendaID,
			AgendaSede:   slot.AgendaSede,
			CreatedBy:    "0", // Bot-created
			Observations: observations,
			SubjectType:  subjectType,
			ContractCode: effectiveContract(sess),
			Procedures:   procedures,
		}

		// Pre-fetch old appointment BEFORE creating the new one.
		// FindBlockByAppointmentID ahora devuelve TODAS las citas del paciente ese día;
		// al reagendar solo debemos cancelar la cita que se reprograma (modelo 1 cita = N slots).
		rescheduleApptID := sess.GetContext("reschedule_appt_id")
		var oldBlockToCancel []domain.Appointment
		if rescheduleApptID != "" && sess.GetContext("reschedule_skip_cancel") != "1" {
			if oldAppt, _, ferr := apptSvc.FindBlockByAppointmentID(ctx, rescheduleApptID); ferr == nil && oldAppt != nil {
				oldBlockToCancel = []domain.Appointment{*oldAppt}
			}
		}

		espacios, _ := strconv.Atoi(sess.GetContext("espacios"))
		create := func() (string, error) { return apptSvc.CreateWithConsecutive(ctx, input, espacios) }
		var apptID string
		var err error
		switch {
		case videoCode != "":
			espacios = 1
			apptID, err = bookVideo(ctx, capacity, videoCode, date, rescheduleApptID, create)
		case sleepCode != "":
			espacios = 1
			beds, _ := capacity.(sleepCapacity)
			apptID, err = bookSleep(ctx, beds, sleepCode, date, rescheduleApptID, create)
		default:
			apptID, err = create()
		}
		if errors.Is(err, errCapacityUnknown) || errors.Is(err, domain.ErrVideoNotStorable) {
			code := videoCode + sleepCode // van solos en su cita: uno de los dos
			slog.Error("create_appointment_special_not_saved", "session_id", sess.ID, "cups_code", code, "error", err)
			return specialStudyEscalation(sess, code, "create_appointment", changesExistingBooking(sess)), nil
		}
		if err != nil {
			errMsg := err.Error()
			// Detect slot taken: error tipado del repo (domain.ErrSlotTaken cubre la colisión
			// PK_citas en el INSERT y el slot reclamado por otro en el UPDATE) O un fallo de
			// disponibilidad multi-slot ("slots_consecutivos_insuficientes": no caben N slots
			// contiguos libres). En todos, el paciente debe re-buscar horarios, no auto-cerrar.
			if errors.Is(err, domain.ErrSlotTaken) ||
				strings.Contains(errMsg, "slots_consecutivos_insuficientes") {
				slog.Warn(
					"create_appointment_slot_taken",
					"session_id", sess.ID,
					"phone", utils.MaskPhone(msg.Phone),
					"time_slot", slot.TimeSlot,
					"agenda_id", slot.AgendaID,
				)
				return sm.NewResult(sm.StateBookingFailed).
					WithContext("booking_failure_reason", "slot_taken"), nil
			}
			// Detect timeout — patient can retry
			reason := "error"
			if errors.Is(err, context.DeadlineExceeded) {
				reason = "timeout"
			}
			slog.Error(
				"create_appointment_create_failed",
				"session_id", sess.ID,
				"phone", utils.MaskPhone(msg.Phone),
				"patient_name", sess.GetContext("patient_name"),
				"time_slot", slot.TimeSlot,
				"agenda_id", slot.AgendaID,
				"error", err,
			)
			return sm.NewResult(sm.StateBookingFailed).
				WithContext("booking_failure_reason", reason).
				WithEvent("appointment_create_error", map[string]interface{}{"error": errMsg}), nil
		}
		slog.Info(
			"create_appointment_success",
			"session_id", sess.ID,
			"appointment_id", apptID,
			"time_slot", slot.TimeSlot,
		)

		// Cancel old appointment if this is a self-service reschedule (block pre-fetched above).
		// M2: la cita NUEVA ya se creó; si la cancelación de la VIEJA falla, el paciente quedaría con
		// dos citas (la vieja huérfana ocupando un bloque de cupos que se le niega a otros). Antes solo
		// se logueaba y se seguía a éxito. Ahora: reintento único (un error transitorio de la BD
		// compartida con SIESA suele pasar al reintentar) y, si persiste, alerta estructurada para que
		// ops cancele la vieja por el endpoint admin (no se disrumpe al paciente: su cita nueva es válida).
		if rescheduleApptID != "" && sess.GetContext("reschedule_skip_cancel") != "1" {
			if len(oldBlockToCancel) > 0 {
				cancelErr := apptSvc.CancelBlock(ctx, oldBlockToCancel, "reprogramada por paciente via bot", "whatsapp_bot", "")
				if cancelErr != nil {
					slog.Warn("reschedule: cancel old block failed, retrying", "old_appt_id", rescheduleApptID, "error", cancelErr)
					cancelErr = apptSvc.CancelBlock(ctx, oldBlockToCancel, "reprogramada por paciente via bot", "whatsapp_bot", "")
				}
				if cancelErr != nil {
					slog.Error("reschedule: old appointment NOT cancelled — orphan duplicate needs manual cancel",
						"error", cancelErr, "phone", utils.MaskPhone(msg.Phone),
						"old_appt_id", rescheduleApptID, "new_appt_id", apptID)
					observability.Emit(observability.TraceSession(sess.ID), "agendar", "reschedule_orphan",
						observability.EmitOpts{
							Phone:   sess.PhoneNumber,
							Reason:  "cancel_old_failed",
							RefType: "cita",
							RefID:   rescheduleApptID, // la cita VIEJA que quedó sin cancelar
						})
				} else {
					slog.Info("reschedule: old appointment cancelled",
						"old_appt_id", rescheduleApptID,
						"new_appt_id", apptID,
						"block_size", len(oldBlockToCancel))
				}
			} else {
				slog.Warn("reschedule: old block not found", "old_appt_id", rescheduleApptID)
			}
		}

		result := sm.NewResult(sm.StateBookingSuccess).
			WithContext("created_appointment_id", apptID).
			WithEvent("appointment_created", map[string]interface{}{
				"appointment_id":  apptID,
				"cups_codes":      len(procedures),
				"cups_code":       sess.GetContext("cups_code"),
				"cups_name":       sess.GetContext("cups_name"),
				"service_type":    currentGroup.ServiceType,
				"date":            slot.Date,
				"time":            slot.TimeDisplay,
				"doctor":          slot.DoctorName,
				"espacios":        espacios,
				"reschedule_from": rescheduleApptID,
			})

		// Atributos para poder auditar el tope MRC desde flow_events SIN cruzar con SIESA: el mes
		// al que fue la cita y los grupos MRC que consume. Antes solo iba el RefID, así que no se
		// podía saber qué agendamientos cayeron en un grupo/mes pasado de tope.
		bookAttrs := map[string]interface{}{"date": slot.Date}
		if groups := mrcGroupNames(currentMRCDemands(sess, sess.GetContext("cups_code"))); len(groups) > 0 {
			bookAttrs["mrc_groups"] = strings.Join(groups, ",")
		}
		observability.Emit(observability.TraceSession(sess.ID), "agendar", "booking_success",
			observability.EmitOpts{Phone: sess.PhoneNumber, RefID: apptID, Attrs: bookAttrs})

		if wlID := sess.GetContext("waiting_list_entry_id"); wlID != "" {
			result.WithEvent("waiting_list_booking_success", map[string]interface{}{
				"waiting_list_id": wlID,
				"appointment_id":  apptID,
			})
			// Marcar la entrada como 'scheduled' CON la cita creada (vínculo permanente del KPI de
			// recuperación de cupos; flow_events se purga a 45 días). Best-effort.
			if err := waitingListRepo.MarkScheduled(ctx, wlID, apptID); err != nil {
				slog.Warn("waiting list mark scheduled failed", "wl_id", wlID, "appt_id", apptID, "error", err)
			}
			// Cierra el recorrido de lista de espera en su propia traza (pivote por ref cita_id).
			// Reason = origen de la notificación (slot_release | daily_check): entra al rollup diario
			// y permite al dashboard separar la efectividad de cada mecanismo tras la purga de crudos.
			observability.Emit(observability.TraceWaitingList(wlID), "lista_espera", "booked",
				observability.EmitOpts{
					Phone:  sess.PhoneNumber,
					RefID:  apptID,
					Reason: sess.GetContext("waiting_list_trigger"),
				})
		}

		return result, nil
	}
}

// BOOKING_SUCCESS (automático) — cita creada exitosamente.
func bookingSuccessHandler(addrMapper *services.AddressMapper) sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		slot := findSelectedSlot(sess)
		cupsName := sess.GetContext("cups_name")

		var doctorName, dateDisplay, timeDisplay, address string
		if slot != nil {
			doctorName = slot.DoctorName
			timeDisplay = slot.TimeDisplay
			address = slot.ClinicAddress
			if dt, err := time.Parse("2006-01-02", slot.Date); err == nil {
				dateDisplay = utils.FormatFriendlyDate(dt)
			} else {
				dateDisplay = slot.Date
			}
		}

		header := "*Cita agendada exitosamente*"
		if sess.GetContext("reschedule_appt_id") != "" {
			header = "*Tu cita ha sido reprogramada exitosamente*"
		}

		successMsg := fmt.Sprintf("%s\n\n"+
			"Procedimiento: %s\n"+
			"Doctor: Dr. %s\n"+
			"Fecha: %s\n"+
			"Hora: %s",
			header, cupsName, doctorName, dateDisplay, timeDisplay)

		if address != "" {
			if addrMapper != nil {
				successMsg += "\n" + addrMapper.FormatAddress(address, sess.GetContext("cups_maps_url"))
			} else {
				successMsg += fmt.Sprintf("\nDirección: %s", address)
			}
		}

		// Preparation instructions
		if prep := sess.GetContext("cups_preparation"); prep != "" {
			successMsg += fmt.Sprintf("\n\n📋 *Preparación:*\n%s", prep)
		}
		if videoURL := sess.GetContext("cups_video_url"); videoURL != "" {
			successMsg += fmt.Sprintf("\n\n🎥 *Video de preparación:*\n%s", videoURL)
		}
		if audioURL := sess.GetContext("cups_audio_url"); audioURL != "" {
			successMsg += fmt.Sprintf("\n\n🎵 *Audio:*\n%s", audioURL)
		}

		successMsg += "\n\nRecuerda presentarte 30 minutos antes para realizar el proceso de facturación, con tu documento y orden médica."

		// Check multi-procedure flow
		if next := advanceToNextProcedure(sess); next != nil {
			next.Messages = append([]sm.OutboundMessage{&sm.TextMessage{Text: successMsg}}, next.Messages...)
			return next.WithEvent("booking_success", map[string]interface{}{
				"appointment_id": sess.GetContext("created_appointment_id"),
				"cups_code":      sess.GetContext("cups_code"),
				"next_procedure": true,
			}), nil
		}

		// No more procedures → auto-close
		return buildAutoCloseResult(successMsg).
			WithEvent("booking_success", map[string]interface{}{
				"appointment_id": sess.GetContext("created_appointment_id"),
				"cups_code":      sess.GetContext("cups_code"),
				"next_procedure": false,
			}), nil
	}
}

// BOOKING_FAILED (automático) — error al crear cita.
func bookingFailedHandler() sm.StateHandler {
	return func(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		reason := sess.GetContext("booking_failure_reason")

		switch reason {
		case "slot_taken":
			return sm.NewResult(sm.StateSearchSlots).
				WithText("Ese horario ya no está disponible. Te muestro los horarios actualizados...").
				WithClearCtx("selected_slot_id", "available_slots_json").
				WithEvent("slot_taken", nil), nil

		case "timeout":
			return sm.NewResult(sm.StateSearchSlots).
				WithText("Tardó demasiado crear la cita. Buscando horarios nuevamente...").
				WithClearCtx("selected_slot_id", "available_slots_json").
				WithEvent("booking_timeout", nil), nil

		default:
			observability.Emit(observability.TraceSession(sess.ID), "agendar", "booking_failed",
				observability.EmitOpts{Phone: sess.PhoneNumber, Reason: reason})
			return buildAutoCloseResult("Ocurrió un error al crear la cita. Por favor intenta más tarde.").
				WithEvent("booking_failed", map[string]interface{}{"reason": reason}), nil
		}
	}
}

// --- Helpers ---

// slotKey identifica un slot de forma ÚNICA (services.SlotKey): agenda + médico + hora.
func slotKey(s *services.AvailableSlot) string {
	return services.SlotKey(s)
}

// findSelectedSlot retrieves the selected slot from session context.
func findSelectedSlot(sess *session.Session) *services.AvailableSlot {
	selectedSlotID := sess.GetContext("selected_slot_id")
	var slots []services.AvailableSlot
	json.Unmarshal([]byte(sess.GetContext("available_slots_json")), &slots)

	for i := range slots {
		if slotKey(&slots[i]) == selectedSlotID {
			return &slots[i]
		}
	}
	return nil
}

// buildBookingSummary creates the booking confirmation text.
func buildBookingSummary(sess *session.Session, slot *services.AvailableSlot, addrMapper *services.AddressMapper) string {
	dateDisplay := slot.Date
	if dt, err := time.Parse("2006-01-02", slot.Date); err == nil {
		dateDisplay = utils.FormatFriendlyDate(dt)
	}

	// El resumen PREVIO deja claro que la cita está PENDIENTE y NO muestra dirección/mapa ni
	// preparación: eso aparece en booking_success (cuando la cita YA quedó). Mostrarlo aquí hacía
	// que el resumen pareciera una cita hecha y el paciente no tocaba "Confirmar cita" → quedaba sin
	// agendar (≈5,5% de quienes elegían horario). addrMapper se conserva en la firma por compatibilidad.
	_ = addrMapper
	summary := fmt.Sprintf("⚠️ *Tu cita AÚN NO está agendada*\n\n"+
		"Revisa los datos y toca *Confirmar cita* para reservarla:\n\n"+
		"🔹 Procedimiento: %s\n"+
		"🔹 Doctor: Dr. %s\n"+
		"🔹 Fecha: %s\n"+
		"🔹 Hora: %s\n\n"+
		"❗ Si no tocas *Confirmar cita*, el horario NO queda reservado.",
		sess.GetContext("cups_name"),
		slot.DoctorName,
		dateDisplay,
		slot.TimeDisplay)

	return summary
}

// buildObservations creates the observations string for the appointment.
func buildObservations(isContrasted, isSedated bool) string {
	var parts []string
	if isContrasted {
		parts = append(parts, "Contrastada")
	}
	if isSedated {
		parts = append(parts, "Bajo Sedación")
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, ", ")
}
