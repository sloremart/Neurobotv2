package notifications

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

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// Origen de una notificación de lista de espera (KPI recuperación de cupos cancelados). Viaja como
// `reason` en lista_espera/notified y booked (entra al rollup diario → sobrevive la purga de crudos)
// y como WLTrigger en el pending → contexto de sesión.
const (
	WLTriggerDailyCheck  = "daily_check"  // tarea diaria 06:00 (y chequeos manuales por CUP)
	WLTriggerSlotRelease = "slot_release" // disparo en tiempo real al liberarse un slot por cancelación
)

// CheckWaitingListForCups empareja la oferta de cupos disponibles para un CUP contra la demanda de
// la lista de espera, en orden FIFO. Para cada entrada en espera: si su Espacios cabe en la
// capacidad restante y hay un bloque contiguo disponible (con sus restricciones — contraste,
// sedación, médico preferido, tope MRC), la reclama (claim-then-send, N-33) y la notifica; si no
// cabe, salta a la siguiente (FIFO con skip). No hay sobre-cupo: se descuenta la capacidad por cada
// notificado. Devuelve cuántos pacientes notificó. Usada en tiempo real (al liberarse un cupo) y por
// la tarea diaria.
func (m *NotificationManager) CheckWaitingListForCups(ctx context.Context, cupsCode string) int {
	n, _ := m.CheckWaitingListForCupsInRun(ctx, cupsCode)
	return n
}

// CheckWaitingListForCupsInRun es CheckWaitingListForCups para quien recorre varios CUPS en una
// corrida: además devuelve el error de CONFIGURACIÓN de Néctar (bird.IsProactiveConfigError) en el
// que se detuvo, para que la corrida no siga con el próximo CUP (otra apertura que no puede entregar).
// nil en cualquier otro caso.
//
// Recibe una corrida de services.WaitingRuns: un CUPS, o los videos en espera de cualquier duración, o los dos
// estudios de sueño, que se reparten los mismos equipos o camas en una sola fila FIFO.
func (m *NotificationManager) CheckWaitingListForCupsInRun(ctx context.Context, run ...string) (int, error) {
	if len(run) == 0 || m.wlChecker == nil || m.slotSearcher == nil || m.apptChecker == nil {
		return 0, nil
	}
	if m.cfg == nil || m.cfg.BirdTemplateWaitingListProjectID == "" {
		return 0, nil
	}

	cupsCode := strings.Join(run, ",") // para el log
	remaining, err := m.runCapacity(ctx, run[0])
	if err != nil {
		slog.Error("wl_check: capacity query", "cups_code", cupsCode, "error", err)
		return 0, nil
	}
	if remaining.units == 0 {
		slog.Info("wl_check: no slots available", "cups_code", cupsCode)
		return 0, nil
	}

	// Se traen MÁS entradas que la capacidad: con FIFO-con-skip, algunas no caben (requieren más
	// slots que los disponibles) y hay que mirar más abajo en la fila para encontrar las que sí.
	// El loop corta al agotar la capacidad.
	var entries []domain.WaitingListEntry
	if len(run) == 1 {
		entries, err = m.wlChecker.GetWaitingByCups(ctx, run[0], 200)
	} else {
		entries, err = m.wlChecker.GetWaitingByCupsIn(ctx, run, 200)
	}
	if err != nil {
		slog.Error("wl_check: get waiting entries", "cups_code", cupsCode, "error", err)
		return 0, nil
	}

	notified, configErr := m.notifyWaitingEntries(ctx, entries, remaining, WLTriggerDailyCheck)
	if notified > 0 {
		slog.Info("wl_check: notifications sent", "cups_code", cupsCode, "notified", notified)
	}
	return notified, configErr
}

// runCapacity es la capacidad de una corrida, medida con su primer CUPS: el total de slots-unidad libres (cota para
// no sobre-notificar).
func (m *NotificationManager) runCapacity(ctx context.Context, cupsCode string) (waitingCapacity, error) {
	if services.IsSleepStudy(cupsCode) {
		return m.sleepCapacity(ctx), nil
	}
	video := services.IsVideo(cupsCode)
	if video {
		cupsCode = videoRepresentative() // la corrida puede empezar por uno que el bot no agenda
	}
	slots, err := m.slotSearcher.GetAvailableSlots(ctx, services.SlotQuery{CupsCode: cupsCode, Espacios: 1, MaxSlots: 500})
	if err != nil {
		return waitingCapacity{}, err
	}
	return m.slotCapacity(ctx, slots, video), nil
}

