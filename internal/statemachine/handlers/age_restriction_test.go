package handlers

import (
	"context"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/config"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Huecos del inventario (pruebas del flujo completo, 2026-11-30): restricción de edad entre
// Neurología de adultos y Neurología Pediátrica.
func TestCheckAgeRestriction_AdultsVsPediatrics(t *testing.T) {
	for _, tc := range []struct {
		name, cups, age string
		want            string
		blocked         bool
	}{
		{"menor pide neurología de adultos", "890274", "12", sm.StateMainMenu, true},
		{"adulto pide neuropediatría", "890275", "30", sm.StateMainMenu, true},
		{"adulto pide neurología de adultos", "890274", "30", sm.StateSearchSlots, false},
		{"menor pide neuropediatría", "890375", "8", sm.StateSearchSlots, false},
		// Sin edad en la sesión no se sabe: no se bloquea a nadie diciéndole «tienes 0 años».
		{"edad desconocida", "890274", "", sm.StateSearchSlots, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := sm.NewMachine()
			m.Register(sm.StateCheckAgeRestriction, checkAgeRestrictionHandler(&config.Config{}))
			sess := testSess(sm.StateCheckAgeRestriction)
			sess.Context["cups_code"] = tc.cups
			if tc.age != "" {
				sess.Context["patient_age"] = tc.age
			}
			res, err := m.Process(context.Background(), sess, textM(""))
			if err != nil {
				t.Fatal(err)
			}
			if res.NextState != tc.want || hasEvent(res, "age_restriction_blocked") != tc.blocked {
				t.Fatalf("estado %s bloqueado=%v; quería %s bloqueado=%v", res.NextState, hasEvent(res, "age_restriction_blocked"), tc.want, tc.blocked)
			}
		})
	}
}
