package worker

import (
	"context"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/session"
	"github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// sendAndSave es el chokepoint de envío: debe coalescer los mensajes acumulados del turno
// (texto de transición + prompt siguiente) en un solo envío cobrado.
func TestSendAndSave_CoalescesTurnMessages(t *testing.T) {
	sender := &mockMessageSender{}
	pool := NewMessageWorkerPool(1, 10)
	pool.SetDependencies(&mockSessionMgmt{}, sender, &mockMessageProcessor{})
	sess := &session.Session{ID: "s-coal", PhoneNumber: "+573001234567"}

	pool.sendAndSave(context.Background(), sess, sess.PhoneNumber, &statemachine.StateResult{
		NextState: "ASK_ENTITY_NUMBER",
		Messages: []statemachine.OutboundMessage{
			&statemachine.TextMessage{Text: "✅ ¡Registro exitoso!"},
			&statemachine.ListMessage{
				Body:     "Selecciona tu entidad",
				Title:    "Entidades",
				Sections: []statemachine.ListSection{{Title: "S", Rows: []statemachine.ListRow{{ID: "1", Title: "EPS X"}}}},
			},
		},
	})

	total := countSent(sender, "text") + countSent(sender, "list")
	if total != 1 {
		t.Fatalf("el turno debe salir en 1 solo envío fusionado, hubo %d", total)
	}
	if countSent(sender, "list") != 1 {
		t.Errorf("el mensaje fusionado debe ser la lista (con el texto en el body)")
	}
}

// Un texto que WhatsApp rechazaría por largo sale en varios envíos, sin perder nada.
func TestSendAndSave_SplitsLongTexts(t *testing.T) {
	sender := &mockMessageSender{}
	pool := NewMessageWorkerPool(1, 10)
	pool.SetDependencies(&mockSessionMgmt{}, sender, &mockMessageProcessor{})
	sess := &session.Session{ID: "s-long", PhoneNumber: "+573001234567"}
	a, b := strings.Repeat("a", 3000), strings.Repeat("b", 3000)

	pool.sendAndSave(context.Background(), sess, sess.PhoneNumber, &statemachine.StateResult{
		NextState: "MAIN_MENU",
		Messages:  []statemachine.OutboundMessage{&statemachine.TextMessage{Text: a + "\n" + b}},
	})

	sender.mu.Lock()
	defer sender.mu.Unlock()
	if len(sender.sent) != 2 || sender.sent[0].text != a || sender.sent[1].text != b {
		t.Fatalf("envíos = %d", len(sender.sent))
	}
}
