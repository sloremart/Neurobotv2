package notifications

import (
	"context"
	"slices"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
)

// Migración 052: una inscripción desde «Ninguno me sirve» guarda los horarios que el paciente
// descartó. El aviso (tarea diaria y liberación de cupo) no los cuenta: si solo encajan esos, la
// entrada no se avisa y sigue en espera; si hay OTRO horario, se avisa.
func TestNotifyWaitingEntries_SkipsExcludedSlots(t *testing.T) {
	birdClient, srv := newTestBirdClient()
	defer srv.Close()

	cfg := &config.Config{
		BirdTemplateWaitingListProjectID: "proj-wl-123",
		BirdTemplateWaitingListVersionID: "ver-wl-456",
		BirdTemplateWaitingListLocale:    "es-CO",
	}
	mgr := NewNotificationManager(birdClient, nil, cfg)

	shown := []services.AvailableSlot{
		{AgendaID: 712, DoctorSiesaCode: "20", TimeSlot: "202612010800"},
		{AgendaID: 712, DoctorSiesaCode: "20", TimeSlot: "202612010820"},
	}
	excluded := []string{services.SlotKey(&shown[0]), services.SlotKey(&shown[1])}

	entries := []domain.WaitingListEntry{
		// Solo encajan los descartados → no se avisa.
		{ID: "wl-excl", PhoneNumber: "+573005550001", PatientID: "P1", CupsCode: "890274", PatientAge: 40, Espacios: 1, ExcludedSlots: excluded},
		// Sin exclusiones (misma consulta) → se avisa como siempre.
		{ID: "wl-plain", PhoneNumber: "+573005550002", PatientID: "P2", CupsCode: "890274", PatientAge: 40, Espacios: 1},
	}
	var claimed []string
	wlChecker := &mockWLChecker{
		getWaitingFn: func(_ context.Context, _ string, _ int) ([]domain.WaitingListEntry, error) {
			return entries, nil
		},
		markNotifiedFn: func(_ context.Context, id string) (bool, error) {
			claimed = append(claimed, id)
			return true, nil
		},
	}
	slotSearcher := &mockSlotSearcher{
		getSlotsFn: func(_ context.Context, _ services.SlotQuery) ([]services.AvailableSlot, error) {
			return shown, nil
		},
	}
	apptChecker := &mockFutureApptChecker{
		hasFutureFn: func(_ context.Context, _, _ string) (bool, error) { return false, nil },
	}
	mgr.SetWaitingListCheckDeps(slotSearcher, apptChecker, wlChecker, nil, nil)

	if n := mgr.CheckWaitingListForCups(context.Background(), "890274"); n != 1 {
		t.Fatalf("notificados = %d, want 1 (solo la entrada sin exclusiones)", n)
	}
	if len(claimed) != 1 || claimed[0] != "wl-plain" {
		t.Fatalf("reclamadas = %v, want [wl-plain]", claimed)
	}

	// Con un horario NUEVO además de los descartados, la entrada excluida sí se avisa.
	shown = append(shown, services.AvailableSlot{AgendaID: 712, DoctorSiesaCode: "20", TimeSlot: "202612010840"})
	entries = entries[:1]
	claimed = nil
	if n := mgr.CheckWaitingListForCups(context.Background(), "890274"); n != 1 || len(claimed) != 1 || claimed[0] != "wl-excl" {
		t.Fatalf("con otro horario: notificados = %d, reclamadas = %v, want 1 [wl-excl]", n, claimed)
	}
}

func TestWithoutExcludedSlots(t *testing.T) {
	a := services.AvailableSlot{AgendaID: 1, DoctorSiesaCode: "3", TimeSlot: "202612010800"}
	b := services.AvailableSlot{AgendaID: 1, DoctorSiesaCode: "4", TimeSlot: "202612010800"}
	slots := []services.AvailableSlot{a, b}
	if got := withoutExcludedSlots("890274", slots, nil); len(got) != 2 {
		t.Errorf("sin exclusiones = %d, want 2", len(got))
	}
	got := withoutExcludedSlots("890274", slots, []string{services.SlotKey(&a)})
	if len(got) != 1 || got[0].DoctorSiesaCode != "4" {
		t.Errorf("excluir a = %+v, want solo b (otro médico a la misma hora)", got)
	}
	if len(slots) != 2 || slots[0].DoctorSiesaCode != "3" {
		t.Errorf("no debe tocar el slice memoizado: %+v", slots)
	}
}

