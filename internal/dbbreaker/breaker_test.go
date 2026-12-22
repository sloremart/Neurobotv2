package dbbreaker

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock { return &fakeClock{t: time.Date(2026, 12, 21, 9, 14, 0, 0, time.UTC)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func openBreaker(t *testing.T) (*Breaker, *fakeClock) {
	t.Helper()
	c := newClock()
	b := New(c.Now)
	for i := 0; i < FailuresToOpen; i++ {
		b.Failure()
	}
	if !b.Open() {
		t.Fatal("tras 3 fallos debía estar abierto")
	}
	return b, c
}

func TestBreaker_OpensAfterThreeFailures(t *testing.T) {
	b := New(newClock().Now)
	b.Failure()
	b.Failure()
	if b.Open() || !b.Allow() {
		t.Fatal("con 2 fallos sigue cerrado")
	}
	b.Failure()
	if !b.Open() || b.Allow() {
		t.Fatal("con 3 fallos seguidos abre y niega")
	}
}

func TestBreaker_SuccessResetsCount(t *testing.T) {
	b := New(newClock().Now)
	b.Failure()
	b.Failure()
	b.Success()
	b.Failure()
	b.Failure()
	if b.Open() {
		t.Fatal("un éxito intermedio reinicia la cuenta")
	}
}

func TestBreaker_OneTrialAfterWait(t *testing.T) {
	b, c := openBreaker(t)
	c.Add(14 * time.Second)
	if b.Allow() {
		t.Fatal("a los 14 s no hay prueba")
	}
	c.Add(time.Second)
	if !b.Allow() {
		t.Fatal("a los 15 s se concede una prueba")
	}
	if b.Allow() {
		t.Fatal("solo una prueba a la vez")
	}
	if !b.Open() {
		t.Fatal("en prueba sigue contando como abierto")
	}
}

func TestBreaker_TrialSuccessCloses(t *testing.T) {
	b, c := openBreaker(t)
	c.Add(TrialEvery)
	if !b.Allow() {
		t.Fatal("prueba no concedida")
	}
	b.Success()
	if b.Open() || !b.Allow() || !b.Allow() {
		t.Fatal("la prueba buena cierra")
	}
}

func TestBreaker_TrialFailureReopens(t *testing.T) {
	b, c := openBreaker(t)
	c.Add(TrialEvery)
	b.Allow()
	b.Failure()
	if !b.Open() {
		t.Fatal("la prueba mala reabre")
	}
	c.Add(29 * time.Second)
	if b.Allow() {
		t.Fatal("tras la primera prueba mala espera el doble, 30 s")
	}
	c.Add(time.Second)
	if !b.Allow() {
		t.Fatal("a los 30 s de la prueba mala, otra prueba")
	}
}

func TestBreaker_TrialWithoutReportGrantsAnother(t *testing.T) {
	b, c := openBreaker(t)
	c.Add(TrialEvery)
	b.Allow()
	c.Add(9 * time.Second)
	if b.Allow() {
		t.Fatal("a los 9 s la prueba sigue viva")
	}
	c.Add(time.Second)
	if !b.Allow() {
		t.Fatal("a los 10 s sin informe se concede otra")
	}
}

func TestBreaker_SuccessWhileOpenCloses(t *testing.T) {
	b, _ := openBreaker(t)
	b.Success()
	if b.Open() {
		t.Fatal("una escritura buena cierra en cualquier estado")
	}
}

func TestBreaker_FailureWhileOpenDoesNotExtend(t *testing.T) {
	b, c := openBreaker(t)
	c.Add(10 * time.Second)
	b.Failure() // petición vieja que termina mal
	c.Add(5 * time.Second)
	if !b.Allow() {
		t.Fatal("un fallo estando abierto no alarga los 15 s")
	}
}

func TestBreaker_OnChangeInOrder(t *testing.T) {
	c := newClock()
	b := New(c.Now)
	var mu sync.Mutex
	var got []bool
	b.OnChange(func(open bool, _ time.Time) {
		mu.Lock()
		got = append(got, open)
		mu.Unlock()
	})
	for i := 0; i < 3; i++ {
		b.Failure()
	}
	b.Failure() // ya abierto: no avisa
	b.Success()
	b.Success() // ya cerrado: no avisa
	mu.Lock()
	defer mu.Unlock()
	if fmt.Sprint(got) != "[true false]" {
		t.Fatalf("avisos = %v, quería [true false]", got)
	}
}

func TestBreaker_NilIsClosed(t *testing.T) {
	var b *Breaker
	if !b.Allow() || b.Open() {
		t.Fatal("un disyuntor nil está cerrado")
	}
	b.Success()
	b.Failure()
	b.Report(context.DeadlineExceeded)
	b.OnChange(func(bool, time.Time) {})
}

func TestIsDown(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"plazo envuelto", fmt.Errorf("insert: %w", context.DeadlineExceeded), true},
		{"cancelado por el cliente", context.Canceled, false},
		{"bad conn", driver.ErrBadConn, true},
		{"invalid conn", mysql.ErrInvalidConn, true},
		{"1040", &mysql.MySQLError{Number: 1040}, true},
		{"1205", fmt.Errorf("x: %w", &mysql.MySQLError{Number: 1205}), true},
		{"1213", &mysql.MySQLError{Number: 1213}, true},
		{"1062 duplicado", &mysql.MySQLError{Number: 1062}, false},
		{"red", &net.OpError{Op: "dial", Err: errors.New("refused")}, true},
		{"otro", errors.New("x"), false},
	}
	for _, tc := range cases {
		if got := IsDown(tc.err); got != tc.want {
			t.Errorf("%s: IsDown = %v, quería %v", tc.name, got, tc.want)
		}
	}
}

