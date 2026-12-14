package handlers

import (
	"context"
	"errors"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/testutil"
)

// Huecos del inventario de cobertura (pruebas del flujo completo, 2026-11-30): ramas de la búsqueda
// de horarios que no tenían prueba.

type fixedPrice struct{ price float64 }

func (f fixedPrice) FindPrice(context.Context, string, string) (*float64, error) {
	p := f.price
	return &p, nil
}

func entityWithManual() *testutil.MockEntityRepo {
	return &testutil.MockEntityRepo{FindByCodeFn: func(_ context.Context, code string) (*domain.Entity, error) {
		return &domain.Entity{Code: code, PriceType: "15"}, nil
	}}
}

// Sin convenio (precio 0 en el manual del contrato) la búsqueda NO busca horarios: va a la puerta
// de cobertura (particular o asesor).
func TestSearchSlots_NoCoverageGoesToCoverageGate(t *testing.T) {
	scheduleCalled := false
	slotSvc := services.NewSlotService(
		&testutil.MockProcedureRepo{FindSubjectTypeForCupsFn: func(context.Context, string) (int, error) { return 4, nil }},
		&testutil.MockScheduleRepo{FindAvailableSlotsFn: func(context.Context, int, string, []int) ([]domain.AvailableSlotRow, error) {
			scheduleCalled = true
			return nil, nil
		}},
	)
	m := sm.NewMachine()
	RegisterSlotHandlers(m, slotSvc, nil, nil, fixedPrice{price: 0}, entityWithManual(), nil, nil, nil)
	sess := testSess(sm.StateSearchSlots)
	sess.Context["cups_code"] = "883108"
	sess.Context["cups_name"] = "RESONANCIA MAGNETICA DE PARES CRANEANOS"
	sess.Context["patient_contract"] = "13"
	sess.Context["patient_age"] = "40"

	res, err := m.Process(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateCoverageNoConvenio || scheduleCalled {
		t.Fatalf("estado %s, buscó horarios=%v; quería COVERAGE_NO_CONVENIO sin buscar", res.NextState, scheduleCalled)
	}
	if !hasEvent(res, "coverage_no_convenio") {
		t.Errorf("falta el evento coverage_no_convenio: %+v", res.Events)
	}
}

// Un error de SIESA al buscar horarios no deja al paciente sin respuesta: ofrece reintentar o
// volver al menú.
func TestSearchSlots_ScheduleErrorOffersRetry(t *testing.T) {
	slotSvc := services.NewSlotService(
		&testutil.MockProcedureRepo{FindSubjectTypeForCupsFn: func(context.Context, string) (int, error) { return 4, nil }},
		&testutil.MockScheduleRepo{FindAvailableSlotsFn: func(context.Context, int, string, []int) ([]domain.AvailableSlotRow, error) {
			return nil, errors.New("siesa caída")
		}},
	)
	m := sm.NewMachine()
	RegisterSlotHandlers(m, slotSvc, nil, nil, fixedPrice{price: 1000}, entityWithManual(), nil, nil, nil)
	sess := testSess(sm.StateSearchSlots)
	sess.Context["cups_code"] = "883101"
	sess.Context["patient_contract"] = "13"
	sess.Context["patient_age"] = "40"

	res, err := m.Process(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateSlotSearchRetry {
		t.Fatalf("estado %s, quería SLOT_SEARCH_RETRY", res.NextState)
	}
	if !hasEvent(res, "slot_search_error") {
		t.Errorf("falta el evento slot_search_error: %+v", res.Events)
	}
}

// Revisión final I3 (2026-11-30): para un bloqueo (053105) la búsqueda toma el médico de la última
// consulta de neurología como preferido, pero lo guardaba con sess.SetContext y se perdía: la
// inscripción a lista de espera del turno siguiente no lo llevaba. Debe ir en el resultado.
func TestSearchSlots_BloqueoPreferredDoctorIsPersisted(t *testing.T) {
	slotSvc := services.NewSlotService(
		&testutil.MockProcedureRepo{FindSubjectTypeForCupsFn: func(context.Context, string) (int, error) { return 16, nil }},
		&testutil.MockScheduleRepo{},
	)
	apptSvc := services.NewAppointmentService(&testutil.MockAppointmentRepo{
		FindLastDoctorForCupsFn: func(context.Context, string, []string) (string, error) { return "DOC-NEURO-9", nil },
	}, nil)
	m := sm.NewMachine()
	RegisterSlotHandlers(m, slotSvc, apptSvc, nil, fixedPrice{price: 1000}, entityWithManual(), nil, nil, nil)
	sess := testSess(sm.StateSearchSlots)
	sess.Context["cups_code"] = "053105"
	sess.Context["patient_id"] = "P1"
	sess.Context["patient_contract"] = "13"
	sess.Context["patient_age"] = "50"
	res, err := m.Process(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if res.UpdateCtx["preferred_doctor_doc"] != "DOC-NEURO-9" {
		t.Fatalf("preferred_doctor_doc debe ir en UpdateCtx: estado %s ctx %+v", res.NextState, res.UpdateCtx)
	}
}
