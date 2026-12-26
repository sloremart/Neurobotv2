package nectar

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// closeScript es un cierre con guion: cada llamada consume el siguiente error (el último se repite).
type closeScript struct {
	mu    sync.Mutex
	errs  []error
	calls int
	noted []bool // si ese intento cuenta para el aviso de Néctar caída
}

func (s *closeScript) close(ctx context.Context, _ int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.errs[min(s.calls, len(s.errs)-1)]
	s.calls++
	s.noted = append(s.noted, CountsTowardDown(ctx))
	return err
}

func (s *closeScript) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

var (
	errDown    = &statusError{status: http.StatusServiceUnavailable, msg: "503"}
	errLimited = &statusError{status: http.StatusTooManyRequests, msg: "429", retryAfter: 40 * time.Second}
	errBad     = &statusError{status: http.StatusBadRequest, msg: "400"}
)

func idle(context.Context, string) (bool, error) { return false, nil }

func TestCloseRetrier(t *testing.T) {
	tests := []struct {
		name  string
		first error
		then  []error
		after time.Duration
		want  int // reintentos hechos pasado ese tiempo
	}{
		{"se recupera al primer reintento", errDown, []error{nil}, time.Hour, 1},
		{"sigue hasta que sale", errDown, []error{errDown, errDown, nil}, time.Hour, 3},
		{"se rinde tras el último", errDown, []error{errDown}, time.Hour, 4},
		{"404 es cierre cumplido", errDown, []error{ErrNotMine}, time.Hour, 1},
		{"un rechazo definitivo no se repite", errDown, []error{errBad}, time.Hour, 1},
		{"el primero ya era definitivo", errBad, []error{nil}, time.Hour, 0},
		{"el primero ya era 404", ErrNotMine, []error{nil}, time.Hour, 0},
		{"antes de 5 s no hay reintento", errDown, []error{nil}, 4 * time.Second, 0},
		{"espera lo que pide el 429", errLimited, []error{nil}, 39 * time.Second, 0},
		{"y luego reintenta", errLimited, []error{nil}, 61 * time.Second, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				s := &closeScript{errs: tc.then}
				NewCloseRetrier(ctx, idle).Schedule(7, tc.first, s.close)
				time.Sleep(tc.after)
				synctest.Wait()
				if s.count() != tc.want {
					t.Errorf("reintentos = %d, want %d", s.count(), tc.want)
				}
				for _, counts := range s.noted {
					if counts {
						t.Error("un reintento no debe acercar el aviso de Néctar caída")
					}
				}
				cancel()
				synctest.Wait()
			})
		})
	}
}

// El paciente volvió a escribir mientras se esperaba: su conversación NO se cierra.
func TestCloseRetrier_InUseIsNeverClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &closeScript{errs: []error{nil}}
		var asked atomic.Value
		r := NewCloseRetrier(t.Context(), func(_ context.Context, key string) (bool, error) {
			asked.Store(key)
			return true, nil
		})
		r.Schedule(7, errDown, s.close)
		time.Sleep(time.Hour)
		synctest.Wait()
		if s.count() != 0 {
			t.Fatalf("cerró una conversación en uso (%d)", s.count())
		}
		if asked.Load() != "nectar:7" {
			t.Fatalf("clave consultada: %v", asked.Load())
		}
	})
}

// Sin poder comprobar si está en uso no se cierra en ese intento; el siguiente vuelve a mirar.
func TestCloseRetrier_UnknownUseSkipsTheAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &closeScript{errs: []error{nil}}
		var asks atomic.Int32
		r := NewCloseRetrier(t.Context(), func(context.Context, string) (bool, error) {
			if asks.Add(1) == 1 {
				return false, errors.New("bd caída")
			}
			return false, nil
		})
		r.Schedule(7, errDown, s.close)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if s.count() != 0 {
			t.Fatal("cerró sin poder comprobar")
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		if s.count() != 1 {
			t.Fatalf("cierres = %d, want 1", s.count())
		}
	})
}

