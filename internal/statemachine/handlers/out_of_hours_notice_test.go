package handlers

import (
	"context"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/config"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// R1.9 de las pruebas del flujo completo (2026-11-30): fuera de horario el saludo era igual al de
// siempre y el menú solo traía 3 opciones; el paciente no sabía por qué no podía agendar. El saludo
// dice que es fuera de horario y cuál es el horario de atención.
func TestOutOfHours_GreetingSaysItIsOutOfHours(t *testing.T) {
	m := sm.NewMachine()
	m.Register(sm.StateOutOfHours, outOfHoursHandler(&config.Config{BotName: "Samuel", CenterName: "Neurodx"}))
	res, err := m.Process(context.Background(), testSess(sm.StateOutOfHours), textM("hola"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(patientReads(res.Messages), "\n")
	if !strings.Contains(text, "fuera de nuestro horario de atención") || !strings.Contains(text, "Lunes a Viernes") {
		t.Fatalf("el saludo fuera de horario debe decirlo y dar el horario: %s", text)
	}
	// WhatsApp rechaza el cuerpo de una lista de más de 1024 caracteres.
	for _, msg := range res.Messages {
		if l, ok := msg.(*sm.ListMessage); ok {
			if n := len([]rune(l.Body)); n > 1024 {
				t.Errorf("cuerpo de la lista de %d caracteres (> 1024)", n)
			}
		}
	}
}
