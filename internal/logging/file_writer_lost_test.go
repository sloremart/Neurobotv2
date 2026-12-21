package logging

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeLog es un archivo en memoria que falla las primeras failWrites escrituras; con partial > 0,
// la escritura que falla deja antes esos bytes.
type fakeLog struct {
	mu         sync.Mutex
	buf        bytes.Buffer
	failWrites int
	partial    int
}

func (f *fakeLog) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failWrites > 0 {
		f.failWrites--
		n := min(f.partial, len(p))
		f.buf.Write(p[:n])
		return n, errors.New("no space left on device")
	}
	return f.buf.Write(p)
}
func (f *fakeLog) Close() error               { return nil }
func (f *fakeLog) Stat() (os.FileInfo, error) { return nil, errors.New("sin stat") }
func (f *fakeLog) content() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.buf.String()
}

// newFakeWriter devuelve un writer sobre el archivo falso, cuántas veces se abrió y lo que salió a stderr.
func newFakeWriter(t *testing.T, f *fakeLog) (*DailyFileWriter, *int, *bytes.Buffer) {
	t.Helper()
	opens := 0
	stderr := &bytes.Buffer{}
	w := &DailyFileWriter{dir: t.TempDir(), prefix: "bot", errOut: stderr}
	w.open = func(string) (logFile, error) { opens++; return f, nil }
	if err := w.rotate(); err != nil {
		t.Fatal(err)
	}
	return w, &opens, stderr
}

func TestWrite_FailureIsCountedAndSwallowed(t *testing.T) {
	w, _, _ := newFakeWriter(t, &fakeLog{failWrites: 3})
	before := time.Now()
	for i := 0; i < 3; i++ {
		if n, err := w.Write([]byte("línea\n")); n != len("línea\n") || err != nil {
			t.Fatalf("Write = (%d, %v): el fallo no sube a quien escribe el log", n, err)
		}
	}
	lost, from := w.Lost()
	if lost != 3 || from.Before(before) || from.After(time.Now()) {
		t.Fatalf("Lost = (%d, %v)", lost, from)
	}
}

func TestWrite_RecoveryWritesLossLineFirst(t *testing.T) {
	f := &fakeLog{failWrites: 2}
	w, _, _ := newFakeWriter(t, f)
	for _, l := range []string{"a\n", "b\n", "c\n"} {
		_, _ = w.Write([]byte(l))
	}
	lines := strings.Split(strings.TrimSuffix(f.content(), "\n"), "\n")
	if len(lines) != 2 || lines[1] != "c" {
		t.Fatalf("contenido: %q", f.content())
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
		t.Fatalf("el renglón de pérdida no es JSON: %q", lines[0])
	}
	if got["msg"] != "logging: líneas perdidas en el archivo" || got["lost"] != float64(2) || got["level"] != "ERROR" ||
		got["error"] != "no space left on device" {
		t.Fatalf("renglón de pérdida: %v", got)
	}
	for _, k := range []string{"time", "from", "to"} {
		if _, err := time.Parse(time.RFC3339Nano, got[k].(string)); err != nil {
			t.Errorf("%s no es una hora: %v", k, got[k])
		}
	}
	if lost, _ := w.Lost(); lost != 0 {
		t.Fatalf("tras recuperar, Lost = %d", lost)
	}
}

func TestWrite_ReopensFileAfterFailure(t *testing.T) {
	w, opens, _ := newFakeWriter(t, &fakeLog{failWrites: 1})
	_, _ = w.Write([]byte("a\n"))
	_, _ = w.Write([]byte("b\n"))
	if *opens != 2 {
		t.Fatalf("aperturas = %d, quería 2 (la inicial y la de después del fallo)", *opens)
	}
}

func TestWrite_PartialThenGoodKeepsLinesApart(t *testing.T) {
	f := &fakeLog{failWrites: 1, partial: 4}
	w, _, _ := newFakeWriter(t, f)
	_, _ = w.Write([]byte(`{"msg":"cortada"}` + "\n"))
	_, _ = w.Write([]byte("buena\n"))
	if got := f.content(); !strings.HasPrefix(got, `{"ms`+"\n"+`{"`) || !strings.HasSuffix(got, "\nbuena\n") {
		t.Fatalf("el trozo y el renglón de pérdida quedaron pegados: %q", got)
	}
}

