package telegram

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// waitAlert espera un mensaje del canal (los avisos del modo salen desde su propia goroutine).
func waitAlert(t *testing.T, h *AlertHandler) string {
	t.Helper()
	select {
	case m := <-h.ch:
		return m
	case <-time.After(2 * time.Second):
		t.Fatal("no llegó el aviso")
		return ""
	}
}

// openDown abre el modo y consume su aviso.
func openDown(t *testing.T, h *AlertHandler, at time.Time) string {
	t.Helper()
	h.LocalDBChanged(true, at)
	return waitAlert(t, h)
}

func TestIsLocalDBError(t *testing.T) {
	const pass = "bucle de fondo: la pasada venció su plazo, la siguiente arranca normal"
	for _, tc := range []struct {
		msg, errText string
		want         bool
	}{
		{"escalated sessions check error", "context deadline exceeded", true},
		{"cualquier cosa", "Error 1040 (08004): Too many connections", true},
		{"cualquier cosa", "Error 1205 (HY000): Lock wait timeout exceeded", true},
		{"cualquier cosa", "Error 1213 (40001): Deadlock found", true},
		{"cualquier cosa", "invalid connection", true},
		{"cualquier cosa", "driver: bad connection", false},
		{"nectar: inbox persist failed", "context deadline exceeded", true},
		{"nectar: inbox persist failed (cuarto aviso)", "context canceled", true},
		{"siesa: query failed", "context deadline exceeded", false},
		{"send message error", "i/o timeout", false},
		{pass, "", false}, // sin saber qué bucle, no se calla
		{"inbox persist failed", "Error 1406", false},
		{"session error", "context deadline exceeded", false},
	} {
		if got := isLocalDBError(tc.msg, tc.errText, ""); got != tc.want {
			t.Errorf("isLocalDBError(%q, %q) = %v, quería %v", tc.msg, tc.errText, got, tc.want)
		}
	}
}

// La pasada vencida de un bucle solo es de la base local si el bucle solo toca la base local.
func TestIsLocalDBError_PassDeadlineByLoop(t *testing.T) {
	const pass = "bucle de fondo: la pasada venció su plazo, la siguiente arranca normal"
	for loop, want := range map[string]bool{
		"inactive-sessions": true, "escalated-sessions": true, "notification-expiry": true, "stale-replay": true,
		"nectar-reports": false, "voice-calls": false, "siesa-pending-retry": false, "presencia": false,
	} {
		if got := isLocalDBError(pass, "", loop); got != want {
			t.Errorf("bucle %s: %v, quería %v", loop, got, want)
		}
	}
}

// newDownHandler: el aviso de apertura sale de una vez (sin la espera que descarta cortes breves).
func newDownHandler() *AlertHandler {
	h := newClassHandler()
	h.down.noticeDelay = -1
	return h
}

// Abrir y cerrar seguidos: el 🔴 llega antes que el 🟢, siempre.
func TestDownMode_NoticesKeepOrder(t *testing.T) {
	for i := 0; i < 200; i++ {
		h := newDownHandler()
		t0 := time.Now()
		h.LocalDBChanged(true, t0)
		h.LocalDBChanged(false, t0.Add(time.Second))
		if first := waitAlert(t, h); !strings.Contains(first, "🔴") {
			t.Fatalf("vuelta %d: el primero fue %q", i, first)
		}
		if second := waitAlert(t, h); !strings.Contains(second, "🟢") {
			t.Fatalf("vuelta %d: el segundo fue %q", i, second)
		}
	}
}

// Un corte que se cierra antes de la espera no da 🔴 ni 🟢: un solo aviso de cortes breves, y si la
// base aletea, como mucho uno cada 5 min con la cuenta.
func TestDownMode_BriefOutagesAreBatched(t *testing.T) {
	h := newClassHandler() // con la espera normal: nunca llega a avisar la apertura
	t0 := time.Date(2026, 12, 21, 9, 14, 0, 0, time.Local)
	h.LocalDBChanged(true, t0)
	for i := 0; i < 3; i++ {
		emit(h, "nectar: inbox persist failed", "error", "context deadline exceeded")
	}
	h.LocalDBChanged(false, t0.Add(4*time.Second))
	msg := waitAlert(t, h)
	if !strings.Contains(msg, "1 corte breve") || !strings.Contains(msg, "Errores silenciados: 3") || strings.Contains(msg, "🔴") {
		t.Fatalf("aviso de corte breve: %q", msg)
	}
	for i := 1; i <= 10; i++ {
		at := t0.Add(time.Duration(i) * 10 * time.Second)
		h.LocalDBChanged(true, at)
		emit(h, "nectar: inbox persist failed", "error", "context deadline exceeded")
		h.LocalDBChanged(false, at.Add(2*time.Second))
	}
	h.maybeRemind(t0.Add(4 * time.Minute))
	h.maybeRemind(t0.Add(5*time.Minute + 4*time.Second))
	msg = waitAlert(t, h)
	if !strings.Contains(msg, "10 cortes breves") || !strings.Contains(msg, "Errores silenciados: 10") {
		t.Fatalf("resumen de cortes breves: %q", msg)
	}
	time.Sleep(30 * time.Millisecond)
	if len(h.ch) != 0 {
		t.Fatalf("mensajes de más: %d (uno por ventana de 5 min)", len(h.ch))
	}
}

