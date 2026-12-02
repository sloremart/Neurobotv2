package bird

import (
	"errors"
	"testing"
)

// IVR por Telnyx: las guardas de la llamada saliente (apagado del IVR, lista de pruebas y límite de
// envíos) son las mismas sea cual sea el proveedor; GuardOutboundCall las expone para el de Telnyx.
func TestGuardOutboundCall(t *testing.T) {
	c := &Client{notifIVRDisabled: true}
	if err := c.GuardOutboundCall("+573000000001"); !errors.Is(err, ErrIVRNotificationsDisabled) {
		t.Fatalf("IVR apagado: %v", err)
	}
	c.notifIVRDisabled = false
	c.SetOutboundAllowed(func(phone string) bool { return phone == "+573000000001" })
	if err := c.GuardOutboundCall("+573000000002"); !errors.Is(err, ErrOutboundNotWhitelisted) {
		t.Fatalf("fuera de la lista: %v", err)
	}
	if err := c.GuardOutboundCall("+573000000001"); err != nil {
		t.Fatalf("en la lista: %v", err)
	}
	// Regresión: PlaceCall de Bird sigue respetando el apagado.
	c.notifIVRDisabled = true
	if _, err := c.PlaceCall("+573000000001", map[string]string{}); !errors.Is(err, ErrIVRNotificationsDisabled) {
		t.Fatalf("PlaceCall con IVR apagado: %v", err)
	}
}
