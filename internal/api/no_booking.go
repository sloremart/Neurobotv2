package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	localrepo "github.com/neuro-bot/neuro-bot/internal/repository/local"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// Conversaciones que intentaron agendar y se fueron sin cita (spec
// docs/superpowers/specs/2026-12-15-revision-chats-sin-cita-design.md). Entrega HECHOS sin datos
// personales; la regla «posible bug / abandono» vive en la skill local revisar-dia-sin-cita.

const (
	noBookingMaxDays = 7
	noBookingLimit   = 500
	noBookingMaxStr  = 64 // runas de un valor de texto de event_data
)

// NoBookingReader lee las conversaciones sin cita de un rango.
type NoBookingReader interface {
	FindNoBooking(ctx context.Context, from, to time.Time, limit int) ([]localrepo.NoBookingSession, bool, error)
}

// SetNoBookingReader inyecta el lector de GET /api/internal/sessions/sin-cita.
func (h *InternalHandler) SetNoBookingReader(r NoBookingReader) { h.noBooking = r }

// noBookingPIIStates son los pasos cuyo último mensaje del bot puede traer datos del paciente: el
// nombre al confirmarlo (identification.go), correo, municipio o dirección del registro, y los nombres
// leídos de la orden (pueden traer el diagnóstico). Ahí last_bot_msg no se devuelve. Los REG_* también.
var noBookingPIIStates = map[string]bool{
	"REGISTRATION_START": true, "CONFIRM_REGISTRATION": true, "CREATE_PATIENT": true,
	"ASK_DOCUMENT_TYPE": true, "ASK_DOCUMENT": true, "PATIENT_LOOKUP": true, "CONFIRM_IDENTITY": true,
	"CONFIRM_OCR_RESULT": true,
}

// noBookingEventKeys son las únicas claves de event_data que salen: motivos, códigos, conteos y
// pasos. Nunca texto del paciente ni lo leído de la orden («skipped» puede traer nombres leídos).
var noBookingEventKeys = map[string]bool{
	"option": true, "next_procedure": true, "cups_code": true, "cups_codes": true, "reason": true,
	"gate": true, "pre_state": true, "from_state": true, "state": true, "idle_minutes": true, "count": true,
	"unassigned": true, "motivo": true, "cups_count": true, "skipped_count": true, "corrected_count": true,
	"name_assigned_count": true, "source": true, "attempt": true, "wl_offer_reason": true, "appointment_id": true,
}

type noBookingEventJSON struct {
	Type      string                 `json:"type"`
	CreatedAt time.Time              `json:"created_at"`
	Data      map[string]interface{} `json:"data,omitempty"`
}

type noBookingFlowJSON struct {
	Flow      string    `json:"flow"`
	Step      string    `json:"step"`
	Outcome   string    `json:"outcome"`
	Reason    string    `json:"reason,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type noBookingEscalationJSON struct {
	EscalatedAt time.Time `json:"escalated_at"`
	FromState   string    `json:"from_state,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	Outcome     string    `json:"outcome,omitempty"`
	Answered    bool      `json:"answered"`
}

type noBookingSessionJSON struct {
	SessionID           string                    `json:"session_id"`
	Channel             string                    `json:"channel"`
	Contact             string                    `json:"contact"`
	StartedAt           time.Time                 `json:"started_at"`
	LastActivityAt      time.Time                 `json:"last_activity_at"`
	Status              string                    `json:"status"`
	FinalState          string                    `json:"final_state"`
	RetryCount          int                       `json:"retry_count"`
	Entry               string                    `json:"entry"`
	EntryAt             time.Time                 `json:"entry_at"`
	PendingAfterBooking bool                      `json:"pending_after_booking"`
	BookedCups          []string                  `json:"booked_cups"`
	BookedLaterSameDay  bool                      `json:"booked_later_same_day"`
	OrderCups           []string                  `json:"order_cups"`
	LastBotMsg          string                    `json:"last_bot_msg"`
	LastBotMsgOmitted   bool                      `json:"last_bot_msg_omitted"`
	LastEvents          []noBookingEventJSON      `json:"last_events"`
	AgendarEvents       []noBookingFlowJSON       `json:"agendar_events"`
	Escalations         []noBookingEscalationJSON `json:"escalations"`
}

// HandleNoBooking — GET /api/internal/sessions/sin-cita?from=AAAA-MM-DD&to=AAAA-MM-DD (to exclusivo; por
// defecto hoy; máx. 7 días; tope 500 conversaciones con truncated).
func (h *InternalHandler) HandleNoBooking(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if h.noBooking == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"no-booking not configured"}`))
		return
	}
	from, to, err := parseNoBookingRange(r.URL.Query(), time.Now())
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	list, truncated, err := h.noBooking.FindNoBooking(r.Context(), from, to, noBookingLimit)
	if err != nil {
		slog.Error("sin-cita: query failed", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"query failed"}`))
		return
	}
	out := make([]noBookingSessionJSON, 0, len(list))
	for i := range list {
		out = append(out, publicNoBookingSession(&list[i]))
	}
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"from": from.Format("2006-01-02"), "to": to.Format("2006-01-02"),
		"truncated": truncated, "count": len(out), "sessions": out,
	})
}

