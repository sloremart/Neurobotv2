package api

import (
	"context"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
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
	if m, _ := sink.counts(); m != 0 || len(notify.invalid) != 1 {
		t.Fatalf("mensajes %d, inválidas %v", m, notify.invalid)
	}
}
