package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/ivr"
	"github.com/neuro-bot/neuro-bot/internal/scheduler"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// AppointmentCaller hace la llamada real del IVR para una sola cita (scheduler.Tasks).
type AppointmentCaller interface {
	CallAppointment(ctx context.Context, appt domain.Appointment) (string, error)
}

// SetAppointmentCaller inyecta quien llama a una cita puntual (opcional: sin él, 503).
func (h *InternalHandler) SetAppointmentCaller(c AppointmentCaller) { h.apptCaller = c }

// HandleIVRCallAppointment llama YA al paciente de UNA cita con el flujo real del IVR (no es
// test-voice-call): la tecla confirma o cancela en SIESA todas las citas del paciente de ese día, se
// graba y queda en el registro. El documento va en el cuerpo, nunca en la URL ni en el log.
// POST /api/internal/ivr/call-appointment
// Body: { "appointment_id": "54445" } o { "document": "...", "document_type": "CC" } (su próxima cita sin confirmar)
func (h *InternalHandler) HandleIVRCallAppointment(w http.ResponseWriter, r *http.Request) {
	if h.apptCaller == nil {
		http.Error(w, "llamadas no disponibles", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		AppointmentID string `json:"appointment_id"`
		Document      string `json:"document"`
		DocumentType  string `json:"document_type"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	id, doc := strings.TrimSpace(req.AppointmentID), strings.TrimSpace(req.Document)
	if (id == "") == (doc == "") {
		http.Error(w, "indica appointment_id o document (uno de los dos)", http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	var appt *domain.Appointment
	var err error
	if id != "" {
		appt, err = h.appointmentRepo.FindByID(ctx, id)
	} else {
		appt, err = h.nextCallableByDocument(ctx, strings.ToUpper(strings.TrimSpace(req.DocumentType)), doc)
	}
	if err != nil {
		slog.Error("ivr call appointment: find", "error", err)
		http.Error(w, "error consultando la cita", http.StatusInternalServerError)
		return
	}
	if appt == nil {
		http.Error(w, "no hay una cita que llamar", http.StatusNotFound)
		return
	}
	if !callable(appt, time.Now()) {
		http.Error(w, "la cita está cancelada, atendida, ya confirmada o su hora ya pasó", http.StatusConflict)
		return
	}
	appt.PatientName, appt.PatientPhone = h.resolvePatientNamePhone(ctx, appt)

	callID, err := h.apptCaller.CallAppointment(ctx, *appt)
	if err != nil {
		slog.Error("ivr call appointment failed", "appointment_id", appt.ID, "error", err)
		writeIVRCallError(w, err)
		return
	}
	slog.Info("ivr call appointment placed", "appointment_id", appt.ID, "call_id", callID)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"status":         "ok",
		"call_id":        callID,
		"appointment_id": appt.ID,
		"slot":           appt.TimeSlot,
		"phone":          utils.MaskPhone(appt.PatientPhone),
	})
}

// callable dice si la llamada tiene sentido, con el criterio de la tarea de las 13:00: la cita sigue
// vigente, sin confirmar y por venir.
func callable(a *domain.Appointment, now time.Time) bool {
	if a.Canceled || a.Confirmed || a.Fulfilled {
		return false
	}
	at, err := time.ParseInLocation("200601021504", a.TimeSlot, now.Location())
	return err == nil && at.After(now)
}

// nextCallableByDocument busca la próxima cita que se puede llamar del paciente; nil si no hay.
func (h *InternalHandler) nextCallableByDocument(ctx context.Context, docType, doc string) (*domain.Appointment, error) {
	if h.patientRepo == nil {
		return nil, errors.New("lector de pacientes no disponible")
	}
	if docType == "" {
		docType = "CC"
	}
	patient, err := h.patientRepo.FindByDocument(ctx, docType, doc)
	if err != nil || patient == nil {
		return nil, err
	}
	appts, err := h.appointmentRepo.FindUpcomingByPatient(ctx, patient.ID)
	if err != nil {
		return nil, err
	}
	var next *domain.Appointment
	now := time.Now()
	for i := range appts {
		if callable(&appts[i], now) && (next == nil || appts[i].TimeSlot < next.TimeSlot) {
			next = &appts[i]
		}
	}
	return next, nil
}

// writeIVRCallError responde lo que el operador puede accionar; el detalle queda en el log.
func writeIVRCallError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, scheduler.ErrNoValidPhone):
		http.Error(w, "paciente sin teléfono válido", http.StatusUnprocessableEntity)
	case errors.Is(err, scheduler.ErrOtherPending):
		http.Error(w, "ese teléfono tiene pendiente el aviso de otra cita", http.StatusConflict)
	case errors.Is(err, bird.ErrIVRNotificationsDisabled):
		http.Error(w, "las llamadas están apagadas (IVR_NOTIFICATIONS_ENABLED=false)", http.StatusConflict)
	case errors.Is(err, bird.ErrOutboundNotWhitelisted):
		http.Error(w, "el teléfono no está en la lista de pruebas", http.StatusForbidden)
	case errors.Is(err, bird.ErrSendRateLimited):
		http.Error(w, "límite de envíos a ese teléfono", http.StatusTooManyRequests)
	case errors.Is(err, ivr.ErrNoCallSlot):
		http.Error(w, "no hay cupo de llamada libre", http.StatusServiceUnavailable)
	default:
		http.Error(w, "la llamada no salió", http.StatusBadGateway)
	}
}
