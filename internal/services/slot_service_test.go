package services

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
)

// --- Mocks for SlotService tests ---

type mockProcedureRepo struct {
	findSubjectTypeForCupsFn func(ctx context.Context, cupsCode string) (int, error)
	findMedicosForCupsFn     func(ctx context.Context, cupsCode string) ([]int, error)
	findByCodeFn             func(ctx context.Context, code string) (*domain.Procedure, error)
}

func (m *mockProcedureRepo) FindByCode(ctx context.Context, code string) (*domain.Procedure, error) {
	if m.findByCodeFn != nil {
		return m.findByCodeFn(ctx, code)
	}
	return nil, nil
}

func (m *mockProcedureRepo) FindByID(ctx context.Context, id int) (*domain.Procedure, error) {
	return nil, nil
}

func (m *mockProcedureRepo) SearchByName(ctx context.Context, name string) ([]domain.Procedure, error) {
	return nil, nil
}

func (m *mockProcedureRepo) FindAllActive(ctx context.Context) ([]domain.Procedure, error) {
	return nil, nil
}

func (m *mockProcedureRepo) FindSubjectTypeForCups(ctx context.Context, cupsCode string) (int, error) {
	if m.findSubjectTypeForCupsFn != nil {
		return m.findSubjectTypeForCupsFn(ctx, cupsCode)
	}
	// Default: a valid consultation subject so slot search proceeds.
	return 8, nil
}

func (m *mockProcedureRepo) FindMedicosForCups(ctx context.Context, cupsCode string) ([]int, error) {
	if m.findMedicosForCupsFn != nil {
		return m.findMedicosForCupsFn(ctx, cupsCode)
	}
	// Default: un médico mapeado (pasa el gate estricto de cups_medico). Los tests que prueban el
	// filtrado por médico o el corte estricto fijan findMedicosForCupsFn explícitamente.
	return []int{1}, nil
}

func (m *mockProcedureRepo) FindCupsForDoctorAndAsuntos(_ context.Context, _ int, _ []int) ([]string, error) {
	return nil, nil
}

type mockScheduleRepo struct {
	findAvailableSlotsFn func(ctx context.Context, asuntoID int, afterDate string, allowedDoctors []int) ([]domain.AvailableSlotRow, error)
}

func (m *mockScheduleRepo) FindAvailableSlots(ctx context.Context, asuntoID int, afterDate string, allowedDoctors []int) ([]domain.AvailableSlotRow, error) {
	if m.findAvailableSlotsFn != nil {
		return m.findAvailableSlotsFn(ctx, asuntoID, afterDate, allowedDoctors)
	}
	return nil, nil
}

func (m *mockScheduleRepo) GetAsuntosByAgenda(_ context.Context, _ int) ([]int, error) {
	return nil, nil
}

func (m *mockScheduleRepo) FindByScheduleID(ctx context.Context, scheduleID int, scheduleType string) (*domain.Schedule, error) {
	return nil, nil
}

func (m *mockScheduleRepo) FindWorkingDayException(ctx context.Context, agendaID int, doctorDoc, date string) (*domain.WorkingDay, error) {
	return nil, nil
}

func (m *mockScheduleRepo) UpdateWorkingDayExceptionDate(ctx context.Context, agendaID int, doctorDoc, oldDate, newDate string) (bool, error) {
	return false, nil
}

func (m *mockScheduleRepo) DeleteWorkingDayException(ctx context.Context, agendaID int, doctorDoc, date string) (bool, error) {
	return false, nil
}

// slotRow builds an AvailableSlotRow at the given date (YYYY-MM-DD) and HH:MM.
func slotRow(doc, name, siesaCode, date, hhmm string, agendaID, durationMin int) domain.AvailableSlotRow {
	t, _ := time.Parse("2006-01-02 15:04", date+" "+hhmm)
	return domain.AvailableSlotRow{
		SlotTime:        t,
		DoctorDocument:  doc,
		DoctorName:      name,
		DoctorSiesaCode: siesaCode,
		AgendaID:        agendaID,
		DurationMin:     durationMin,
		AgendaSede:      2,
	}
}

// dayRows generates a row per slot from start to end (HH:MM, exclusive) every durationMin.
func dayRows(doc, name, date string, agendaID, durationMin, startMin, endMin int) []domain.AvailableSlotRow {
	var rows []domain.AvailableSlotRow
	for m := startMin; m < endMin; m += durationMin {
		hhmm := fmt.Sprintf("%02d:%02d", m/60, m%60)
		rows = append(rows, slotRow(doc, name, "S-"+doc, date, hhmm, agendaID, durationMin))
	}
	return rows
}

func TestGetAvailableSlots_BasicFlow(t *testing.T) {
	// 08:00–10:00, 30-min slots = 4 slots.
	scheduleRepo := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			return dayRows("12345", "Dr. Garcia", "2026-03-16", 1, 30, 8*60, 10*60), nil
		},
	}
	svc := NewSlotService(&mockProcedureRepo{}, scheduleRepo)
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "890271", MaxSlots: 10})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(slots) != 4 {
		t.Errorf("expected 4 slots, got %d", len(slots))
	}
	if len(slots) > 0 {
		if slots[0].DoctorName != "Dr. Garcia" {
			t.Errorf("expected doctor name 'Dr. Garcia', got %q", slots[0].DoctorName)
		}
		if slots[0].Date != "2026-03-16" {
			t.Errorf("expected date '2026-03-16', got %q", slots[0].Date)
		}
		if slots[0].TimeSlot != "202603160800" {
			t.Errorf("expected first time slot '202603160800', got %q", slots[0].TimeSlot)
		}
	}
}

func TestGetAvailableSlots_CupsMedicoFilter(t *testing.T) {
	proc := &mockProcedureRepo{
		findSubjectTypeForCupsFn: func(_ context.Context, _ string) (int, error) { return 15, nil },
		findMedicosForCupsFn:     func(_ context.Context, _ string) ([]int, error) { return []int{19, 22}, nil },
	}

	t.Run("el filtro cups_medico se pasa a la query", func(t *testing.T) {
		var got []int
		sched := &mockScheduleRepo{
			findAvailableSlotsFn: func(_ context.Context, _ int, _ string, allowedDoctors []int) ([]domain.AvailableSlotRow, error) {
				got = allowedDoctors
				return nil, nil
			},
		}
		_, _ = NewSlotService(proc, sched).GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "930860"})
		if len(got) != 2 || got[0] != 19 || got[1] != 22 {
			t.Errorf("esperaba allowedDoctors [19 22], got %v", got)
		}
	})

	t.Run("con sedacion NO se restringe por cups_medico", func(t *testing.T) {
		got := []int{-1} // sentinela: debe quedar en nil
		sched := &mockScheduleRepo{
			findAvailableSlotsFn: func(_ context.Context, _ int, _ string, allowedDoctors []int) ([]domain.AvailableSlotRow, error) {
				got = allowedDoctors
				return nil, nil
			},
		}
		_, _ = NewSlotService(proc, sched).GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "930860", IsSedated: true})
		if got != nil {
			t.Errorf("con sedación esperaba allowedDoctors nil, got %v", got)
		}
	})

	// Modo estricto: un CUP sin médico en cups_medico → 0 slots y ni siquiera consulta la agenda (el
	// bot no lo agenda; se enruta a lista de espera/agente). P.ej. PET y 891503 se manejan por agente.
	t.Run("cups sin médico → estricto, 0 slots", func(t *testing.T) {
		proc := &mockProcedureRepo{
			findSubjectTypeForCupsFn: func(_ context.Context, _ string) (int, error) { return 15, nil },
			findMedicosForCupsFn:     func(_ context.Context, _ string) ([]int, error) { return nil, nil },
		}
		called := false
		sched := &mockScheduleRepo{
			findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
				called = true
				return []domain.AvailableSlotRow{{}}, nil
			},
		}
		slots, err := NewSlotService(proc, sched).GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "891503"})
		if err != nil {
			t.Fatal(err)
		}
		if len(slots) != 0 {
			t.Errorf("CUP sin médico → esperaba 0 slots, got %d", len(slots))
		}
		if called {
			t.Error("no debía consultar la agenda si el CUP no tiene médico (corte temprano)")
		}
	})
}

func TestGetAvailableSlots_NoSubject(t *testing.T) {
	// Subject resolves to 0 → no slots.
	procRepo := &mockProcedureRepo{
		findSubjectTypeForCupsFn: func(ctx context.Context, cupsCode string) (int, error) { return 0, nil },
	}
	svc := NewSlotService(procRepo, &mockScheduleRepo{})
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "890271"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if slots != nil {
		t.Errorf("expected nil slots when subject is 0, got %d", len(slots))
	}
}

func TestGetAvailableSlots_NoRows(t *testing.T) {
	svc := NewSlotService(&mockProcedureRepo{}, &mockScheduleRepo{})
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "890271"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if slots != nil {
		t.Errorf("expected nil slots, got %d", len(slots))
	}
}

func TestGetAvailableSlots_AgeRestrictionFilters(t *testing.T) {
	// "7178922" has a minimum-age restriction; "99999" has none. A 10-year-old patient
	// must only get slots from the unrestricted doctor.
	scheduleRepo := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			var rows []domain.AvailableSlotRow
			rows = append(rows, dayRows("7178922", "Dr. Restricted", "2026-03-16", 1, 60, 8*60, 10*60)...)
			rows = append(rows, dayRows("99999", "Dr. NoRestriction", "2026-03-16", 2, 60, 8*60, 10*60)...)
			return rows, nil
		},
	}
	svc := NewSlotService(&mockProcedureRepo{}, scheduleRepo)
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "890271", PatientAge: 10, MaxSlots: 20})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, s := range slots {
		if s.DoctorDoc == "7178922" {
			t.Errorf("slot from age-restricted doctor should have been filtered: %+v", s)
		}
	}
	if len(slots) == 0 {
		t.Error("expected at least some slots from unrestricted doctor")
	}
}

func TestGetAvailableSlots_PreferredDoctor(t *testing.T) {
	scheduleRepo := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			var rows []domain.AvailableSlotRow
			rows = append(rows, dayRows("docA", "Dr. Alpha", "2026-03-16", 1, 60, 8*60, 10*60)...)
			rows = append(rows, dayRows("docB", "Dr. Beta", "2026-03-16", 2, 60, 8*60, 10*60)...)
			return rows, nil
		},
	}
	svc := NewSlotService(&mockProcedureRepo{}, scheduleRepo)
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "890271", PreferredDoctor: "docB", MaxSlots: 20})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, s := range slots {
		if s.DoctorDoc != "docB" {
			t.Errorf("expected only preferred doctor docB, got %q", s.DoctorDoc)
		}
	}
	if len(slots) == 0 {
		t.Error("expected at least some slots for preferred doctor")
	}
}