// Dos cierres fallidos de la misma conversación comparten un solo reintento; el apagado lo corta.
func TestCloseRetrier_OnePerConversationAndStopsOnShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		s := &closeScript{errs: []error{errDown}}
		r := NewCloseRetrier(ctx, idle)
		r.Schedule(7, errDown, s.close)
		r.Schedule(7, errDown, s.close)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if s.count() != 1 {
			t.Fatalf("reintentos = %d, want 1", s.count())
		}
		cancel()
		time.Sleep(time.Hour)
		synctest.Wait()
		if s.count() != 1 {
			t.Fatalf("siguió tras el apagado: %d", s.count())
		}
	})
}

// Muchos cierres que fallan a la vez no vuelven todos en el mismo instante.
func TestCloseRetrier_SpreadsRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &closeScript{errs: []error{nil}}
		r := NewCloseRetrier(t.Context(), idle)
		for id := int64(1); id <= 100; id++ {
			r.Schedule(id, errDown, s.close)
		}
		time.Sleep(5*time.Second + 500*time.Millisecond)
		synctest.Wait()
		if n := s.count(); n == 0 || n > 60 {
			t.Fatalf("en el primer medio segundo volvieron %d de 100", n)
		}
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if s.count() != 100 {
			t.Fatalf("faltan reintentos: %d", s.count())
		}
	})
}

// El router es el paso de todos los cierres: devuelve el error de siempre y programa el reintento.
func TestLineRouter_CloseSchedulesRetry(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	router := NewLineRouter(nil, map[Line]*Bridge{LineMain: NewBridge(NewClient(srv.URL, "k", "s"), nil)})
	r := NewCloseRetrier(t.Context(), idle)
	r.waits = []time.Duration{time.Millisecond}
	router.SetCloseRetrier(r)
	if err := router.Close(context.Background(), 7); !RetryableSend(err) {
		t.Fatalf("quien llama ve el fallo de siempre: %v", err)
	}
	for end := time.Now().Add(3 * time.Second); hits.Load() < 2 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	if hits.Load() != 2 {
		t.Fatalf("llamadas = %d, want 2", hits.Load())
	}
}

func TestEscalate_HonorsRetryAfter(t *testing.T) {
	ok := scriptedReply{status: http.StatusOK, body: `{}`}
	tests := []struct {
		name    string
		replies []scriptedReply
		calls   int
		waits   []time.Duration
		fails   bool
	}{
		{"429 con espera", []scriptedReply{{status: 429, retryAfter: "4"}, ok}, 2, []time.Duration{4 * time.Second}, false},
		{"503 con espera", []scriptedReply{{status: 503, retryAfter: "2"}, ok}, 2, []time.Duration{2 * time.Second}, false},
		{"una sola repetición", []scriptedReply{{status: 429, retryAfter: "1"}, {status: 429, retryAfter: "1"}, ok}, 2, []time.Duration{time.Second}, true},
		{"sin cabecera, como siempre", []scriptedReply{{status: 503}, ok}, 1, nil, true},
		{"espera larga, como siempre", []scriptedReply{{status: 429, retryAfter: "60"}, ok}, 1, nil, true},
		{"otro error, como siempre", []scriptedReply{{status: 500, retryAfter: "1"}, ok}, 1, nil, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				reply := tc.replies[calls.Add(1)-1]
				if reply.retryAfter != "" {
					w.Header().Set("Retry-After", reply.retryAfter)
				}
				w.WriteHeader(reply.status)
				_, _ = w.Write([]byte(reply.body))
			}))
			defer srv.Close()
			c := NewClient(srv.URL, "k", "s")
			var waits []time.Duration
			c.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
			_, err := c.Escalate(context.Background(), 7, Escalation{Reason: ReasonBotCannotAnswer}, nil)
			if (err != nil) != tc.fails {
				t.Fatalf("err = %v", err)
			}
			if int(calls.Load()) != tc.calls || !slices.Equal(waits, tc.waits) {
				t.Fatalf("llamadas=%d esperas=%v", calls.Load(), waits)
			}
		})
	}
}
