package bench

import (
	"sync"

	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/statemachine/handlers"
)

var registerMenus sync.Once

// MenuFor es el menú de retorno REAL del paso (sm.BuildReturnMenu tras registrar los handlers que
// lo declaran, con dependencias nil: el registro no las toca), sobre una sesión con el contexto del
// escenario (el de ASK_MEDICAL_ORDER depende de entity_category). Los escenarios no lo copian: lo
// generan de aquí, así que no se desfasan cuando el bot cambie un menú.
func MenuFor(step string, ctx map[string]string) sm.ReturnMenu {
	ensureMenus()
	sess := &session.Session{ID: "bench-menu", PhoneNumber: "nectar:1", CurrentState: step}
	for k, v := range ctx {
		sess.SetContext(k, v)
	}
	return sm.BuildReturnMenu(sess, step)
}

// ensureMenus registra una sola vez los menús de retorno de los pasos (los registros son globales).
func ensureMenus() {
	registerMenus.Do(func() {
		m := sm.NewMachine()
		cfg := &config.Config{BotName: "NeuroBot", CenterName: "Neuro"}
		handlers.RegisterGreetingHandlers(m, cfg, nil)
		handlers.RegisterIdentificationHandlers(m, nil)
		handlers.RegisterMedicalOrderHandlers(m, nil, nil, nil, nil, nil, nil, nil)
		handlers.RegisterAppointmentHandlers(m, nil, nil, nil, nil, nil)
		handlers.RegisterSlotHandlers(m, nil, nil, nil, nil, nil, nil, nil, nil)
		handlers.RegisterRegistrationHandlers(m, nil, nil)
		handlers.RegisterEntityManagementHandlers(m, nil, nil)
		handlers.RegisterMedicalValidationHandlers(m, nil, nil, nil, nil)
	})
}
