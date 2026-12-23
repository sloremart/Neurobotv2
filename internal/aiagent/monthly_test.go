package aiagent

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/llm/llmtest"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// enterTimes entra n veces con ese tope y ese consumo previo, y devuelve los ERROR (los que van a Telegram).
func enterTimes(t *testing.T, limit, used, n int) []string {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelError})))
	defer slog.SetDefault(prev)
	fake := &llmtest.Fake{}
	for range n {
		fake.Responses = append(fake.Responses, llm.Response{Text: "¿Me cuentas más?"})
	}
	store := &fakeStore{used: used}
	cfg := testConfig()
	cfg.MonthlyLimit = limit
	for range n {
		// Otro asistente cada vez: el aviso no depende de la memoria del proceso (reinicios).
		a := New(cfg, fake, &fakePorts{}, store)
		sess := &session.Session{ID: "s", PhoneNumber: "nectar:42"}
		if _, err := a.Enter(context.Background(), sess, sm.AIAgentEntry{Reason: "max_reintentos", Step: testStep}, textMsg("hola")); err != nil {
			t.Fatal(err)
		}
	}
	return strings.Split(strings.TrimSpace(buf.String()), "\n")
}

// El cupo del mes avisa una vez al 80 % y otra al agotarse (el 22-dic se agotó sin que nadie lo supiera).
func TestMonthlyLimit_WarnsOnceAtEachMark(t *testing.T) {
	got := enterTimes(t, 10, 6, 4) // 7, 8, 9, 10
	if len(got) != 2 || !strings.Contains(got[0], "80 %") || !strings.Contains(got[1], "agotado") {
		t.Fatalf("avisos = %q", got)
	}
	if got := enterTimes(t, 0, 0, 3); got[0] != "" {
		t.Fatalf("sin tope no hay avisos: %q", got)
	}
}

// El cupo ya estaba lleno (al desplegar, o el tope bajó por debajo de lo usado): un aviso, sin repetirse aunque
// el bot se reinicie. Otro tope que también se llena es otro aviso.
func TestMonthlyLimit_WarnsOnceWhenAlreadyFull(t *testing.T) {
	store := &fakeStore{used: 30}
	offer := func(limit int) string {
		var buf bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelError})))
		defer slog.SetDefault(prev)
		cfg := testConfig()
		cfg.MonthlyLimit = limit
		New(cfg, &llmtest.Fake{}, &fakePorts{}, store).Offerable(context.Background(),
			&session.Session{ID: "s", PhoneNumber: "nectar:42"}, sm.AIAgentEntry{Reason: "max_reintentos", Step: testStep})
		return buf.String()
	}
	if !strings.Contains(offer(20), "agotado") || offer(20) != "" {
		t.Fatal("un aviso, y no se repite")
	}
	if !strings.Contains(offer(25), "agotado") {
		t.Fatal("el tope nuevo también se llenó")
	}
}

// Con el cupo lleno no se ofrece un asistente que no va a entrar; si no se puede leer el contador, sí (la
// reserva de Enter decide).
func TestOfferable_MonthFull(t *testing.T) {
	entry := sm.AIAgentEntry{Reason: "max_reintentos", Step: testStep}
	for _, c := range []struct {
		name        string
		limit, used int
		err         error
		want        bool
	}{
		{"lleno", 5, 5, nil, false},
		{"con cupo", 5, 4, nil, true},
		{"sin tope", 0, 99, nil, true},
		{"sin lectura", 5, 0, errors.New("bd caída"), true},
	} {
		cfg := testConfig()
		cfg.MonthlyLimit = c.limit
		a := New(cfg, &llmtest.Fake{}, &fakePorts{}, &fakeStore{used: c.used, usedErr: c.err})
		if got := a.Offerable(context.Background(), &session.Session{ID: "s", PhoneNumber: "nectar:42"}, entry); got != c.want {
			t.Errorf("%s: Offerable = %v", c.name, got)
		}
	}
}
