package nectar

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
)

// Plan 63 de Néctar: `author` viaja SOLO cuando el bot lo pone; el texto del bot de menús sale byte a
// byte como siempre (sin la clave).
func TestSendTextAs_AuthorOnlyWhenSet(t *testing.T) {
	f := newFakeNectar(t)
	c := newTestClient(f)
	if _, err := c.SendTextAs(context.Background(), 1234, "hola", "assistant"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SendTextAs(context.Background(), 1234, "hola", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SendText(context.Background(), 1234, "hola"); err != nil {
		t.Fatal(err)
	}
	var signed map[string]any
	_ = json.Unmarshal(f.bodies[0], &signed)
	if signed["author"] != "assistant" || signed["type"] != "text" || signed["text"] != "hola" {
		t.Fatalf("firmado: %s", f.bodies[0])
	}
	for _, b := range f.bodies[1:] {
		var plain map[string]any
		_ = json.Unmarshal(b, &plain)
		if _, has := plain["author"]; has {
			t.Fatalf("sin autor no viaja la clave: %s", b)
		}
	}
}

// 409 assistant_disabled: el admin apagó el asistente; el mensaje NO salió. Error tipado y permanente.
func TestSendTextAs_AssistantDisabledIsTyped(t *testing.T) {
	f := newFakeNectar(t)
	f.conflict = "assistant_disabled"
	_, err := newTestClient(f).SendTextAs(context.Background(), 1234, "hola", "assistant")
	if !errors.Is(err, ErrAssistantDisabled) {
		t.Fatalf("err = %v", err)
	}
	if !errors.Is(err, bird.ErrPermanentSend) {
		t.Fatal("no se reintenta: tiene que ser permanente")
	}
}

// `assistant_enabled` ausente (Néctar sin el Plan 63) = apagado.
func TestEnabled_FieldAbsentIsFalse(t *testing.T) {
	f := newFakeNectar(t)
	b := NewBridge(newTestClient(f), nil)
	on, err := b.AssistantEnabled(context.Background(), 1234)
	if err != nil || on {
		t.Fatalf("ausente: on=%v err=%v", on, err)
	}
	f.mu.Lock()
	f.stateBody = `{"state":"bot","window_open":true,"window_expires_at":null,"assistant_enabled":true}`
	f.mu.Unlock()
	on, err = b.AssistantEnabled(context.Background(), 1234)
	if err != nil || !on {
		t.Fatalf("presente: on=%v err=%v", on, err)
	}
	f.mu.Lock()
	f.notMine = true
	f.mu.Unlock()
	if _, err := b.AssistantEnabled(context.Background(), 1234); !errors.Is(err, ErrNotMine) {
		t.Fatalf("404 = ErrNotMine: %v", err)
	}
}

// El puente firma por la línea de la conversación, como SendText.
func TestBridgeSendTextAs_SignsAndReturnsID(t *testing.T) {
	f := newFakeNectar(t)
	b := NewBridge(newTestClient(f), nil)
	id, err := b.SendTextAs(context.Background(), 1234, "hola", "assistant")
	if err != nil || id != "55" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	var got map[string]any
	_ = json.Unmarshal(f.bodies[0], &got)
	if got["author"] != "assistant" {
		t.Fatalf("cuerpo: %s", f.bodies[0])
	}
}
