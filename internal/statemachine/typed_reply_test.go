package statemachine

import (
	"context"
	"slices"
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

// listMachine: MAIN_MENU muestra la lista que le pasen (y, si se pide, antes unos botones) y anota
// lo que recibe.
func listMachine(got *bird.InboundMessage, rows []ListRow, buttonsFirst bool) *Machine {
	m := NewMachine()
	m.Register(StateMainMenu, func(_ context.Context, _ *session.Session, msg bird.InboundMessage) (*StateResult, error) {
		*got = msg
		r := NewResult(StateMainMenu)
		if buttonsFirst {
			r.WithButtons("¿Algo?", Button{Text: "Sí, soy yo", Payload: "identity_yes"})
		}
		return r.WithList("Elige", "Opciones", ListSection{Title: "Horarios", Rows: rows}), nil
	})
	return m
}

// P1 (pruebas del flujo completo, 2026-11-30): el título de una fila de lista escrito vale como
// elegirla, igual que los botones (un número que no recibe interactivos, Meta 131026).
func TestTypedListRow_ActsAsPostback(t *testing.T) {
	var got bird.InboundMessage
	m := listMachine(&got, []ListRow{{ID: "slot_1", Title: "Jue 03/12 7:40 AM"}, {ID: "slot_2", Title: "Vie 04/12 8:00 AM"}}, false)
	sess := newTestSession(StateMainMenu)
	r, _ := m.Process(context.Background(), sess, newTestMessage("hola"))
	applyResult(sess, r)
	if _, err := m.Process(context.Background(), sess, newTestMessage("jue 03/12 7:40 am")); err != nil {
		t.Fatal(err)
	}
	if !got.IsPostback || got.PostbackPayload != "slot_1" {
		t.Fatalf("quería postback slot_1, llegó %+v", got)
	}
}

// Dos opciones con el mismo título normalizado son ambiguas: ninguna se elige por texto.
func TestTypedReply_DuplicateTitlesNotTranslated(t *testing.T) {
	var got bird.InboundMessage
	m := listMachine(&got, []ListRow{{ID: "a", Title: "Ver más"}, {ID: "b", Title: "ver mas."}, {ID: "c", Title: "Otra"}}, false)
	sess := newTestSession(StateMainMenu)
	r, _ := m.Process(context.Background(), sess, newTestMessage("hola"))
	applyResult(sess, r)
	if _, err := m.Process(context.Background(), sess, newTestMessage("Ver más")); err != nil {
		t.Fatal(err)
	}
	if got.IsPostback {
		t.Fatalf("un título repetido no se traduce: %+v", got)
	}
}

// Con botones y lista en el mismo turno, valen las opciones del ÚLTIMO mensaje interactivo.
func TestTypedReply_LastInteractiveWins(t *testing.T) {
	var got bird.InboundMessage
	m := listMachine(&got, []ListRow{{ID: "slot_1", Title: "Jue 03/12 7:40 AM"}}, true)
	sess := newTestSession(StateMainMenu)
	r, _ := m.Process(context.Background(), sess, newTestMessage("hola"))
	applyResult(sess, r)
	if _, err := m.Process(context.Background(), sess, newTestMessage("Sí, soy yo")); err != nil {
		t.Fatal(err)
	}
	if got.IsPostback {
		t.Fatalf("los botones anteriores a la lista ya no valen: %+v", got)
	}
	if _, err := m.Process(context.Background(), sess, newTestMessage("Jue 03/12 7:40 AM")); err != nil {
		t.Fatal(err)
	}
	if !got.IsPostback || got.PostbackPayload != "slot_1" {
		t.Fatalf("la fila de la lista sí vale: %+v", got)
	}
}

// Un emoji al inicio del título no obliga a escribirlo («💉 Aplicar medicamentos»).
func TestTypedListRow_IgnoresLeadingEmoji(t *testing.T) {
	var got bird.InboundMessage
	m := listMachine(&got, []ListRow{{ID: "medicamentos", Title: "💉 Aplicar medicamentos"}, {ID: "agendar", Title: "Agendar cita"}}, false)
	sess := newTestSession(StateMainMenu)
	r, _ := m.Process(context.Background(), sess, newTestMessage("hola"))
	applyResult(sess, r)
	if _, err := m.Process(context.Background(), sess, newTestMessage("aplicar medicamentos")); err != nil {
		t.Fatal(err)
	}
	if !got.IsPostback || got.PostbackPayload != "medicamentos" {
		t.Fatalf("quería postback medicamentos, llegó %+v", got)
	}
}

// M5 de la revisión final: el signo de tecla (1️⃣ = «1» + FE0F + U+20E3) y los signos iniciales
// «¿»/«¡» quedaban en el título normalizado y el texto escrito no casaba.
func TestNormalizeButtonTitle_KeycapAndLeadingMarks(t *testing.T) {
	cases := map[string]string{
		"1️⃣ Agendar":   "1 agendar",
		"¿Es correcto?": "es correcto",
		"¡Listo!":       "listo",
	}
	for in, want := range cases {
		if got := NormalizeButtonTitle(in); got != want {
			t.Errorf("NormalizeButtonTitle(%q) = %q, quiero %q", in, got, want)
		}
	}
}

// Al entrar al asistente las opciones mostradas se conservan: el paciente puede pulsar después un botón
// del mensaje anterior y el modelo debe saber cuál fue.
func TestShownButtons_KeptWhenEnteringAIAgent(t *testing.T) {
	sess := newSess(StateMainMenu)
	sess.SetContext(CtxShownButtons, `{"state":"MAIN_MENU","buttons":{"citas programadas":"consultar"}}`)
	r := NewResult(StateAIAgent).WithText("hola")
	rememberShownReplies(sess, r)
	if slices.Contains(r.ClearCtx, CtxShownButtons) {
		t.Fatal("entrar al asistente no borra las opciones mostradas")
	}
	if got := ShownButtonTitle(sess, "consultar"); got != "citas programadas" {
		t.Fatalf("título = %q", got)
	}
}
