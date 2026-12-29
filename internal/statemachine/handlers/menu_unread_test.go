package handlers

import (
	"context"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Lo que el menú no entiende se guarda para el asistente; elegir otra opción lo olvida y SIAU lo conserva.
func TestMainMenu_KeepsWhatItDidNotUnderstand(t *testing.T) {
	m := sm.NewMachine()
	RegisterGreetingHandlers(m, &config.Config{TestingAlwaysOpen: true}, nil)
	process := func(msg bird.InboundMessage) *sm.StateResult {
		sess := testSess(sm.StateMainMenu)
		sess.SetContext(sm.CtxMenuUnread, "algo de antes")
		res, err := m.Process(context.Background(), sess, msg)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	const question = "Ustedes toman resonancias y qué costo tiene"
	if got := process(textM(question)).UpdateCtx[sm.CtxMenuUnread]; got != question {
		t.Errorf("guardado = %q", got)
	}
	if got := process(textM("mi cédula es 1000000001 y mi correo ana@example.com, ¿qué hago?")).UpdateCtx[sm.CtxMenuUnread]; strings.Contains(got, "1000000001") || strings.Contains(got, "ana@example.com") || got == "" {
		t.Errorf("sin enmascarar: %q", got)
	}
	if res := process(postbackM("no_existe")); res.UpdateCtx[sm.CtxMenuUnread] != "" {
		t.Error("un botón ajeno no es algo que el paciente escribió")
	}
	if !hasClear(process(postbackM("agendar")), sm.CtxMenuUnread) {
		t.Error("otra opción lo olvida")
	}
	if hasClear(process(postbackM("siau")), sm.CtxMenuUnread) {
		t.Error("SIAU lo conserva para el asistente")
	}
}