func TestGetAvailableSlots_PaginationAfterDate(t *testing.T) {
	// The repo is responsible for the afterDate window; assert SlotService forwards it
	// and returns whatever the repo gives back.
	var gotAfter string
	scheduleRepo := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, afterDate string, _ []int) ([]domain.AvailableSlotRow, error) {
			gotAfter = afterDate
			return dayRows("doc1", "Dr. Test", "2026-03-18", 1, 60, 8*60, 10*60), nil
		},
	}
	svc := NewSlotService(&mockProcedureRepo{}, scheduleRepo)
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "890271", AfterDate: "2026-03-17", MaxSlots: 20})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotAfter != "2026-03-17" {
		t.Errorf("expected afterDate forwarded as '2026-03-17', got %q", gotAfter)
	}
	for _, s := range slots {
		if s.Date != "2026-03-18" {
			t.Errorf("expected only date 2026-03-18, got %q", s.Date)
		}
	}
	if len(slots) != 2 {
		t.Errorf("expected 2 slots, got %d", len(slots))
	}
}

func TestGetAvailableSlots_MaxSlotsLimit(t *testing.T) {
	scheduleRepo := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			return dayRows("doc1", "Dr. Test", "2026-03-16", 1, 30, 8*60, 12*60), nil // 8 slots
		},
	}
	svc := NewSlotService(&mockProcedureRepo{}, scheduleRepo)
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "890271", MaxSlots: 3})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(slots) != 3 {
		t.Errorf("expected MaxSlots=3 to limit to 3, got %d", len(slots))
	}
}

func TestGetAvailableSlots_ContrastedSkipsSaturday(t *testing.T) {
	scheduleRepo := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			var rows []domain.AvailableSlotRow
			rows = append(rows, dayRows("doc1", "Dr. Test", "2026-03-20", 1, 60, 8*60, 10*60)...) // Friday
			rows = append(rows, dayRows("doc1", "Dr. Test", "2026-03-21", 1, 60, 8*60, 10*60)...) // Saturday
			return rows, nil
		},
	}
	svc := NewSlotService(&mockProcedureRepo{}, scheduleRepo)
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "890271", IsContrasted: true, MaxSlots: 20})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, s := range slots {
		if s.Date == "2026-03-21" {
			t.Error("contrasted should skip Saturday slots")
		}
	}
	if len(slots) != 2 {
		t.Errorf("expected 2 slots (Friday only), got %d", len(slots))
	}
}

func TestGetAvailableSlots_ContrastedTimeWindow(t *testing.T) {
	// Contrasted: only 7AM–5PM. Provide slots at 06:00 and 18:00 (excluded) plus 09:00 (kept).
	scheduleRepo := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			return []domain.AvailableSlotRow{
				slotRow("doc1", "Dr. Test", "S-doc1", "2026-03-20", "06:00", 1, 60),
				slotRow("doc1", "Dr. Test", "S-doc1", "2026-03-20", "09:00", 1, 60),
				slotRow("doc1", "Dr. Test", "S-doc1", "2026-03-20", "18:00", 1, 60),
			}, nil
		},
	}
	svc := NewSlotService(&mockProcedureRepo{}, scheduleRepo)
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "890271", IsContrasted: true, MaxSlots: 20})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(slots) != 1 || slots[0].TimeSlot != "202603200900" {
		t.Errorf("expected only 09:00 slot within 7AM-5PM, got %+v", slots)
	}
}

func TestGetAvailableSlots_ConsecutiveSpaces(t *testing.T) {
	// 08:00–10:00, 30-min slots, but 09:00 missing (booked). Need 2 consecutive:
	// valid starts: 08:00 (08:00+08:30). 08:30 fails (needs 09:00). 09:30 fails (needs 10:00).
	scheduleRepo := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			return []domain.AvailableSlotRow{
				slotRow("doc1", "Dr. Test", "S-doc1", "2026-03-16", "08:00", 1, 30),
				slotRow("doc1", "Dr. Test", "S-doc1", "2026-03-16", "08:30", 1, 30),
				slotRow("doc1", "Dr. Test", "S-doc1", "2026-03-16", "09:30", 1, 30),
			}, nil
		},
	}
	svc := NewSlotService(&mockProcedureRepo{}, scheduleRepo)
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "890271", Espacios: 2, MaxSlots: 20})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(slots) != 1 || slots[0].TimeSlot != "202603160800" {
		t.Errorf("expected only 08:00 valid for 2 consecutive spaces, got %+v", slots)
	}
}

// TestGetAvailableSlots_ContrastWindowConsecutive verifica el fix N1: en un bloque
// consecutivo contrastado, NINGÚN slot del bloque puede caer fuera de la ventana 7–17h,
// no solo el inicial. Slots de 30 min, Espacios=2, contraste:
//   - inicio 16:00 → 2º slot 16:30 (<17:00) → VÁLIDO
//   - inicio 16:30 → 2º slot 17:00 (>=17:00) → INVÁLIDO (antes del fix se aceptaba)
//   - inicio 17:00 → el slot inicial ya cae fuera de ventana → INVÁLIDO
func TestGetAvailableSlots_ContrastWindowConsecutive(t *testing.T) {
	scheduleRepo := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			return []domain.AvailableSlotRow{
				slotRow("doc1", "Dr. Test", "S-doc1", "2026-03-16", "16:00", 1, 30),
				slotRow("doc1", "Dr. Test", "S-doc1", "2026-03-16", "16:30", 1, 30),
				slotRow("doc1", "Dr. Test", "S-doc1", "2026-03-16", "17:00", 1, 30),
			}, nil
		},
	}
	svc := NewSlotService(&mockProcedureRepo{}, scheduleRepo)
	// CUPS 890271 no tiene ventana propia → aísla la ventana de contraste.
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{
		CupsCode: "890271", Espacios: 2, IsContrasted: true, MaxSlots: 20,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(slots) != 1 || slots[0].TimeSlot != "202603161600" {
		t.Errorf("esperaba solo 16:00 (bloque dentro de 7-17h), got %+v", slots)
	}
}

// TestGetAvailableSlots_CupWindowConsecutive verifica el fix N9: la ventana específica de
// CUPS (879420 TAC → 10–15h) también se aplica a cada slot del bloque consecutivo.
// Slots de 30 min, Espacios=2:
//   - inicio 14:00 → 2º slot 14:30 (<15:00) → VÁLIDO
//   - inicio 14:30 → 2º slot 15:00 (>=15:00) → INVÁLIDO (antes del fix se aceptaba)
//   - inicio 15:00 → slot inicial fuera de ventana → INVÁLIDO
func TestGetAvailableSlots_CupWindowConsecutive(t *testing.T) {
	scheduleRepo := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			return []domain.AvailableSlotRow{
				slotRow("doc1", "Dr. Test", "S-doc1", "2026-03-16", "14:00", 1, 30),
				slotRow("doc1", "Dr. Test", "S-doc1", "2026-03-16", "14:30", 1, 30),
				slotRow("doc1", "Dr. Test", "S-doc1", "2026-03-16", "15:00", 1, 30),
			}, nil
		},
	}
	// El asunto debe resolver para que el flujo siga; TAC 879420 usa la ventana 10-15h.
	procRepo := &mockProcedureRepo{findSubjectTypeForCupsFn: func(_ context.Context, _ string) (int, error) { return 3, nil }}
	svc := NewSlotService(procRepo, scheduleRepo)
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{
		CupsCode: "879420", Espacios: 2, MaxSlots: 20,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(slots) != 1 || slots[0].TimeSlot != "202603161400" {
		t.Errorf("esperaba solo 14:00 (bloque dentro de 10-15h), got %+v", slots)
	}
}

// tacRepo/rnmRepo fijan el asunto (3=TAC, 4=RNM) para aislar la franja de contraste por modalidad.
func tacRepo() *mockProcedureRepo {
	return &mockProcedureRepo{findSubjectTypeForCupsFn: func(_ context.Context, _ string) (int, error) { return 3, nil }}
}

func rnmRepo() *mockProcedureRepo {
	return &mockProcedureRepo{findSubjectTypeForCupsFn: func(_ context.Context, _ string) (int, error) { return 4, nil }}
}

// TestGetAvailableSlots_ContrastTACAfternoonEnds15 verifica el ajuste de la clínica: la cita
// contrastada TAC de la tarde debe TERMINAR a más tardar 15:00. Slot único
// de 30 min: 14:30 termina 15:00 → VÁLIDO; 15:00 termina 15:30 → INVÁLIDO.
func TestGetAvailableSlots_ContrastTACAfternoonEnds15(t *testing.T) {
	scheduleRepo := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			return []domain.AvailableSlotRow{
				slotRow("doc1", "Dr. TAC", "S-doc1", "2026-03-16", "14:30", 1, 30),
				slotRow("doc1", "Dr. TAC", "S-doc1", "2026-03-16", "15:00", 1, 30),
			}, nil
		},
	}
	svc := NewSlotService(tacRepo(), scheduleRepo)
	// 879301 (TAC tórax) NO es abdomen ni tiene ventana de prep → aísla la franja de contraste.
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "879301", IsContrasted: true, MaxSlots: 20})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(slots) != 1 || slots[0].TimeSlot != "202603161430" {
		t.Errorf("esperaba solo 14:30 (termina 15:00), got %+v", slots)
	}
}

// TestGetAvailableSlots_ContrastTACAfternoonCountsDuration verifica que el tope 15:00 considera
// duración×cantidad de slots: con Espacios=2 (bloque de 60 min), el último inicio válido es 14:00
// (termina 15:00). 14:30 terminaría 15:30 → INVÁLIDO.
func TestGetAvailableSlots_ContrastTACAfternoonCountsDuration(t *testing.T) {
	scheduleRepo := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			return []domain.AvailableSlotRow{
				slotRow("doc1", "Dr. TAC", "S-doc1", "2026-03-16", "14:00", 1, 30),
				slotRow("doc1", "Dr. TAC", "S-doc1", "2026-03-16", "14:30", 1, 30),
				slotRow("doc1", "Dr. TAC", "S-doc1", "2026-03-16", "15:00", 1, 30),
			}, nil
		},
	}
	svc := NewSlotService(tacRepo(), scheduleRepo)
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "879301", IsContrasted: true, Espacios: 2, MaxSlots: 20})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(slots) != 1 || slots[0].TimeSlot != "202603161400" {
		t.Errorf("esperaba solo 14:00 (bloque de 60 min termina ≤15:00), got %+v", slots)
	}
}

