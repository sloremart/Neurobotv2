package bird

import (
	"context"
	"errors"
	"testing"
)

// Con la lista de salida activa (pruebas locales contra una réplica con teléfonos reales), ninguna
// plantilla, apertura ni llamada sale hacia un teléfono fuera de la lista, y nada llega a la red.
func TestOutboundWhitelist_BlocksProactiveToOtherPhones(t *testing.T) {
	c, fb, stub := newBridgedClient(t)
	c.SetOutboundAllowed(func(phone string) bool { return phone == "+573000000001" })
	fb.openID, fb.openMsg = 9, "m-9"

	if _, err := c.SendTemplate("+573111111111", TemplateConfig{ProjectID: "p"}); !errors.Is(err, ErrOutboundNotWhitelisted) {
		t.Fatalf("plantilla por Bird: %v", err)
	}
	if _, err := c.SendProactiveTemplate(context.Background(), "+573111111111", TemplateConfig{ProjectID: "p"}); !errors.Is(err, ErrOutboundNotWhitelisted) {
		t.Fatalf("apertura por Néctar: %v", err)
	}
	c.notifIVRDisabled = false
	if _, err := c.PlaceCall("+573111111111", map[string]string{}); !errors.Is(err, ErrOutboundNotWhitelisted) {
		t.Fatalf("llamada: %v", err)
	}
	if len(fb.openPhones) != 0 || fb.templates != 0 || len(stub.requests()) != 0 {
		t.Fatalf("nada debía salir: opens=%v templates=%d bird=%v", fb.openPhones, fb.templates, stub.requests())
	}

	// El teléfono de la lista sí abre.
	if _, err := c.SendProactiveTemplate(context.Background(), "+573000000001", TemplateConfig{ProjectID: "p"}); err != nil {
		t.Fatalf("teléfono de la lista: %v", err)
	}
	if len(fb.openPhones) != 1 {
		t.Fatalf("debía abrir una vez: %v", fb.openPhones)
	}
	// Una conversación de Néctar ya abierta (el paciente escribió y pasó el filtro de entrada) no se toca.
	if _, err := c.SendTemplate("nectar:5", TemplateConfig{ProjectID: "p"}); err != nil {
		t.Fatalf("plantilla sobre conversación viva: %v", err)
	}
}

// Sin la función (producción) todo sale como siempre.
func TestOutboundWhitelist_NilAllowsAll(t *testing.T) {
	c, fb, _ := newBridgedClient(t)
	fb.openID, fb.openMsg = 9, "m-9"
	if _, err := c.SendProactiveTemplate(context.Background(), "+573111111111", TemplateConfig{ProjectID: "p"}); err != nil {
		t.Fatalf("sin lista: %v", err)
	}
}