// El resumen pasa por la misma redacción que una alerta.
func TestDownMode_SummaryRedactsPII(t *testing.T) {
	h := newDownHandler()
	t0 := time.Now()
	openDown(t, h, t0)
	emit(h, "cita 1029987853 no guardada", "error", "Error 1205 (HY000): Lock wait timeout exceeded")
	h.LocalDBChanged(false, t0.Add(time.Minute))
	if msg := waitAlert(t, h); strings.Contains(msg, "1029987853") {
		t.Fatalf("el resumen lleva un número sin tapar: %q", msg)
	}
}

func TestDownMode_OpenSendsOneNotice(t *testing.T) {
	h := newDownHandler()
	t0 := time.Date(2026, 12, 21, 9, 14, 23, 0, time.Local)
	msg := openDown(t, h, t0)
	if !strings.Contains(msg, "Base local del bot no responde desde 09:14:23") {
		t.Fatalf("aviso de apertura: %q", msg)
	}
	h.LocalDBChanged(true, t0.Add(time.Second)) // repetido: nada más
	time.Sleep(50 * time.Millisecond)
	if len(h.ch) != 0 {
		t.Fatal("abrir dos veces avisa una")
	}
}

func TestDownMode_SuppressesLocalDBErrors(t *testing.T) {
	h := newDownHandler()
	openDown(t, h, time.Now())
	for i := 0; i < 20; i++ {
		emit(h, "nectar: inbox persist failed", "event_id", fmt.Sprintf("e-%d", i), "error", "context deadline exceeded")
	}
	if len(h.ch) != 0 || len(h.dedup) != 0 {
		t.Fatalf("mensajes = %d, agrupado = %d: lo silenciado ni sale ni entra al mapa", len(h.ch), len(h.dedup))
	}
}

func TestDownMode_ForeignTimeoutStillSent(t *testing.T) {
	h := newDownHandler()
	openDown(t, h, time.Now())
	emit(h, "siesa: query failed", "error", "context deadline exceeded")
	emit(h, "bucle de fondo: la pasada venció su plazo, la siguiente arranca normal", "loop", "nectar-reports")
	emit(h, "bucle de fondo: la pasada venció su plazo, la siguiente arranca normal", "loop", "stale-replay")
	if len(h.ch) != 2 {
		t.Fatalf("mensajes = %d: un plazo vencido de SIESA sale como siempre", len(h.ch))
	}
}

// El error llega como valor error (no como texto) y bajo la clave «err».
func TestDownMode_ErrorAttrAsErrorValue(t *testing.T) {
	h := newDownHandler()
	openDown(t, h, time.Now())
	emit(h, "algo falló", "err", fmt.Errorf("guardar: %w", fmt.Errorf("Error 1205 (HY000): Lock wait timeout exceeded")))
	if len(h.ch) != 0 {
		t.Fatal("un error de MySQL bajo «err» también se silencia")
	}
}

func TestDownMode_CloseSendsSummary(t *testing.T) {
	h := newDownHandler()
	t0 := time.Date(2026, 12, 21, 9, 14, 0, 0, time.Local)
	openDown(t, h, t0)
	for i := 0; i < 5; i++ {
		emit(h, "nectar: inbox persist failed", "error", "context deadline exceeded")
	}
	for i := 0; i < 2; i++ {
		emit(h, "inactivity close failed", "error", "invalid connection")
	}
	h.LocalDBChanged(false, t0.Add(12*time.Minute))
	msg := waitAlert(t, h)
	for _, want := range []string{
		"Base local de vuelta tras 12 min", "Errores silenciados: 7",
		"5 × nectar: inbox persist failed", "2 × inactivity close failed",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("falta %q en el resumen: %q", want, msg)
		}
	}
	if strings.Index(msg, "5 × ") > strings.Index(msg, "2 × ") {
		t.Error("el más frecuente va primero")
	}
	// Cerrado otra vez, vuelve a salir todo.
	emit(h, "nectar: inbox persist failed", "error", "context deadline exceeded")
	if len(h.ch) != 1 {
		t.Fatal("con la base de vuelta, un error de base local sale como siempre")
	}
}

