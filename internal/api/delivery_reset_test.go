package api

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/notifications"
	"github.com/neuro-bot/neuro-bot/internal/testutil/fakenectar"
	"github.com/neuro-bot/neuro-bot/internal/worker"
)

// H150-2: el contador de fallos de entrega NO tenia marcha atras. Se resetea solo con un
// delivered/read de un saliente, pero cuando el teléfono cruza el umbral los templates programados
// se SUPRIMEN — no sale ningun saliente, no llega ningun delivered, el contador no baja nunca.
// Para un paciente que solo RECIBE recordatorios eso es una exclusion permanente y silenciosa.
//
// El comentario de delivery_repo.go decia "o el numero escribio — prueba de WhatsApp", pero ese
// camino NO existia: ningun webhook de ENTRADA llamaba a RecordSuccess. Un mensaje entrante es la
// prueba mas barata y directa de que el numero tiene WhatsApp: no cuesta ningun envio.
func TestHandleWhatsApp_InboundMessageResetsDeliveryFailures(t *testing.T) {
	const secret = "test-secret"
	birdClient := &bird.Client{WebhookSecret: secret}
	pool := worker.NewMessageWorkerPool(1, 10)
	h := NewWebhookHandler(birdClient, pool, nil, &config.Config{})
	tracker := &mockDeliveryTracker{}
	h.SetDeliveryTracker(tracker)

	event := bird.WebhookEvent{
		Payload: bird.WebhookPayload{
			ID:        "msg-in-reset-1",
			Direction: "inbound",
			Sender:    bird.SenderInfo{Contacts: []bird.Contact{{IdentifierValue: "+573001234567"}}},
			Body:      bird.MessageBody{Type: "text", Text: bird.TextBody{Text: "Hola"}},
		},
	}
	body, _ := json.Marshal(event)
	rec := httptest.NewRecorder()
	h.HandleWhatsApp(rec, signedRequest("POST", "/api/webhooks/whatsapp", body, secret))

	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	if len(tracker.successes) != 1 {
		t.Errorf("un mensaje ENTRANTE prueba que el numero tiene WhatsApp y debe resetear el contador; "+
			"se registro %d veces (%v) — sin esto, un paciente que nunca escribe queda sin recordatorios para siempre",
			len(tracker.successes), tracker.successes)
	}
}

// Recordatorio fallido (pending Unsent bajo el teléfono): en Bird el texto libre del paciente sigue
// el flujo normal —va al worker— y el pending queda intacto para el IVR (regla del dueño).
func TestHandleWhatsApp_UnsentPendingTextGoesToWorker(t *testing.T) {
	const secret = "test-secret"
	const phone = "+573001234567"
	birdClient := &bird.Client{WebhookSecret: secret}
	pool := worker.NewMessageWorkerPool(1, 10)
	nm := notifications.NewNotificationManager(birdClient, nil, &config.Config{})
	nm.RegisterPending(notifications.PendingNotification{Type: "confirmation", Phone: phone, AppointmentID: "APT001", Unsent: true})
	t.Cleanup(func() {
		if p, ok := nm.LoadPendingForTest(phone); ok {
			p.Timer.Stop()
		}
	})
	h := NewWebhookHandler(birdClient, pool, nm, &config.Config{})

	event := bird.WebhookEvent{
		Payload: bird.WebhookPayload{
			ID:        "msg-in-unsent-1",
			Direction: "inbound",
			Sender:    bird.SenderInfo{Contacts: []bird.Contact{{IdentifierValue: phone}}},
			Body:      bird.MessageBody{Type: "text", Text: bird.TextBody{Text: "Hola"}},
		},
	}
	body, _ := json.Marshal(event)
	h.HandleWhatsApp(httptest.NewRecorder(), signedRequest("POST", "/api/webhooks/whatsapp", body, secret))

	if size, _ := pool.QueueStats(); size != 1 {
		t.Fatalf("el texto libre va al worker, encolados=%d", size)
	}
	p, ok := nm.LoadPendingForTest(phone)
	if !ok || p.InvalidInputs != 0 {
		t.Fatalf("el pending sigue intacto: %+v %v", p, ok)
	}
	if ivr := nm.GetPendingForIVR(); len(ivr) != 1 {
		t.Fatalf("y el IVR lo sigue viendo: %+v", ivr)
	}
}

// Recordatorio fallido + postback de OTRA plantilla («Agendar» de una lista de espera): en Bird no se
// lo come HandleResponse (handleConfirmation no tiene caso y perdería la cita del IVR); va al worker.
func TestHandleWhatsApp_UnsentPendingOtherTemplatePostbackGoesToWorker(t *testing.T) {
	const secret = "test-secret"
	const phone = "+573001234567"
	birdClient := &bird.Client{WebhookSecret: secret}
	pool := worker.NewMessageWorkerPool(1, 10)
	nm := notifications.NewNotificationManager(birdClient, nil, &config.Config{})
	nm.RegisterPending(notifications.PendingNotification{Type: "confirmation", Phone: phone, AppointmentID: "APT001", Unsent: true})
	t.Cleanup(func() {
		if p, ok := nm.LoadPendingForTest(phone); ok {
			p.Timer.Stop()
		}
	})
	h := NewWebhookHandler(birdClient, pool, nm, &config.Config{})

	body := []byte(`{"payload":{"id":"msg-in-unsent-2","direction":"incoming",
	  "sender":{"contacts":[{"identifierValue":"` + phone + `"}]},
	  "body":{"type":"text","text":{"text":"Agendar","actions":[{"type":"postback","postback":{"payload":"wl_schedule"}}]}}}}`)
	var ev bird.WebhookEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		t.Fatal(err)
	}
	if m := bird.ParseInboundMessage(ev); !m.IsPostback || m.PostbackPayload != "wl_schedule" {
		t.Fatalf("la premisa: es un postback de notificación, got %+v", m)
	}
	h.HandleWhatsApp(httptest.NewRecorder(), signedRequest("POST", "/api/webhooks/whatsapp", body, secret))

	if size, _ := pool.QueueStats(); size != 1 {
		t.Fatalf("va al worker, encolados=%d", size)
	}
	if ivr := nm.GetPendingForIVR(); len(ivr) != 1 || ivr[0].Phone != phone {
		t.Fatalf("el pending sigue para el IVR: %+v", ivr)
	}
}

