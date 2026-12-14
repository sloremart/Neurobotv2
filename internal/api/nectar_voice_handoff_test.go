package api

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/notifications"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/statemachine/handlers"
	"github.com/neuro-bot/neuro-bot/internal/testutil/fakenectar"
)

func voiceTextBody(eventID, text string) string {
	return `{"event_id":"` + eventID + `","kind":"mensaje_entrante","conversation_id":77,
	  "occurred_at":"2026-10-29T15:42:07Z","message":{"id":91,"external_id":"wamid.V","sequence":4,
	  "kind":"text","text":"` + text + `"}}`
}

// pendingHandler tiene un recordatorio en espera bajo la conversación 77.
func pendingHandler(provider string) (*WebhookHandler, *sinkRecorder, *memInbox, *fakeNectarNotifier) {
	sink := &sinkRecorder{}
	inbox := newMemInbox()
	h := newNectarContactHandler(inbox, sink, &fakenectar.Bridge{ContactValue: bird.NectarContact{Identifier: "573000000000"}})
	h.cfg.VoiceAgentProvider = provider
	notify := newFakeNectarNotifier("nectar:77")
	h.SetNectarNotifier(notify)
	return h, sink, inbox, notify
}

// El botón del paso desde la llamada va al worker sin tocar el recordatorio en espera, y un «Confirmar»
// posterior lo resuelve como siempre.
func TestNectarInbound_VoiceHandoff_KeepsPendingReminder(t *testing.T) {
	h, sink, inbox, notify := pendingHandler(config.VoiceAgentTelnyx)

	postNotice(h, signedNotice(nectarTestSecret, buttonBody("e-voz-1", handlers.VoiceHandoffButton)))
	postNotice(h, signedNotice(nectarTestSecret, voiceTextBody("e-voz-2", "seguir con mi cita")))
	postNotice(h, signedNotice(nectarTestSecret, buttonBody("e-voz-1", handlers.VoiceHandoffButton))) // repetido por Néctar
	if m, _ := sink.counts(); m != 2 {
		t.Fatalf("pulsado y escrito van al worker una vez cada uno, got %d", m)
	}
	if !handlers.IsVoiceHandoff(sink.messages[0]) || !handlers.IsVoiceHandoff(sink.messages[1]) {
		t.Fatalf("el worker debe reconocerlos: %+v", sink.messages)
	}
	if len(notify.invalid) != 0 || len(notify.adoptCalls()) != 0 || !notify.HasPending("nectar:77") {
		t.Fatalf("el recordatorio no se toca: inválidas %v, adopciones %v", notify.invalid, notify.adoptCalls())
	}
	if len(notify.letThrough) != 2 || notify.letThrough[0] != "nectar:77" {
		t.Fatalf("el toque deja pasar los mensajes siguientes: %v", notify.letThrough)
	}
	if inbox.isDone("e-voz-1") {
		t.Error("la fila del WAL la cierra el worker")
	}

	postNotice(h, signedNotice(nectarTestSecret, buttonBody("e-voz-3", "Confirmar")))
	if got := notify.waitResponse(t); got != [3]string{"nectar:77", "confirm", "77"} {
		t.Fatalf("HandleResponse%v", got)
	}
}

// El replay del WAL clasifica igual que el camino HTTP.
func TestNectarReplay_VoiceHandoff_GoesToWorker(t *testing.T) {
	h, sink, _, notify := pendingHandler(config.VoiceAgentTelnyx)
	if err := h.DispatchNectarNotice(context.Background(), buttonBody("e-voz-4", handlers.VoiceHandoffButton)); err != nil {
		t.Fatal(err)
	}
	if m, _ := sink.counts(); m != 1 || len(notify.invalid) != 0 {
		t.Fatalf("al worker sin tocar el recordatorio: %d, %v", m, notify.invalid)
	}
}

// Con el agente de voz apagado, como hoy: no es un botón del recordatorio y se reenvían los suyos.
func TestNectarInbound_VoiceHandoff_ProviderOff_SameAsToday(t *testing.T) {
	h, sink, _, notify := pendingHandler("")
	postNotice(h, signedNotice(nectarTestSecret, buttonBody("e-voz-5", handlers.VoiceHandoffButton)))
	if m, _ := sink.counts(); m != 0 || len(notify.invalid) != 1 || len(notify.letThrough) != 0 {
		t.Fatalf("mensajes %d, inválidas %v", m, notify.invalid)
	}
}