// En un estudio de sueño, una hora descartada descarta la noche entera.
func TestWithoutExcludedSlots_SleepNight(t *testing.T) {
	seen := services.AvailableSlot{AgendaID: 1, DoctorSiesaCode: "25", TimeSlot: "202612011800"}
	slots := []services.AvailableSlot{
		{AgendaID: 1, DoctorSiesaCode: "25", TimeSlot: "202612011805"}, {AgendaID: 1, DoctorSiesaCode: "25", TimeSlot: "202612021800"},
	}
	got := withoutExcludedSlots("891704", slots, []string{services.SlotKey(&seen)})
	if len(got) != 1 || got[0].TimeSlot != "202612021800" {
		t.Errorf("got %+v, want solo la otra noche", got)
	}
}

// La consulta de una entrada con exclusiones pide uno más que los excluidos (el buscador devuelve
// los más próximos y corta en MaxSlots): con los 2 primeros descartados y el 3.º libre, se avisa;
// con solo los descartados libres, no. El memo no comparte resultado entre límites distintos.
func TestNotifyWaitingEntries_ExcludedEarliestSlotsStillFindLaterOne(t *testing.T) {
	birdClient, srv := newTestBirdClient()
	defer srv.Close()
	cfg := &config.Config{
		BirdTemplateWaitingListProjectID: "proj-wl-123",
		BirdTemplateWaitingListVersionID: "ver-wl-456",
		BirdTemplateWaitingListLocale:    "es-CO",
	}
	free := []services.AvailableSlot{
		{AgendaID: 9, DoctorSiesaCode: "20", TimeSlot: "202612010800"},
		{AgendaID: 9, DoctorSiesaCode: "20", TimeSlot: "202612010820"},
		{AgendaID: 9, DoctorSiesaCode: "20", TimeSlot: "202612010840"},
	}
	excluded := []string{services.SlotKey(&free[0]), services.SlotKey(&free[1])}

	for _, tc := range []struct {
		name  string
		slots []services.AvailableSlot
		want  []string
	}{
		{"3.º libre: avisa", free, []string{"wl-plain", "wl-excl"}},
		{"solo los excluidos: no avisa", free[:2], []string{"wl-plain"}},
	} {
		mgr := NewNotificationManager(birdClient, nil, cfg)
		entries := []domain.WaitingListEntry{
			// Primero la sin exclusiones (MaxSlots 1): su resultado memoizado no debe servir a la otra.
			{ID: "wl-plain", PhoneNumber: "+573005550002", PatientID: "P2", CupsCode: "890274", PatientAge: 40, Espacios: 1},
			{ID: "wl-excl", PhoneNumber: "+573005550001", PatientID: "P1", CupsCode: "890274", PatientAge: 40, Espacios: 1, ExcludedSlots: excluded},
		}
		var claimed []string
		wlChecker := &mockWLChecker{
			getWaitingFn: func(_ context.Context, _ string, _ int) ([]domain.WaitingListEntry, error) {
				return entries, nil
			},
			markNotifiedFn: func(_ context.Context, id string) (bool, error) {
				claimed = append(claimed, id)
				return true, nil
			},
		}
		slots := tc.slots
		slotSearcher := &mockSlotSearcher{
			getSlotsFn: func(_ context.Context, _ services.SlotQuery) ([]services.AvailableSlot, error) {
				return slots, nil
			},
		}
		apptChecker := &mockFutureApptChecker{
			hasFutureFn: func(_ context.Context, _, _ string) (bool, error) { return false, nil },
		}
		mgr.SetWaitingListCheckDeps(slotSearcher, apptChecker, wlChecker, nil, nil)
		mgr.CheckWaitingListForCups(context.Background(), "890274")
		if !slices.Equal(claimed, tc.want) {
			t.Errorf("%s: reclamadas = %v, want %v", tc.name, claimed, tc.want)
		}
	}
}