func TestBreaker_Report(t *testing.T) {
	b := New(newClock().Now)
	b.Report(context.DeadlineExceeded)
	b.Report(context.DeadlineExceeded)
	b.Report(errors.New("x")) // ni cuenta ni reinicia
	if b.Open() {
		t.Fatal("un error ajeno no cuenta")
	}
	b.Report(context.DeadlineExceeded)
	if !b.Open() {
		t.Fatal("3 plazos vencidos abren aunque haya un error ajeno en medio")
	}
	b.Report(nil)
	if b.Open() {
		t.Fatal("Report(nil) es un éxito")
	}
}

// Un listener que llama de vuelta al disyuntor no lo deja colgado.
func TestBreaker_ListenerMayCallBack(t *testing.T) {
	b := New(newClock().Now)
	var got []bool
	b.OnChange(func(open bool, _ time.Time) {
		got = append(got, open)
		if open {
			b.Success()
		}
	})
	done := make(chan struct{})
	go func() {
		for i := 0; i < FailuresToOpen; i++ {
			b.Failure()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("interbloqueo: el listener llamó a Success y Failure no volvió")
	}
	if fmt.Sprint(got) != "[true false]" || b.Open() {
		t.Fatalf("avisos = %v, abierto = %v", got, b.Open())
	}
}

// La cancelación del cliente no es «base caída», ni envuelta en un error de red.
func TestIsDown_CancelledDialIsNotDown(t *testing.T) {
	err := &net.OpError{Op: "dial", Err: context.Canceled}
	if IsDown(err) {
		t.Fatal("un dial cancelado por el cliente no cuenta como base caída")
	}
}

// Sin tráfico nadie llama a Allow: la sonda es quien prueba la base y cierra el disyuntor.
func TestRunProbe_ClosesWhenProbeSucceeds(t *testing.T) {
	b, c := openBreaker(t)
	c.Add(TrialEvery)
	var calls int
	var mu sync.Mutex
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.RunProbe(ctx, 5*time.Millisecond, func(context.Context) error {
		mu.Lock()
		calls++
		mu.Unlock()
		return nil
	})
	deadline := time.Now().Add(2 * time.Second)
	for b.Open() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if b.Open() {
		t.Fatal("la sonda buena debía cerrar el disyuntor")
	}
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("sondas = %d: cerrado no se sondea", calls)
	}
}

func TestRunProbe_FailedProbeKeepsOpenAndWaits(t *testing.T) {
	b, c := openBreaker(t)
	c.Add(TrialEvery)
	var calls int
	var mu sync.Mutex
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.RunProbe(ctx, 5*time.Millisecond, func(context.Context) error {
		mu.Lock()
		calls++
		mu.Unlock()
		return context.DeadlineExceeded
	})
	// Espera a la primera sonda (con la máquina cargada puede tardar) y luego da tiempo a que,
	// si hubiera una segunda de más, se vea.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := calls
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if !b.Open() || calls != 1 {
		t.Fatalf("abierto = %v, sondas = %d: una sonda mala y a esperar los 15 s", b.Open(), calls)
	}
}

// Cada prueba fallida deja una consulta viva en el servidor: tras varias seguidas se espacian.
func TestBreaker_FailedTrialsBackOff(t *testing.T) {
	b, c := openBreaker(t)
	for i, wait := range []time.Duration{15 * time.Second, 30 * time.Second, 60 * time.Second, 120 * time.Second, 120 * time.Second} {
		c.Add(wait - time.Second)
		if b.Allow() {
			t.Fatalf("prueba %d: concedida 1 s antes de %s", i, wait)
		}
		c.Add(time.Second)
		if !b.Allow() {
			t.Fatalf("prueba %d: no concedida a los %s", i, wait)
		}
		b.Failure()
	}
	// Al cerrar y volver a abrir, la espera empieza otra vez en 15 s.
	b.Success()
	for i := 0; i < FailuresToOpen; i++ {
		b.Failure()
	}
	c.Add(TrialEvery)
	if !b.Allow() {
		t.Fatal("tras cerrar, la espera vuelve a 15 s")
	}
}
