package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	localrepo "github.com/neuro-bot/neuro-bot/internal/repository/local"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// IVRCallReader lee la constancia de llamadas IVR (local.CallRepo).
type IVRCallReader interface {
	ListCalls(ctx context.Context, from, to time.Time, phone, appointmentID string, limit int) ([]localrepo.CallRecord, error)
	DailySummary(ctx context.Context, from, to time.Time) ([]localrepo.CallDaySummary, error)
}

// IVRRecordingReader entrega las grabaciones (ivr.RecordingService).
type IVRRecordingReader interface {
	LocalFile(ctx context.Context, callID string) (string, bool, error)
	Recording(ctx context.Context, callID string) (*localrepo.IVRRecording, error)
	FreshURL(ctx context.Context, recordingID string) (string, error)
}

// IVRHandler expone la constancia del IVR por Telnyx en la API interna (con INTERNAL_API_KEY):
// verificar que se notifica a diario y escuchar una grabación ante un reclamo.
type IVRHandler struct {
	calls IVRCallReader
	recs  IVRRecordingReader
	now   func() time.Time
}

// NewIVRHandler arma el handler; recs puede ser nil (IVR por Bird: sin grabaciones propias).
func NewIVRHandler(calls IVRCallReader, recs IVRRecordingReader) *IVRHandler {
	return &IVRHandler{calls: calls, recs: recs, now: time.Now}
}

const ivrCallsLimit = 2000

// ivrRange lee [from, to) (YYYY-MM-DD) con el mismo tope que el resto de la API (92 días); por
// defecto, los últimos 7 días.
func (h *IVRHandler) ivrRange(r *http.Request) (time.Time, time.Time, error) {
	from, to, err := analyticsRangeFromRequest(r, 7, h.now())
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	loc := h.now().Location()
	f, _ := time.ParseInLocation("2006-01-02", from, loc)
	t, _ := time.ParseInLocation("2006-01-02", to, loc)
	return f, t, nil
}

// HandleCalls atiende GET /api/internal/ivr/calls?from&to[&phone|&appointment_id]. Teléfono enmascarado.
func (h *IVRHandler) HandleCalls(w http.ResponseWriter, r *http.Request) {
	from, to, err := h.ivrRange(r)
	if err != nil {
		http.Error(w, "invalid range", http.StatusBadRequest)
		return
	}
	q := r.URL.Query()
	calls, err := h.calls.ListCalls(r.Context(), from, to, q.Get("phone"), q.Get("appointment_id"), ivrCallsLimit)
	if err != nil {
		slog.Error("ivr calls", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	out := make([]map[string]interface{}, 0, len(calls))
	for _, c := range calls {
		item := map[string]interface{}{
			"call_id": c.CallID, "phone": utils.MaskPhone(c.Phone), "appointment_id": c.AppointmentID,
			"provider": c.Provider, "status": c.Status, "result": c.Result, "keys": c.Keys,
			"hangup_cause": c.HangupCause, "created_at": c.CreatedAt,
			"recording_local": c.HasLocalRecording, "recording_telnyx": c.HasTelnyxRecording,
		}
		if c.AnsweredAt != nil {
			item["answered_at"] = *c.AnsweredAt
		}
		if c.DurationSec != nil {
			item["duration_sec"] = *c.DurationSec
		}
		out = append(out, item)
	}
	writeJSON(w, map[string]interface{}{"from": from.Format("2006-01-02"), "to": to.Format("2006-01-02"), "calls": out})
}

// HandleSummary atiende GET /api/internal/ivr/calls/summary?from&to — por día.
func (h *IVRHandler) HandleSummary(w http.ResponseWriter, r *http.Request) {
	from, to, err := h.ivrRange(r)
	if err != nil {
		http.Error(w, "invalid range", http.StatusBadRequest)
		return
	}
	days, err := h.calls.DailySummary(r.Context(), from, to)
	if err != nil {
		slog.Error("ivr summary", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if days == nil {
		days = []localrepo.CallDaySummary{}
	}
	writeJSON(w, map[string]interface{}{"from": from.Format("2006-01-02"), "to": to.Format("2006-01-02"), "days": days})
}

// HandleRecording atiende GET /api/internal/ivr/recordings/{call_id}. La copia local; si aún no está pero
// sigue en Telnyx, 302 a un enlace temporal; si no, 404. Cada acceso queda en el log.
func (h *IVRHandler) HandleRecording(w http.ResponseWriter, r *http.Request) {
	callID := r.PathValue("call_id")
	if callID == "" || h.recs == nil {
		http.NotFound(w, r)
		return
	}
	slog.Info("ivr_recording_accessed", "call_id", callID, "ip", r.RemoteAddr) //nolint:gosec // G706: endpoint admin (X-API-Key); slog estructura los valores.
	if path, ok, err := h.recs.LocalFile(r.Context(), callID); err != nil {
		slog.Error("ivr recording", "call_id", callID, "error", err) //nolint:gosec // G706: endpoint admin (X-API-Key); slog estructura los valores.
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	} else if ok {
		w.Header().Set("Content-Type", "audio/mpeg")
		http.ServeFile(w, r, path) //nolint:gosec // G703: la ruta sale de la BD y el nombre es un hash del call_id, no texto del cliente.
		return
	}
	row, err := h.recs.Recording(r.Context(), callID)
	if err != nil || row == nil || row.TelnyxDeletedAt != nil || row.TelnyxRecordingID == "" {
		http.NotFound(w, r)
		return
	}
	url, err := h.recs.FreshURL(r.Context(), row.TelnyxRecordingID)
	if err != nil || url == "" {
		http.Error(w, "recording unavailable", http.StatusBadGateway)
		return
	}
	http.Redirect(w, r, url, http.StatusFound) //nolint:gosec // G710: el enlace lo entrega la API de Telnyx, no el cliente.
}

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Warn("ivr: escribir respuesta", "error", err)
	}
}