func TestWrite_RotationFailureIsCounted(t *testing.T) {
	f := &fakeLog{}
	w, _, _ := newFakeWriter(t, f)
	day := time.Now()
	w.now = func() time.Time { return day }
	_, _ = w.Write([]byte("hoy\n"))
	w.open = func(string) (logFile, error) { return nil, errors.New("read-only file system") }
	day = day.AddDate(0, 0, 1)

	if n, err := w.Write([]byte("mañana\n")); n != len("mañana\n") || err != nil {
		t.Fatalf("Write = (%d, %v)", n, err)
	}
	if lost, _ := w.Lost(); lost != 1 {
		t.Fatalf("Lost = %d, quería 1", lost)
	}
	// Vuelve el disco: se reabre y sigue.
	w.open = func(string) (logFile, error) { return f, nil }
	_, _ = w.Write([]byte("sigue\n"))
	if !strings.HasSuffix(f.content(), "sigue\n") || !strings.Contains(f.content(), `"lost":1`) {
		t.Fatalf("contenido tras volver: %q", f.content())
	}
}

func TestWrite_SizeRollOpenFailureNoPanic(t *testing.T) {
	f := &fakeLog{}
	w, _, _ := newFakeWriter(t, f)
	w.maxBytes = 5
	_, _ = w.Write([]byte("1234\n"))
	w.open = func(string) (logFile, error) { return nil, errors.New("read-only file system") }
	for i := 0; i < 2; i++ { // la 1.ª pide rodar por tamaño y no puede abrir; la 2.ª llega sin archivo
		if n, err := w.Write([]byte("5678\n")); n != 5 || err != nil {
			t.Fatalf("Write = (%d, %v)", n, err)
		}
	}
	if lost, _ := w.Lost(); lost != 2 {
		t.Fatalf("Lost = %d, quería 2", lost)
	}
}

func TestWrite_FirstFailureGoesToStderrOnce(t *testing.T) {
	w, _, stderr := newFakeWriter(t, &fakeLog{failWrites: 3})
	for i := 0; i < 3; i++ {
		_, _ = w.Write([]byte("x\n"))
	}
	if got := stderr.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "no space left on device") {
		t.Fatalf("stderr: %q (una sola línea por racha, con el error)", got)
	}
}

func TestWrite_SizeCountsOnlyWrittenBytes(t *testing.T) {
	w, _, _ := newFakeWriter(t, &fakeLog{failWrites: 1, partial: 2})
	_, _ = w.Write([]byte("123456\n"))
	if w.curSize != 2 {
		t.Fatalf("curSize = %d, quería 2 (lo escrito de verdad)", w.curSize)
	}
}

func TestOnRecovered_CalledOnceOutsideLock(t *testing.T) {
	w, _, _ := newFakeWriter(t, &fakeLog{failWrites: 2})
	got := make(chan int64, 4)
	w.OnRecovered(func(lost int64, from, to time.Time, firstErr string) {
		_, _ = w.Write([]byte("desde el aviso\n")) // se bloquearía si corriera con el candado
		if from.After(to) || firstErr == "" {
			lost = -1
		}
		got <- lost
	})
	for i := 0; i < 4; i++ {
		_, _ = w.Write([]byte("x\n"))
	}
	select {
	case lost := <-got:
		if lost != 2 {
			t.Fatalf("lost = %d, quería 2", lost)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no se avisó la recuperación")
	}
	select {
	case <-got:
		t.Fatal("se avisó dos veces")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestLost_ZeroWhenHealthy(t *testing.T) {
	w, _, stderr := newFakeWriter(t, &fakeLog{})
	_, _ = w.Write([]byte("x\n"))
	if lost, from := w.Lost(); lost != 0 || !from.IsZero() || stderr.Len() != 0 {
		t.Fatalf("Lost = (%d, %v), stderr %q", lost, from, stderr.String())
	}
}
