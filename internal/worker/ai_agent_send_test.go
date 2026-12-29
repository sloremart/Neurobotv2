package worker

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
	"github.com/neuro-bot/neuro-bot/internal/session"
	"github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// nectarMessages es un falso Néctar que guarda el cuerpo de cada POST …/messages y contesta 409
// assistant_disabled a los textos firmados cuando disabled.
type nectarMessages struct {
	mu       sync.Mutex
	bodies   []map[string]any
	disabled bool
	// notMine: los textos firmados reciben 404 («ya no es del bot»: una persona tomó la conversación).
	notMine bool
}

func (n *nectarMessages) server(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		n.mu.Lock()
		n.bodies = append(n.bodies, body)
		disabled, notMine := n.disabled, n.notMine
		n.mu.Unlock()
		if _, signed := body["author"]; signed && notMine {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not_found"}`))
			return
		}
		if _, signed := body["author"]; signed && disabled {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"x","reason":"assistant_disabled"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":55}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (n *nectarMessages) authors() []any {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]any, len(n.bodies))
	for i, b := range n.bodies {
		out[i] = b["author"]
	}
	return out
}

// aiAgentSendFixture es una sesión de Néctar en AI_AGENT con el cliente de Bird real contra un falso
// Néctar: el texto del asistente sale firmado por el camino de siempre.
func aiAgentSendFixture(t *testing.T, n *nectarMessages) (*MessageWorkerPool, *session.Session, *mockSessionMgmt, *[]bird.InboundMessage) {
	t.Helper()
	srv := n.server(t)
	bc := bird.NewClientForTest(srv.URL)
	bc.SetNectar(nectar.NewBridge(nectar.NewClient(srv.URL, "clave", "secreto"), nil))
	sess := &session.Session{
		ID: "s-as", PhoneNumber: testNectarPhone, Status: session.StatusActive,
		CurrentState: statemachine.StateAIAgent, Context: map[string]string{
			statemachine.CtxAIAgentConvID:     "91",
			statemachine.CtxAIAgentTranscript: `[{"r":"paciente","t":"hola"}]`,
			statemachine.CtxAIAgentEntries:    `{"_total":1}`,
			statemachine.CtxEscalationReason:  "max_reintentos",
		},
	}
	sm := newMockSessionMgmt()
	sm.saveFn = func(_ context.Context, s *session.Session, state string, update map[string]string, clearKeys []string) error {
		s.CurrentState = state
		for _, k := range clearKeys {
			delete(s.Context, k)
		}
		for k, v := range update {
			s.SetContext(k, v)
		}
		return nil
	}
	var processed []bird.InboundMessage
	machine := &mockMessageProcessor{processFn: func(_ context.Context, s *session.Session, msg bird.InboundMessage) (*statemachine.StateResult, error) {
		// Lo que el asistente ve al recibir el aviso: la sesión ya guardada en AI_AGENT.
		if s.CurrentState != statemachine.StateAIAgent || s.GetContext(statemachine.CtxAIAgentConvID) != "91" {
			t.Errorf("el aviso llega con la estancia guardada: estado %s, contexto %v", s.CurrentState, s.Context)
		}
		processed = append(processed, msg)
		// El asistente decide (menú o persona); aquí, aviso sin firma y menú.
		return &statemachine.StateResult{NextState: statemachine.StateMainMenu, Messages: []statemachine.OutboundMessage{
			&statemachine.TextMessage{Text: "El asistente no está disponible."},
			&statemachine.ButtonMessage{Text: "Menú principal", Buttons: []statemachine.Button{{Text: "Agendar", Payload: "agendar"}}},
		}}, nil
	}}
	pool := NewMessageWorkerPool(1, 10)
	pool.SetDependencies(sm, bc, machine)
	pool.SetAIAgentReturnHook(&fakeReturnHook{})
	return pool, sess, sm, &processed
}

func assistantReply() *statemachine.StateResult {
	return &statemachine.StateResult{
		NextState: statemachine.StateAIAgent,
		Messages:  []statemachine.OutboundMessage{&statemachine.TextMessage{Text: "Hola, soy el asistente.", Author: statemachine.AuthorAssistant}},
		UpdateCtx: map[string]string{statemachine.CtxAIAgentTranscript: `[{"r":"asistente","t":"x"}]`, statemachine.CtxAIAgentTurns: "1"},
	}
}

// El texto del asistente sale con `author`; los demás, sin él.
func TestSend_AssistantTextIsSigned(t *testing.T) {
	n := &nectarMessages{}
	pool, sess, _, processed := aiAgentSendFixture(t, n)
	pool.sendAndSave(context.Background(), sess, sess.PhoneNumber, assistantReply())
	if got := n.authors(); len(got) != 1 || got[0] != "assistant" {
		t.Fatalf("autores: %v", got)
	}
	if sess.CurrentState != statemachine.StateAIAgent || len(*processed) != 0 {
		t.Fatalf("estado %s, avisos %v", sess.CurrentState, *processed)
	}
}

// assertDisabledTurn comprueba lo común del 409 con la sesión quedándose en AI_AGENT: el texto firmado
// no se reenvía, la estancia se guarda tal cual (con su bitácora) y el asistente recibe el aviso
// virtual; lo que él decide sale sin firma.
func assertDisabledTurn(t *testing.T, n *nectarMessages, processed []bird.InboundMessage, marker string) {
	t.Helper()
	got := n.authors()
	if len(got) < 2 || got[0] != "assistant" {
		t.Fatalf("primero el firmado (rechazado), después lo que decide el asistente: %v", got)
	}
	for _, a := range got[1:] {
		if a != nil {
			t.Fatalf("tras el 409 nada sale firmado: %v", got)
		}
	}
	n.mu.Lock()
	for _, b := range n.bodies[1:] {
		if text, _ := b["text"].(string); strings.Contains(text, "Hola, soy el asistente.") {
			t.Fatalf("el texto del asistente no se reenvía: %v", b)
		}
	}
	n.mu.Unlock()
	if len(processed) != 1 || processed[0].Text != marker {
		t.Fatalf("el asistente recibe el aviso %q: %v", marker, processed)
	}
}

// Empalme punto 2: 409 assistant_disabled a mitad de la estancia = el admin lo apagó y el texto NO
// salió. El asistente decide la salida (menú sin firma, o persona si el paciente la pidió).
func TestSend_AssistantDisabledResendsPlain(t *testing.T) {
	n := &nectarMessages{disabled: true}
	pool, sess, _, processed := aiAgentSendFixture(t, n)
	pool.sendAndSave(context.Background(), sess, sess.PhoneNumber, assistantReply())
	assertDisabledTurn(t, n, *processed, statemachine.AIAgentDisabledText)
	if sess.CurrentState != statemachine.StateMainMenu {
		t.Fatalf("estado = %s", sess.CurrentState)
	}
}

// 409 en el turno de ENTRADA: la sesión venía de la escalación (no estaba en AI_AGENT) y el id de la
// bitácora solo está en el resultado. Se guarda la estancia (con el id, para cerrar la bitácora) y el
// aviso es el de entrada (el asistente sigue la escalación a una persona).
func TestSend_AssistantDisabledOnEntryKeepsConvID(t *testing.T) {
	n := &nectarMessages{disabled: true}
	pool, sess, _, processed := aiAgentSendFixture(t, n)
	sess.CurrentState = statemachine.StateEscalateToAgent
	delete(sess.Context, statemachine.CtxAIAgentConvID)
	delete(sess.Context, statemachine.CtxAIAgentTranscript)
	entry := &statemachine.StateResult{
		NextState: statemachine.StateAIAgent,
		Messages: []statemachine.OutboundMessage{
			&statemachine.TextMessage{Text: "Soy el asistente virtual.", Author: statemachine.AuthorAssistant},
			&statemachine.TextMessage{Text: "Hola, soy el asistente.", Author: statemachine.AuthorAssistant},
		},
		UpdateCtx: map[string]string{
			statemachine.CtxAIAgentConvID: "91", statemachine.CtxAIAgentReason: "max_reintentos",
			statemachine.CtxAIAgentTranscript: `[{"r":"asistente","t":"x"}]`, statemachine.CtxAIAgentTurns: "1",
		},
	}
	pool.sendAndSave(context.Background(), sess, sess.PhoneNumber, entry)
	assertDisabledTurn(t, n, *processed, statemachine.AIAgentDisabledEntryText)
}

// Si el turno ya salía del asistente (despedida + menú), el 409 solo reenvía ese texto sin firma.
func TestSend_AssistantDisabledOnFarewellResendsSameTextPlain(t *testing.T) {
	n := &nectarMessages{disabled: true}
	pool, sess, _, processed := aiAgentSendFixture(t, n)
	result := &statemachine.StateResult{
		NextState: statemachine.StateMainMenu,
		Messages:  []statemachine.OutboundMessage{&statemachine.TextMessage{Text: "Hasta luego.", Author: statemachine.AuthorAssistant}},
	}
	pool.sendAndSave(context.Background(), sess, sess.PhoneNumber, result)
	got := n.authors()
	if len(got) != 2 || got[0] != "assistant" || got[1] != nil {
		t.Fatalf("autores: %v", got)
	}
	n.mu.Lock()
	second := n.bodies[1]["text"]
	n.mu.Unlock()
	if second != "Hasta luego." {
		t.Fatalf("reenvío: %v", second)
	}
	if len(*processed) != 0 || sess.CurrentState != statemachine.StateMainMenu {
		t.Fatalf("nada más cambia: processed=%v estado=%s", *processed, sess.CurrentState)
	}
}

// 404 al texto firmado con el turno quedándose en el asistente: una persona tomó la conversación en
// Néctar. Nada más sale, la estancia se guarda y el asistente recibe el aviso de toma (sin él la sesión
// quedaría en AI_AGENT mientras atiende una persona, porque Néctar ya no le manda al bot los mensajes).
func TestSend_AssistantNotMineGoesToTakeover(t *testing.T) {
	n := &nectarMessages{notMine: true}
	pool, sess, _, processed := aiAgentSendFixture(t, n)
	// Texto firmado + botones: tras el 404 del texto, los botones tampoco salen.
	reply := assistantReply()
	reply.Messages = append(reply.Messages, &statemachine.ButtonMessage{Text: "¿Seguimos?", Buttons: []statemachine.Button{{Text: "Sí", Payload: "si"}}})
	pool.sendAndSave(context.Background(), sess, sess.PhoneNumber, reply)
	n.mu.Lock()
	first := n.bodies[0]["text"]
	for _, b := range n.bodies[1:] {
		if text, _ := b["text"].(string); strings.Contains(text, "¿Seguimos?") {
			t.Errorf("tras el 404 no sale nada más del turno: %v", b)
		}
	}
	n.mu.Unlock()
	if first != "Hola, soy el asistente." {
		t.Fatalf("primer envío: %q", first)
	}
	for _, a := range n.authors()[1:] {
		if a != nil {
			t.Fatalf("tras el 404 nada sale firmado: %v", n.authors())
		}
	}
	if len(*processed) != 1 || (*processed)[0].Text != statemachine.AIAgentNotMineText ||
		!strings.HasPrefix((*processed)[0].ID, statemachine.AIAgentDisabledIDPrefix) {
		t.Fatalf("el asistente recibe el aviso de toma: %v", *processed)
	}
}

// Si el turno ya salía del asistente, el 404 es un error permanente más: no hay aviso.
func TestSend_AssistantNotMineOnExitNoNotice(t *testing.T) {
	n := &nectarMessages{notMine: true}
	pool, sess, _, processed := aiAgentSendFixture(t, n)
	result := &statemachine.StateResult{
		NextState: statemachine.StateMainMenu,
		Messages:  []statemachine.OutboundMessage{&statemachine.TextMessage{Text: "Hasta luego.", Author: statemachine.AuthorAssistant}},
	}
	pool.sendAndSave(context.Background(), sess, sess.PhoneNumber, result)
	if len(*processed) != 0 || sess.CurrentState != statemachine.StateMainMenu {
		t.Fatalf("processed=%v estado=%s", *processed, sess.CurrentState)
	}
}

// Con el asistente apagado, la frase de una devolución aplicada sale sin firma y sin la presentación «Soy el
// asistente virtual», que ya no sería cierta.
func TestSend_AssistantDisabledDropsPresentation(t *testing.T) {
	n := &nectarMessages{disabled: true}
	pool, sess, _, _ := aiAgentSendFixture(t, n)
	sess.SetContext(statemachine.CtxAIAgentReturnMessage, `{"option":"x","intro":"Soy el asistente virtual.","text":"Sigamos."}`)
	msg := statemachine.AIAgentReturnMessage(sess, "x")
	result := statemachine.NewResult(statemachine.StateMainMenu)
	result.Messages = []statemachine.OutboundMessage{msg, &statemachine.TextMessage{Text: "Menú"}}
	pool.sendAndSave(context.Background(), sess, sess.PhoneNumber, result)
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.bodies) != 3 || n.bodies[0]["text"] != "Soy el asistente virtual.\n\nSigamos." || n.bodies[1]["text"] != "Sigamos." || n.bodies[1]["author"] != nil {
		t.Fatalf("envíos: %v", n.bodies)
	}
}