func TestDownMode_SummaryKeepsTopFive(t *testing.T) {
	h := newDownHandler()
	t0 := time.Now()
	openDown(t, h, t0)
	msgs := []string{
		"inbox persist failed", "inbox mark done failed", "inactivity close failed",
		"inactivity check error", "presencia: escritura fallida", "check expired notifications", "inbox replay",
	}
	for i, m := range msgs {
		for j := 0; j <= i; j++ {
			emit(h, m, "error", "invalid connection")
		}
	}
	h.LocalDBChanged(false, t0.Add(time.Minute))
	msg := waitAlert(t, h)
	if strings.Count(msg, " × ") != 5 || strings.Contains(msg, "1 × ") || !strings.Contains(msg, "Errores silenciados: 28") {
		t.Fatalf("resumen con los 5 más frecuentes y el total: %q", msg)
	}
}

func TestDownMode_NoBurstAfterClose(t *testing.T) {
	h := newDownHandler()
	t0 := time.Now()
	openDown(t, h, t0)
	for i := 0; i < 30; i++ {
		emit(h, "nectar: inbox persist failed", "error", "context deadline exceeded")
	}
	h.LocalDBChanged(false, t0.Add(time.Minute))
	waitAlert(t, h)
	h.mu.Lock()
	for k, e := range h.dedup {
		e.sent = time.Now().Add(-2 * dedupWindow)
		h.dedup[k] = e
	}
	h.mu.Unlock()
	h.cleanupDedup()
	if len(h.ch) != 0 {
		t.Fatalf("mensajes = %d: lo silenciado no vuelve como ráfaga", len(h.ch))
	}
}

func TestDownMode_ReminderEvery15Min(t *testing.T) {
	h := newDownHandler()
	t0 := time.Date(2026, 12, 21, 9, 14, 0, 0, time.Local)
	h.maybeRemind(t0) // cerrado: nada
	openDown(t, h, t0)
	h.maybeRemind(t0.Add(14 * time.Minute))
	time.Sleep(30 * time.Millisecond)
	if len(h.ch) != 0 {
		t.Fatal("antes de 15 min no hay recordatorio")
	}
	h.maybeRemind(t0.Add(15 * time.Minute))
	if msg := waitAlert(t, h); !strings.Contains(msg, "Sigue caída (15 min)") {
		t.Fatalf("recordatorio: %q", msg)
	}
	h.maybeRemind(t0.Add(16 * time.Minute))
	time.Sleep(30 * time.Millisecond)
	if len(h.ch) != 0 {
		t.Fatal("a los 16 min, ninguno")
	}
	h.maybeRemind(t0.Add(30 * time.Minute))
	if msg := waitAlert(t, h); !strings.Contains(msg, "Sigue caída (30 min)") {
		t.Fatalf("segundo recordatorio: %q", msg)
	}
}

func TestDownMode_SharedAcrossClones(t *testing.T) {
	h := newDownHandler()
	h2 := h.WithAttrs([]slog.Attr{slog.String("component", "x")}).WithGroup("g")
	openDown(t, h, time.Now())
	emit(h2, "nectar: inbox persist failed", "error", "context deadline exceeded")
	if len(h.ch) != 0 {
		t.Fatal("el modo se comparte con los handlers derivados")
	}
}

func TestDownMode_NoticeNotDroppedWhenChannelFull(t *testing.T) {
	h := newDownHandler()
	for i := 0; i < channelSize; i++ {
		h.ch <- "relleno"
	}
	done := make(chan struct{})
	go func() { h.LocalDBChanged(true, time.Now()); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("LocalDBChanged no puede bloquear a quien lo llama")
	}
	<-h.ch // se abre un hueco
	deadline := time.After(2 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("el aviso se perdió con el canal lleno")
		default:
		}
		h.mu.Lock()
		n := len(h.ch)
		h.mu.Unlock()
		if n == channelSize {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	var last string
	for len(h.ch) > 0 {
		last = <-h.ch
	}
	if !strings.Contains(last, "Base local del bot no responde") {
		t.Fatalf("el aviso entró al abrirse el hueco: %q", last)
	}
}

func TestDownMode_ClosedBehavesAsBefore(t *testing.T) {
	h := newDownHandler()
	emit(h, "nectar: inbox persist failed", "error", "context deadline exceeded")
	if len(h.ch) != 1 {
		t.Fatal("sin el modo abierto, un error de base local sale como siempre")
	}
}
