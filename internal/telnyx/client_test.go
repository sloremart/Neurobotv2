package telnyx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// recorder guarda cada petición que recibe el Telnyx falso.
type recorder struct {
	mu   sync.Mutex
	reqs []recorded
}

type recorded struct {
	method, path, auth string
	body               map[string]interface{}
}

func (r *recorder) add(req *http.Request) {
	b, _ := io.ReadAll(req.Body)
	var m map[string]interface{}
	_ = json.Unmarshal(b, &m)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs = append(r.reqs, recorded{req.Method, req.URL.Path, req.Header.Get("Authorization"), m})
}

func (r *recorder) all() []recorded {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recorded(nil), r.reqs...)
}

func newFake(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, n int)) (*Client, *recorder) {
	t.Helper()
	rec := &recorder{}
	n := 0
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		mu.Lock()
		n++
		cur := n
		mu.Unlock()
		handler(w, r, cur)
	}))
	t.Cleanup(srv.Close)
	return NewClient(srv.URL, "test-key", nil), rec
}

func TestDial_SendsSpecFields(t *testing.T) {
	c, rec := newFake(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
		_, _ = w.Write([]byte(`{"data":{"call_control_id":"v3:abc","call_leg_id":"leg"}}`))
	})
	id, err := c.Dial(context.Background(), DialRequest{
		ConnectionID: "conn", To: "+573000000000", From: "+576000000000",
		ClientState: "c3RhdGU=", CommandID: "cmd-1", TimeoutSecs: 30, TimeLimitSecs: 120, Record: true,
	})
	if err != nil || id != "v3:abc" {
		t.Fatalf("Dial = %q, %v", id, err)
	}
	r := rec.all()[0]
	if r.method != http.MethodPost || r.path != "/v2/calls" || r.auth != "Bearer test-key" {
		t.Fatalf("petición: %+v", r)
	}
	want := map[string]interface{}{
		"connection_id": "conn", "to": "+573000000000", "from": "+576000000000",
		"timeout_secs": 30.0, "time_limit_secs": 120.0, "record": "record-from-answer",
		"record_format": "mp3", "record_channels": "single", "command_id": "cmd-1", "client_state": "c3RhdGU=",
	}
	for k, v := range want {
		if r.body[k] != v {
			t.Errorf("%s = %v, quiero %v", k, r.body[k], v)
		}
	}
}

func TestGather_SendsSpecFields(t *testing.T) {
	c, rec := newFake(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
		_, _ = w.Write([]byte(`{"data":{"result":"ok"}}`))
	})
	err := c.GatherUsingSpeak(context.Background(), "v3:abc", GatherRequest{Payload: "Hola", Voice: "AWS.Polly.Mia-Neural", CommandID: "g1", TimeoutMillis: 10000})
	if err != nil {
		t.Fatal(err)
	}
	r := rec.all()[0]
	if r.path != "/v2/calls/v3:abc/actions/gather_using_speak" {
		t.Fatalf("ruta %s", r.path)
	}
	want := map[string]interface{}{
		"payload": "Hola", "voice": "AWS.Polly.Mia-Neural", "valid_digits": "0123456789*#",
		"minimum_digits": 1.0, "maximum_digits": 1.0, "maximum_tries": 1.0, "timeout_millis": 10000.0,
		"terminating_digit": "", "command_id": "g1",
	}
	for k, v := range want {
		got, ok := r.body[k]
		if !ok || got != v {
			t.Errorf("%s = %v (%v), quiero %v", k, got, ok, v)
		}
	}
}

