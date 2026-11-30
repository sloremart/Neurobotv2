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

// Vistas de detalle (spec docs/superpowers/specs/2026-11-29-kpi-detalle-design.md): cortes de citas por
// asunto y contrato (× bot) y por recordatorio, solo agregados.

// Categorías de recordatorio, de mejor a peor resultado (la de mejor resultado gana si hay varios avisos).
const (
	reminderConfirmed = "confirmo"
	reminderOther     = "otra_respuesta"
	reminderNoAnswer  = "sin_respuesta"
	reminderNotSent   = "no_consta"
	reminderNoData    = "sin_dato"
)

// reminderRank ordena las categorías: menor = mejor resultado.
var reminderRank = map[string]int{reminderConfirmed: 0, reminderOther: 1, reminderNoAnswer: 2, reminderNotSent: 3}

// reminderHistoryDays es la retención del historial de avisos (CleanupHistory(ctx, 45)); el corte de
// «sin dato» deja un día de margen (44).
const (
	reminderHistoryDays = 45
	reminderCutoffDays  = 44
)

// classifyReminder traduce el estado final de un aviso de confirmación a su categoría. Solo WhatsApp:
// escalated_to_ivr es un WhatsApp sin respuesta (el IVR se omite); un aviso que no salió no consta.
func classifyReminder(status string, unsent bool) string {
	if unsent {
		return reminderNotSent
	}
	switch status {
	case "confirmed":
		return reminderConfirmed
	case "expired", "timeout", "no_response", "escalated_to_ivr":
		return reminderNoAnswer
	default: // reschedule_requested, cancel_requested, cancelled, escalated_agent, acknowledged, responded, otros
		return reminderOther
	}
}

// DetailCounts son los totales de un corte.
type DetailCounts struct {
	Citas      int `json:"citas"`         // no canceladas, todo el período
	Canceladas int `json:"canceladas"`    // estado C
	Pasadas    int `json:"citas_pasadas"` // no canceladas y pasadas (base de la inasistencia)
	Atendidas  int `json:"atendidas"`
	SinCerrar  int `json:"sin_cerrar"`
	Inasist    int `json:"inasistencias"`
}

func (d *DetailCounts) add(c domain.CitaOutcome) {
	if c.Cancelled {
		d.Canceladas++
		return
	}
	d.Citas++
	if !c.Past {
		return
	}
	d.Pasadas++
	switch {
	case c.Attended:
		d.Atendidas++
	case c.Unclosed:
		d.SinCerrar++
	default:
		d.Inasist++
	}
}

// DetailAsuntoRow es el corte por asunto de la cita y por si la agendó el bot.
type DetailAsuntoRow struct {
	Asunto int  `json:"asunto"`
	Bot    bool `json:"bot"`
	DetailCounts
}

// DetailContractRow es el corte por contrato (entidad) y por si la agendó el bot.
type DetailContractRow struct {
	Contract string `json:"contrato"`
	Name     string `json:"nombre"`
	Bot      bool   `json:"bot"`
	DetailCounts
}

// DetailReminderRow es el corte por categoría de recordatorio (solo citas pasadas no canceladas).
type DetailReminderRow struct {
	Category string `json:"categoria"`
	DetailCounts
}

// DetailResponse es la respuesta de GET /api/internal/siesa/detalle.
type DetailResponse struct {
	From              string              `json:"from"`
	To                string              `json:"to"`
	BotUserConfigured bool                `json:"bot_user_configured"`
	ByAsunto          []DetailAsuntoRow   `json:"by_asunto"`
	ByContract        []DetailContractRow `json:"by_contrato"`
	ByReminder        []DetailReminderRow `json:"by_recordatorio"`
	Horario           *[7][24]bool        `json:"horario,omitempty"`
}

