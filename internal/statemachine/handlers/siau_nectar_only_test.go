package handlers

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/config"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Mientras conviven las dos líneas (decisión del dueño, 2026-12-16), SIAU se atiende solo por
// Néctar: en un chat del número de Bird, con el puente armado, el menú no la ofrece.
func bridgeArmedConfig() *config.Config {
	cfg := sampleConfig()
	cfg.NectarBridgeArmed = true
	return cfg
}

func TestMainMenu_BirdChatWithBridgeHidesSIAU(t *testing.T) {
	sess := testSess(sm.StateMainMenu) // teléfono, no nectar:
	if slices.Contains(mainMenuRowIDs(buildMainMenuList(bridgeArmedConfig(), sess)), "siau") {
		t.Error("en un chat de Bird con el puente armado el menú no debe ofrecer SIAU")
	}
}

func TestMainMenu_NectarChatKeepsSIAU(t *testing.T) {
	sess := testSess(sm.StateMainMenu)
	sess.PhoneNumber = "nectar:123"
	if !slices.Contains(mainMenuRowIDs(buildMainMenuList(bridgeArmedConfig(), sess)), "siau") {
		t.Error("en Néctar el menú debe ofrecer SIAU")
	}
}

// Sin puente (vuelta atrás a Bird) todo se atiende en Bird: SIAU sigue en el menú.
func TestMainMenu_BirdChatWithoutBridgeKeepsSIAU(t *testing.T) {
	if !slices.Contains(mainMenuRowIDs(buildMainMenuList(sampleConfig(), testSess(sm.StateMainMenu))), "siau") {
		t.Error("sin puente SIAU debe seguir en el menú")
	}
}

// Quien la pide igual en Bird (un menú viejo o «tengo una queja»): no se escala en Bird; se le
// dice que SIAU va por la línea nueva y vuelve al menú.
func TestMainMenu_BirdChatSIAURedirectsToNewLine(t *testing.T) {
	cfg := bridgeArmedConfig()
	cfg.NewLineAnnouncement = "Nuestro nuevo número es el 300."
	m := sm.NewMachine()
	RegisterGreetingHandlers(m, cfg, nil)
	result, err := m.Process(context.Background(), testSess(sm.StateMainMenu), postbackM("siau"))
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateMainMenu {
		t.Fatalf("esperaba MAIN_MENU, fue %s", result.NextState)
	}
	if result.UpdateCtx[sm.CtxEscalationReason] != "" {
		t.Error("no debe escalar en Bird")
	}
	text := extractText(result)
	if !strings.Contains(text, "nuevo número") || !strings.Contains(text, "Atención al usuario") {
		t.Errorf("texto = %q", text)
	}
	var menu *sm.ListMessage
	for _, msg := range result.Messages {
		if l, ok := msg.(*sm.ListMessage); ok {
			menu = l
		}
	}
	if menu == nil || slices.Contains(mainMenuRowIDs(menu), "siau") {
		t.Error("debe volver a mostrar el menú, sin SIAU")
	}
}