// TestGetAvailableSlots_ContrastTACMorningEnds13 verifica la mañana fin-basada: la cita debe terminar
// ≤13:00 (almuerzo). 12:30 termina 13:00 → VÁLIDO; 13:00 caería en el almuerzo → INVÁLIDO.
func TestGetAvailableSlots_ContrastTACMorningEnds13(t *testing.T) {
	scheduleRepo := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			return []domain.AvailableSlotRow{
				slotRow("doc1", "Dr. TAC", "S-doc1", "2026-03-16", "12:30", 1, 30),
				slotRow("doc1", "Dr. TAC", "S-doc1", "2026-03-16", "13:00", 1, 30),
			}, nil
		},
	}
	svc := NewSlotService(tacRepo(), scheduleRepo)
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "879301", IsContrasted: true, MaxSlots: 20})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(slots) != 1 || slots[0].TimeSlot != "202603161230" {
		t.Errorf("esperaba solo 12:30 (termina 13:00), got %+v", slots)
	}
}

// TestGetAvailableSlots_ContrastTACAbdomenNotBefore10 verifica que el abdomen contrastado no se
// ofrece antes de las 10:00 (regla preservada). 879410 es abdomen: 09:30 → INVÁLIDO; 10:00 → VÁLIDO.
func TestGetAvailableSlots_ContrastTACAbdomenNotBefore10(t *testing.T) {
	scheduleRepo := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			return []domain.AvailableSlotRow{
				slotRow("doc1", "Dr. TAC", "S-doc1", "2026-03-16", "09:30", 1, 30),
				slotRow("doc1", "Dr. TAC", "S-doc1", "2026-03-16", "10:00", 1, 30),
			}, nil
		},
	}
	svc := NewSlotService(tacRepo(), scheduleRepo)
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "879410", IsContrasted: true, MaxSlots: 20})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(slots) != 1 || slots[0].TimeSlot != "202603161000" {
		t.Errorf("esperaba solo 10:00 (abdomen no antes de 10:00), got %+v", slots)
	}
}

// TestGetAvailableSlots_ContrastRNMAfternoonEndCounts verifica que RNM también es fin-basado (tope
// 16:20 sin cambiar su valor). Grid 20 min, Espacios=2 (bloque 40 min): 15:40 termina 16:20 → VÁLIDO;
// 16:00 terminaría 16:40 → INVÁLIDO (antes se ofrecía porque el inicio 16:00 < 16:20).
func TestGetAvailableSlots_ContrastRNMAfternoonEndCounts(t *testing.T) {
	scheduleRepo := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			return []domain.AvailableSlotRow{
				slotRow("doc1", "Dr. RNM", "S-doc1", "2026-03-16", "15:40", 1, 20),
				slotRow("doc1", "Dr. RNM", "S-doc1", "2026-03-16", "16:00", 1, 20),
				slotRow("doc1", "Dr. RNM", "S-doc1", "2026-03-16", "16:20", 1, 20),
			}, nil
		},
	}
	svc := NewSlotService(rnmRepo(), scheduleRepo)
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "883210", IsContrasted: true, Espacios: 2, MaxSlots: 20})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(slots) != 1 || slots[0].TimeSlot != "202603161540" {
		t.Errorf("esperaba solo 15:40 (bloque de 40 min termina ≤16:20), got %+v", slots)
	}
}

// TestGetAvailableSlots_PreferredDoctorAgeRestricted verifica el fix N8: si el médico
// preferido está descalificado por edad, NO debe activar el filtro "solo preferido" (que
// dejaría 0 slots); deben devolverse los slots de los demás médicos elegibles.
func TestGetAvailableSlots_PreferredDoctorAgeRestricted(t *testing.T) {
	scheduleRepo := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			var rows []domain.AvailableSlotRow
			rows = append(rows, dayRows("7178922", "Dr. Restringido", "2026-03-16", 1, 60, 8*60, 10*60)...) // min 18 años
			rows = append(rows, dayRows("99999", "Dr. Libre", "2026-03-16", 2, 60, 8*60, 10*60)...)
			return rows, nil
		},
	}
	svc := NewSlotService(&mockProcedureRepo{}, scheduleRepo)
	// Paciente de 10 años con el preferido = médico restringido por edad.
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{
		CupsCode: "890271", PatientAge: 10, PreferredDoctor: "7178922", MaxSlots: 20,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(slots) == 0 {
		t.Fatal("esperaba slots del médico libre; el preferido restringido por edad no debe vaciar el resultado")
	}
	for _, s := range slots {
		if s.DoctorDoc == "7178922" {
			t.Errorf("no debería haber slots del médico restringido por edad: %+v", s)
		}
	}
}

// TestGetAvailableSlots_ConsecutiveRealInterval prueba el fix del intervalo real (bug B):
// los slots están a 20 min, pero DurationMin viene en 30 (el default falso de SIESA, pm.intervalo
// NULL). La verificación de consecutivos debe usar el intervalo DERIVADO (20) de los gaps, no 30.
// Espacios=2: 08:00 (necesita 08:20) y 08:20 (necesita 08:40) son válidos; 08:40 no (no hay 09:00).
func TestGetAvailableSlots_ConsecutiveRealInterval(t *testing.T) {
	scheduleRepo := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			return []domain.AvailableSlotRow{
				slotRow("doc1", "Dr. Test", "S-doc1", "2026-03-16", "08:00", 1, 30), // DurationMin=30 (falso)
				slotRow("doc1", "Dr. Test", "S-doc1", "2026-03-16", "08:20", 1, 30),
				slotRow("doc1", "Dr. Test", "S-doc1", "2026-03-16", "08:40", 1, 30),
			}, nil
		},
	}
	svc := NewSlotService(&mockProcedureRepo{}, scheduleRepo)
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "890271", Espacios: 2, MaxSlots: 20})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(slots) != 2 {
		t.Fatalf("esperaba 2 starts válidos (08:00, 08:20) con intervalo real 20min, got %d: %+v", len(slots), slots)
	}
	if slots[0].TimeSlot != "202603160800" || slots[1].TimeSlot != "202603160820" {
		t.Errorf("starts inesperados: %+v", slots)
	}
	// La duración reportada debe ser el intervalo real derivado (20), no 30.
	if slots[0].Duration != 20 {
		t.Errorf("esperaba Duration=20 (intervalo real), got %d", slots[0].Duration)
	}
}

// TestGetAvailableSlots_GridIntervalGCD prueba el fix C: el intervalo (grilla) se deriva con
// el MCD de los gaps entre libres, no el menor gap. Libres a 08:00, 08:20, 08:50 (gaps 20 y 30):
// un gap de 30 prueba que la grilla ≤ 10 (30 no es múltiplo de 20), así que MCD(20,30)=10. Con
// grilla=10 NINGÚN par de libres es físicamente adyacente, por lo que con Espacios=2 no debe
// ofrecerse ningún inicio (el claim de repo.Create reclama filas contiguas y los rechazaría).
// Con el viejo min-gap=20 se habría ofrecido 08:00 (08:20 libre) → oferta falsa.
func TestGetAvailableSlots_GridIntervalGCD(t *testing.T) {
	rows := func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
		return []domain.AvailableSlotRow{
			slotRow("doc1", "Dr. Test", "S-doc1", "2026-03-16", "08:00", 1, 30),
			slotRow("doc1", "Dr. Test", "S-doc1", "2026-03-16", "08:20", 1, 30),
			slotRow("doc1", "Dr. Test", "S-doc1", "2026-03-16", "08:50", 1, 30),
		}, nil
	}
	svc := NewSlotService(&mockProcedureRepo{}, &mockScheduleRepo{findAvailableSlotsFn: rows})

	// Espacios=1: los 3 slots son válidos como cita simple.
	single, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "890271", Espacios: 1, MaxSlots: 20})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(single) != 3 {
		t.Fatalf("Espacios=1: esperaba 3 slots, got %d", len(single))
	}
	if single[0].Duration != 10 {
		t.Errorf("esperaba grilla derivada=10 (MCD de 20 y 30), got %d", single[0].Duration)
	}

	// Espacios=2: ningún par contiguo a grilla 10 → 0 inicios válidos.
	multi, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "890271", Espacios: 2, MaxSlots: 20})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(multi) != 0 {
		t.Fatalf("Espacios=2: esperaba 0 inicios (grilla 10, sin pares adyacentes), got %d: %+v", len(multi), multi)
	}
}

func TestGCD(t *testing.T) {
	cases := []struct{ a, b, want int }{
		{0, 20, 20}, {20, 30, 10}, {20, 0, 20}, {12, 8, 4}, {10, 10, 10}, {0, 0, 0},
	}
	for _, c := range cases {
		if got := gcd(c.a, c.b); got != c.want {
			t.Errorf("gcd(%d,%d)=%d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestGetAvailableSlots_FindSlotsError(t *testing.T) {
	scheduleRepo := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			return nil, fmt.Errorf("database connection failed")
		},
	}
	svc := NewSlotService(&mockProcedureRepo{}, scheduleRepo)
	_, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "890271"})
	if err == nil {
		t.Error("expected error to be propagated from FindAvailableSlots")
	}
}

func TestIsAbdomenTAC(t *testing.T) {
	for _, c := range []struct {
		code string
		want bool
	}{
		{"879410", true},
		{"879420", true},
		{"879411", true},
		{"879420-1", true}, // con sufijo → código base
		{"879460", false},  // pelvis: NO abdomen (confirmado)
		{"879421", false},  // cadera: NO
		{"879111", false},  // TAC cráneo
		{"883401", false},  // RNM abdomen (no TAC)
	} {
		if got := isAbdomenTAC(c.code); got != c.want {
			t.Errorf("isAbdomenTAC(%q)=%v, quiero %v", c.code, got, c.want)
		}
	}
}

func TestGroupCupTimeRestriction(t *testing.T) {
	cases := []struct {
		name             string
		cups             []string
		wantMin, wantMax int
		wantOK           bool
	}{
		{"sin ventana", []string{"879301", "879410"}, 0, 0, false},  // ninguno tiene prep-window
		{"solo 879420", []string{"879301", "879420"}, 10, 15, true}, // abdomen total impone 10-15
		{"879420 solo", []string{"879420"}, 10, 15, true},           // CUP único con ventana
		{"cup único sin ventana", []string{"890271"}, 0, 0, false},  // consulta, sin restricción
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mn, mx, ok := groupCupTimeRestriction(c.cups)
			if ok != c.wantOK || (ok && (mn != c.wantMin || mx != c.wantMax)) {
				t.Errorf("groupCupTimeRestriction(%v) = (%d,%d,%v), quiero (%d,%d,%v)",
					c.cups, mn, mx, ok, c.wantMin, c.wantMax, c.wantOK)
			}
		})
	}
}

