package local

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Chats que intentaron agendar sin cita (spec 2026-12-15-revision-chats-sin-cita): qué evento cuenta
// como entrada al flujo de agendar.
func TestEntryFromEvent(t *testing.T) {
	cases := []struct {
		typ  string
		data map[string]interface{}
		want string
	}{
		{"menu_selected", map[string]interface{}{"option": "agendar"}, "menu"},
		{"menu_selected", map[string]interface{}{"option": "resultados"}, ""},
		{"menu_selected", nil, ""},
		{"photo_intent_scheduling", nil, "foto"},
		{"photo_first_message", nil, ""}, // solo guarda la foto y muestra el menú
		{"voice_handoff_resumed", nil, "voz"},
		{"waiting_list_schedule_accepted", nil, "lista_espera"},
		{"waiting_list_selected", nil, "lista_espera"},
		{"appointment_reschedule_started", nil, "reprogramar"},
		{"notification_reschedule_confirmed", nil, "reprogramar"},
		{"notif_pending_reschedule", nil, "reprogramar"},
		{"notif_reschedule_select", nil, "reprogramar"},
		{"booking_success", nil, ""},
	}
	for _, c := range cases {
		if got := entryFromEvent(c.typ, c.data); got != c.want {
			t.Errorf("entryFromEvent(%q, %v) = %q, quería %q", c.typ, c.data, got, c.want)
		}
	}
}

func TestOrderCupsCodes(t *testing.T) {
	got := orderCupsCodes(`[{"cups_code":"883230","cups_name":"RM"},{"cups_code":"","cups_name":"X"}]`)
	if !slices.Equal(got, []string{"883230"}) {
		t.Errorf("solo códigos, sin nombres: %v", got)
	}
	if got := orderCupsCodes("{roto"); got != nil {
		t.Errorf("JSON roto → nil: %v", got)
	}
	var parts []string
	for i := range 25 {
		parts = append(parts, fmt.Sprintf(`{"cups_code":"8800%02d"}`, i))
	}
	if got := orderCupsCodes("[" + strings.Join(parts, ",") + "]"); len(got) != 20 {
		t.Errorf("tope de 20: %d", len(got))
	}
}
