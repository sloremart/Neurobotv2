package bird

import (
	"context"
	"errors"
	"testing"
)

// assistantBridge es un puente con las rutas del asistente (NectarAssistant, Plan 63).
type assistantBridge struct {
	*fakeBridge
	signed   []string // autores recibidos en SendTextAs
	enabled  bool
	stateErr error
}

func (a *assistantBridge) SendTextAs(_ context.Context, _ int64, _, author string) (string, error) {
	a.signed = append(a.signed, author)
	return "n-as", nil
}

func (a *assistantBridge) AssistantEnabled(context.Context, int64) (bool, error) {
	return a.enabled, a.stateErr
}

// Con autor y conversación de Néctar, el texto sale firmado; sin autor, por SendText de siempre.
func TestSendTextAsCtx_SignsOnlyNectarWithAuthor(t *testing.T) {
	ab := &assistantBridge{fakeBridge: &fakeBridge{}}
	c := NewClientForTest("http://unused")
	c.SetNectar(ab)
	if id, err := c.SendTextAsCtx(context.Background(), "nectar:55", "", "hola", "assistant"); err != nil || id != "n-as" {
		t.Fatalf("firmado: id=%q err=%v", id, err)
	}
	if _, err := c.SendTextAsCtx(context.Background(), "nectar:55", "", "hola", ""); err != nil {
		t.Fatal(err)
	}
	if len(ab.signed) != 1 || ab.signed[0] != "assistant" || ab.texts != 1 {
		t.Fatalf("firmados=%v textos=%d", ab.signed, ab.texts)
	}
}

// Un puente sin las rutas del asistente manda el texto sin firma (nunca se pierde).
func TestSendTextAsCtx_BridgeWithoutAssistantSendsPlain(t *testing.T) {
	fb := &fakeBridge{}
	c := NewClientForTest("http://unused")
	c.SetNectar(fb)
	if _, err := c.SendTextAsCtx(context.Background(), "nectar:55", "", "hola", "assistant"); err != nil {
		t.Fatal(err)
	}
	if fb.texts != 1 {
		t.Fatalf("textos=%d", fb.texts)
	}
}

func TestNectarAssistantEnabled(t *testing.T) {
	ctx := context.Background()
	ab := &assistantBridge{fakeBridge: &fakeBridge{}, enabled: true}
	c := NewClientForTest("http://unused")
	c.SetNectar(ab)
	if on, err := c.NectarAssistantEnabled(ctx, "nectar:55"); err != nil || !on {
		t.Fatalf("on=%v err=%v", on, err)
	}
	ab.stateErr = errNotMine
	if _, err := c.NectarAssistantEnabled(ctx, "nectar:55"); !errors.Is(err, errNotMine) {
		t.Fatalf("el error pasa tal cual: %v", err)
	}
	// Clave que no es de Néctar, puente sin las rutas, o puente apagado: sin dato (error).
	if _, err := c.NectarAssistantEnabled(ctx, "+573000000000"); err == nil {
		t.Fatal("Bird no publica el interruptor")
	}
	c.SetNectar(&fakeBridge{})
	if _, err := c.NectarAssistantEnabled(ctx, "nectar:55"); err == nil {
		t.Fatal("puente sin las rutas del asistente")
	}
	c.SetNectar(nil)
	if _, err := c.NectarAssistantEnabled(ctx, "nectar:55"); !errors.Is(err, ErrNectarBridgeOff) {
		t.Fatalf("puente apagado: %v", err)
	}
}