// realPendingHandler es pendingHandler con el NotificationManager de verdad; confirms cuenta las citas
// confirmadas en SIESA.
func realPendingHandler(t *testing.T) (*WebhookHandler, *sinkRecorder, *notifications.NotificationManager, *atomic.Int32) {
	t.Helper()
	confirms := &atomic.Int32{}
	repo := &mockApptRepoAPI{
		findByIDFn: func(context.Context, string) (*domain.Appointment, error) {
			a := adminAppt("A1")
			return &a, nil
		},
		confirmBatchFn: func(context.Context, []string, string, string) error {
			confirms.Add(1)
			return nil
		},
	}
	sink := &sinkRecorder{}
	h := newNectarContactHandler(newMemInbox(), sink, &fakenectar.Bridge{ContactValue: bird.NectarContact{Identifier: "573000000000"}})
	h.cfg.VoiceAgentProvider = config.VoiceAgentTelnyx
	nm := notifications.NewNotificationManager(h.birdClient, services.NewAppointmentService(repo, nil), h.cfg)
	nm.RegisterPending(notifications.PendingNotification{Type: "confirmation", Phone: "nectar:77", AppointmentID: "A1"})
	t.Cleanup(func() {
		if p, ok := nm.LoadPendingForTest("nectar:77"); ok && p.Timer != nil {
			p.Timer.Stop()
		}
	})
	h.SetNectarNotifier(nm)
	return h, sink, nm, confirms
}

// Tras el toque el paciente puede agendar entero con el recordatorio en espera: sus botones y textos llegan al
// worker (más de los 3 que antes escalaban), los del flujo no confirman la cita recordada y «Confirmar» sí.
func TestNectarInbound_VoiceHandoff_SchedulingAdvancesWithReminder(t *testing.T) {
	h, sink, nm, confirms := realPendingHandler(t)
	bodies := []string{buttonBody("e-f-0", handlers.VoiceHandoffButton)}
	for i, id := range []string{"ct_2", "booking_confirm", "booking_change", "confirm", "cancel", "reschedule", "agendar"} {
		bodies = append(bodies, buttonBody(fmt.Sprintf("e-f-b%d", i), id))
	}
	for i, text := range []string{"1000000000", "Sanitas", "Confirmar", "seguir con mi cita"} { // el último: otro toque, a mitad de paso
		bodies = append(bodies, voiceTextBody(fmt.Sprintf("e-f-t%d", i), text))
	}
	for i, b := range bodies {
		postNotice(h, signedNotice(nectarTestSecret, b))
		if m, _ := sink.counts(); m != i+1 {
			t.Fatalf("el mensaje %d no llegó al worker (%d): %s", i+1, m, b)
		}
	}
	nm.WaitResponses(0)
	if p, ok := nm.LoadPendingForTest("nectar:77"); !ok || p.InvalidInputs != 0 || confirms.Load() != 0 {
		t.Fatalf("el recordatorio no se toca: ok=%v confirmadas=%d %+v", ok, confirms.Load(), p)
	}

	postNotice(h, signedNotice(nectarTestSecret, buttonBody("e-f-fin", "Confirmar")))
	waitFor(t, "la cita recordada se confirma", func() bool { return confirms.Load() == 1 && !nm.HasPending("nectar:77") })
	if m, _ := sink.counts(); m != len(bodies) {
		t.Fatalf("el botón del recordatorio no va al worker: %d", m)
	}
}

// Sin el toque, lo de siempre: el recordatorio se queda con los mensajes y su «confirm» lo resuelve.
func TestNectarInbound_ReminderWithoutTap_SameAsToday(t *testing.T) {
	h, sink, nm, confirms := realPendingHandler(t)
	postNotice(h, signedNotice(nectarTestSecret, buttonBody("e-s-1", "ct_2")))
	postNotice(h, signedNotice(nectarTestSecret, voiceTextBody("e-s-2", "hola")))
	if p, _ := nm.LoadPendingForTest("nectar:77"); p == nil || p.InvalidInputs != 2 {
		t.Fatalf("pending = %+v", p)
	}
	postNotice(h, signedNotice(nectarTestSecret, buttonBody("e-s-3", "confirm")))
	waitFor(t, "la cita se confirma", func() bool { return confirms.Load() == 1 })
	if m, _ := sink.counts(); m != 0 {
		t.Fatalf("nada llega al worker, got %d", m)
	}
}
