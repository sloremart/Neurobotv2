package worker

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/session"

	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Observabilidad de la salida a producción (2026-11-30): resultados, medicamentos y el menú (SIAU,
// imágenes, ubicación) solo dejaban eventos del chat, y no salían en /flow-trace ni /flow-stats. El
// worker copia esos eventos a la traza de la sesión, con los datos permitidos y sin PII.
func TestTraceChatEvents_MirrorsSelfServiceFlows(t *testing.T) {
	sink := &observability.CaptureSink{}
	stop := observability.StartCapture(sink)
	traceChatEvents("s1", "nectar:7", []statemachine.Event{
		{Type: "results_verification_failed", Data: map[string]interface{}{"attempt": 2}},
		{Type: "results_fallback_link", Data: map[string]interface{}{"reason": "locked"}},
		{Type: "results_sent", Data: map[string]interface{}{"study_type": "EMG"}},
		{Type: "menu_selected", Data: map[string]interface{}{"option": "siau"}},
		{Type: "medication_not_sanitas", Data: map[string]interface{}{"contract": "13"}},
		{Type: "evento_que_no_se_copia"},
	})
	stop()

	if ev := sink.FindStep("resultados", "verificacion_fallida"); ev == nil || ev.TraceID != "sess:s1" || ev.Attrs["n"] != 2 {
		t.Fatalf("verificación fallida con el intento: %+v", ev)
	}
	if ev := sink.FindStep("resultados", "enlace_portal"); ev == nil || ev.Reason != "locked" {
		t.Fatalf("enlace en vez del PDF con el motivo: %+v", ev)
	}
	if ev := sink.FindStep("resultados", "pdf_enviado"); ev == nil || ev.Reason != "" {
		t.Fatalf("PDF enviado, sin el tipo de estudio en la traza: %+v", ev)
	}
	if ev := sink.FindStep("menu", "opcion"); ev == nil || ev.Reason != "siau" {
		t.Fatalf("opción del menú: %+v", ev)
	}
	if ev := sink.FindStep("medicamentos", "entidad_no_habilitada"); ev == nil || ev.Attrs["contrato"] != "13" {
		t.Fatalf("medicamentos con entidad no habilitada: %+v", ev)
	}
	if n := len(sink.Events()); n != 5 {
		t.Fatalf("solo se copian los eventos de la tabla: %d", n)
	}
}

// Cada paso de la tabla está en el catálogo de la traza: uno desconocido se guardaría con un
// warning y el nivel por defecto.
func TestTraceChatEvents_AllStepsAreCataloged(t *testing.T) {
	for event, m := range chatEventTrace {
		if !observability.KnownStep(m.flow, m.step) {
			t.Errorf("%s → %s/%s no está en el catálogo", event, m.flow, m.step)
		}
	}
}

// Observabilidad (2026-11-30): un mensaje que no le llega al paciente quedaba solo en el log (salvo
// el 429). Ahora deja infra/send_undelivered en la traza de la sesión con el motivo, el paso y el
// tipo de mensaje: es el caso de soporte «el bot no me respondió».
func TestSendAndSave_PermanentFailureLeavesUndeliveredTrace(t *testing.T) {
	sink := &observability.CaptureSink{}
	stop := observability.StartCapture(sink)
	sender := &mockMessageSender{sendErr: &bird.APIError{Status: 422, Body: "InvalidPayload"}}
	pool := retryTestPool(sender, &mockSessionMgmt{})
	sess := &session.Session{ID: "s-perm", PhoneNumber: "+573001234567", CurrentState: statemachine.StateMainMenu}

	pool.sendAndSave(context.Background(), sess, sess.PhoneNumber, textResult())
	time.Sleep(100 * time.Millisecond)
	stop()

	ev := sink.FindStep("infra", "send_undelivered")
	if ev == nil || ev.TraceID != "sess:s-perm" || ev.Reason != "permanent" || ev.Attrs["msg_type"] != "text" {
		t.Fatalf("traza del mensaje no entregado: %+v", ev)
	}
}

func TestRetrySend_ExhaustedLeavesUndeliveredTrace(t *testing.T) {
	sink := &observability.CaptureSink{}
	stop := observability.StartCapture(sink)
	pool, f, sess := newNectarRetryPool(t, status(http.StatusBadGateway))
	pool.retryDelay = 20 * time.Millisecond

	pool.sendAndSave(context.Background(), sess, sess.PhoneNumber, textResult())
	waitAttempts(t, f, 3, 200*time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	stop()

	ev := sink.FindStep("infra", "send_undelivered")
	if ev == nil || ev.Reason != "retries_exhausted" {
		t.Fatalf("traza tras agotar los reintentos: %+v", ev)
	}
	if n := sink.CountStep("infra", "send_undelivered"); n != 1 {
		t.Fatalf("una sola traza por mensaje perdido: %d", n)
	}
}

// Observabilidad (2026-11-30): el cambio de paso de cada turno iba en debug y en producción (info) no
// se veía. Sale en info con sesión, conversación, pasos y cuántos mensajes y eventos llevó el turno.
func TestLogStateTransition_IsInfoWithIDs(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	sess := &session.Session{ID: "s9", PhoneNumber: "nectar:44", ConversationID: "44", RetryCount: 1}
	logStateTransition(sess, "nectar:44", statemachine.StateMainMenu,
		&statemachine.StateResult{NextState: statemachine.StateAskClientType})

	out := buf.String()
	for _, want := range []string{`"msg":"state_transition"`, `"level":"INFO"`, `"session_id":"s9"`, `"conversation_id":"44"`, `"from":"MAIN_MENU"`, `"to":"ASK_CLIENT_TYPE"`} {
		if !strings.Contains(out, want) {
			t.Errorf("falta %s en %s", want, out)
		}
	}
}