// TestGetAvailableSlots_GroupAbdomenContrastWindow reproduce el bug de la conversación e6b001e2:
// un grupo TAC tórax (879301) + abdomen y pelvis (879420), ambos contrastados, se agendó a las
// 07:40 — inválido para la componente abdomen (contraste ≥10:00). Con GroupCups, el flag abdomen
// aplica a TODO el bloque: los slots <10:00 se descartan aunque el ancla sea el tórax.
func TestGetAvailableSlots_GroupAbdomenContrastWindow(t *testing.T) {
	sched := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			return []domain.AvailableSlotRow{
				slotRow("doc1", "Dr. Lopera", "S-doc1", "2026-07-09", "07:40", 1, 20), // válido tórax, NO abdomen
				slotRow("doc1", "Dr. Lopera", "S-doc1", "2026-07-09", "10:00", 1, 20), // válido para ambos
			}, nil
		},
	}
	proc := &mockProcedureRepo{findSubjectTypeForCupsFn: func(_ context.Context, _ string) (int, error) { return 3, nil }}
	svc := NewSlotService(proc, sched)
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{
		CupsCode:     "879301", // ancla = tórax (ventana permisiva ≥07:40)
		GroupCups:    []string{"879301", "879420"},
		IsContrasted: true,
		MaxSlots:     20,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(slots) != 1 || slots[0].TimeSlot != "202607091000" {
		t.Errorf("esperaba solo 10:00 (07:40 inválido por abdomen contrastado), got %+v", slots)
	}
}

// TestGetAvailableSlots_GroupDoctorIntersection: el médico ofrecido debe poder hacer TODOS los CUPS
// del grupo. doc 5 hace tórax pero no abdomen → debe excluirse; solo doc 9 (hace ambos) sobrevive.
func TestGetAvailableSlots_GroupDoctorIntersection(t *testing.T) {
	proc := &mockProcedureRepo{
		findSubjectTypeForCupsFn: func(_ context.Context, _ string) (int, error) { return 3, nil },
		findMedicosForCupsFn: func(_ context.Context, code string) ([]int, error) {
			switch code {
			case "879301": // tórax → doc 5 y 9
				return []int{5, 9}, nil
			case "879420": // abdomen → solo doc 9
				return []int{9}, nil
			}
			return nil, nil
		},
	}
	var gotDoctors []int
	sched := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, allowed []int) ([]domain.AvailableSlotRow, error) {
			gotDoctors = allowed
			return nil, nil
		},
	}
	_, _ = NewSlotService(proc, sched).GetAvailableSlots(context.Background(), SlotQuery{
		CupsCode:  "879301",
		GroupCups: []string{"879301", "879420"},
	})
	if len(gotDoctors) != 1 || gotDoctors[0] != 9 {
		t.Errorf("esperaba intersección [9] (único que hace ambos), got %v", gotDoctors)
	}
}

// TestGetAvailableSlots_GroupUnmappedSiblingDoesNotZero: un CUP sin médicos (p.ej. NC 891509
// sintético) NO debe vaciar la intersección; se conserva el set del CUP que sí tiene médicos.
func TestGetAvailableSlots_GroupUnmappedSiblingDoesNotZero(t *testing.T) {
	proc := &mockProcedureRepo{
		findSubjectTypeForCupsFn: func(_ context.Context, _ string) (int, error) { return 15, nil },
		findMedicosForCupsFn: func(_ context.Context, code string) ([]int, error) {
			if code == "930810" { // EMG → fisiatras
				return []int{19, 22}, nil
			}
			return nil, nil // 891509 sin mapeo (sintético)
		},
	}
	var gotDoctors []int
	sched := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, allowed []int) ([]domain.AvailableSlotRow, error) {
			gotDoctors = allowed
			return nil, nil
		},
	}
	_, _ = NewSlotService(proc, sched).GetAvailableSlots(context.Background(), SlotQuery{
		CupsCode:  "930810",
		GroupCups: []string{"930810", "891509"},
	})
	if len(gotDoctors) != 2 || gotDoctors[0] != 19 || gotDoctors[1] != 22 {
		t.Errorf("esperaba [19 22] (el CUP sin mapeo no restringe), got %v", gotDoctors)
	}
}

// TestGetAvailableSlots_GroupDisjointDoctorsStrict: si NINGÚN médico hace todos los CUPS del grupo
// (sets disjuntos), la intersección queda vacía → corte estricto, 0 slots (sin consultar agenda).
func TestGetAvailableSlots_GroupDisjointDoctorsStrict(t *testing.T) {
	proc := &mockProcedureRepo{
		findSubjectTypeForCupsFn: func(_ context.Context, _ string) (int, error) { return 3, nil },
		findMedicosForCupsFn: func(_ context.Context, code string) ([]int, error) {
			if code == "879301" {
				return []int{5}, nil
			}
			return []int{9}, nil // abdomen: doc distinto
		},
	}
	called := false
	sched := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			called = true
			return []domain.AvailableSlotRow{{}}, nil
		},
	}
	slots, err := NewSlotService(proc, sched).GetAvailableSlots(context.Background(), SlotQuery{
		CupsCode:  "879301",
		GroupCups: []string{"879301", "879420"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(slots) != 0 {
		t.Errorf("sets disjuntos → esperaba 0 slots, got %d", len(slots))
	}
	if called {
		t.Error("no debía consultar la agenda si ningún médico hace todos los CUPS (corte temprano)")
	}
}

func TestContrastWindowAllows(t *testing.T) {
	hm := func(h, m int) int { return h*60 + m }
	// Topes SUPERIORES fin-basados: la cita [inicio, inicio+dur) debe TERMINAR dentro de la franja.
	for _, c := range []struct {
		name    string
		subject int
		abdomen bool
		start   int
		dur     int
		want    bool
	}{
		// TAC no-abdomen: mañana inicio≥07:40 y fin≤13:00; tarde inicio≥14:00 y fin≤15:00.
		{"TAC 07:20 antes", 3, false, hm(7, 20), 30, false},
		{"TAC 07:40 ok", 3, false, hm(7, 40), 30, true},
		{"TAC 12:30 termina 13:00 ok", 3, false, hm(12, 30), 30, true},
		{"TAC 12:31 cruza almuerzo", 3, false, hm(12, 31), 30, false},
		{"TAC 13:00 almuerzo", 3, false, hm(13, 0), 30, false},
		{"TAC 14:00 ok", 3, false, hm(14, 0), 30, true},
		{"TAC 14:30 termina 15:00 ok", 3, false, hm(14, 30), 30, true},
		{"TAC 15:00 pasa de 15:00", 3, false, hm(15, 0), 30, false},
		{"TAC 15:30 pasa de 15:00", 3, false, hm(15, 30), 30, false},
		// TAC abdomen: no antes de 10:00 (mismo tope tarde 15:00).
		{"TAC abd 07:40 no", 3, true, hm(7, 40), 30, false},
		{"TAC abd 09:59 no", 3, true, hm(9, 59), 30, false},
		{"TAC abd 10:00 ok", 3, true, hm(10, 0), 30, true},
		{"TAC abd 14:00 ok", 3, true, hm(14, 0), 30, true},
		{"TAC abd 14:30 termina 15:00 ok", 3, true, hm(14, 30), 30, true},
		{"TAC abd 15:00 pasa de 15:00", 3, true, hm(15, 0), 30, false},
		// TAC duración: bloque de 60 min → último inicio válido 14:00 (termina 15:00).
		{"TAC tarde 60min 14:00 ok", 3, false, hm(14, 0), 60, true},
		{"TAC tarde 60min 14:01 no", 3, false, hm(14, 1), 60, false},
		// RNM: mañana inicio≥07:40 y fin≤12:00; tarde inicio≥14:00 y fin≤16:20.
		{"RNM 07:40 ok", 4, false, hm(7, 40), 20, true},
		{"RNM 11:40 termina 12:00 ok", 4, false, hm(11, 40), 20, true},
		{"RNM 11:41 pasa de 12:00", 4, false, hm(11, 41), 20, false},
		{"RNM 12:00 mediodia", 4, false, hm(12, 0), 20, false},
		{"RNM 14:00 ok", 4, false, hm(14, 0), 20, true},
		{"RNM 16:00 termina 16:20 ok", 4, false, hm(16, 0), 20, true},
		{"RNM 16:01 pasa de 16:20", 4, false, hm(16, 1), 20, false},
		{"RNM 16:20 corte", 4, false, hm(16, 20), 20, false},
		// Otras (RX): regla amplia inicio≥07:00 y fin≤17:00.
		{"RX 06:59 no", 2, false, hm(6, 59), 30, false},
		{"RX 07:00 ok", 2, false, hm(7, 0), 30, true},
		{"RX 16:30 termina 17:00 ok", 2, false, hm(16, 30), 30, true},
		{"RX 16:31 pasa de 17:00", 2, false, hm(16, 31), 30, false},
	} {
		if got := contrastWindowAllows(c.subject, c.abdomen, c.start, c.dur); got != c.want {
			t.Errorf("%s: contrastWindowAllows(%d,%v,%d,%d)=%v, quiero %v", c.name, c.subject, c.abdomen, c.start, c.dur, got, c.want)
		}
	}
}

// --- Estudios especiales (EEG, sueño, video): casilla, franja y festivos ---

// eegProcRepo es un catálogo cuya fila BASE de cada código tiene la casilla agenda_bot indicada.
func eegProcRepo(botSchedules bool) *mockProcedureRepo {
	return &mockProcedureRepo{
		findByCodeFn: func(_ context.Context, code string) (*domain.Procedure, error) {
			return &domain.Procedure{Code: code, IsActive: true, BotSchedules: botSchedules}, nil
		},
	}
}

func TestCupTimeRestriction_EEG(t *testing.T) {
	for _, code := range []string{"891402", "891401-1", "891402PED"} {
		mn, mx, ok := cupTimeRestriction(code)
		if mn != 8 || mx != 17 || !ok {
			t.Errorf("cupTimeRestriction(%q) = (%d, %d, %v), want (8, 17, true)", code, mn, mx, ok)
		}
	}
	// La ventana de TAC abdomen sigue igual.
	if mn, mx, ok := cupTimeRestriction("879420-1"); mn != 10 || mx != 15 || !ok {
		t.Errorf("cupTimeRestriction(879420-1) = (%d, %d, %v), want (10, 15, true)", mn, mx, ok)
	}
}

func TestGetAvailableSlots_SpecialNotBookable_NoSlots(t *testing.T) {
	sched := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			return dayRows("12345", "Dr. Sueño", "2026-03-16", 1, 30, 8*60, 12*60), nil
		},
	}
	withHolidays := func() config.BusinessHours {
		return config.DefaultBusinessHours().WithHolidays(map[string]bool{"2026-03-23": true})
	}

	// Sueño con la casilla apagada.
	svc := NewSlotService(eegProcRepo(false), sched)
	svc.SetHolidaySource(withHolidays)
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "891704", MaxSlots: 10})
	if err != nil || len(slots) != 0 {
		t.Fatalf("891704: got %d slots, err=%v; want 0, nil", len(slots), err)
	}

	// EEG con la casilla apagada.
	svc = NewSlotService(eegProcRepo(false), sched)
	svc.SetHolidaySource(withHolidays)
	slots, err = svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "891402", MaxSlots: 10})
	if err != nil || len(slots) != 0 {
		t.Fatalf("891402 casilla apagada: got %d slots, err=%v; want 0, nil", len(slots), err)
	}

	// Un especial en el grupo (no el ancla) también corta.
	slots, err = svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "890274", GroupCups: []string{"890274", "891402"}, MaxSlots: 10})
	if err != nil || len(slots) != 0 {
		t.Fatalf("grupo con 891402 apagado: got %d slots, err=%v; want 0, nil", len(slots), err)
	}
}

