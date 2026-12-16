package handlers

import (
	"context"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// P1: escribir el título de una fila del menú principal llega como el id de esa fila, el mismo que
// ya daba su TextToOption cuando lo traduce: la traducción genérica no cambia lo que el paso entendía.
func TestTypedReply_AgreesWithStepTextToOption(t *testing.T) {
	cfg := &config.Config{}
	menu := buildMainMenuList(cfg, nil)
	textToOption := mainMenuTextToOption(nil)
	var got bird.InboundMessage
	m := sm.NewMachine()
	m.Register(sm.StateMainMenu, func(_ context.Context, _ *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		got = msg
		r := sm.NewResult(sm.StateMainMenu)
		r.Messages = append(r.Messages, menu)
		return r, nil
	})
	for _, sec := range menu.Sections {
		for _, row := range sec.Rows {
			sess := testSess(sm.StateMainMenu)
			r, err := m.Process(context.Background(), sess, textM("hola"))
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range r.UpdateCtx {
				sess.SetContext(k, v)
			}
			if _, err := m.Process(context.Background(), sess, textM(row.Title)); err != nil {
				t.Fatal(err)
			}
			if !got.IsPostback || got.PostbackPayload != row.ID {
				t.Errorf("fila %q: llegó %+v", row.Title, got)
			}
			if id := textToOption(row.Title); id != "" && id != row.ID {
				t.Errorf("fila %q: TextToOption=%q y la fila es %q", row.Title, id, row.ID)
			}
		}
	}
}
