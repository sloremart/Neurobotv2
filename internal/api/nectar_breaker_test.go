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

	"github.com/neuro-bot/neuro-bot/internal/dbbreaker"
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