func TestGetAvailableSlots_EEG_ExcludesOutsideWindowAndHolidays(t *testing.T) {
	// 2026-03-16 es lunes; 2026-03-23 es festivo (San José).
	sched := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			var rows []domain.AvailableSlotRow
			for _, hhmm := range []string{"05:30", "07:40", "08:00", "16:50", "17:00"} {
				rows = append(rows, slotRow("12345", "Dr. EEG", "S-12345", "2026-03-16", hhmm, 1, 10))
			}
			rows = append(rows, slotRow("12345", "Dr. EEG", "S-12345", "2026-03-23", "08:00", 1, 10))
			return rows, nil
		},
	}
	svc := NewSlotService(eegProcRepo(true), sched)
	svc.SetHolidaySource(func() config.BusinessHours {
		return config.DefaultBusinessHours().WithHolidays(map[string]bool{"2026-03-23": true})
	})
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "891402", MaxSlots: 10})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var got []string
	for _, s := range slots {
		got = append(got, s.TimeSlot)
	}
	want := []string{"202603160800", "202603161650"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("slots = %v, want %v", got, want)
	}
}

func TestGetAvailableSlots_EEG_NoHolidayList_NoSlots(t *testing.T) {
	sched := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			return dayRows("12345", "Dr. EEG", "2026-03-16", 1, 30, 8*60, 12*60), nil
		},
	}

	// Sin fuente de festivos.
	svc := NewSlotService(eegProcRepo(true), sched)
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "891402", MaxSlots: 10})
	if err != nil || len(slots) != 0 {
		t.Fatalf("sin fuente: got %d slots, err=%v; want 0, nil", len(slots), err)
	}
	// Un procedimiento normal no cambia sin fuente.
	slots, err = svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "890274", MaxSlots: 10})
	if err != nil || len(slots) != 8 {
		t.Fatalf("normal sin fuente: got %d slots, err=%v; want 8", len(slots), err)
	}

	// Fuente sin festivos cargados.
	svc.SetHolidaySource(config.DefaultBusinessHours)
	slots, err = svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "891402", MaxSlots: 10})
	if err != nil || len(slots) != 0 {
		t.Fatalf("fuente sin festivos: got %d slots, err=%v; want 0, nil", len(slots), err)
	}
	slots, err = svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "890274", MaxSlots: 10})
	if err != nil || len(slots) != 8 {
		t.Fatalf("normal con fuente sin festivos: got %d slots, err=%v; want 8", len(slots), err)
	}

	// La fuente se lee en cada búsqueda: al cargar festivos aparecen los cupos.
	svc.SetHolidaySource(func() config.BusinessHours {
		return config.DefaultBusinessHours().WithHolidays(map[string]bool{"2026-03-23": true})
	})
	slots, err = svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "891402", MaxSlots: 10})
	if err != nil || len(slots) != 8 {
		t.Fatalf("con festivos: got %d slots, err=%v; want 8", len(slots), err)
	}
}

// El Warn de «sin festivos» sale como máximo una vez por hora.
func TestSlotService_NoHolidaysWarnThrottle(t *testing.T) {
	svc := NewSlotService(&mockProcedureRepo{}, &mockScheduleRepo{})
	t0 := time.Date(2026, 3, 16, 8, 0, 0, 0, time.UTC)
	if !svc.shouldWarnNoHolidays(t0) {
		t.Fatal("primer aviso: want true")
	}
	if svc.shouldWarnNoHolidays(t0.Add(59 * time.Minute)) {
		t.Fatal("a los 59 min: want false")
	}
	if !svc.shouldWarnNoHolidays(t0.Add(time.Hour)) {
		t.Fatal("a la hora: want true")
	}
}

// Un EEG con sufijo o letras busca con la fila BASE: su asunto y sus médicos (la fila -1 se ignora,
// y 891402PED, que no está en el catálogo, no se queda sin asunto).
func TestGetAvailableSlots_EEG_UsesBaseRowForSubjectAndDoctors(t *testing.T) {
	repo := eegProcRepo(true)
	repo.findSubjectTypeForCupsFn = func(_ context.Context, code string) (int, error) {
		switch code {
		case "891402":
			return 14, nil
		case "891402-1":
			return 99, nil
		}
		return 0, nil
	}
	repo.findMedicosForCupsFn = func(_ context.Context, code string) ([]int, error) {
		switch code {
		case "891402":
			return []int{24}, nil
		case "891402-1":
			return []int{25}, nil
		}
		return nil, nil
	}
	for _, code := range []string{"891402-1", "891402PED"} {
		t.Run(code, func(t *testing.T) {
			var gotSubject int
			var gotDoctors []int
			sched := &mockScheduleRepo{
				findAvailableSlotsFn: func(_ context.Context, subject int, _ string, doctors []int) ([]domain.AvailableSlotRow, error) {
					gotSubject, gotDoctors = subject, doctors
					return dayRows("12345", "Dr. EEG", "2026-03-16", 1, 30, 8*60, 12*60), nil
				},
			}
			svc := NewSlotService(repo, sched)
			svc.SetHolidaySource(func() config.BusinessHours {
				return config.DefaultBusinessHours().WithHolidays(map[string]bool{"2026-03-23": true})
			})
			slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: code, GroupCups: []string{code}, MaxSlots: 10})
			if err != nil || len(slots) == 0 {
				t.Fatalf("got %d slots, err=%v", len(slots), err)
			}
			if gotSubject != 14 || fmt.Sprint(gotDoctors) != "[24]" {
				t.Fatalf("asunto=%d médicos=%v; want 14 [24]", gotSubject, gotDoctors)
			}
		})
	}
}

// Defensa: un especial nunca pasa a la agenda de SOPORTE SEDACIÓN (asunto 17); con sedación, cero cupos.
func TestGetAvailableSlots_EEGWithSedation_NoSlots(t *testing.T) {
	called := false
	sched := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			called = true
			return dayRows("12345", "Dr. EEG", "2026-03-16", 1, 30, 8*60, 12*60), nil
		},
	}
	svc := NewSlotService(eegProcRepo(true), sched)
	svc.SetHolidaySource(func() config.BusinessHours {
		return config.DefaultBusinessHours().WithHolidays(map[string]bool{"2026-03-23": true})
	})
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "891402", IsSedated: true, MaxSlots: 10})
	if err != nil || len(slots) != 0 || called {
		t.Fatalf("got %d slots, err=%v, buscó=%v; want 0, nil, false", len(slots), err, called)
	}
}

// Sin quien cuente los equipos ocupados no se ofrece ningún cupo de video, aunque la casilla esté marcada.
func TestSlots_VideoWithoutCapacitySource(t *testing.T) {
	sched := &mockScheduleRepo{
		findAvailableSlotsFn: func(_ context.Context, _ int, _ string, _ []int) ([]domain.AvailableSlotRow, error) {
			return dayRows("12345", "Dr. Video", daysFromToday(2), 1, 5, 5*60+30, 6*60), nil
		},
	}
	svc := NewSlotService(eegProcRepo(true), sched)
	svc.SetHolidaySource(func() config.BusinessHours {
		return config.DefaultBusinessHours().WithHolidays(map[string]bool{"2026-03-23": true})
	})
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "891901-12", MaxSlots: 10})
	if err != nil || len(slots) != 0 {
		t.Fatalf("got %d cupos, err=%v; want 0, nil", len(slots), err)
	}
}

// --- Videotelemetría: cupos de madrugada con equipos libres ---

// fakeVideoBookings es la lectura de los videos agendados; anota los rangos que se le piden.
type fakeVideoBookings struct {
	bookings []domain.VideoBooking
	err      error
	ranges   [][2]string
}

func (f *fakeVideoBookings) FindVideoBookings(_ context.Context, from, to time.Time) ([]domain.VideoBooking, error) {
	f.ranges = append(f.ranges, [2]string{from.Format("2006-01-02"), to.Format("2006-01-02")})
	return f.bookings, f.err
}

// daysFromToday es la fecha civil de dentro de n días.
func daysFromToday(n int) string { return time.Now().AddDate(0, 0, n).Format("2006-01-02") }

// videosOn son n videos de 12 horas que empiezan ese día a las 5:00, con ids «<día>-<i>».
func videosOn(day string, n int) []domain.VideoBooking {
	date, _ := time.Parse("2006-01-02", day)
	var out []domain.VideoBooking
	for i := range n {
		out = append(out, domain.VideoBooking{AppointmentID: fmt.Sprintf("%s-%d", day, i), Date: date, Start: date.Add(5 * time.Hour), Hours: 12})
	}
	return out
}

// videoSlotService: casilla marcada, festivos cargados y esos horarios («YYYY-MM-DD HH:MM») libres.
func videoSlotService(src VideoBookingSource, free ...string) *SlotService {
	svc := NewSlotService(eegProcRepo(true), &mockScheduleRepo{
		findAvailableSlotsFn: func(context.Context, int, string, []int) ([]domain.AvailableSlotRow, error) {
			var rows []domain.AvailableSlotRow
			for _, f := range free {
				rows = append(rows, slotRow("12345", "Dr. Video", "24", f[:10], f[11:], 1, 5))
			}
			return rows, nil
		},
	})
	svc.SetHolidaySource(func() config.BusinessHours {
		return config.DefaultBusinessHours().WithHolidays(map[string]bool{daysFromToday(9): true})
	})
	if src != nil {
		svc.SetVideoBookingSource(src)
	}
	return svc
}