// CheckWaitingListForSlot empareja un SLOT liberado (médico + agenda) contra la lista de espera. Un
// slot no pertenece a un CUP sino a (médico + asuntos de su agenda): puede llenarlo cualquier CUP que
// el médico realice (cups_medico) cuyo asunto atienda esa agenda. Trae TODOS esos candidatos en FIFO
// y corre la misma validación por-entrada que el matching por CUP. Devuelve cuántos notificó. Se llama
// al liberarse un slot (cancelación). Requiere las deps de matching por slot (agenda/cups resolvers).
func (m *NotificationManager) CheckWaitingListForSlot(ctx context.Context, codMedi, agendaID int) int {
	if m.wlChecker == nil || m.slotSearcher == nil || m.apptChecker == nil {
		return 0
	}
	if m.agendaResolver == nil || m.cupsResolver == nil {
		return 0
	}
	if m.cfg == nil || m.cfg.BirdTemplateWaitingListProjectID == "" {
		return 0
	}

	asuntos, err := m.agendaResolver.GetAsuntosByAgenda(ctx, agendaID)
	if err != nil {
		slog.Error("wl_slot: get asuntos by agenda", "agenda_id", agendaID, "error", err)
		return 0
	}
	if len(asuntos) == 0 {
		slog.Info("wl_slot: agenda sin asuntos", "agenda_id", agendaID)
		return 0
	}

	// Conjunto elegible = CUPS del médico en esos asuntos, resuelto por asunto. El EEG y el video comparten
	// médico y asunto pero no la franja ni los equipos, así que cada familia corre con su propia capacidad: medida
	// con un solo CUPS, un video sin cupos dejaba sin aviso al EEG. Todo lo demás va junto, con un CUPS
	// representativo por asunto para acotar la capacidad con pocas consultas. Los dos estudios de sueño también van
	// juntos, por las mismas camas.
	var eeg, video, sleep, rest waitingFamily
	for _, a := range asuntos {
		cs, cerr := m.cupsResolver.FindCupsForDoctorAndAsuntos(ctx, codMedi, []int{a})
		if cerr != nil {
			slog.Error("wl_slot: eligible cups", "cod_medi", codMedi, "asunto", a, "error", cerr)
			continue
		}
		restRep := ""
		for _, c := range cs {
			switch {
			case services.IsEEG(c):
				eeg.eligible, eeg.reps = append(eeg.eligible, c), append(eeg.reps, c)
			case services.IsVideo(c):
				// El catálogo trae la fila base; los que esperan llevan sus horas en el código.
				if !video.video {
					video.video, video.reps = true, []string{videoRepresentative()}
					for _, h := range services.BookableVideoHours() {
						video.eligible = append(video.eligible, services.VideoCode(h))
					}
				}
			case services.IsSleepStudy(c):
				if !sleep.sleep {
					sleep.sleep, sleep.eligible = true, services.SleepStudyCodes()
				}
				if !slices.Contains(sleep.eligible, c) {
					sleep.eligible = append(sleep.eligible, c)
				}
			default:
				rest.eligible = append(rest.eligible, c)
				if restRep == "" {
					restRep = c
					rest.reps = append(rest.reps, c)
				}
			}
		}
	}
	if len(eeg.eligible)+len(video.eligible)+len(sleep.eligible)+len(rest.eligible) == 0 {
		slog.Info("wl_slot: sin cups elegibles", "cod_medi", codMedi, "asuntos", asuntos)
		return 0
	}

	notified := 0
	checked := false
	for _, f := range []waitingFamily{eeg, video, sleep, rest} {
		if len(f.eligible) == 0 {
			continue
		}
		entries, err := m.wlChecker.GetWaitingByCupsIn(ctx, f.eligible, 200)
		if err != nil {
			slog.Error("wl_slot: get waiting by cups", "cod_medi", codMedi, "error", err)
			continue
		}
		remaining := m.freeSlotCapacity(ctx, codMedi, f)
		if remaining.units == 0 {
			slog.Info("wl_slot: sin capacidad libre", "cod_medi", codMedi, "agenda_id", agendaID, "cups", f.reps)
			continue
		}
		checked = true
		n, configErr := m.notifyWaitingEntries(ctx, entries, remaining, WLTriggerSlotRelease)
		notified += n
		if n > 0 {
			slog.Info("wl_slot: notifications sent",
				"cod_medi", codMedi, "agenda_id", agendaID, "eligible_cups", len(f.eligible), "notified", n)
		}
		if configErr != nil {
			// Configuración de Néctar: la familia siguiente fallaría igual. El error ya quedó registrado.
			break
		}
	}
	if !checked {
		return 0
	}
	// KPI recuperación de cupos: registrar el disparo por liberación (incluye los que notificaron 0,
	// p.ej. lista vacía) para tener el denominador "liberaciones que dispararon chequeo". Terminal
	// de un solo evento (outcome info): no deja trazas "estancadas" en la auditoría.
	observability.Emit(fmt.Sprintf("slotrel:%d:%d:%d", codMedi, agendaID, time.Now().UnixMilli()),
		"lista_espera", "slot_released", observability.EmitOpts{
			Attrs: map[string]interface{}{"cod_medi": codMedi, "agenda_id": agendaID, "notified": notified},
		})
	return notified
}

