package api

import (
	"context"
	"log/slog"
	"net/http"
)

// VoiceRecordingHandler atiende GET /api/internal/voice/recordings/{recording_id}: el audio guardado en el servidor
// de una llamada del canal de voz. Cada acceso queda en el log. file da la ruta, vacía si no está.
func VoiceRecordingHandler(file func(ctx context.Context, id string) (string, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("recording_id")
		slog.Info("voice_recording_accessed", "recording_id", id, "ip", r.RemoteAddr) //nolint:gosec // G706: endpoint admin (X-API-Key); slog estructura los valores.
		path, err := file(r.Context(), id)
		if err != nil {
			slog.Error("voice recording", "recording_id", id, "error", err) //nolint:gosec // G706: ídem.
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if path == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		http.ServeFile(w, r, path) //nolint:gosec // G703: la ruta sale de la BD y el nombre es un hash, no texto del cliente.
	}
}