func offeredTimes(t *testing.T, svc *SlotService, q SlotQuery) []string {
	t.Helper()
	q.MaxSlots = 50
	slots, err := svc.GetAvailableSlots(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, s := range slots {
		out = append(out, s.Date+" "+s.TimeSlot[8:10]+":"+s.TimeSlot[10:])
	}
	return out
}

func TestSlots_VideoWindowAndDays(t *testing.T) {
	today, tomorrow, holiday := daysFromToday(0), daysFromToday(1), daysFromToday(9)
	svc := videoSlotService(&fakeVideoBookings{}, today+" 05:30",
		tomorrow+" 04:55", tomorrow+" 05:30", tomorrow+" 05:55", tomorrow+" 07:00", tomorrow+" 08:00", tomorrow+" 17:00", holiday+" 05:30")
	want := []string{tomorrow + " 05:30", tomorrow + " 05:55"}
	if got := offeredTimes(t, svc, SlotQuery{CupsCode: "891901-12"}); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSlots_VideoDayWithSixIsFull(t *testing.T) {
	full, free := daysFromToday(2), daysFromToday(3)
	src := &fakeVideoBookings{bookings: append(videosOn(full, 6), videosOn(free, 5)...)}
	svc := videoSlotService(src, full+" 05:30", free+" 05:30")
	if got := offeredTimes(t, svc, SlotQuery{CupsCode: "891901-6"}); fmt.Sprint(got) != fmt.Sprint([]string{free + " 05:30"}) {
		t.Fatalf("con 6 no hay cupo y con 5 sí: got %v", got)
	}
	// Review Focus 4: la cita que se mueve no compite consigo misma.
	if got := offeredTimes(t, svc, SlotQuery{CupsCode: "891901-6", ExcludeApptID: full + "-0"}); len(got) != 2 {
		t.Fatalf("reprogramar dentro del día lleno: got %v", got)
	}
}

func TestSlots_VideoSourceErrorMeansNoSlots(t *testing.T) {
	svc := videoSlotService(&fakeVideoBookings{err: errors.New("SIESA caída")}, daysFromToday(2)+" 05:30")
	if got := offeredTimes(t, svc, SlotQuery{CupsCode: "891901-12"}); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

// Un video ocupa un cupo aunque la cita que se reprograma ocupara varios.
func TestSlots_VideoAlwaysOneSpace(t *testing.T) {
	day := daysFromToday(2)
	svc := videoSlotService(&fakeVideoBookings{}, day+" 05:30")
	if got := offeredTimes(t, svc, SlotQuery{CupsCode: "891901-12", Espacios: 3}); len(got) != 1 {
		t.Fatalf("got %v", got)
	}
}

func TestVideoBookings_RangesRead(t *testing.T) {
	src := &fakeVideoBookings{}
	svc := videoSlotService(src, daysFromToday(2)+" 05:30", daysFromToday(2)+" 08:00")
	offeredTimes(t, svc, SlotQuery{CupsCode: "891402"})
	if len(src.ranges) != 0 {
		t.Fatalf("una búsqueda de EEG no lee videos: %v", src.ranges)
	}
	offeredTimes(t, svc, SlotQuery{CupsCode: "891901-12"})
	day, _ := time.Parse("2006-01-02", "2027-03-04")
	if _, err := svc.VideoDayFull(context.Background(), "891901-12", day, ""); err != nil {
		t.Fatal(err)
	}
	want := [][2]string{{daysFromToday(-3), daysFromToday(90)}, {"2027-03-01", "2027-03-04"}}
	if fmt.Sprint(src.ranges) != fmt.Sprint(want) {
		t.Fatalf("rangos: got %v, want %v", src.ranges, want)
	}
}

func TestVideoDayFull(t *testing.T) {
	date := daysFromToday(4)
	day, _ := time.Parse("2006-01-02", date)
	ctx := context.Background()
	svc := videoSlotService(&fakeVideoBookings{bookings: videosOn(date, 6)})
	if full, err := svc.VideoDayFull(ctx, "891901-12", day, ""); err != nil || !full {
		t.Errorf("con 6: full=%v err=%v", full, err)
	}
	if full, err := svc.VideoDayFull(ctx, "891901-12", day, date+"-2"); err != nil || full {
		t.Errorf("sin la cita que se mueve: full=%v err=%v", full, err)
	}
	// Sin poder contar no se dice que hay equipo.
	if _, err := videoSlotService(&fakeVideoBookings{err: errors.New("SIESA caída")}).VideoDayFull(ctx, "891901-12", day, ""); err == nil {
		t.Error("error de lectura: debía fallar")
	}
	if _, err := videoSlotService(nil).VideoDayFull(ctx, "891901-12", day, ""); err == nil {
		t.Error("sin fuente: debía fallar")
	}
	var none *SlotService
	if _, err := none.VideoDayFull(ctx, "891901-12", day, ""); err == nil {
		t.Error("sin servicio: debía fallar")
	}
}

// weekdayFrom es el primer día de la semana wd a partir de dentro de n días.
func weekdayFrom(n int, wd time.Weekday) time.Time {
	d := civilDay(time.Now().AddDate(0, 0, n))
	return d.AddDate(0, 0, int(wd-d.Weekday()+7)%7)
}

// Un video de 24 h ocupa un equipo el día que empieza y la mañana en que termina, y una cama esa noche.
func TestVideoDayFull_DayLong(t *testing.T) {
	ctx := context.Background()
	mon, fri := weekdayFrom(10, time.Monday), weekdayFrom(10, time.Friday)
	on := func(d time.Time) string { return d.Format("2006-01-02") }
	next, sat, prev := mon.AddDate(0, 0, 1), fri.AddDate(0, 0, 1), mon.AddDate(0, 0, -1)
	mine := videoAt(on(mon)+" 05:30", 24)
	for name, c := range map[string]struct {
		day     time.Time
		videos  []domain.VideoBooking
		sleep   []domain.SleepBooking
		holiday time.Time
		exclude string
		want    bool
	}{
		"libre":                       {day: mon},
		"seis ese día":                {day: mon, videos: videosOn(on(mon), 6), want: true},
		"cinco ese día":               {day: mon, videos: videosOn(on(mon), 5)},
		"seis el día en que sale":     {day: mon, videos: videosOn(on(next), 6), want: true},
		"cinco el día en que sale":    {day: mon, videos: videosOn(on(next), 5)},
		"viernes":                     {day: fri},
		"viernes con sábado lleno":    {day: fri, videos: videosOn(on(sat), 6), want: true},
		"sábado":                      {day: sat, want: true},
		"domingo":                     {day: prev, want: true},
		"festivo":                     {day: mon, holiday: mon, want: true},
		"víspera de festivo":          {day: mon, holiday: next, want: true},
		"viernes y sábado festivo":    {day: fri, holiday: sat, want: true},
		"noche con ocho":              {day: mon, sleep: sleepOn(on(mon), 8, 0), want: true},
		"noche con siete":             {day: mon, sleep: sleepOn(on(mon), 7, 0)},
		"siete y otro video de noche": {day: mon, sleep: sleepOn(on(mon), 7, 0), videos: []domain.VideoBooking{videoAt(on(mon)+" 17:00", 12)}, want: true},
		"la noche siguiente llena":    {day: mon, sleep: sleepOn(on(next), 8, 0)},
		"se mueve en su propio día": {
			day: mon, sleep: sleepOn(on(mon), 7, 0), videos: append(videosOn(on(mon), 5), mine), exclude: mine.AppointmentID,
		},
		"se mueve al día siguiente": {day: next, videos: append(videosOn(on(next), 5), mine), exclude: mine.AppointmentID},
		"y otra no puede":           {day: next, videos: append(videosOn(on(next), 5), mine), want: true},
		"se mueve al día anterior": {
			day: mon, videos: append(videosOn(on(next), 5), videoAt(on(next)+" 05:30", 24)), exclude: videoAt(on(next)+" 05:30", 24).AppointmentID,
		},
	} {
		svc := sleepSlotService(&fakeSleepBookings{bookings: c.sleep}, &fakeVideoBookings{bookings: c.videos})
		svc.SetHolidaySource(func() config.BusinessHours {
			return config.DefaultBusinessHours().WithHolidays(map[string]bool{"2020-01-01": true, on(c.holiday): true})
		})
		if got, err := svc.VideoDayFull(ctx, "891901-24", c.day, c.exclude); err != nil || got != c.want {
			t.Errorf("%s: got %v %v, want %v", name, got, err, c.want)
		}
	}
	// Las lecturas llegan al día en que sale; un video corto no lee las camas.
	sleep, videos := &fakeSleepBookings{}, &fakeVideoBookings{}
	svc := sleepSlotService(sleep, videos)
	for _, code := range []string{"891901-24", "891901-12"} {
		if _, err := svc.VideoDayFull(ctx, code, mon, ""); err != nil {
			t.Fatal(err)
		}
	}
	from := on(mon.AddDate(0, 0, -videoLookbackDays))
	if want := [][2]string{{from, on(next)}, {from, on(mon)}}; fmt.Sprint(videos.ranges) != fmt.Sprint(want) {
		t.Errorf("videos: %v, want %v", videos.ranges, want)
	}
	if want := [][2]string{{on(mon), on(next)}}; fmt.Sprint(sleep.ranges) != fmt.Sprint(want) {
		t.Errorf("camas: %v, want %v", sleep.ranges, want)
	}
	// Sin poder contar, o sin festivos, no se dice que cabe.
	noHolidays := sleepSlotService(&fakeSleepBookings{}, &fakeVideoBookings{})
	noHolidays.SetHolidaySource(nil)
	for name, s := range map[string]*SlotService{
		"error de camas":      sleepSlotService(&fakeSleepBookings{err: errors.New("SIESA caída")}, &fakeVideoBookings{}),
		"sin fuente de camas": sleepSlotService(nil, &fakeVideoBookings{}),
		"error de videos":     sleepSlotService(&fakeSleepBookings{}, &fakeVideoBookings{err: errors.New("SIESA caída")}),
		"sin festivos":        noHolidays,
	} {
		if _, err := s.VideoDayFull(ctx, "891901-24", mon, ""); err == nil {
			t.Errorf("%s: debía fallar", name)
		}
	}
	var none *SlotService
	if _, err := none.VideoDayFull(ctx, "891901-24", mon, ""); err == nil {
		t.Error("sin servicio: debía fallar")
	}
}

// Un video de 24 h se ofrece solo los días que le sirven, y son los mismos que se dejan grabar.
func TestSlots_VideoDayLong(t *testing.T) {
	// Tres semanas de lunes a domingo, cada una con una casuística; la segunda y la tercera, a la semana.
	mon := weekdayFrom(8, time.Monday)
	on := func(d int) string { return mon.AddDate(0, 0, d).Format("2006-01-02") }
	var free []string
	for d := range 21 {
		free = append(free, on(d)+" 05:30")
	}
	videos := slices.Concat(videosOn(on(1), 6), []domain.VideoBooking{videoAt(on(3)+" 05:30", 24)}, videosOn(on(4), 4))
	sleep := slices.Concat(sleepOn(on(9), 8, 0), sleepOn(on(10), 7, 0))
	svc := videoSlotService(&fakeVideoBookings{bookings: videos}, free...)
	svc.SetSleepBookingSource(&fakeSleepBookings{bookings: sleep})
	svc.SetHolidaySource(func() config.BusinessHours {
		return config.DefaultBusinessHours().WithHolidays(map[string]bool{on(8): true, on(19): true})
	})
	var want []string
	// Semana 1: el martes está lleno (ni lunes ni martes); el viernes tiene cuatro y el que sale: cabe uno.
	// Semana 2: martes festivo (ni lunes ni martes), miércoles con la noche llena, jueves con una cama.
	// Semana 3: sábado festivo, así que el viernes no.
	for _, d := range []int{2, 3, 4, 10, 11, 14, 15, 16, 17} {
		want = append(want, on(d)+" 05:30")
	}
	got := offeredTimes(t, svc, SlotQuery{CupsCode: "891901-24", GroupCups: []string{"891901-24"}, Espacios: 3})
	assertTimes(t, "24 h", got, want...)
	for d := range 21 {
		full, err := svc.VideoDayFull(context.Background(), "891901-24", mon.AddDate(0, 0, d), "")
		if offered := slices.Contains(got, on(d)+" 05:30"); err != nil || full == offered {
			t.Errorf("%s: ofrecido %v, lleno %v (%v)", on(d), offered, full, err)
		}
	}
	// Al mover la cita del jueves, el viernes tiene un equipo más; y la suya, su propio lugar.
	if got := offeredTimes(t, svc, SlotQuery{CupsCode: "891901-24", ExcludeApptID: "v-" + on(3) + " 05:30"}); !slices.Contains(got, on(3)+" 05:30") {
		t.Errorf("reprogramar en su día: %v", got)
	}
	// Uno corto no mira la cama ni el día siguiente.
	if got := offeredTimes(t, svc, SlotQuery{CupsCode: "891901-12"}); len(got) != 21-1-2 {
		t.Errorf("12 h: %v", got)
	}
}

// Sin saber cuántas camas hay no se ofrece ningún video de 24 h; los cortos siguen.
func TestSlots_VideoDayLongWithoutBeds(t *testing.T) {
	day := weekdayFrom(2, time.Wednesday).Format("2006-01-02") + " 05:30"
	for name, sleep := range map[string]SleepBookingSource{"error": &fakeSleepBookings{err: errors.New("SIESA caída")}, "sin fuente": nil} {
		svc := videoSlotService(&fakeVideoBookings{}, day)
		if sleep != nil {
			svc.SetSleepBookingSource(sleep)
		}
		assertTimes(t, name+" 24 h", offeredTimes(t, svc, SlotQuery{CupsCode: "891901-24"}))
		assertTimes(t, name+" 12 h", offeredTimes(t, svc, SlotQuery{CupsCode: "891901-12"}), day)
	}
}

// La lista pudo mostrarse antes de la medianoche: el video de hoy ya no se graba.
func TestVideoDayFull_NeverToday(t *testing.T) {
	svc := sleepSlotService(&fakeSleepBookings{}, &fakeVideoBookings{})
	for _, code := range []string{"891901-12", "891901-24"} {
		if full, err := svc.VideoDayFull(context.Background(), code, time.Now(), ""); err != nil || !full {
			t.Errorf("%s: got %v %v", code, full, err)
		}
	}
}

// El video de 24 h que agenda el bot ocupa una cama: la noche con siete pacientes queda llena.
func TestSleepNightFull_CountsDayLongVideo(t *testing.T) {
	night := daysFromToday(2)
	for hours, want := range map[int]bool{12: false, 24: true} {
		svc := sleepSlotService(&fakeSleepBookings{bookings: sleepOn(night, 7, 0)},
			&fakeVideoBookings{bookings: []domain.VideoBooking{videoAt(night+" 05:30", hours)}})
		if got, err := svc.SleepNightFull(context.Background(), "891704", time.Now().AddDate(0, 0, 2), ""); err != nil || got != want {
			t.Errorf("video de %d h: got %v %v, want %v", hours, got, err, want)
		}
	}
}

// slotsOn son n cupos ese día.
func slotsOn(day time.Time, n int) []AvailableSlot {
	return slices.Repeat([]AvailableSlot{{Date: day.Format("2006-01-02")}}, n)
}

// La capacidad de video es, por día, lo que haya menos: cupos o equipos.
func TestVideoPlaces_Units(t *testing.T) {
	src := &fakeVideoBookings{bookings: append(videosOn("2027-03-01", 5), videosOn("2027-03-02", 7)...)}
	slots := slices.Concat(slotsOn(videoDay(4, 0), 2), slotsOn(videoDay(0, 0), 6), slotsOn(videoDay(1, 0), 3))
	places, err := videoSlotService(src).VideoPlaces(context.Background(), slots)
	if err != nil || places.Units() != 1+0+2 {
		t.Fatalf("got %+v, err=%v; want 3", places, err)
	}
	if want := [][2]string{{"2027-02-26", "2027-03-05"}}; fmt.Sprint(src.ranges) != fmt.Sprint(want) {
		t.Errorf("una sola lectura del rango: %v", src.ranges)
	}
	if none, err := videoSlotService(nil).VideoPlaces(context.Background(), nil); err != nil || none.Units() != 0 || none.Fits(4) {
		t.Errorf("sin cupos no hay qué leer: %+v %v", none, err)
	}
	if _, err := videoSlotService(nil).VideoPlaces(context.Background(), slots); err == nil {
		t.Error("sin fuente debía fallar")
	}
}

// Los lugares se reparten en orden: quien no cabe no gasta nada.
func TestVideoPlaces_Take(t *testing.T) {
	const mon, tue, wed, fri = 0, 1, 2, 4
	date := func(day int) string { return videoDay(day, 0).Format("2006-01-02") }
	lab := func(sleep SleepBookingSource, videos ...domain.VideoBooking) *SlotService {
		svc := sleepSlotService(sleep, &fakeVideoBookings{bookings: videos})
		svc.SetHolidaySource(func() config.BusinessHours {
			return config.DefaultBusinessHours().WithHolidays(map[string]bool{date(wed + 7): true})
		})
		return svc
	}
	beds := func(day, free int) SleepBookingSource {
		return &fakeSleepBookings{bookings: sleepOn(date(day), SleepBeds-free, 0)}
	}
	for name, c := range map[string]struct {
		svc   *SlotService
		slots []AvailableSlot
		ask   []int
		want  []bool
	}{
		"una cama, dos de 24 h":             {lab(beds(mon, 1)), slotsOn(videoDay(mon, 0), 6), []int{24, 24, 12}, []bool{true, false, true}},
		"noche llena":                       {lab(beds(mon, 0)), slotsOn(videoDay(mon, 0), 6), []int{24, 12}, []bool{false, true}},
		"el de 24 h toma el equipo del mar": {lab(beds(mon, 8), append(videosOn(date(mon), 5), videosOn(date(tue), 5)...)...), slices.Concat(slotsOn(videoDay(mon, 0), 2), slotsOn(videoDay(tue, 0), 2)), []int{24, 12}, []bool{true, false}},
		"el del viernes no gasta el sábado": {lab(beds(fri, 8), videosOn(date(fri), 5)...), slotsOn(videoDay(fri, 0), 2), []int{24, 12}, []bool{true, false}},
		"un solo cupo":                      {lab(beds(mon, 8)), slotsOn(videoDay(mon, 0), 1), []int{24, 24}, []bool{true, false}},
		"víspera de festivo":                {lab(beds(mon, 8)), slotsOn(videoDay(tue+7, 0), 6), []int{24, 6}, []bool{false, true}},
		"sin lectura de camas":              {lab(&fakeSleepBookings{err: errors.New("SIESA caída")}), slotsOn(videoDay(mon, 0), 6), []int{24, 6}, []bool{false, true}},
	} {
		places, err := c.svc.VideoPlaces(context.Background(), c.slots)
		if err != nil {
			t.Fatal(name, err)
		}
		var got []bool
		for _, hours := range c.ask {
			got = append(got, places.Fits(hours))
			places.Take(hours)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v caben %v, want %v", name, c.ask, got, c.want)
		}
	}
}

// Los videos en espera compiten por los mismos equipos: van juntos en una corrida; los demás, como siempre.
func TestWaitingRuns(t *testing.T) {
	got := WaitingRuns([]string{"890274", "891901-12", "883101", "891901-6", "891402"})
	want := [][]string{{"890274"}, {"891901-12", "891901-6"}, {"883101"}, {"891402"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// --- Polisomnografía y CPAP: una opción por noche con cama libre ---

// fakeSleepBookings es la lectura de las citas de sueño; anota los rangos que se le piden.
type fakeSleepBookings struct {
	bookings []domain.SleepBooking
	err      error
	ranges   [][2]string
}

func (f *fakeSleepBookings) FindSleepBookings(_ context.Context, from, to time.Time) ([]domain.SleepBooking, error) {
	f.ranges = append(f.ranges, [2]string{from.Format("2006-01-02"), to.Format("2006-01-02")})
	return f.bookings, f.err
}

// sleepSlotService: las dos casillas marcadas, festivos cargados y esos horarios libres del médico 25.
func sleepSlotService(sleep SleepBookingSource, videos VideoBookingSource, free ...string) *SlotService {
	svc := NewSlotService(eegProcRepo(true), &mockScheduleRepo{
		findAvailableSlotsFn: func(context.Context, int, string, []int) ([]domain.AvailableSlotRow, error) {
			var rows []domain.AvailableSlotRow
			for _, f := range free {
				rows = append(rows, slotRow("1000000025", "Dr. Sueño", "25", f[:10], f[11:], 1, 5))
			}
			return rows, nil
		},
	})
	svc.SetHolidaySource(func() config.BusinessHours {
		return config.DefaultBusinessHours().WithHolidays(map[string]bool{daysFromToday(9): true})
	})
	if sleep != nil {
		svc.SetSleepBookingSource(sleep)
	}
	if videos != nil {
		svc.SetVideoBookingSource(videos)
	}
	return svc
}

func assertTimes(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

// Sin quien cuente las camas, los CPAP o los videos no se ofrece ninguna noche, aunque la casilla esté marcada.
func TestSlots_SleepWithoutCapacitySource(t *testing.T) {
	night := daysFromToday(2) + " 18:00"
	down := errors.New("SIESA caída")
	for name, svc := range map[string]*SlotService{
		"sin lectura de camas":    sleepSlotService(nil, &fakeVideoBookings{}, night),
		"sin lectura de videos":   sleepSlotService(&fakeSleepBookings{}, nil, night),
		"error al leer camas":     sleepSlotService(&fakeSleepBookings{err: down}, &fakeVideoBookings{}, night),
		"error al leer los video": sleepSlotService(&fakeSleepBookings{}, &fakeVideoBookings{err: down}, night),
	} {
		for _, code := range []string{"891704", "891703"} {
			assertTimes(t, name+" "+code, offeredTimes(t, svc, SlotQuery{CupsCode: code}))
		}
	}
}

func TestSlots_SleepWindowAndDays(t *testing.T) {
	today, tomorrow, holiday := daysFromToday(0), daysFromToday(1), daysFromToday(9)
	svc := sleepSlotService(&fakeSleepBookings{}, &fakeVideoBookings{}, today+" 21:55", tomorrow+" 05:30", tomorrow+" 17:55",
		tomorrow+" 18:15", tomorrow+" 19:10", tomorrow+" 21:00", tomorrow+" 22:00", holiday+" 18:00")
	assertTimes(t, "todos", offeredTimes(t, svc, SlotQuery{CupsCode: "891704", AllSlots: true}), tomorrow+" 18:15", tomorrow+" 19:10", tomorrow+" 21:00")
	assertTimes(t, "uno por noche", offeredTimes(t, svc, SlotQuery{CupsCode: "891704"}), tomorrow+" 18:15")
	assertTimes(t, "la cita movida ocupaba tres", offeredTimes(t, svc, SlotQuery{CupsCode: "891704-1", Espacios: 3}), tomorrow+" 18:15")
}

func TestSlots_SleepNightCapacity(t *testing.T) {
	full, noCPAP, free := daysFromToday(2), daysFromToday(3), daysFromToday(4)
	sleep := &fakeSleepBookings{bookings: append(sleepOn(full, 8, 1), sleepOn(noCPAP, 4, 2)...)}
	svc := sleepSlotService(sleep, &fakeVideoBookings{}, full+" 18:00", noCPAP+" 18:00", free+" 18:00")
	assertTimes(t, "polisomnografía", offeredTimes(t, svc, SlotQuery{CupsCode: "891704"}), noCPAP+" 18:00", free+" 18:00")
	assertTimes(t, "CPAP", offeredTimes(t, svc, SlotQuery{CupsCode: "891703"}), free+" 18:00")
	assertTimes(t, "reprogramar en su noche llena", offeredTimes(t, svc, SlotQuery{CupsCode: "891704", ExcludeApptID: full + "-0"}),
		full+" 18:00", noCPAP+" 18:00", free+" 18:00")
	if want := [2]string{daysFromToday(0), daysFromToday(90)}; sleep.ranges[0] != want {
		t.Errorf("rango leído: %v, want %v", sleep.ranges[0], want)
	}
	// Un video conectado esa noche quita una cama.
	sleep.bookings = sleepOn(free, 7, 0)
	svc.SetVideoBookingSource(&fakeVideoBookings{bookings: []domain.VideoBooking{videoAt(noCPAP+" 05:30", 48)}})
	assertTimes(t, "con un video de 48 h", offeredTimes(t, svc, SlotQuery{CupsCode: "891704"}), full+" 18:00", noCPAP+" 18:00")
}

// Buscar (90 días de videos) y grabar (solo hasta esa noche) cuentan las mismas camas: el video que llega a la mañana
// siguiente no ocupa la de esta noche.
func TestSleep_SearchAndBookingAgree(t *testing.T) {
	night, next := daysFromToday(2), daysFromToday(3)
	for name, c := range map[string]struct {
		video string
		hours int
		free  bool
	}{
		"de la mañana siguiente": {next + " 05:30", 12, true},
		"de esa tarde":           {night + " 17:00", 12, false},
		"de varios días":         {night + " 05:30", 48, false},
	} {
		svc := sleepSlotService(&fakeSleepBookings{bookings: sleepOn(night, 7, 0)},
			&fakeVideoBookings{bookings: []domain.VideoBooking{videoAt(c.video, c.hours)}}, night+" 18:00")
		slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "891704"})
		full, fullErr := svc.SleepNightFull(context.Background(), "891704", time.Now().AddDate(0, 0, 2), "")
		if err != nil || fullErr != nil || (len(slots) == 1) != c.free || full == c.free {
			t.Errorf("%s: ofrecidos %d, llena %v (%v %v)", name, len(slots), full, err, fullErr)
		}
	}
}

// Las camas son las del médico 25: un cupo de otro, aunque el catálogo lo traiga, no es una cama.
func TestSlots_SleepOnlyBedsDoctor(t *testing.T) {
	svc := videoSlotService(&fakeVideoBookings{}, daysFromToday(2)+" 18:00") // cupos del médico 24
	svc.SetSleepBookingSource(&fakeSleepBookings{})
	assertTimes(t, "médico 24", offeredTimes(t, svc, SlotQuery{CupsCode: "891704"}))
}

// Un horario ya visto quita la noche entera, no solo esa hora; en los demás estudios, solo ese horario.
func TestSlots_SleepExcludesWholeNight(t *testing.T) {
	first, second := daysFromToday(2), daysFromToday(3)
	svc := sleepSlotService(&fakeSleepBookings{}, &fakeVideoBookings{}, first+" 18:00", first+" 18:05", second+" 18:00")
	slots, err := svc.GetAvailableSlots(context.Background(), SlotQuery{CupsCode: "891704"})
	if err != nil || len(slots) != 2 {
		t.Fatalf("got %+v %v", slots, err)
	}
	seen := map[string]bool{SlotKey(&slots[0]): true}
	assertTimes(t, "noche vista", offeredTimes(t, svc, SlotQuery{CupsCode: "891704", Exclude: seen}), second+" 18:00")
	if SlotExcluder("890274", seen)(&slots[1]) || !SlotExcluder("890274", seen)(&slots[0]) {
		t.Error("en una consulta se excluye el horario exacto")
	}
}

func TestSleepNightFull(t *testing.T) {
	ctx := context.Background()
	full := daysFromToday(2)
	night := time.Now().AddDate(0, 0, 2)
	svc := sleepSlotService(&fakeSleepBookings{bookings: sleepOn(full, 8, 1)}, &fakeVideoBookings{})
	noCPAP := sleepSlotService(&fakeSleepBookings{bookings: sleepOn(full, 3, 2)}, &fakeVideoBookings{})
	for name, c := range map[string]struct {
		svc     *SlotService
		code    string
		night   time.Time
		exclude string
		want    bool
	}{
		"llena":                  {svc: svc, code: "891704", night: night, want: true},
		"llena por la que mueve": {svc: svc, code: "891704", night: night, exclude: full + "-7"},
		"con camas y sin CPAP":   {svc: noCPAP, code: "891703", night: night, want: true},
		"con camas":              {svc: noCPAP, code: "891704", night: night},
		"esta noche":             {svc: noCPAP, code: "891704", night: time.Now(), want: true},
		"una noche que ya pasó":  {svc: noCPAP, code: "891704", night: time.Now().AddDate(0, 0, -1), want: true},
		"otra noche":             {svc: svc, code: "891703", night: night.AddDate(0, 0, 1)},
	} {
		if got, err := c.svc.SleepNightFull(ctx, c.code, c.night, c.exclude); err != nil || got != c.want {
			t.Errorf("%s: got %v %v, want %v", name, got, err, c.want)
		}
	}
	// Sin poder contar no se dice que hay cama.
	var none *SlotService
	for name, s := range map[string]*SlotService{
		"error":               sleepSlotService(&fakeSleepBookings{err: errors.New("SIESA caída")}, &fakeVideoBookings{}),
		"sin fuente de camas": sleepSlotService(nil, &fakeVideoBookings{}), "sin fuente de videos": sleepSlotService(&fakeSleepBookings{}, nil), "sin servicio": none,
	} {
		if _, err := s.SleepNightFull(ctx, "891704", night, ""); err == nil {
			t.Errorf("%s: debía fallar", name)
		}
	}
}

// Los lugares de sueño para la lista de espera: por noche, lo que haya menos entre cupos, camas y CPAP.
func TestSleepFreeUnits(t *testing.T) {
	a, b, c := daysFromToday(2), daysFromToday(3), daysFromToday(4)
	var free []string
	for _, day := range []string{a, b, c} {
		for i := range 6 {
			free = append(free, fmt.Sprintf("%s 18:%02d", day, 5*i))
		}
	}
	free = append(free, daysFromToday(5)+" 18:00") // un solo cupo y ocho camas
	for name, tc := range map[string]struct {
		marked     []string
		beds, cpap int
	}{
		"las dos casillas":     {[]string{"891704", "891703"}, 1 + 1 + 3 + 1, 1 + 0 + 1 + 1},
		"solo polisomnografía": {[]string{"891704"}, 1 + 1 + 3 + 1, 0},
		"solo CPAP":            {[]string{"891703"}, 1 + 3 + 1, 1 + 1 + 1},
		"ninguna":              {nil, 0, 0},
	} {
		// Pacientes por noche: 7 con un CPAP, 7 con dos y 5 con uno.
		sleep := &fakeSleepBookings{bookings: slices.Concat(sleepOn(a, 7, 1), sleepOn(b, 7, 2), sleepOn(c, 5, 1))}
		svc := sleepSlotService(sleep, &fakeVideoBookings{}, free...)
		svc.procedureRepo = &mockProcedureRepo{findByCodeFn: func(_ context.Context, code string) (*domain.Procedure, error) {
			return &domain.Procedure{Code: code, IsActive: true, BotSchedules: slices.Contains(tc.marked, code)}, nil
		}}
		beds, cpap, err := svc.SleepFreeUnits(context.Background())
		if err != nil || beds != tc.beds || cpap != tc.cpap {
			t.Errorf("%s: got %d camas y %d CPAP (%v), want %d y %d", name, beds, cpap, err, tc.beds, tc.cpap)
		}
	}
}

// Los dos estudios de sueño comparten camas: van juntos en una corrida.
func TestWaitingRuns_Sleep(t *testing.T) {
	got := WaitingRuns([]string{"891703", "891901-12", "883101", "891704", "891901-6", "891704-1"})
	want := [][]string{{"891703", "891704", "891704-1"}, {"891901-12", "891901-6"}, {"883101"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestWaitingListDays(t *testing.T) {
	for code, want := range map[string]int{"891704": 90, "891703-1": 90, "883101": 30, "891402": 30, "891901-12": 30} {
		if got := WaitingListDays(code); got != want {
			t.Errorf("%s: got %d, want %d", code, got, want)
		}
	}
}