// waitingFamily son los CUPS en espera que se reparten una misma capacidad y los CUPS con los que se mide.
type waitingFamily struct {
	eligible, reps []string
	video, sleep   bool // sueño no usa reps: sus camas se cuentan por noche (SleepFreeUnits)
}

// waitingCapacity es lo que queda por ofrecer en una corrida: cupos (camas, en sueño), cuántos de ellos con equipo de
// CPAP, que solo cuenta para quien espera uno, y en video los lugares de cada día.
type waitingCapacity struct {
	units, cpap int
	videos      *services.VideoPlaces // nil si la corrida no es de video
}

// use descuenta lo que ocupa una entrada avisada.
func (c *waitingCapacity) use(e domain.WaitingListEntry) {
	if c.videos != nil {
		c.videos.Take(services.VideoCodeHours(e.CupsCode))
		c.units = c.videos.Units()
		return
	}
	c.units -= e.Espacios
	if services.IsCPAP(e.CupsCode) {
		c.cpap--
	}
}

// videoRepresentative es el código con el que se mide la capacidad de video: cualquiera de los que agenda el
// bot sirve, porque todos usan los mismos cupos; el código a secas no tiene ninguno.
func videoRepresentative() string {
	return services.VideoCode(services.BookableVideoHours()[0])
}

// sleepCapacity es cuántos avisos aguantan las noches de sueño. Sin poder contarlas, ninguno.
func (m *NotificationManager) sleepCapacity(ctx context.Context) waitingCapacity {
	beds, cpap, err := m.slotSearcher.SleepFreeUnits(ctx)
	if err != nil {
		slog.Error("wl_check: sleep capacity", "error", err)
		return waitingCapacity{}
	}
	return waitingCapacity{units: beds, cpap: cpap}
}

// slotCapacity es cuántos avisos aguantan esos cupos: uno por cupo y, si son de video, sin pasar de los equipos (y
// las camas, los de 24 horas). Sin poder contarlos, ninguno.
func (m *NotificationManager) slotCapacity(ctx context.Context, slots []services.AvailableSlot, video bool) waitingCapacity {
	if !video {
		return waitingCapacity{units: len(slots)}
	}
	places, err := m.slotSearcher.VideoPlaces(ctx, slots)
	if err != nil {
		slog.Error("wl_check: video capacity", "error", err)
		return waitingCapacity{}
	}
	return waitingCapacity{units: places.Units(), videos: places}
}

// freeSlotCapacity cuenta los slots-unidad libres del médico codMedi a través de los CUPS
// representativos de la familia, deduplicando por (agenda, día, hora). Es la cota para no
// sobre-notificar; reutiliza GetAvailableSlots (sin query nueva). Bounded por el nº de asuntos.
func (m *NotificationManager) freeSlotCapacity(ctx context.Context, codMedi int, f waitingFamily) waitingCapacity {
	if f.sleep {
		return m.sleepCapacity(ctx)
	}
	codStr := strconv.Itoa(codMedi)
	seen := make(map[string]bool)
	var free []services.AvailableSlot
	for _, cup := range f.reps {
		slots, err := m.slotSearcher.GetAvailableSlots(ctx, services.SlotQuery{CupsCode: cup, Espacios: 1, MaxSlots: 500})
		if err != nil {
			continue
		}
		for _, s := range slots {
			key := strconv.Itoa(s.AgendaID) + "|" + s.Date + "|" + s.TimeSlot
			if s.DoctorSiesaCode != codStr || seen[key] {
				continue
			}
			seen[key] = true
			free = append(free, s)
		}
	}
	return m.slotCapacity(ctx, free, f.video)
}

// entryQueryKey identifica una consulta de slots por los campos de la entrada que la determinan
// (ver entrySlotQuery: CupsCode, edad, contraste, sedación, espacios, médico preferido, grupo de
// CUPS y — vía MonthFilter — el contrato MRC). Dos entradas con la misma clave producen la MISMA
// consulta, así que dentro de una corrida pueden compartir resultado.
func entryQueryKey(e domain.WaitingListEntry) string {
	return e.CupsCode + "|" + strconv.Itoa(e.PatientAge) + "|" +
		strconv.FormatBool(e.IsContrasted) + "|" + strconv.FormatBool(e.IsSedated) + "|" +
		strconv.Itoa(e.Espacios) + "|" + e.PreferredDoctorDoc + "|" + e.ContractCode + "|" +
		e.ProceduresJSON + "|" + strconv.Itoa(entrySlotLimit(e))
}

// entrySlotLimit es cuántos slots pide la consulta de una entrada: basta uno para saber si hay
// bloque, pero con horarios excluidos (migración 052) hay que pedir uno más que los excluidos:
// la búsqueda devuelve los más próximos, que suelen ser justo los descartados, y con uno solo la
// entrada quedaría callada aunque encajen otros.
func entrySlotLimit(e domain.WaitingListEntry) int {
	return len(e.ExcludedSlots) + 1
}

