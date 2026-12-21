package api

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/dbbreaker"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
	"github.com/neuro-bot/neuro-bot/internal/testutil/fakenectar"
)

// breakerClock es un reloj que las pruebas adelantan a mano.
type breakerClock struct {
	mu sync.Mutex
	t  time.Time
}

func newBreakerClock() *breakerClock {
	return &breakerClock{t: time.Date(2026, 12, 21, 9, 14, 0, 0, time.UTC)}
}

func (c *breakerClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *breakerClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newBreakerHandler(inbox *memInbox, sink *sinkRecorder) (*WebhookHandler, *dbbreaker.Breaker, *breakerClock) {
	h := newNectarHandler(inbox, sink)
	clock := newBreakerClock()
	b := dbbreaker.New(clock.Now)
	h.SetLocalDBBreaker(b)
	return h, b, clock
}

func openDBBreaker(b *dbbreaker.Breaker) {
	for i := 0; i < dbbreaker.FailuresToOpen; i++ {
		b.Failure()
	}
}

// hangUntilDeadline imita la base colgada: el INSERT no vuelve hasta que vence su contexto.
func hangUntilDeadline(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// La escritura del WAL no hereda la cancelación del cliente: si Néctar corta, el INSERT termina
// (o vence su propio plazo), no queda a medias.
func TestNotice_WriteNotCancelledByClient(t *testing.T) {
	inbox := newMemInbox()
	inbox.onInsert = func(ctx context.Context) error { return ctx.Err() }
	sink := &sinkRecorder{}
	h, _, _ := newBreakerHandler(inbox, sink)

	req := signedNotice(nectarTestSecret, inboundBody("e-cancel"))
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	rec := postNotice(h, req.WithContext(ctx))

	if rec.Code != http.StatusOK {
		t.Fatalf("código = %d, quería 200", rec.Code)
	}
	if m, _ := sink.counts(); m != 1 {
		t.Fatalf("mensajes encolados = %d, quería 1", m)
	}
}

func TestNotice_WriteTimesOutAndOpensBreaker(t *testing.T) {
	inbox := newMemInbox()
	inbox.onInsert = hangUntilDeadline
	h, b, _ := newBreakerHandler(inbox, &sinkRecorder{})
	h.nectarWriteTimeout = 30 * time.Millisecond

	for _, id := range []string{"e-t1", "e-t2", "e-t3"} {
		start := time.Now()
		rec := postNotice(h, signedNotice(nectarTestSecret, inboundBody(id)))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("%s: código = %d, quería 500", id, rec.Code)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("%s: tardó %s, debía fallar por su plazo corto", id, d)
		}
	}
	if !b.Open() {
		t.Fatal("tres escrituras vencidas debían abrir el disyuntor")
	}
}

// Sin línea vieja, registerNoticeLine no toca MySQL: su nil no puede contar como éxito ni
// reiniciar la cuenta de fallos del INSERT.
func TestNotice_KnownLineDoesNotResetFailures(t *testing.T) {
	inbox := newMemInbox()
	inbox.failing = context.DeadlineExceeded
	h, b, _ := newBreakerHandler(inbox, &sinkRecorder{})

	for _, id := range []string{"e-k1", "e-k2", "e-k3"} {
		postNotice(h, signedNotice(nectarTestSecret, inboundBody(id)))
	}
	if !b.Open() {
		t.Fatal("tres INSERT fallidos seguidos debían abrir el disyuntor")
	}
}

func TestNotice_BreakerOpenReturns503WithoutTouchingDB(t *testing.T) {
	inbox := newMemInbox()
	sink := &sinkRecorder{}
	h, b, _ := newBreakerHandler(inbox, sink)
	openDBBreaker(b)

	rec := postNotice(h, signedNotice(nectarTestSecret, inboundBody("e-503")))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("código = %d, quería 503", rec.Code)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"status":"retry","reason":"local_db_down"}` {
		t.Fatalf("cuerpo = %s", got)
	}
	if inbox.insertCount() != 0 {
		t.Fatalf("el WAL se tocó %d veces con el disyuntor abierto", inbox.insertCount())
	}
	if m, c := sink.counts(); m != 0 || c != 0 {
		t.Fatalf("no debía despachar nada: mensajes=%d comandos=%d", m, c)
	}
}

func TestNotice_BreakerOpenFourthNoticeAnswersAgent(t *testing.T) {
	inbox := newMemInbox()
	h, b, _ := newBreakerHandler(inbox, &sinkRecorder{})
	openDBBreaker(b)

	rec := postNotice(h, signedNotice(nectarTestSecret, openedBody))

	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"respuesta_va_a":"agent"}` {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if inbox.insertCount() != 0 {
		t.Fatalf("el WAL se tocó %d veces con el disyuntor abierto", inbox.insertCount())
	}
}

func TestNotice_SuccessfulWriteClosesBreaker(t *testing.T) {
	inbox := newMemInbox()
	sink := &sinkRecorder{}
	h, b, clock := newBreakerHandler(inbox, sink)
	openDBBreaker(b)
	clock.Add(dbbreaker.TrialEvery)

	rec := postNotice(h, signedNotice(nectarTestSecret, inboundBody("e-trial-ok")))

	if rec.Code != http.StatusOK || b.Open() {
		t.Fatalf("código = %d, abierto = %v; la prueba buena debía cerrar", rec.Code, b.Open())
	}
	if m, _ := sink.counts(); m != 1 {
		t.Fatalf("mensajes = %d, quería 1", m)
	}
}

func TestNotice_TrialThatFailsKeepsOpen(t *testing.T) {
	inbox := newMemInbox()
	inbox.failing = context.DeadlineExceeded
	h, b, clock := newBreakerHandler(inbox, &sinkRecorder{})
	openDBBreaker(b)
	clock.Add(dbbreaker.TrialEvery)

	rec := postNotice(h, signedNotice(nectarTestSecret, inboundBody("e-trial-bad")))

	if rec.Code != http.StatusInternalServerError || !b.Open() {
		t.Fatalf("código = %d, abierto = %v; la prueba mala debía dejarlo abierto", rec.Code, b.Open())
	}
	if rec2 := postNotice(h, signedNotice(nectarTestSecret, inboundBody("e-after"))); rec2.Code != http.StatusServiceUnavailable {
		t.Fatalf("tras la prueba mala, código = %d, quería 503", rec2.Code)
	}
}

func TestNotice_NonDownErrorDoesNotOpen(t *testing.T) {
	inbox := newMemInbox()
	inbox.failing = errors.New("boom")
	h, b, _ := newBreakerHandler(inbox, &sinkRecorder{})

	for _, id := range []string{"e-b1", "e-b2", "e-b3", "e-b4", "e-b5"} {
		if rec := postNotice(h, signedNotice(nectarTestSecret, inboundBody(id))); rec.Code != http.StatusInternalServerError {
			t.Fatalf("%s: código = %d", id, rec.Code)
		}
	}
	if b.Open() {
		t.Fatal("un error que no es de base caída no abre el disyuntor")
	}
}

// El INSERT del cuarto aviso también tiene plazo: no cuelga sin fin con la base trabada.
func TestNotice_FourthNoticeInsertHasDeadline(t *testing.T) {
	inbox := newMemInbox()
	var hadDeadline bool
	inbox.onInsert = func(ctx context.Context) error {
		_, hadDeadline = ctx.Deadline()
		return nil
	}
	h, _, _ := newBreakerHandler(inbox, &sinkRecorder{})

	rec := postNotice(h, signedNotice(nectarTestSecret, openedBody))

	if rec.Code != http.StatusOK {
		t.Fatalf("código = %d", rec.Code)
	}
	if !hadDeadline {
		t.Fatal("el INSERT del cuarto aviso corrió sin plazo")
	}
}

// Rechazados: el primero se registra ya; los siguientes se cuentan y salen juntos pasado 1 min.
func TestNotice_BreakerRejectedWarnsOncePerMinute(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	// Reloj aparte para el aviso: adelantar el del disyuntor concedería una prueba y el aviso
	// siguiente ya no se rechazaría.
	h, b, _ := newBreakerHandler(newMemInbox(), &sinkRecorder{})
	clock := newBreakerClock()
	h.breakerWarnNow = clock.Now
	openDBBreaker(b)

	const msg = "nectar: aviso rechazado, la base local no responde"
	for _, id := range []string{"e-w1", "e-w2", "e-w3", "e-w4", "e-w5"} {
		postNotice(h, signedNotice(nectarTestSecret, inboundBody(id)))
	}
	if n := strings.Count(buf.String(), msg); n != 1 {
		t.Fatalf("avisos en el primer minuto = %d, quería 1", n)
	}
	clock.Add(61 * time.Second)
	postNotice(h, signedNotice(nectarTestSecret, inboundBody("e-w6")))
	if n := strings.Count(buf.String(), msg); n != 2 {
		t.Fatalf("avisos tras 1 min = %d, quería 2", n)
	}
	if !strings.Contains(buf.String(), "rejected=5") {
		t.Fatalf("el segundo aviso debía contar los 5 rechazados desde el anterior:\n%s", buf.String())
	}
}

const deliveryBody = `{"event_id":"e-dl","kind":"estado_de_entrega","conversation_id":77,` +
	`"occurred_at":"2026-12-21T14:20:00Z","delivery":{"message_id":5,"idempotency_key":"k","status":"read"}}`

// newDeliveryHandler: contacto ya en caché (no pregunta a Néctar) y el trabajo de fondo en línea.
func newDeliveryHandler(inbox *memInbox) (*WebhookHandler, *mockDeliveryTracker, *dbbreaker.Breaker) {
	h, b, _ := newBreakerHandler(inbox, &sinkRecorder{})
	tracker := &mockDeliveryTracker{}
	h.SetDeliveryTracker(tracker)
	h.deliveryRun = func(job func()) { job() }
	h.nectarContacts.put(77, nectarContactEntry{contact: bird.NectarContact{Identifier: "573001112233"}, at: time.Now()})
	return h, tracker, b
}

func TestDeliveryStatus_NeverTouchesWAL(t *testing.T) {
	inbox := newMemInbox()
	inbox.failing = errors.New("base caída")
	h, _, _ := newDeliveryHandler(inbox)

	rec := postNotice(h, signedNotice(nectarTestSecret, deliveryBody))

	if rec.Code != http.StatusOK {
		t.Fatalf("código = %d: un estado de entrega nunca da error", rec.Code)
	}
	if cl := rec.Header().Get("Content-Length"); cl != "0" {
		t.Fatalf("Content-Length = %q, quería 0 (Néctar suelta su carril al leer el fin del cuerpo)", cl)
	}
	if inbox.insertCount() != 0 || inbox.doneCalls != 0 {
		t.Fatalf("WAL tocado: inserts=%d done=%d", inbox.insertCount(), inbox.doneCalls)
	}
}

func TestDeliveryStatus_RecordedInBackground(t *testing.T) {
	h, tracker, _ := newDeliveryHandler(newMemInbox())
	postNotice(h, signedNotice(nectarTestSecret, deliveryBody))
	if len(tracker.successes) != 1 {
		t.Fatalf("entregas anotadas = %d, quería 1", len(tracker.successes))
	}
}

func TestDeliveryStatus_DuplicateEventIgnored(t *testing.T) {
	h, _, _ := newDeliveryHandler(newMemInbox())
	runs := 0
	h.deliveryRun = func(job func()) { runs++; job() }
	for i := 0; i < 2; i++ {
		if rec := postNotice(h, signedNotice(nectarTestSecret, deliveryBody)); rec.Code != http.StatusOK {
			t.Fatalf("código = %d", rec.Code)
		}
	}
	if runs != 1 {
		t.Fatalf("trabajos lanzados = %d: el reintento del mismo aviso no se procesa otra vez", runs)
	}
}

func TestDeliveryStatus_BreakerOpenIsDroppedWith200(t *testing.T) {
	h, tracker, b := newDeliveryHandler(newMemInbox())
	openDBBreaker(b)
	rec := postNotice(h, signedNotice(nectarTestSecret, deliveryBody))
	if rec.Code != http.StatusOK || len(tracker.successes) != 0 {
		t.Fatalf("código = %d, anotadas = %d: con la base caída se acusa y se descarta", rec.Code, len(tracker.successes))
	}
}

func TestDeliveryStatus_NoSlotIsDropped(t *testing.T) {
	h, tracker, _ := newDeliveryHandler(newMemInbox())
	for i := 0; i < cap(h.deliverySlots); i++ {
		h.deliverySlots <- struct{}{}
	}
	rec := postNotice(h, signedNotice(nectarTestSecret, deliveryBody))
	if rec.Code != http.StatusOK || len(tracker.successes) != 0 {
		t.Fatalf("código = %d, anotadas = %d: sin cupo se descarta", rec.Code, len(tracker.successes))
	}
}

// El plazo vencido del llamador no es «Néctar inalcanzable»: no puede cortar los contactos de toda la línea.
func TestNectarContact_ParentDeadlineDoesNotMarkLineUnreachable(t *testing.T) {
	fb := &fakenectar.Bridge{ContactErr: context.DeadlineExceeded}
	h := newNectarContactHandler(newMemInbox(), &sinkRecorder{}, fb)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	h.nectarContact(ctx, 901)

	if h.nectarContacts.unreachable(nectar.LineMain, time.Now()) {
		t.Fatal("la línea quedó marcada como inalcanzable por un plazo que venció en el llamador")
	}
}

// Un cuarto aviso que escribe bien también es una prueba buena: cierra el disyuntor.
func TestNotice_FourthNoticeTrialSuccessCloses(t *testing.T) {
	h, b, clock := newBreakerHandler(newMemInbox(), &sinkRecorder{})
	openDBBreaker(b)
	clock.Add(dbbreaker.TrialEvery)

	rec := postNotice(h, signedNotice(nectarTestSecret, openedBody))

	if rec.Code != http.StatusOK || b.Open() {
		t.Fatalf("código = %d, abierto = %v", rec.Code, b.Open())
	}
}

// failingLineStore: la tabla de líneas no responde.
type failingLineStore struct{}

func (failingLineStore) LineOf(context.Context, int64) (nectar.Line, bool, error) {
	return "", false, context.DeadlineExceeded
}
func (failingLineStore) Register(context.Context, int64, nectar.Line) error { return nil }

// Si no se puede leer la línea de la conversación (base local caída), no se pregunta el contacto:
// se preguntaría con la clave equivocada, y el fallo se le cargaría a Néctar.
func TestNectarContact_LineLookupFailureSkipsTheQuestion(t *testing.T) {
	fb := &fakenectar.Bridge{ContactValue: bird.NectarContact{Identifier: "573001112233"}}
	h := newNectarContactHandler(newMemInbox(), &sinkRecorder{}, fb)
	h.SetNectarLines(nectar.NewLineRegistry(failingLineStore{}))

	c := h.nectarContact(context.Background(), 902)

	if c.Identifier != "" || len(fb.ContactQuestions()) != 0 {
		t.Fatalf("contacto = %+v, preguntas = %d: sin línea no se pregunta", c, len(fb.ContactQuestions()))
	}
	if h.nectarContacts.unreachable(nectar.LineMain, time.Now()) {
		t.Fatal("la línea principal quedó marcada como inalcanzable por un fallo de la base local")
	}
	if _, cached := h.nectarContacts.get(902, time.Now()); cached {
		t.Fatal("el fallo de la base local no se cachea: el siguiente mensaje vuelve a intentar")
	}
}

// Un pánico en el trabajo de fondo no tumba el proceso y devuelve su cupo.
func TestDeliveryStatus_PanicIsRecovered(t *testing.T) {
	h, _, _ := newDeliveryHandler(newMemInbox())
	h.SetDeliveryTracker(panicTracker{})

	postNotice(h, signedNotice(nectarTestSecret, deliveryBody))

	if len(h.deliverySlots) != 0 {
		t.Fatal("el cupo no se devolvió tras el pánico")
	}
}

type panicTracker struct{}

func (panicTracker) RecordFailure(context.Context, string, string) error { panic("boom") }
func (panicTracker) RecordSuccess(context.Context, string) error         { panic("boom") }