// aggregateDetail suma las citas por (asunto, bot), (contrato, bot) y por recordatorio. reminderByKey es
// la mejor categoría de aviso por (paciente, fecha); una cita pasada sin aviso no consta, y una con fecha
// anterior a cutoff (YYYY-MM-DD) es «sin dato» (el historial ya se borró). El recordatorio solo cuenta
// citas pasadas no canceladas.
func aggregateDetail(citas []domain.CitaOutcome, reminderByKey map[domain.PatientDate]string, cutoff string) (asunto []DetailAsuntoRow, contract []DetailContractRow, reminder []DetailReminderRow) {
	type ak struct {
		asunto int
		bot    bool
	}
	type ck struct {
		contract string
		bot      bool
	}
	am := map[ak]*DetailAsuntoRow{}
	cm := map[ck]*DetailContractRow{}
	rm := map[string]*DetailReminderRow{}
	for _, c := range citas {
		a, ok := am[ak{c.Asunto, c.Bot}]
		if !ok {
			a = &DetailAsuntoRow{Asunto: c.Asunto, Bot: c.Bot}
			am[ak{c.Asunto, c.Bot}] = a
		}
		a.add(c)
		k, ok := cm[ck{c.Contract, c.Bot}]
		if !ok {
			k = &DetailContractRow{Contract: c.Contract, Name: c.ContractName, Bot: c.Bot}
			cm[ck{c.Contract, c.Bot}] = k
		}
		k.add(c)
		if c.Cancelled || !c.Past {
			continue
		}
		cat := reminderNoData
		if c.Date >= cutoff {
			cat = reminderByKey[domain.PatientDate{PatientID: c.PatientID, Date: c.Date}]
			if cat == "" {
				cat = reminderNotSent
			}
		}
		r, ok := rm[cat]
		if !ok {
			r = &DetailReminderRow{Category: cat}
			rm[cat] = r
		}
		r.add(c)
	}
	asunto = make([]DetailAsuntoRow, 0, len(am))
	for _, v := range am {
		asunto = append(asunto, *v)
	}
	sort.Slice(asunto, func(i, j int) bool {
		if asunto[i].Asunto != asunto[j].Asunto {
			return asunto[i].Asunto < asunto[j].Asunto
		}
		return asunto[i].Bot && !asunto[j].Bot
	})
	contract = make([]DetailContractRow, 0, len(cm))
	for _, v := range cm {
		contract = append(contract, *v)
	}
	sort.Slice(contract, func(i, j int) bool {
		if contract[i].Contract != contract[j].Contract {
			return contract[i].Contract < contract[j].Contract
		}
		return contract[i].Bot && !contract[j].Bot
	})
	reminder = make([]DetailReminderRow, 0, len(rm))
	for _, cat := range []string{reminderConfirmed, reminderOther, reminderNoAnswer, reminderNotSent, reminderNoData} {
		if v, ok := rm[cat]; ok {
			reminder = append(reminder, *v)
		}
	}
	return asunto, contract, reminder
}

// HandleSiesaDetalle devuelve los cortes de las vistas de detalle del rango (sin PII ni IDs).
// GET /api/internal/siesa/detalle?from&to (por defecto los últimos 30 días; máx. 92, si no 400)
func (h *InternalHandler) HandleSiesaDetalle(w http.ResponseWriter, r *http.Request) {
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

	resp, err := h.buildDetail(ctx, botCedula, from, to, now)
	if err != nil {
		if isClientAbort(err) {
			slog.Info("siesa detalle abortada por el cliente (dashboard cerró la request)")
			return
		}
		slog.Error("siesa detalle failed", "error", err)
		http.Error(w, "failed to read detalle", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// buildDetail lee las citas de SIESA, cruza los avisos de confirmación por (paciente, fecha) y arma la
// respuesta.
func (h *InternalHandler) buildDetail(ctx context.Context, botCedula, from, to string, now time.Time) (DetailResponse, error) {
	resp := DetailResponse{From: from, To: to, BotUserConfigured: botCedula != ""}
	today := now.Format("2006-01-02")
	citas, err := h.siesaAnalytics.CitaOutcomes(ctx, botCedula, from, to, today)
	if err != nil {
		return resp, err
	}
	reminders := map[domain.PatientDate]string{}
	if h.reminders != nil {
		records, err := h.reminders.ConfirmationReminders(ctx, now.AddDate(0, 0, -reminderHistoryDays))
		if err != nil {
			return resp, err
		}
		ids := make([]string, 0, len(records))
		for _, rec := range records {
			ids = append(ids, rec.CitaID)
		}
		where, err := h.siesaAnalytics.CitaPatientDates(ctx, ids)
		if err != nil {
			return resp, err
		}
		for _, rec := range records {
			key, ok := where[rec.CitaID]
			if !ok {
				continue
			}
			cat := classifyReminder(rec.Status, rec.Unsent)
			if prev, seen := reminders[key]; !seen || reminderRank[cat] < reminderRank[prev] {
				reminders[key] = cat
			}
		}
	}
	cutoff := now.AddDate(0, 0, -reminderCutoffDays).Format("2006-01-02")
	resp.ByAsunto, resp.ByContract, resp.ByReminder = aggregateDetail(citas, reminders, cutoff)
	if h.cfg != nil {
		grid := h.cfg.Hours().OpenHourGrid()
		resp.Horario = &grid
	}
	return resp, nil
}