// notifyWaitingEntries recorre entradas en FIFO y notifica a las que caben en la capacidad y tienen un
// bloque contiguo válido (con sus restricciones), en claim-then-send. Descuenta capacidad por notificado
// (FIFO con skip). Cada entrada se auto-describe por su CupsCode, así que sirve tanto al matching por
// CUP como al matching por SLOT. Devuelve cuántas notificó y, si se detuvo por un error de
// CONFIGURACIÓN de Néctar (bird.IsProactiveConfigError), ese error: la entrada vuelve a 'waiting',
// queda UN solo error en el log y no se intenta ninguna otra (fallarían igual, sin entregar).
//
// Auditoría queries P2: hasta 200 entradas por corrida y muchas comparten CUP y restricciones →
// las consultas idénticas (slots y cita-futura) se MEMOIZAN dentro de la corrida. Es seguro:
// notificar no reserva cupos, así que el resultado de la misma consulta no cambia entre entradas.
func (m *NotificationManager) notifyWaitingEntries(ctx context.Context, entries []domain.WaitingListEntry, remaining waitingCapacity, trigger string) (int, error) {
	notified := 0
	slotMemo := make(map[string][]services.AvailableSlot)
	futureMemo := make(map[string]bool)
	for i, entry := range entries {
		if remaining.units < 1 {
			break
		}
		trace := observability.TraceWaitingList(entry.ID)
		// Desde aquí la entrada (copia local) lleva el teléfono al que se le ofrece el cupo: el de
		// siempre, o el de SIESA si nació en Néctar. El whitelist y el envío van sobre ese E.164.
		phone, ok := m.waitingListPhone(ctx, entry)
		if !ok {
			continue
		}
		entry.PhoneNumber = phone
		if !m.cfg.IsPhoneWhitelisted(entry.PhoneNumber) {
			continue
		}
		// BLOQUEOS SANITAS (H146): el bot JAMÁS agenda bloqueos a contratos SANITAS — los gates de
		// búsqueda/creación lo cortarían de todas formas, así que OFRECER esta entrada sería pagar
		// un template condenado (principio de costo: ni un envío que no puede terminar en cita).
		// La entrada queda 'waiting' para gestión del agente; solo se emite el skip medible.
		if services.IsSanitasContract(entry.ContractCode) && entryHasBloqueo(entry) {
			observability.Emit(trace, "lista_espera", "skipped",
				observability.EmitOpts{Phone: entry.PhoneNumber, Reason: "bloqueo_sanitas"})
			continue
		}
		// DOBLE VALIDACIÓN DE CONVENIO (pedido del dueño, 2026-11-30): el flujo no inscribe a quien no
		// tiene convenio, pero una entrada pudo quedar así (el convenio cambió, o el chequeo del flujo
		// falló y siguió). Sin convenio no se avisa NUNCA: la entrada se cierra. Si el chequeo falla,
		// esta corrida no la avisa (no se paga un envío dudoso) y sigue en espera.
		if !m.entryCovered(ctx, entry, trace) {
			continue
		}
		if services.IsSleepStudy(entry.CupsCode) || services.IsVideo(entry.CupsCode) {
			entry.Espacios = 1 // una cama o un video es un cupo, aunque la cita que se canceló ocupara varios
		}
		// Igual con el video de 24 horas que ya no cabe: el siguiente puede ser uno corto.
		if remaining.videos != nil && !remaining.videos.Fits(services.VideoCodeHours(entry.CupsCode)) {
			observability.Emit(trace, "lista_espera", "skipped",
				observability.EmitOpts{Phone: entry.PhoneNumber, Reason: "no_video_day"})
			continue
		}
		// Sin CPAP libre, quien lo espera sigue en la fila y se mira al siguiente, que puede necesitar solo la cama.
		if services.IsCPAP(entry.CupsCode) && remaining.cpap < 1 {
			observability.Emit(trace, "lista_espera", "skipped",
				observability.EmitOpts{Phone: entry.PhoneNumber, Reason: "no_cpap"})
			continue
		}
		// FIFO con skip: si no cabe en la capacidad restante, intentar el siguiente (más chico).
		if entry.Espacios > remaining.units {
			observability.Emit(trace, "lista_espera", "skipped", observability.EmitOpts{
				Phone: entry.PhoneNumber, Reason: "too_big",
				Attrs: map[string]interface{}{"espacios": entry.Espacios, "remaining": remaining.units},
			})
			continue
		}
		// Ya tiene cita para este CUP → no notificar.
		futureKey := entry.PatientID + "|" + entry.CupsCode
		hasFuture, seen := futureMemo[futureKey]
		if !seen {
			var herr error
			hasFuture, herr = m.apptChecker.HasFutureForCup(ctx, entry.PatientID, entry.CupsCode)
			if herr != nil {
				slog.Error("wl_check: has future check", "patient_id", entry.PatientID, "error", herr)
				continue
			}
			futureMemo[futureKey] = hasFuture
		}
		if hasFuture {
			if uerr := m.wlChecker.UpdateStatus(ctx, entry.ID, "duplicate_found"); uerr != nil {
				slog.Warn("wl_check: update duplicate status", "entry_id", entry.ID, "error", uerr)
			}
			slog.Info("wl_check: duplicate found", "entry_id", entry.ID, "cups_code", entry.CupsCode)
			observability.Emit(trace, "lista_espera", "duplicate_found",
				observability.EmitOpts{Phone: entry.PhoneNumber})
			continue
		}
		// ¿Existe un bloque contiguo del tamaño que requiere ESTA entrada, con sus restricciones?
		slotKey := entryQueryKey(entry)
		slots, seen := slotMemo[slotKey]
		if !seen {
			var serr error
			slots, serr = m.slotSearcher.GetAvailableSlots(ctx, m.entrySlotQuery(ctx, entry))
			if serr != nil {
				slog.Error("wl_check: get available slots", "cups_code", entry.CupsCode, "entry_id", entry.ID, "error", serr)
				continue
			}
			slotMemo[slotKey] = slots
		}
		if len(slots) == 0 {
			observability.Emit(trace, "lista_espera", "skipped",
				observability.EmitOpts{Phone: entry.PhoneNumber, Reason: "no_block"})
			continue // no hay bloque contiguo para esta entrada → siguiente (FIFO con skip)
		}
		// Inscripción desde «Ninguno me sirve» (migración 052): los horarios que el paciente ya vio
		// y descartó no cuentan; solo se avisa por OTRO horario. Si solo encajan esos, la entrada
		// sigue en espera sin envío. (La capacidad de la corrida sí los cuenta: es solo una cota.)
		if len(entry.ExcludedSlots) > 0 && len(withoutExcludedSlots(entry.CupsCode, slots, entry.ExcludedSlots)) == 0 {
			observability.Emit(trace, "lista_espera", "skipped",
				observability.EmitOpts{Phone: entry.PhoneNumber, Reason: "only_excluded_slots"})
			continue
		}
		observability.Emit(trace, "lista_espera", "slot_match", observability.EmitOpts{
			Phone: entry.PhoneNumber,
			Attrs: map[string]interface{}{"espacios": entry.Espacios, "remaining": remaining.units},
		})
		// Claim-then-send: reclamar SOLO si sigue en 'waiting' (evita doble notificación, N-33).
		claimed, cerr := m.wlChecker.MarkNotified(ctx, entry.ID)
		if cerr != nil {
			slog.Error("wl_check: claim entry", "entry_id", entry.ID, "error", cerr)
			continue
		}
		if !claimed {
			observability.Emit(trace, "lista_espera", "claim_lost",
				observability.EmitOpts{Phone: entry.PhoneNumber})
			continue // otra corrida concurrente ya la reclamó
		}
		// Enviar; si falla TRANSITORIO se revierte a 'waiting' (el siguiente ciclo reintenta).
		// Un fallo PERMANENTE (4xx de Bird / identificador no contactable) queda 'unreachable':
		// devolverlo a 'waiting' sería pagar un envío condenado en cada ciclo, para siempre.
		// En Néctar, tres clases de error envuelven ErrPermanentSend sin ser «no contactable»:
		//   - el paciente conversando con un agente es pasajero: vuelve a 'waiting' y el próximo
		//     ciclo la ofrece de nuevo;
		//   - un error de CONFIGURACIÓN de la cuenta (clave, plantilla, canal; sin canal de apertura
		//     incluido) falla igual con todos: la entrada vuelve a 'waiting' y la corrida se DETIENE;
		//   - la apertura EN DUDA (la oferta pudo salir) deja la entrada 'notified', sin tocarla:
		//     la resuelve ExpireStaleNotified como a cualquier oferta sin respuesta. Su capacidad se
		//     descuenta igual, por si el paciente la recibió.
		if err := m.sendWaitingNotification(ctx, entry, trigger); err != nil {
			if errors.Is(err, nectar.ErrOpenInDoubt) {
				remaining.use(entry)
				continue
			}
			status := "waiting"
			configErr := bird.IsProactiveConfigError(err)
			switch {
			case errors.Is(err, bird.ErrConversationWithAgent), configErr:
			case bird.IsPermanentSendError(err) || errors.Is(err, ErrSuppressedNoWhatsApp):
				status = "unreachable"
				slog.Warn("wl_check: entrada no contactable (fallo permanente, sin reintentos)",
					"entry_id", entry.ID, "phone", utils.MaskPhone(entry.PhoneNumber), "error", err)
			}
			if uerr := m.wlChecker.UpdateStatus(ctx, entry.ID, status); uerr != nil {
				slog.Warn("wl_check: update status tras fallo de envio", "entry_id", entry.ID, "status", status, "error", uerr)
			}
			if configErr {
				bird.ReportProactiveConfigStop(ctx, m.urgent, "waiting_list", err, len(entries)-i)
				return notified, err
			}
			continue
		}
		remaining.use(entry)
		notified++
	}
	return notified, nil
}

