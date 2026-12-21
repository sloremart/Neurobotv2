package telegram

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func newClassHandler() *AlertHandler {
	inner := slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelDebug})
	return NewAlertHandler(inner, &Client{})
}

func emit(h slog.Handler, msg string, kv ...any) {
	r := slog.NewRecord(time.Now(), slog.LevelError, msg, 0)
	r.Add(kv...)
	_ = h.Handle(context.Background(), r)
}

func TestClass_DifferentEventIDsGroup(t *testing.T) {
	h := newClassHandler()
	for i := 0; i < 10; i++ {
		emit(h, "nectar: inbox persist failed",
			"event_id", fmt.Sprintf("0f8fad5b-d9cb-469f-a165-70867728950%d", i),
			"error", "context deadline exceeded")
	}
	if len(h.ch) != 1 {
		t.Fatalf("alertas = %d, quería 1 (la misma causa con otro event_id)", len(h.ch))
	}
	first := <-h.ch
	// El cuerpo pasa por la redacción de siempre (corridas de dígitos): el primer caso acaba en …00.
	if !strings.Contains(first, "0f8fad5b-d9cb-469f-a165-70***00") {
		t.Errorf("la alerta enviada conserva entero el primer caso: %q", first)
	}

	// Vencida la ventana, la limpieza publica cuántas veces se repitió.
	h.mu.Lock()
	for k, e := range h.dedup {
		e.sent = time.Now().Add(-2 * dedupWindow)
		h.dedup[k] = e
	}
	h.mu.Unlock()
	h.cleanupDedup()
	if len(h.ch) != 1 {
		t.Fatalf("tras la limpieza, alertas = %d, quería 1 con el conteo", len(h.ch))
	}
	if msg := <-h.ch; !strings.Contains(msg, "se repitió 9 veces más") {
		t.Errorf("falta el conteo de repeticiones: %q", msg)
	}
}

func TestClass_DifferentMySQLCodesSplit(t *testing.T) {
	h := newClassHandler()
	emit(h, "nectar: inbox persist failed", "event_id", "a", "error", "Error 1040 (08004): Too many connections")
	emit(h, "nectar: inbox persist failed", "event_id", "b", "error", "Error 1205 (HY000): Lock wait timeout exceeded")
	if len(h.ch) != 2 {
		t.Fatalf("alertas = %d, quería 2 (son causas distintas)", len(h.ch))
	}
}

func TestClass_DifferentTaskSplits(t *testing.T) {
	h := newClassHandler()
	emit(h, "pass deadline exceeded", "task", "reminders")
	emit(h, "pass deadline exceeded", "task", "waiting_list")
	if len(h.ch) != 2 {
		t.Fatalf("alertas = %d, quería 2", len(h.ch))
	}
}

func TestClass_LongNumbersAndUUIDsNormalized(t *testing.T) {
	for name, pair := range map[string][2]string{
		"uuid":   {"fila 0f8fad5b-d9cb-469f-a165-708677289501 rota", "fila 7c9e6679-7425-40de-944b-e07fc1f90ae7 rota"},
		"hex":    {"hash 9f86d081884c7d659a2feaa0c55ad015 malo", "hash 2c26b46b68ffc68ff99b453c1d304134 malo"},
		"número": {"documento 1000000001 sin fila", "documento 1000000002 sin fila"},
	} {
		h := newClassHandler()
		emit(h, "x", "error", pair[0])
		emit(h, "x", "error", pair[1])
		if len(h.ch) != 1 {
			t.Errorf("%s: alertas = %d, quería 1", name, len(h.ch))
		}
	}
}

func TestClass_ShortCodesSplit(t *testing.T) {
	for name, pair := range map[string][2]string{
		"estado HTTP":    {"status 404", "status 500"},
		"código de Meta": {"meta 131026", "meta 132000"},
		"puerto":         {"dial tcp db:3306", "dial tcp db:1433"},
	} {
		h := newClassHandler()
		emit(h, "x", "error", pair[0])
		emit(h, "x", "error", pair[1])
		if len(h.ch) != 2 {
			t.Errorf("%s: alertas = %d, quería 2", name, len(h.ch))
		}
	}
}

func TestClass_InstanceKeysIgnored(t *testing.T) {
	for key := range instanceAttrKeys {
		h := newClassHandler()
		emit(h, "x", key, "uno", "error", "boom")
		emit(h, "x", key, "dos", "error", "boom")
		if len(h.ch) != 1 {
			t.Errorf("%s: alertas = %d, quería 1", key, len(h.ch))
		}
	}
	if len(instanceAttrKeys) != 14 {
		t.Errorf("claves de instancia = %d, el diseño fija 14", len(instanceAttrKeys))
	}
}

// Los atributos fijados con With también forman la clase.
func TestClass_PresetAttrsCount(t *testing.T) {
	h := newClassHandler()
	emit(h.WithAttrs([]slog.Attr{slog.String("task", "a")}), "x")
	emit(h.WithAttrs([]slog.Attr{slog.String("task", "b")}), "x")
	if len(h.ch) != 2 {
		t.Fatalf("alertas = %d, quería 2", len(h.ch))
	}
}