// parseNoBookingRange lee [from, to) en días de la zona del bot. Sin from = hoy; sin to = from + 1 día.
func parseNoBookingRange(q url.Values, now time.Time) (from, to time.Time, err error) {
	y, m, d := now.Date()
	from = time.Date(y, m, d, 0, 0, 0, 0, time.Local)
	if v := q.Get("from"); v != "" {
		if from, err = time.ParseInLocation("2006-01-02", v, time.Local); err != nil {
			return from, to, errors.New("'from' debe ser AAAA-MM-DD")
		}
	}
	to = from.AddDate(0, 0, 1)
	if v := q.Get("to"); v != "" {
		if to, err = time.ParseInLocation("2006-01-02", v, time.Local); err != nil {
			return from, to, errors.New("'to' debe ser AAAA-MM-DD")
		}
	}
	if !to.After(from) {
		return from, to, errors.New("'to' debe ser posterior a 'from'")
	}
	if to.After(from.AddDate(0, 0, noBookingMaxDays)) {
		return from, to, errors.New("rango máximo: 7 días")
	}
	return from, to, nil
}

// publicNoBookingSession da forma a una sesión sin datos personales.
func publicNoBookingSession(s *localrepo.NoBookingSession) noBookingSessionJSON {
	out := noBookingSessionJSON{
		SessionID: s.SessionID, Channel: "bird", Contact: utils.MaskPhoneAlways(s.Phone),
		StartedAt: s.StartedAt, LastActivityAt: s.LastActivityAt, Status: s.Status, FinalState: s.FinalState,
		RetryCount: s.RetryCount, Entry: s.Entry, EntryAt: s.EntryAt, PendingAfterBooking: s.PendingAfterBooking,
		BookedCups: nonNil(s.BookedCups), BookedLaterSameDay: s.BookedLaterSameDay, OrderCups: nonNil(s.OrderCups),
		LastEvents: []noBookingEventJSON{}, AgendarEvents: []noBookingFlowJSON{}, Escalations: []noBookingEscalationJSON{},
	}
	if strings.HasPrefix(s.Phone, "nectar:") {
		out.Channel, out.Contact = "nectar", s.Phone // el id de conversación de Néctar no es PII
	}
	if noBookingPIIStates[s.FinalState] || strings.HasPrefix(s.FinalState, "REG_") {
		out.LastBotMsgOmitted = s.LastBotMsg != ""
	} else {
		out.LastBotMsg = utils.MaskDigitRuns(s.LastBotMsg)
	}
	for _, e := range s.LastEvents {
		out.LastEvents = append(out.LastEvents, noBookingEventJSON{Type: e.EventType, CreatedAt: e.CreatedAt, Data: publicEventData(e.EventData)})
	}
	for _, f := range s.FlowEvents {
		out.AgendarEvents = append(out.AgendarEvents, noBookingFlowJSON{Flow: f.Flow, Step: f.Step, Outcome: f.Outcome, Reason: f.Reason, CreatedAt: f.CreatedAt})
	}
	for _, e := range s.Escalations {
		out.Escalations = append(out.Escalations, noBookingEscalationJSON{
			EscalatedAt: e.EscalatedAt, FromState: e.FromState, Reason: e.Reason, Outcome: e.Outcome, Answered: e.FirstAgentMsgAt != nil,
		})
	}
	return out
}

// publicEventData deja solo las claves permitidas con valor escalar corto; cups_codes pasa solo si es
// una lista de códigos de dígitos y guion (891509-16). Un código con letras (891704PED) quita la lista
// entera: es raro y no vale el riesgo de dejar pasar texto.
func publicEventData(data map[string]interface{}) map[string]interface{} {
	if data == nil {
		return nil
	}
	out := map[string]interface{}{}
	for k, v := range data {
		if !noBookingEventKeys[k] {
			continue
		}
		switch val := v.(type) {
		case string:
			if utf8.RuneCountInString(val) <= noBookingMaxStr {
				out[k] = val
			}
		case bool, float64, int, int64:
			out[k] = val
		case []interface{}:
			if k == "cups_codes" && allCodes(val) {
				out[k] = val
			}
		}
	}
	return out
}

// allCodes dice si todos los valores son códigos CUPS (dígitos y, opcional, un sufijo «-n»).
func allCodes(list []interface{}) bool {
	for _, v := range list {
		s, ok := v.(string)
		if !ok || s == "" || strings.Trim(s, "0123456789-") != "" {
			return false
		}
	}
	return true
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