// withoutExcludedSlots devuelve los slots cuya clave (services.SlotKey) no está entre los
// excluidos de la entrada; en un estudio de sueño, los de otra noche (services.SlotExcluder). Devuelve un slice nuevo: el de entrada puede estar memoizado y lo
// comparten otras entradas de la corrida.
func withoutExcludedSlots(cupsCode string, slots []services.AvailableSlot, excluded []string) []services.AvailableSlot {
	if len(excluded) == 0 {
		return slots
	}
	skip := make(map[string]bool, len(excluded))
	for _, k := range excluded {
		skip[k] = true
	}
	isExcluded := services.SlotExcluder(cupsCode, skip)
	kept := make([]services.AvailableSlot, 0, len(slots))
	for i := range slots {
		if !isExcluded(&slots[i]) {
			kept = append(kept, slots[i])
		}
	}
	return kept
}

// waitingListPhone devuelve el teléfono al que se ofrece la entrada. Las entradas creadas desde una
// sesión de Néctar guardan la clave "nectar:<id>" en phone_number, y esa conversación ya no sirve
// para una oferta días después: el teléfono sale de la ficha del paciente en SIESA. Sin teléfono
// válido (o sin poder leerlo) la entrada se salta sin envío y sin tocarla: queda 'waiting'.
func (m *NotificationManager) waitingListPhone(ctx context.Context, entry domain.WaitingListEntry) (string, bool) {
	if !session.IsNectarSession(entry.PhoneNumber) {
		return entry.PhoneNumber, true
	}
	phone := ""
	if m.patientReader != nil && entry.PatientID != "" {
		p, err := m.patientReader.FindByID(ctx, entry.PatientID)
		if err != nil {
			slog.Warn("wl_check: no se pudo leer el paciente de una entrada de Néctar",
				"entry_id", entry.ID, "patient_id", entry.PatientID, "error", err)
		} else if p != nil {
			phone = utils.ParseColombianPhone(p.Phone)
		}
	}
	if phone == "" {
		slog.Warn("wl_check: entrada de Néctar sin teléfono válido en SIESA, se omite",
			"entry_id", entry.ID, "patient_id", entry.PatientID)
		observability.Emit(observability.TraceWaitingList(entry.ID), "lista_espera", "skipped",
			observability.EmitOpts{Phone: entry.PhoneNumber, Reason: "no_contact_phone"})
		return "", false
	}
	return phone, true
}

