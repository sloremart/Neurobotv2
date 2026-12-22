package api

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	localrepo "github.com/neuro-bot/neuro-bot/internal/repository/local"
)

// seedPendingRow deja en el WAL la fila de un aviso que nunca se despachó: el INSERT terminó tarde
// en el servidor y su petición dio 500 (lo que pasó con la base colgada).
func seedPendingRow(t *testing.T, inbox *memInbox, id, body string) {
	t.Helper()
	if _, err := inbox.InsertIfNotExists(context.Background(), id, "nectar:1234", body, nectarInboxType, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestRetry_PendingRowIsDispatched(t *testing.T) {
	inbox := newMemInbox()
	seedPendingRow(t, inbox, "e-late", inboundBody("e-late"))
	sink := &sinkRecorder{}
	h := newNectarHandler(inbox, sink)

	rec := postNotice(h, signedNotice(nectarTestSecret, inboundBody("e-late")))

	if rec.Code != http.StatusOK {
		t.Fatalf("código = %d", rec.Code)
	}
	if m, _ := sink.counts(); m != 1 {
		t.Fatalf("mensajes = %d: la fila pendiente se despacha al llegar su reintento", m)
	}
}

func TestRetry_DoneRowIsNotDispatched(t *testing.T) {
	inbox := newMemInbox()
	seedPendingRow(t, inbox, "e-done", inboundBody("e-done"))
	_ = inbox.MarkDone(context.Background(), "e-done")
	sink := &sinkRecorder{}
	h := newNectarHandler(inbox, sink)

	rec := postNotice(h, signedNotice(nectarTestSecret, inboundBody("e-done")))

	if m, c := sink.counts(); rec.Code != http.StatusOK || m+c != 0 {
		t.Fatalf("código = %d, despachos = %d: un aviso ya procesado no se repite", rec.Code, m+c)
	}
}

func TestRetry_SecondRetryNotDispatchedTwice(t *testing.T) {
	inbox := newMemInbox()
	seedPendingRow(t, inbox, "e-twice", inboundBody("e-twice"))
	sink := &sinkRecorder{}
	h := newNectarHandler(inbox, sink)

	for i := 0; i < 2; i++ {
		postNotice(h, signedNotice(nectarTestSecret, inboundBody("e-twice")))
	}

	if m, _ := sink.counts(); m != 1 {
		t.Fatalf("mensajes = %d, quería 1 (la fila sigue pendiente hasta que el worker la cierre)", m)
	}
}

func TestRetry_InFlightNotDispatched(t *testing.T) {
	inbox := newMemInbox()
	seedPendingRow(t, inbox, "e-fly", inboundBody("e-fly"))
	sink := &sinkRecorder{}
	h := newNectarHandler(inbox, sink)
	h.SetNectarSink(inFlightSink{sinkRecorder: sink, ids: map[string]bool{"e-fly": true}})

	postNotice(h, signedNotice(nectarTestSecret, inboundBody("e-fly")))

	if m, _ := sink.counts(); m != 0 {
		t.Fatalf("mensajes = %d: el pool ya lo tiene", m)
	}
}

func TestRetry_IsPendingErrorAcksWithoutDispatch(t *testing.T) {
	inbox := newMemInbox()
	seedPendingRow(t, inbox, "e-perr", inboundBody("e-perr"))
	inbox.pendingErr = errors.New("base lenta")
	sink := &sinkRecorder{}
	h := newNectarHandler(inbox, sink)

	rec := postNotice(h, signedNotice(nectarTestSecret, inboundBody("e-perr")))

	if m, _ := sink.counts(); rec.Code != http.StatusOK || m != 0 {
		t.Fatalf("código = %d, mensajes = %d: sin saber si está pendiente, lo recoge el barredor", rec.Code, m)
	}
}

// El hueco real: el NotificationManager ya atendió el botón y MarkDone falló (base lenta). El
// barredor vuelve a despachar la fila: no puede llegar otra vez al manager.
func TestDispatchNectar_HandledNotRedispatched(t *testing.T) {
	inbox := newMemInbox()
	inbox.failDone = errors.New("base lenta")
	sink := &sinkRecorder{}
	h := newNectarHandler(inbox, sink)
	notify := newFakeNectarNotifier("nectar:77")
	h.SetNectarNotifier(notify)
	body := buttonBody("e-btn-h", "Confirmar")

	if err := h.DispatchNectarNotice(context.Background(), body); err != nil {
		t.Fatal(err)
	}
	notify.waitResponse(t)
	inbox.mu.Lock()
	firstDone := inbox.doneCalls
	inbox.failDone = nil
	inbox.mu.Unlock()

	if err := h.DispatchNectarNotice(context.Background(), body); err != nil {
		t.Fatal(err)
	}

	select {
	case got := <-notify.responses:
		t.Fatalf("el botón llegó dos veces al NotificationManager: %v", got)
	default:
	}
	if !inbox.isDone("e-btn-h") || inbox.doneCalls != firstDone+1 {
		t.Fatalf("el segundo despacho solo debía reintentar MarkDone: done=%v intentos=%d→%d",
			inbox.isDone("e-btn-h"), firstDone, inbox.doneCalls)
	}
}

// Lo encolado al pool NO se da por atendido aquí: si el pool lo suelta, el barredor lo retoma (el
// dedupe de lo encolado es del pool).
func TestDispatchNectar_EnqueuedIsNotMarkedHandled(t *testing.T) {
	sink := &sinkRecorder{}
	h := newNectarHandler(newMemInbox(), sink)
	body := inboundBody("e-enq")

	for i := 0; i < 2; i++ {
		if err := h.DispatchNectarNotice(context.Background(), body); err != nil {
			t.Fatal(err)
		}
	}
	if m, _ := sink.counts(); m != 2 {
		t.Fatalf("mensajes = %d, quería 2", m)
	}
}

func TestNectarSeen_HasExpires(t *testing.T) {
	var s nectarSeen
	now := time.Now()
	s.claim("a", now)
	if !s.has("a", now.Add(time.Hour)) || s.has("b", now) {
		t.Fatal("has: lo anotado está, lo demás no")
	}
	if s.has("a", now.Add(nectarSeenTTL+time.Minute)) {
		t.Fatal("has: pasado el TTL ya no cuenta")
	}
}

// El WAL real sabe decir si una fila sigue pendiente: sin esto el reintento de un aviso guardado
// dejaría de despacharse en silencio.
var _ pendingChecker = (*localrepo.InboxRepo)(nil)
