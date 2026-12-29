package services

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const nectarMediaURL = "https://nectar.colibrixa.com/api/bot/attachments/7"

// busyTransport responde por clave de servicio la secuencia de códigos dada (el último se repite); el
// 503 lleva el Retry-After indicado.
type busyTransport struct {
	statuses   map[string][]int
	retryAfter string
	calls      map[string]int
}

func (c *busyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	key := r.Header.Get("X-Bot-Service-Key")
	seq := c.statuses[key]
	status := seq[min(c.calls[key], len(seq)-1)]
	c.calls[key]++
	h := http.Header{}
	if status == http.StatusServiceUnavailable && c.retryAfter != "" {
		h.Set("Retry-After", c.retryAfter)
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("data")), Header: h, Request: r}, nil
}

// newBusySvc arma el servicio con las esperas de producción y apunta las que pide, sin dormir.
func newBusySvc(rt http.RoundTripper) (*OCRService, *[]time.Duration) {
	s := newDownloadSvc(rt)
	s.SetNectarCredentials("https://nectar.colibrixa.com", "service-key", "req-secret")
	waits := &[]time.Duration{}
	s.mediaSleep = func(_ context.Context, d time.Duration) error {
		*waits = append(*waits, d)
		return nil
	}
	return s, waits
}

// Néctar sin plaza de descarga (503 con Retry-After): el bot espera lo pedido y vuelve a intentar, en
// vez de pedirle al paciente otra foto. Nunca más de maxMediaBusyRetries veces.
func TestDownloadMedia_NectarBusy(t *testing.T) {
	cases := []struct {
		name       string
		statuses   []int
		retryAfter string
		ok         bool
		calls      int
		waits      []time.Duration
	}{
		{"se libera la plaza", []int{503, 200}, "5", true, 2, []time.Duration{5 * time.Second}},
		{"espera al menos lo de siempre", []int{503, 200}, "1", true, 2, []time.Duration{2 * time.Second}},
		{"tope de reintentos", []int{503}, "5", false, 3, []time.Duration{5 * time.Second, 5 * time.Second}},
		{"sin Retry-After no se reintenta", []int{503, 200}, "", false, 1, nil},
		{"espera demasiado larga", []int{503, 200}, "3600", false, 1, nil},
		{"mezclado con el 404", []int{404, 503, 200}, "5", true, 3, []time.Duration{2 * time.Second, 5 * time.Second}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt := &busyTransport{statuses: map[string][]int{"service-key": tc.statuses}, retryAfter: tc.retryAfter, calls: map[string]int{}}
			s, waits := newBusySvc(rt)
			_, err := s.downloadMedia(context.Background(), nectarMediaURL)
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v, quería éxito=%v", err, tc.ok)
			}
			if rt.calls["service-key"] != tc.calls {
				t.Errorf("GET = %d, quería %d", rt.calls["service-key"], tc.calls)
			}
			if len(*waits) != len(tc.waits) {
				t.Fatalf("esperas = %v, quería %v", *waits, tc.waits)
			}
			for i, w := range tc.waits {
				if (*waits)[i] != w {
					t.Errorf("espera %d = %v, quería %v", i, (*waits)[i], w)
				}
			}
		})
	}
}

// Adjunto de la línea vieja sin plaza: la principal da 404 y la vieja 503. Se respeta la espera de la
// vieja y cuenta para el mismo tope.
func TestDownloadMedia_LegacyBusy(t *testing.T) {
	rt := &busyTransport{
		statuses:   map[string][]int{"service-key": {404}, "legacy-key": {503, 200}},
		retryAfter: "5", calls: map[string]int{},
	}
	s, waits := newBusySvc(rt)
	s.SetNectarFallbackCredentials("legacy-key", "legacy-secret")
	if _, err := s.downloadMedia(context.Background(), nectarMediaURL); err != nil {
		t.Fatalf("downloadMedia: %v", err)
	}
	if len(*waits) != 1 || (*waits)[0] != 5*time.Second {
		t.Errorf("esperas = %v, quería [5s]", *waits)
	}

	rt = &busyTransport{
		statuses:   map[string][]int{"service-key": {404}, "legacy-key": {503}},
		retryAfter: "5", calls: map[string]int{},
	}
	s, _ = newBusySvc(rt)
	s.SetNectarFallbackCredentials("legacy-key", "legacy-secret")
	if _, err := s.downloadMedia(context.Background(), nectarMediaURL); err == nil {
		t.Fatal("esperaba error")
	}
	if rt.calls["legacy-key"] != 1+maxMediaBusyRetries {
		t.Errorf("GET con la vieja = %d, quería %d", rt.calls["legacy-key"], 1+maxMediaBusyRetries)
	}
}

// Un 503 de Bird falla al primer intento, como siempre.
func TestDownloadMedia_BirdNoRetryOn503(t *testing.T) {
	rt := &busyTransport{statuses: map[string][]int{"": {503, 200}}, retryAfter: "5", calls: map[string]int{}}
	s, _ := newBusySvc(rt)
	if _, err := s.downloadMedia(context.Background(), "https://media.api.bird.com/x.jpg"); err == nil {
		t.Fatal("esperaba error")
	}
	if rt.calls[""] != 1 {
		t.Errorf("GET = %d, quería 1", rt.calls[""])
	}
}

// Con el plazo del mensaje vencido la espera se corta.
func TestDownloadMedia_BusyRespectsContext(t *testing.T) {
	rt := &busyTransport{statuses: map[string][]int{"service-key": {503, 200}}, retryAfter: "5", calls: map[string]int{}}
	s, _ := newBusySvc(rt)
	s.mediaSleep = nil // la espera real
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, err := s.downloadMedia(ctx, nectarMediaURL); err == nil {
		t.Fatal("esperaba error")
	}
	if time.Since(started) > 2*time.Second || rt.calls["service-key"] != 1 {
		t.Errorf("no respetó el plazo: %v, GET=%d", time.Since(started), rt.calls["service-key"])
	}
}