// entrySlotQuery arma la consulta de slots para una entrada de lista de espera, con sus
// restricciones (espacios, contraste, sedación, médico preferido y tope mensual MRC).
func (m *NotificationManager) entrySlotQuery(ctx context.Context, entry domain.WaitingListEntry) services.SlotQuery {
	q := services.SlotQuery{
		CupsCode:     entry.CupsCode,
		PatientAge:   entry.PatientAge,
		IsContrasted: entry.IsContrasted,
		IsSedated:    entry.IsSedated,
		Espacios:     entry.Espacios,
		MaxSlots:     entrySlotLimit(entry),
	}
	// PARIDAD CON EL AGENDAMIENTO: validar la franja de contraste (incluida la regla de abdomen TAC,
	// que depende de TODOS los CUPS del grupo, no solo el representativo) y la intersección de médicos
	// sobre la cita completa. Sin esto, una cita en espera multi-CUP (p.ej. TAC tórax+abdomen
	// contrastado) podría ofrecerse un slot que el flujo de reserva rechazaría.
	if gc := groupCupsFromEntry(entry); len(gc) > 0 {
		q.GroupCups = gc
	}
	if entry.PreferredDoctorDoc != "" {
		q.PreferredDoctor = entry.PreferredDoctorDoc
	}
	if m.apptSvc != nil && services.IsMRCPatient(entry.ContractCode) {
		if _, _, found := services.IsMRCGroupCups(entry.CupsCode); found {
			q.MonthFilter = func(year, month int) (bool, error) {
				// Lista de espera = alta nueva (el paciente no tiene esta cita aún) → sin exclusión.
				blocked, _, err := m.apptSvc.CheckMRCLimitForMonth(ctx, entry.CupsCode, entry.ContractCode, 0, year, month, "")
				if err != nil {
					slog.Warn("wl_check: mrc month filter error (fail-open)", "cups_code", entry.CupsCode, "year", year, "month", month, "error", err)
					return true, nil // fail-open
				}
				return !blocked, nil
			}
		}
	}
	return q
}

// entryHasBloqueo indica si la cita en espera incluye algún CUP de BLOQUEO (el primario o
// cualquiera del ProceduresJSON). Entradas así pueden existir en el pool: auto-add tras
// cancelación admin de una cita creada por un agente, o entradas previas al gate de VALIDATE_OCR.
func entryHasBloqueo(entry domain.WaitingListEntry) bool {
	if services.IsBloqueoCups(entry.CupsCode) {
		return true
	}
	for _, c := range groupCupsFromEntry(entry) {
		if services.IsBloqueoCups(c) {
			return true
		}
	}
	return false
}

