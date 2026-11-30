package notifications

import (
	"context"
	"errors"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
)

// Doble validación de convenio (pedido del dueño, 2026-11-30): el flujo ya impide inscribir a un
// paciente sin convenio, pero si una entrada lo está (el convenio cambió, o el chequeo del flujo
// falló y siguió), al avisar se vuelve a mirar. Sin convenio (precio 0 o inexistente) NO se avisa
// nunca: la entrada se cierra (expired). Si el chequeo falla, esta corrida no la avisa y queda en
// espera para la siguiente.
func TestNotifyWaitingEntries_SinConvenioNoSeAvisaNunca(t *testing.T) {
	birdClient, srv := newTestBirdClient()
	defer srv.Close()
	cfg := &config.Config{
		BirdTemplateWaitingListProjectID: "proj-wl-123",
		BirdTemplateWaitingListVersionID: "ver-wl-456",
		BirdTemplateWaitingListLocale:    "es-CO",
	}
	mgr := NewNotificationManager(birdClient, nil, cfg)

	entries := []domain.WaitingListEntry{
		{ID: "wl-ok", PhoneNumber: "+573005550001", PatientID: "P1", CupsCode: "883436", ContractCode: "13", PatientAge: 40, Espacios: 1},
		{ID: "wl-sin", PhoneNumber: "+573005550002", PatientID: "P2", CupsCode: "883108", ContractCode: "13", PatientAge: 40, Espacios: 1},
		{ID: "wl-err", PhoneNumber: "+573005550003", PatientID: "P3", CupsCode: "883111", ContractCode: "13", PatientAge: 40, Espacios: 1},
	}
	var claimed []string
	statuses := map[string]string{}
	wlChecker := &mockWLChecker{
		getWaitingFn: func(context.Context, string, int) ([]domain.WaitingListEntry, error) { return entries, nil },
		markNotifiedFn: func(_ context.Context, id string) (bool, error) {
			claimed = append(claimed, id)
			return true, nil
		},
		updateStatusFn: func(_ context.Context, id, status string) error {
			statuses[id] = status
			return nil
		},
	}
	slotSearcher := &mockSlotSearcher{
		getSlotsFn: func(context.Context, services.SlotQuery) ([]services.AvailableSlot, error) {
			return []services.AvailableSlot{{TimeSlot: "202612141000"}, {TimeSlot: "202612141030"}, {TimeSlot: "202612141100"}}, nil
		},
	}
	apptChecker := &mockFutureApptChecker{hasFutureFn: func(context.Context, string, string) (bool, error) { return false, nil }}
	mgr.SetWaitingListCheckDeps(slotSearcher, apptChecker, wlChecker, nil, nil)
	mgr.SetWaitingListCoverage(func(_ context.Context, contract string, cups []string) (bool, error) {
		if contract != "13" || len(cups) == 0 {
			t.Errorf("contrato %q CUPS %v", contract, cups)
		}
		switch cups[0] {
		case "883108":
			return false, nil
		case "883111":
			return false, errors.New("siesa caída")
		}
		return true, nil
	})

	if n := mgr.CheckWaitingListForCups(context.Background(), "883436"); n != 1 {
		t.Fatalf("notificados = %d, want 1", n)
	}
	if len(claimed) != 1 || claimed[0] != "wl-ok" {
		t.Errorf("solo wl-ok se avisa, reclamadas %v", claimed)
	}
	if statuses["wl-sin"] != "expired" {
		t.Errorf("la entrada sin convenio se cierra: %v", statuses)
	}
	if _, touched := statuses["wl-err"]; touched {
		t.Errorf("con el chequeo caído la entrada sigue en espera: %v", statuses)
	}
}
