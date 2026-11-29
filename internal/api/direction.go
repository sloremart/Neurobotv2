package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

// Panel de dirección (spec docs/superpowers/specs/2026-11-29-panel-direccion-design.md): el bot cruza
// SIESA con su BD local y publica solo agregados por asunto; el dashboard agrupa por especialidad.

// maxBookingLead es la antelación máxima con la que se agenda una cita (la agenda de SIESA abre unos
// meses); acota los cruces del panel con la BD local.
const maxBookingLead = 180 * 24 * time.Hour

// DirectionCriterion es un conteo de citas con su valor a tarifa.
type DirectionCriterion struct {
	Citas int     `json:"citas"`
	Value float64 `json:"valor"`
}

// DirectionValueRow son las citas atendidas de un asunto, del bot o de asesores. Los criterios de «sin el
// bot» solo se llenan en las filas del bot; WithoutBot cuenta cada cita una vez aunque cumpla varios.
type DirectionValueRow struct {
	Asunto      int                `json:"asunto"`
	Bot         bool               `json:"bot"`
	Citas       int                `json:"citas"`
	Value       float64            `json:"valor"`
	Unpriced    int                `json:"sin_tarifa"`
	WithoutBot  DirectionCriterion `json:"sin_bot"`
	OutOfHours  DirectionCriterion `json:"fuera_horario"`
	WaitingList DirectionCriterion `json:"lista_espera"`
	Reminder    DirectionCriterion `json:"recordatorio"`
}

// DirectionResponse es la respuesta de GET /api/internal/siesa/direccion.
type DirectionResponse struct {
	From              string                     `json:"from"`
	To                string                     `json:"to"`
	BotUserConfigured bool                       `json:"bot_user_configured"`
	ValueByAsunto     []DirectionValueRow        `json:"value_by_asunto"`
	PendingBot        DirectionCriterion         `json:"pending_bot"`
	OccupiedByAsunto  []domain.OccupiedAsuntoRow `json:"occupied_by_asunto"`
	FreeByAgenda      []domain.FreeAgendaRow     `json:"free_by_agenda"`
}

// aggregateDirection suma las citas por (asunto, bot). Las pendientes del bot van aparte. Una cita del
// bot atendida es «sin el bot» si se pidió fuera de horario (outOfHours), si ocupó un cupo cancelado Y
// vino de la lista de espera (refill ∧ wl), o si la salvó un recordatorio.
func aggregateDirection(values []domain.CitaValue, refill, wl, reminder map[string]bool, outOfHours func(time.Time) bool) (rows []DirectionValueRow, pending DirectionCriterion) {
	type key struct {
		asunto int
		bot    bool
	}
	acc := map[key]*DirectionValueRow{}
	add := func(c *DirectionCriterion, v float64) {
		c.Citas++
		c.Value += v
	}
	for _, v := range values {
		if !v.Attended {
			if v.Bot {
				add(&pending, v.Value)
			}
			continue
		}
		k := key{v.Asunto, v.Bot}
		row, ok := acc[k]
		if !ok {
			row = &DirectionValueRow{Asunto: v.Asunto, Bot: v.Bot}
			acc[k] = row
		}
		row.Citas++
		row.Value += v.Value
		if !v.Priced {
			row.Unpriced++
		}
		if !v.Bot {
			continue
		}
		late := outOfHours(v.RequestedAt)
		fromWaitingList := refill[v.CitaID] && wl[v.CitaID]
		savedByReminder := reminder[v.CitaID]
		if late {
			add(&row.OutOfHours, v.Value)
		}
		if fromWaitingList {
			add(&row.WaitingList, v.Value)
		}
		if savedByReminder {
			add(&row.Reminder, v.Value)
		}
		if late || fromWaitingList || savedByReminder {
			add(&row.WithoutBot, v.Value)
		}
	}
	rows = make([]DirectionValueRow, 0, len(acc))
	for _, r := range acc {
		rows = append(rows, *r)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Asunto != rows[j].Asunto {
			return rows[i].Asunto < rows[j].Asunto
		}
		return rows[i].Bot && !rows[j].Bot
	})
	return rows, pending
}