// Lo mismo por Néctar: quien escribe por la línea nueva tiene WhatsApp. El contador guarda el
// teléfono con «+» y Néctar lo entrega sin él.
func TestNectarInbound_ResetsDeliveryFailures(t *testing.T) {
	for _, tc := range []struct {
		name    string
		contact bird.NectarContact
		want    []string
	}{
		{"con número", bird.NectarContact{Identifier: "573001112233"}, []string{"+573001112233"}},
		{"número oculto", bird.NectarContact{BSUID: "CO.ABC123"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := &sinkRecorder{}
			h := newNectarContactHandler(newMemInbox(), sink, &fakenectar.Bridge{ContactValue: tc.contact})
			tracker := &mockDeliveryTracker{}
			h.SetDeliveryTracker(tracker)

			postNotice(h, signedNotice(nectarTestSecret, inboundBody("e-reset")))

			if !slices.Equal(tracker.successes, tc.want) {
				t.Errorf("reinicios = %v, quiero %v", tracker.successes, tc.want)
			}
			if m, _ := sink.counts(); m != 1 {
				t.Errorf("el mensaje sigue al worker, got %d", m)
			}
		})
	}
}

// Estado de entrega por Néctar: solo lo que dice algo del NÚMERO mueve el contador. Un rechazo por
// otra causa (plantilla mal armada, ventana cerrada, tope de Meta) bloquearía a pacientes sanos.
func TestNectarDeliveryStatus_CountsOnlyTheNumber(t *testing.T) {
	const phone = "+573001112233"
	sunk := []string{phone + "|failed"}
	for _, tc := range []struct {
		name, delivery    string
		failures, resets  []string
		hidden, sentTwice bool
		wantContactAsked  int
	}{
		{name: "entregado", delivery: `"status":"delivered"`, resets: []string{phone}, wantContactAsked: 1},
		{name: "leído", delivery: `"status":"read"`, resets: []string{phone}, wantContactAsked: 1},
		{name: "número sin WhatsApp", delivery: `"status":"failed","reason":"meta_rejected","meta_error_code":131026`, failures: sunk, wantContactAsked: 1},
		{name: "el mismo fallo dos veces cuenta una", delivery: `"status":"failed","meta_error_code":131026`, failures: sunk, sentTwice: true, wantContactAsked: 1},
		{name: "plantilla mal armada", delivery: `"status":"failed","reason":"meta_rejected","meta_error_code":132000`},
		{name: "fallo sin código", delivery: `"status":"failed","reason":"meta_rejected"`},
		{name: "no se sabe si salió", delivery: `"status":"failed","reason":"unknown_outcome"`},
		{name: "enviado no prueba nada", delivery: `"status":"sent"`},
		{name: "número oculto", delivery: `"status":"delivered"`, hidden: true, wantContactAsked: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fb := &fakenectar.Bridge{ContactValue: bird.NectarContact{Identifier: phone[1:]}}
			if tc.hidden {
				fb.ContactValue = bird.NectarContact{BSUID: "CO.ABC123"}
			}
			sink := &sinkRecorder{}
			inbox := newMemInbox()
			h := newNectarContactHandler(inbox, sink, fb)
			tracker := &mockDeliveryTracker{}
			h.SetDeliveryTracker(tracker)
			h.deliveryRun = func(job func()) { job() } // en línea: la prueba lee el resultado al volver

			ids := []string{"e-1"}
			if tc.sentTwice {
				ids = append(ids, "e-2")
			}
			for _, id := range ids {
				postNotice(h, signedNotice(nectarTestSecret, `{"event_id":"`+id+`","kind":"estado_de_entrega","conversation_id":1,`+
					`"occurred_at":"2026-12-14T15:00:00Z","delivery":{"message_id":5,"idempotency_key":"k",`+tc.delivery+`}}`))
				if inbox.insertCount() != 0 {
					t.Errorf("el estado de entrega %s no pasa por el WAL", id)
				}
			}

			if !slices.Equal(tracker.failures, tc.failures) || !slices.Equal(tracker.successes, tc.resets) {
				t.Errorf("fallos %v reinicios %v; quiero %v y %v", tracker.failures, tracker.successes, tc.failures, tc.resets)
			}
			if got := len(fb.ContactQuestions()); got != tc.wantContactAsked {
				t.Errorf("preguntas por el contacto = %d, quiero %d", got, tc.wantContactAsked)
			}
			if m, c := sink.counts(); m+c != 0 {
				t.Error("no se despacha al worker")
			}
		})
	}
}
