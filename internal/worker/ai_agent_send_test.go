package worker

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
}

func (n *nectarMessages) server(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		n.mu.Lock()
		n.bodies = append(n.bodies, body)
		disabled := n.disabled
		n.mu.Unlock()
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

type disabledHookCall struct{ sessionID, convID string }

type fakeAIAgentHook struct {
	fakeReturnHook
	disabled []disabledHookCall
}

func (h *fakeAIAgentHook) AssistantDisabled(_ context.Context, sess *session.Session, convID string) string {
	h.disabled = append(h.disabled, disabledHookCall{sess.ID, convID})
	return "El asistente virtual no está disponible."
}

// aiAgentSendFixture es una sesión de Néctar en AI_AGENT con el cliente de Bird real contra un falso
// Néctar: el texto del asistente sale firmado por el camino de siempre.
func aiAgentSendFixture(t *testing.T, n *nectarMessages) (*MessageWorkerPool, *session.Session, *fakeAIAgentHook, *[]bird.InboundMessage) {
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
	machine := &mockMessageProcessor{processFn: func(_ context.Context, _ *session.Session, msg bird.InboundMessage) (*statemachine.StateResult, error) {
		processed = append(processed, msg)
		// La máquina real pasa por el horario hasta el menú.
		return &statemachine.StateResult{NextState: statemachine.StateMainMenu, Messages: []statemachine.OutboundMessage{
			&statemachine.ButtonMessage{Text: "Menú principal", Buttons: []statemachine.Button{{Text: "Agendar", Payload: "agendar"}}},
		}}, nil
	}}
	pool := NewMessageWorkerPool(1, 10)
	pool.SetDependencies(sm, bc, machine)
	hook := &fakeAIAgentHook{}
	pool.SetAIAgentReturnHook(hook)
	return pool, sess, hook, &processed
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
	pool, sess, hook, _ := aiAgentSendFixture(t, n)
	pool.sendAndSave(context.Background(), sess, sess.PhoneNumber, assistantReply())
	if got := n.authors(); len(got) != 1 || got[0] != "assistant" {
		t.Fatalf("autores: %v", got)
	}
	if sess.CurrentState != statemachine.StateAIAgent || len(hook.disabled) != 0 {
		t.Fatalf("estado %s, apagados %v", sess.CurrentState, hook.disabled)
	}
}

// Empalme punto 2: 409 assistant_disabled = el admin lo apagó y el texto NO salió. El bot deja al
// asistente (bitácora «disabled»), y manda SIN author un aviso breve y el menú.
func TestSend_AssistantDisabledResendsPlain(t *testing.T) {
	n := &nectarMessages{disabled: true}
	pool, sess, hook, processed := aiAgentSendFixture(t, n)
	pool.sendAndSave(context.Background(), sess, sess.PhoneNumber, assistantReply())

	got := n.authors()
	if len(got) < 2 || got[0] != "assistant" {
		t.Fatalf("primero el firmado (rechazado), después lo demás: %v", got)
	}
	for _, a := range got[1:] {
		if a != nil {
			t.Fatalf("tras el 409 nada sale firmado: %v", got)
		}
	}
	n.mu.Lock()
	for _, b := range n.bodies[1:] {
		if b["text"] == "Hola, soy el asistente." {
			t.Fatalf("el texto del asistente no se reenvía: %v", b)
		}
	}
	n.mu.Unlock()
	if sess.CurrentState != statemachine.StateMainMenu {
		t.Fatalf("estado = %s, se queda en el menú", sess.CurrentState)
	}
	for _, k := range statemachine.AIAgentFlowKeys() {
		if sess.GetContext(k) != "" {
			t.Fatalf("la estancia se borra: %s", k)
		}
	}
	if sess.GetContext(statemachine.CtxEscalationReason) != "" {
		t.Fatal("la escalación que trajo al asistente se borra")
	}
	if sess.GetContext(statemachine.CtxAIAgentEntries) == "" {
		t.Fatal("el contador de entradas se conserva")
	}
	if len(hook.disabled) != 1 || hook.disabled[0].convID != "91" {
		t.Fatalf("la bitácora se cierra como apagada: %v", hook.disabled)
	}
	if len(*processed) != 1 || (*processed)[0].Text != "__resume__" {
		t.Fatalf("el menú sale con el turno sin dato: %v", *processed)
	}
}

// Si el turno ya salía del asistente (despedida + menú), el 409 solo reenvía ese texto sin firma.
func TestSend_AssistantDisabledOnFarewellResendsSameTextPlain(t *testing.T) {
	n := &nectarMessages{disabled: true}
	pool, sess, hook, processed := aiAgentSendFixture(t, n)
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
	if len(hook.disabled) != 0 || len(*processed) != 0 || sess.CurrentState != statemachine.StateMainMenu {
		t.Fatalf("nada más cambia: hook=%v processed=%v estado=%s", hook.disabled, *processed, sess.CurrentState)
	}
}