// HandleSiesaDireccion devuelve los agregados del panel de dirección del rango (sin PII ni IDs).
// GET /api/internal/siesa/direccion?from&to (por defecto los últimos 30 días; máx. 92, si no 400)
func (h *InternalHandler) HandleSiesaDireccion(w http.ResponseWriter, r *http.Request) {
	if h.siesaAnalytics == nil {
		http.Error(w, "siesa analytics not available", http.StatusServiceUnavailable)
		return
	}
	now := time.Now()
	from, to, err := analyticsRangeFromRequest(r, 30, now)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	botCedula := ""
	if h.cfg != nil {
		if c := strings.TrimSpace(h.cfg.SIESAAssignUserCedula); c != "000000" {
			botCedula = c
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), analyticsQueryTimeout)
	defer cancel()

	resp, err := h.buildDirection(ctx, botCedula, from, to, now.Format("2006-01-02"))
	if err != nil {
		if isClientAbort(err) {
			slog.Info("siesa direccion abortada por el cliente (dashboard cerró la request)")
			return
		}
		slog.Error("siesa direccion failed", "error", err)
		http.Error(w, "failed to read direccion", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// buildDirection lee SIESA y la BD local y arma la respuesta. Las citas cruzadas con la BD local son solo
// las del bot atendidas (las únicas que pueden ser «sin el bot»).
func (h *InternalHandler) buildDirection(ctx context.Context, botCedula, from, to, today string) (DirectionResponse, error) {
	resp := DirectionResponse{From: from, To: to, BotUserConfigured: botCedula != ""}
	values, err := h.siesaAnalytics.CitaValues(ctx, botCedula, from, to, today)
	if err != nil {
		return resp, err
	}
	occ, err := h.siesaAnalytics.PeriodOccupancy(ctx, botCedula, from, to)
	if err != nil {
		return resp, err
	}
	var botIDs []string
	for _, v := range values {
		if v.Bot && v.Attended {
			botIDs = append(botIDs, v.CitaID)
		}
	}
	refill, wl, reminder := map[string]bool{}, map[string]bool{}, map[string]bool{}
	// Las citas del período se reservaron como mucho maxBookingLead antes de su fecha: los cruces con la
	// BD local solo miran desde ahí (recorrían toda la historia en cada lote).
	since := time.Time{}
	if f, perr := time.ParseInLocation("2006-01-02", from, time.Local); perr == nil {
		since = f.Add(-maxBookingLead)
	}
	if len(botIDs) > 0 {
		sr, err := h.siesaAnalytics.SlotRecovery(ctx, from, to)
		if err != nil {
			return resp, err
		}
		for _, id := range sr.RefillCitaIDs {
			refill[id] = true
		}
		if h.waitingListRepo != nil {
			if wl, err = h.waitingListRepo.WLBookedAppointments(ctx, botIDs, since); err != nil {
				return resp, err
			}
		}
		if h.eventRepo != nil {
			if reminder, err = h.eventRepo.ReminderRescheduledAppointments(ctx, botIDs, since); err != nil {
				return resp, err
			}
		}
	}
	resp.ValueByAsunto, resp.PendingBot = aggregateDirection(values, refill, wl, reminder, h.cfg.Hours().OutOfHours)
	resp.OccupiedByAsunto, resp.FreeByAgenda = occ.Occupied, occ.Free
	if resp.OccupiedByAsunto == nil {
		resp.OccupiedByAsunto = []domain.OccupiedAsuntoRow{}
	}
	if resp.FreeByAgenda == nil {
		resp.FreeByAgenda = []domain.FreeAgendaRow{}
	}
	return resp, nil
}