// La presentación cuenta como leída solo si salió: con el asistente apagado o la conversación en manos de una
// persona no salió, y si el turno olvida lo del asistente tampoco se anota.
func TestSend_PresentedOnlyWhenDelivered(t *testing.T) {
	for name, c := range map[string]struct {
		n     *nectarMessages
		clear []string
		want  string
	}{
		"sale":       {&nectarMessages{}, nil, "1"},
		"apagado":    {&nectarMessages{disabled: true}, nil, ""},
		"de persona": {&nectarMessages{notMine: true}, nil, ""},
		"se olvida":  {&nectarMessages{}, []string{statemachine.CtxAIAgentPresented}, ""},
	} {
		pool, sess, _, _ := aiAgentSendFixture(t, c.n)
		result := &statemachine.StateResult{NextState: statemachine.StateAIAgent, ClearCtx: c.clear, Messages: []statemachine.OutboundMessage{
			&statemachine.TextMessage{Text: "Soy el asistente.", Author: statemachine.AuthorAssistant, Presents: true},
			&statemachine.TextMessage{Text: "¿Qué necesitas?", Author: statemachine.AuthorAssistant},
		}}
		pool.sendAndSave(context.Background(), sess, sess.PhoneNumber, result)
		if got := result.UpdateCtx[statemachine.CtxAIAgentPresented]; got != c.want {
			t.Errorf("%s: presentado = %q, quiero %q", name, got, c.want)
		}
	}
}
