package statemachine

import (
	"context"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/session"
)

// applyResult hace lo que el worker hace entre turnos: guarda el contexto y mueve el estado.
func applyResult(sess *session.Session, r *StateResult) {
	for _, k := range r.ClearCtx {
		delete(sess.Context, k)
	}
	for k, v := range r.UpdateCtx {
		sess.SetContext(k, v)
	}
	sess.CurrentState = r.NextState
}

// buttonsMachine: ASK_A muestra dos botones y anota lo que recibe; ASK_B es otro paso sin botones.
func buttonsMachine(got *bird.InboundMessage) *Machine {
	m := NewMachine()
	m.Register(StateMainMenu, func(_ context.Context, _ *session.Session, msg bird.InboundMessage) (*StateResult, error) {
		*got = msg
		if msg.Text == "a otro paso" {
			return NewResult(StateConfirmIdentity).WithText("otro paso"), nil
		}
		return NewResult(StateMainMenu).WithButtons("¿Eres tú?",
			Button{Text: "Sí, soy yo", Payload: "identity_yes"},
			Button{Text: "No, no soy yo", Payload: "identity_no"}), nil
	})
	m.Register(StateConfirmIdentity, func(_ context.Context, _ *session.Session, msg bird.InboundMessage) (*StateResult, error) {
		*got = msg
		return NewResult(StateConfirmIdentity).WithText("sin botones"), nil
	})
	return m
}

// Pedido del dueño (2026-11-30): el título de un botón escrito vale como pulsarlo (sin importar
// mayúsculas, tildes ni la puntuación final). Lo demás sigue llegando como texto.
func TestTypedButtonTitle_ActsAsPostback(t *testing.T) {
	var got bird.InboundMessage
	m := buttonsMachine(&got)
	sess := newTestSession(StateMainMenu)
	r, err := m.Process(context.Background(), sess, newTestMessage("hola"))
	if err != nil {
		t.Fatal(err)
	}
	applyResult(sess, r)

	for _, tc := range []struct{ text, payload string }{
		{"Sí, soy yo", "identity_yes"},
		{"  si, SOY yo. ", "identity_yes"},
		{"No, no soy yo", "identity_no"},
	} {
		if _, err := m.Process(context.Background(), sess, newTestMessage(tc.text)); err != nil {
			t.Fatal(err)
		}
		if !got.IsPostback || got.PostbackPayload != tc.payload {
			t.Errorf("%q: quería postback %q, llegó %+v", tc.text, tc.payload, got)
		}
	}
	if _, err := m.Process(context.Background(), sess, newTestMessage("sí")); err != nil {
		t.Fatal(err)
	}
	if got.IsPostback || got.Text != "sí" {
		t.Errorf("un texto que no es el título sigue como texto: %+v", got)
	}
}

// Los botones valen solo en el paso donde se mostraron: al cambiar de paso sin botones nuevos,
// ese texto ya no se traduce.
func TestTypedButtonTitle_OnlyInTheStepThatShowedThem(t *testing.T) {
	var got bird.InboundMessage
	m := buttonsMachine(&got)
	sess := newTestSession(StateMainMenu)
	r, _ := m.Process(context.Background(), sess, newTestMessage("hola"))
	applyResult(sess, r)
	r, _ = m.Process(context.Background(), sess, newTestMessage("a otro paso"))
	applyResult(sess, r)
	if sess.CurrentState != StateConfirmIdentity {
		t.Fatalf("estado %s", sess.CurrentState)
	}
	if _, err := m.Process(context.Background(), sess, newTestMessage("Sí, soy yo")); err != nil {
		t.Fatal(err)
	}
	if got.IsPostback {
		t.Errorf("en otro paso el texto no se traduce: %+v", got)
	}
}