// groupCupsFromEntry reconstruye el conjunto de CUPS de la cita en espera desde ProceduresJSON (un
// []services.CUPSGroup, igual que persiste el agendamiento). Devuelve nil si el JSON está vacío o es
// de datos viejos, en cuyo caso GetAvailableSlots cae al CupsCode representativo (retrocompatible).
func groupCupsFromEntry(entry domain.WaitingListEntry) []string {
	var groups []services.CUPSGroup
	if err := json.Unmarshal([]byte(entry.ProceduresJSON), &groups); err != nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	for _, g := range groups {
		for _, c := range g.Cups {
			if c.Code != "" && !seen[c.Code] {
				seen[c.Code] = true
				out = append(out, c.Code)
			}
		}
	}
	return out
}

// errRegisterPendingFailed: el template salió pero el pending no se pudo almacenar (transitorio:
// el caller revierte el claim para re-ofrecer con un pending rastreable).
var errRegisterPendingFailed = errors.New("register pending failed")

// sendWaitingNotification envía el template de lista de espera, registra el pending (con su
// trigger de origen) y loguea el evento. Devuelve el error del envío (el caller decide revertir o
// marcar unreachable según su clase).
func (m *NotificationManager) sendWaitingNotification(ctx context.Context, entry domain.WaitingListEntry, trigger string) error {
	tmpl := bird.TemplateConfig{
		ProjectID: m.cfg.BirdTemplateWaitingListProjectID,
		VersionID: m.cfg.BirdTemplateWaitingListVersionID,
		Locale:    m.cfg.BirdTemplateWaitingListLocale,
		Params: []bird.TemplateParam{
			{Type: "string", Key: "patient_name", Value: entry.PatientName},
			{Type: "string", Key: "procedure_name", Value: entry.CupsName},
			{Type: "string", Key: "cups_code", Value: entry.CupsCode},
			{Type: "string", Key: "clinic_name", Value: m.cfg.CenterName},
		},
	}
	trace := observability.TraceWaitingList(entry.ID)
	// Número con fallos de entrega confirmados: el template se cobraría sin llegar. Fallo
	// permanente → el caller marca la entrada 'unreachable' (fuera del pool diario).
	if !m.Deliverable(ctx, entry.PhoneNumber) {
		slog.Warn("wl_check: envío suprimido (entregas fallando)",
			"phone", utils.MaskPhone(entry.PhoneNumber), "entry_id", entry.ID)
		observability.Emit(trace, "lista_espera", "notify_failed",
			observability.EmitOpts{Phone: entry.PhoneNumber, Reason: "suppressed_no_whatsapp"})
		return ErrSuppressedNoWhatsApp
	}
	// Plantilla proactiva: con Néctar abre la conversación y proactive.Key es la clave de la sesión
	// que contestará ("nectar:<id>"); en Bird, el teléfono de siempre.
	proactive, err := m.birdClient.SendProactiveTemplate(ctx, entry.PhoneNumber, tmpl)
	if errors.Is(err, bird.ErrConversationWithAgent) {
		slog.Info("wl_check: oferta omitida, el paciente conversa con un agente en Néctar",
			"phone", utils.MaskPhone(entry.PhoneNumber), "entry_id", entry.ID)
		if m.tracker != nil {
			m.tracker.LogEvent(ctx, "", entry.PhoneNumber, "notification_skipped_agent_owned",
				map[string]interface{}{"type": "waiting_list", "waiting_list_id": entry.ID, "cups_code": entry.CupsCode})
		}
		observability.Emit(trace, "lista_espera", "skipped",
			observability.EmitOpts{Phone: entry.PhoneNumber, Reason: "agent_owned"})
		return err
	}
	if errors.Is(err, nectar.ErrOpenInDoubt) {
		// La plantilla pudo haber salido: sin clave no hay pending, y no se reintenta (otra clave
		// = oferta doble).
		slog.Warn("wl_check: oferta en duda, la plantilla pudo haber salido (no se reintenta)",
			"phone", utils.MaskPhone(entry.PhoneNumber), "entry_id", entry.ID, "error", err)
		if m.tracker != nil {
			m.tracker.LogEvent(ctx, "", entry.PhoneNumber, "notification_in_doubt",
				map[string]interface{}{"type": "waiting_list", "waiting_list_id": entry.ID, "cups_code": entry.CupsCode})
		}
		observability.Emit(trace, "lista_espera", "notify_failed",
			observability.EmitOpts{Phone: entry.PhoneNumber, Reason: "in_doubt"})
		return err
	}
	if err != nil {
		// H148: un contacto no alcanzable (username sin BSUID resoluble) es un RESULTADO
		// esperado del gate, no un fallo del servidor — va en WARN. Si sonara en ERROR, cada
		// corrida diaria de la lista de espera dispararía alertas Telegram por comportamiento
		// correcto (regla del ciclo 133). El flow_event de abajo lo deja igualmente medible.
		if errors.Is(err, bird.ErrNonContactable) {
			slog.Warn("wl_check: contacto no alcanzable, oferta suprimida (sin costo)",
				"phone", utils.MaskPhone(entry.PhoneNumber), "error", err)
		} else if !bird.IsProactiveConfigError(err) {
			// El de configuración lo deja notifyWaitingEntries, uno solo por corrida.
			slog.Error("wl_check: send template", "phone", utils.MaskPhone(entry.PhoneNumber), "error", err)
		}
		reason := ""
		if bird.IsPermanentSendError(err) {
			reason = "permanent"
		}
		observability.Emit(trace, "lista_espera", "notify_failed",
			observability.EmitOpts{Phone: entry.PhoneNumber, Reason: reason})
		return err
	}

	msgID := proactive.MessageID
	convID := m.birdClient.ProactiveConversationID(entry.PhoneNumber, proactive) //nolint:contextcheck // la consulta lleva su propio plazo a propósito; no hereda el del llamador.

	// L12: si el pending NO se almacena (timeout del lock), la respuesta del paciente se perdería
	// (HandleResponse no encontraría pending). Error transitorio → el caller revierte el claim a
	// 'waiting' para re-ofrecer la entrada con un pending rastreable.
	//nolint:contextcheck // RegisterPending no toma ctx por diseño (crea su propio timeout acotado para el Upsert; se llama igual desde webhooks/scheduler).
	if !m.RegisterPending(PendingNotification{
		Type:           "waiting_list",
		Phone:          proactive.Key,
		ContactPhone:   proactive.ContactPhone(entry.PhoneNumber),
		WaitingListID:  entry.ID,
		BirdMessageID:  msgID,
		ConversationID: convID,
		WLTrigger:      trigger,
	}) {
		observability.Emit(trace, "lista_espera", "notify_failed",
			observability.EmitOpts{Phone: entry.PhoneNumber, Reason: "register_pending_failed"})
		return errRegisterPendingFailed
	}

	if m.tracker != nil {
		m.tracker.LogEvent(ctx, "", proactive.Key, "notification_sent",
			map[string]interface{}{
				"type":            "waiting_list",
				"waiting_list_id": entry.ID,
				"cups_code":       entry.CupsCode,
				"bird_msg_id":     msgID,
				"conversation_id": convID,
			})
	}

	observability.Emit(trace, "lista_espera", "notified", observability.EmitOpts{
		Phone: entry.PhoneNumber, RefID: msgID, Reason: trigger,
		Attrs: map[string]interface{}{"cups": entry.CupsCode},
	})
	slog.Info("wl_check: notification sent",
		"phone", utils.MaskPhone(entry.PhoneNumber),
		"entry_id", entry.ID,
		"cups_code", entry.CupsCode)
	return nil
}