func TestCommand_Retries5xxOnceWithSameCommandID(t *testing.T) {
	c, rec := newFake(t, func(w http.ResponseWriter, _ *http.Request, n int) {
		if n == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"data":{}}`))
	})
	if err := c.Hangup(context.Background(), "v3:abc", "h1"); err != nil {
		t.Fatalf("tras un 502 debe reintentar y salir bien: %v", err)
	}
	reqs := rec.all()
	if len(reqs) != 2 || reqs[0].body["command_id"] != "h1" || reqs[1].body["command_id"] != "h1" {
		t.Fatalf("dos intentos con el mismo command_id: %+v", reqs)
	}

	c4, rec4 := newFake(t, func(w http.ResponseWriter, _ *http.Request, _ int) { w.WriteHeader(http.StatusUnprocessableEntity) })
	if err := c4.Speak(context.Background(), "v3:abc", "hola", "v", "", "s1"); err == nil || len(rec4.all()) != 1 {
		t.Fatalf("un 422 no se reintenta: err=%v intentos=%d", err, len(rec4.all()))
	}

	c5, rec5 := newFake(t, func(w http.ResponseWriter, _ *http.Request, _ int) { w.WriteHeader(http.StatusBadGateway) })
	if err := c5.Hangup(context.Background(), "v3:abc", "h2"); err == nil || len(rec5.all()) != 2 {
		t.Fatalf("dos 502 dan error tras un solo reintento: err=%v intentos=%d", err, len(rec5.all()))
	}
}

func TestDial_CallLimit(t *testing.T) {
	c, _ := newFake(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"errors":[{"code":"D1","title":"limit"}]}`))
	})
	_, err := c.Dial(context.Background(), DialRequest{To: "+573000000000"})
	if !errors.Is(err, ErrCallLimit) {
		t.Fatalf("403 D1 debe ser ErrCallLimit: %v", err)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden || apiErr.Code != "D1" {
		t.Fatalf("APIError: %+v", apiErr)
	}
}

func TestDownload_NoAuthHeaderAndSizeCap(t *testing.T) {
	var gotAuth string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(strings.Repeat("a", 100)))
	}))
	defer srv.Close()
	c := NewClient("https://api.example", "test-key", srv.Client())

	var buf bytes.Buffer
	n, err := c.Download(context.Background(), srv.URL+"/rec.mp3", 1000, &buf)
	if err != nil || n != 100 || buf.Len() != 100 {
		t.Fatalf("descarga: n=%d err=%v", n, err)
	}
	if gotAuth != "" {
		t.Fatalf("la descarga no lleva la llave: %q", gotAuth)
	}
	if _, err := c.Download(context.Background(), srv.URL+"/rec.mp3", 50, io.Discard); err == nil {
		t.Fatal("más que el tope debe fallar")
	}
	if _, err := c.Download(context.Background(), "http://example.com/rec.mp3", 1000, io.Discard); err == nil {
		t.Fatal("una URL http debe rechazarse")
	}
}

func TestRecordings_GetAndDelete(t *testing.T) {
	c, rec := newFake(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"data":{"id":"rec-1","duration_millis":45000,"download_urls":{"mp3":"https://s3.example/rec.mp3"}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{}}`))
	})
	got, err := c.GetRecording(context.Background(), "rec-1")
	if err != nil || got.ID != "rec-1" || got.MP3URL != "https://s3.example/rec.mp3" || got.DurationMillis != 45000 {
		t.Fatalf("GetRecording = %+v, %v", got, err)
	}
	if err := c.DeleteRecording(context.Background(), "rec-1"); err != nil {
		t.Fatal(err)
	}
	reqs := rec.all()
	if reqs[0].path != "/v2/recordings/rec-1" || reqs[1].method != http.MethodDelete || reqs[1].path != "/v2/recordings/rec-1" {
		t.Fatalf("rutas: %+v", reqs)
	}
}

// La detección de buzón solo se pide (y se cobra) con DetectMachine.
func TestDial_MachineDetection(t *testing.T) {
	for _, want := range []bool{true, false} {
		var got map[string]interface{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&got)
			_, _ = w.Write([]byte(`{"data":{"call_control_id":"v3:x"}}`))
		}))
		_, err := NewClient(srv.URL, "k", srv.Client()).Dial(context.Background(), DialRequest{To: "+57300", DetectMachine: want})
		srv.Close()
		if err != nil || (got["answering_machine_detection"] == "premium") != want {
			t.Fatalf("DetectMachine=%v: %v %v", want, got, err)
		}
	}
}

func TestParseEvent_MachineResult(t *testing.T) {
	e, err := ParseEvent([]byte(`{"data":{"event_type":"call.machine.premium.detection.ended","payload":{"result":"machine"}}}`))
	if err != nil || e.Result != "machine" {
		t.Fatalf("%+v %v", e, err)
	}
}
