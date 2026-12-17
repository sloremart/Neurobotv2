package bird

import (
	"context"
	"errors"
	"testing"
	"time"
)

// detailsBridge es un puente que además publica la ventana con su vencimiento y la disponibilidad
// completa (NectarConversationDetails).
type detailsBridge struct {
	*fakeBridge
	open      bool
	expires   *time.Time
	windowErr error
	avail     NectarAvailability
	availErr  error
	asks      []int64
}

func (d *detailsBridge) Window(_ context.Context, id int64) (bool, *time.Time, error) {
	d.asks = append(d.asks, id)
	return d.open, d.expires, d.windowErr
}

func (d *detailsBridge) Availability(_ context.Context, id int64) (NectarAvailability, error) {
	d.asks = append(d.asks, id)
	return d.avail, d.availErr
}

func TestNectarWindow_PassesThroughTheBridge(t *testing.T) {
	exp := time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)
	db := &detailsBridge{fakeBridge: &fakeBridge{}, open: true, expires: &exp}
	c := NewClientForTest("http://unused")
	c.SetNectar(db)
	open, expires, err := c.NectarWindow(context.Background(), "nectar:55")
	if err != nil || !open || expires == nil || !expires.Equal(exp) {
		t.Fatalf("open=%v expires=%v err=%v", open, expires, err)
	}
	if len(db.asks) != 1 || db.asks[0] != 55 {
		t.Fatalf("preguntas: %v", db.asks)
	}
}

func TestNectarAvailability_PassesThroughTheBridge(t *testing.T) {
	free := false
	db := &detailsBridge{fakeBridge: &fakeBridge{}, avail: NectarAvailability{Available: true, Reason: "available", HasFreeCapacity: &free}}
	c := NewClientForTest("http://unused")
	c.SetNectar(db)
	a, err := c.NectarAvailability(context.Background(), "nectar:55")
	if err != nil || !a.Available || a.HasFreeCapacity == nil || *a.HasFreeCapacity {
		t.Fatalf("a=%+v err=%v", a, err)
	}
}

// Sin conversación de Néctar, o con un puente que no publica estas lecturas, no hay dato: error.
func TestNectarDetails_WithoutDataIsAnError(t *testing.T) {
	ctx := context.Background()
	c := NewClientForTest("http://unused")
	c.SetNectar(&detailsBridge{fakeBridge: &fakeBridge{}})
	if _, _, err := c.NectarWindow(ctx, "+573001112233"); !errors.Is(err, ErrNoConversationState) {
		t.Errorf("una sesión de Bird no tiene ventana en Néctar: %v", err)
	}
	if _, err := c.NectarAvailability(ctx, "+573001112233"); !errors.Is(err, ErrNoConversationState) {
		t.Errorf("una sesión de Bird no tiene disponibilidad en Néctar: %v", err)
	}

	plain := NewClientForTest("http://unused")
	plain.SetNectar(&fakeBridge{})
	if _, _, err := plain.NectarWindow(ctx, "nectar:55"); err == nil {
		t.Error("un puente sin la lectura no da dato de ventana")
	}
	if _, err := plain.NectarAvailability(ctx, "nectar:55"); err == nil {
		t.Error("un puente sin la lectura no da dato de disponibilidad")
	}

	off := NewClientForTest("http://unused")
	if _, _, err := off.NectarWindow(ctx, "nectar:55"); !errors.Is(err, ErrNectarBridgeOff) {
		t.Errorf("con el puente apagado: %v", err)
	}
}
