package handlers

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/services"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// R8.4 de las pruebas del flujo completo (2026-11-30): en una orden de varios grupos, si el paciente
// ya tiene cita para un grupo, el bot se lo dice y SIGUE con el siguiente grupo; antes cerraba la
// conversación y los demás procedimientos de la orden se perdían. Sin más grupos, cierra como antes.
func TestAppointmentExists_SkipsToNextGroup(t *testing.T) {
	groups, _ := json.Marshal([]services.CUPSGroup{
		{Cups: []services.CUPSEntry{{Code: "871121", Name: "RADIOGRAFIA DE TORAX"}}, Espacios: 1},
		{Cups: []services.CUPSEntry{{Code: "881302", Name: "ECOGRAFIA DE ABDOMEN TOTAL"}}, Espacios: 1},
	})
	m := sm.NewMachine()
	m.Register(sm.StateAppointmentExists, appointmentExistsHandler())
	sess := testSess(sm.StateAppointmentExists)
	sess.Context["cups_name"] = "RADIOGRAFIA DE TORAX"
	sess.Context["procedures_json"] = string(groups)
	sess.Context["total_procedures"] = "2"
	sess.Context["current_procedure_idx"] = "0"

	res, err := m.Process(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(patientReads(res.Messages), "\n")
	if res.NextState != sm.StateCheckSpecialCups || res.UpdateCtx["cups_code"] != "881302" {
		t.Fatalf("debe seguir con el siguiente grupo: estado %s cups %q", res.NextState, res.UpdateCtx["cups_code"])
	}
	if !strings.Contains(text, "Ya tienes una cita pendiente para *RADIOGRAFIA DE TORAX*") || !strings.Contains(text, "ECOGRAFIA DE ABDOMEN TOTAL") {
		t.Errorf("debe decir que ya tiene la RX y que sigue con la eco: %s", text)
	}

	// Último grupo: cierra como antes.
	sess2 := testSess(sm.StateAppointmentExists)
	sess2.Context["cups_name"] = "ECOGRAFIA DE ABDOMEN TOTAL"
	sess2.Context["procedures_json"] = string(groups)
	sess2.Context["total_procedures"] = "2"
	sess2.Context["current_procedure_idx"] = "1"
	res2, err := m.Process(context.Background(), sess2, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if res2.NextState == sm.StateCheckSpecialCups {
		t.Errorf("sin más grupos no sigue: %s", res2.NextState)
	}
}