// WaitingListCoverage dice si el contrato cubre ALGUNO de los CUPS de la entrada (precio > 0 en su
// manual). (false, nil) solo cuando todos se revisaron sin convenio; un fallo técnico es error.
type WaitingListCoverage func(ctx context.Context, contractCode string, cups []string) (bool, error)

// SetWaitingListCoverage inyecta la revisión de convenio de la lista de espera (opcional).
func (m *NotificationManager) SetWaitingListCoverage(c WaitingListCoverage) { m.wlCoverage = c }

// entryCovered aplica la doble validación de convenio a una entrada. true = se puede avisar.
func (m *NotificationManager) entryCovered(ctx context.Context, entry domain.WaitingListEntry, trace string) bool {
	if m.wlCoverage == nil {
		return true
	}
	cups := groupCupsFromEntry(entry)
	if len(cups) == 0 {
		cups = []string{entry.CupsCode}
	}
	contract := entry.ContractCode
	if contract == "" {
		contract = entry.PatientEntity
	}
	covered, err := m.wlCoverage(ctx, contract, cups)
	if err != nil {
		slog.Warn("wl_check: chequeo de convenio falló, no se avisa en esta corrida", "entry_id", entry.ID, "error", err)
		observability.Emit(trace, "lista_espera", "skipped",
			observability.EmitOpts{Phone: entry.PhoneNumber, Reason: "convenio_no_verificado"})
		return false
	}
	if covered {
		return true
	}
	if uerr := m.wlChecker.UpdateStatus(ctx, entry.ID, "expired"); uerr != nil {
		slog.Warn("wl_check: cerrar entrada sin convenio", "entry_id", entry.ID, "error", uerr)
	}
	slog.Info("wl_check: entrada sin convenio cerrada", "entry_id", entry.ID, "cups_code", entry.CupsCode)
	observability.Emit(trace, "lista_espera", "skipped",
		observability.EmitOpts{Phone: entry.PhoneNumber, Reason: "sin_convenio"})
	return false
}
