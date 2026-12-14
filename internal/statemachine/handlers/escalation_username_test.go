package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Contacto de Bird con nombre de usuario (número oculto) y sin conversación en caché: la
// escalación la resuelve creando la conversación por su BSUID (Bird responde 409 con la existente),
// sin el GET del mensaje enviado ni el barrido de la lista de conversaciones.
func TestEscalation_UsernameContact_ResolvesViaCreate(t *testing.T) {
	var fetchCalls, listCalls, createCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "PATCH" && strings.Contains(r.URL.Path, "/contacts/identifiers/whatsappusername/usuario1"):
			_, _ = w.Write([]byte(`{"id":"c1","featuredIdentifiers":[{"key":"whatsapp_193596046348777","value":"CO.1abc"}]}`))
		case r.Method == "GET" && r.URL.Path == "/workspaces/ws-test/agents":
			_, _ = w.Write([]byte(`{"results":[{"id":"agent-1","displayName":"Test Agent","teams":[{"id":"team-fallback","name":"CC"}],"availability":{"status":"active","activity":"available"},"rootItemAssignedCount":0}]}`))
		case r.Method == "GET" && r.URL.Path == "/workspaces/ws-test/conversations":
			listCalls.Add(1)
			_, _ = w.Write([]byte(`{"results":[]}`))
		case r.Method == "POST" && r.URL.Path == "/workspaces/ws-test/conversations":
			createCalls.Add(1)
			w.WriteHeader(409)
			_, _ = w.Write([]byte(`{"code":"ContactAlreadyInConversation","details":{"conversationId":"conv-9"}}`))
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/messages/"):
			fetchCalls.Add(1)
			_, _ = w.Write([]byte(`{"id":"msg-ok"}`))
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/search/feed-items"):
			_, _ = w.Write([]byte(`{"results":[{"id":"fi-conv-9","feedId":"channel:ch-test","closed":false}]}`))
		default:
			_, _ = w.Write([]byte(`{"id":"msg-ok"}`))
		}
	}))
	defer srv.Close()

	rec := &mockEscalationCreator{}
	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(srv.URL), testEscalationConfig(), rec)

	sess := testSess(sm.StateEscalateToAgent)
	sess.PhoneNumber = "usuario1"
	sess.Context["patient_name"] = "Juan"
	result, err := m.Process(context.Background(), sess, bird.InboundMessage{Phone: "usuario1"})
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateEscalated {
		t.Fatalf("esperaba ESCALATED, got %s", result.NextState)
	}
	if sess.ConversationID != "conv-9" {
		t.Errorf("conversación de la sesión: got %q, want conv-9", sess.ConversationID)
	}
	if createCalls.Load() != 1 {
		t.Errorf("esperaba 1 creación por BSUID, hubo %d", createCalls.Load())
	}
	if fetchCalls.Load() != 0 {
		t.Errorf("no debe consultar el mensaje enviado (FetchMessageConversationID), hubo %d", fetchCalls.Load())
	}
	if listCalls.Load() != 0 {
		t.Errorf("no debe recorrer la lista de conversaciones, hubo %d", listCalls.Load())
	}
	if rec.calls != 1 {
		t.Errorf("esperaba 1 fila de escalación, got %d", rec.calls)
	}
}

// Si la resolución termina sin conversación, EscalateToAgentWithSummary se intenta UNA vez:
// reintentar no resuelve una conversación que no existe (solo suma esperas y barridos). Cada
// llamada con la conversación vacía hace un lookup por lista; antes hacen el suyo el pre-envío del
// aviso (resolución para enviar) y el handler.
func TestEscalation_EmptyConversationNoRetries(t *testing.T) {
	var listCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/workspaces/ws-test/agents":
			_, _ = w.Write([]byte(`{"results":[{"id":"a1","teams":[{"id":"team-fallback"}],"availability":{"status":"active"}}]}`))
		case r.Method == "GET" && r.URL.Path == "/workspaces/ws-test/conversations":
			listCalls.Add(1)
			_, _ = w.Write([]byte(`{"results":[]}`))
		case r.Method == "POST" && r.URL.Path == "/workspaces/ws-test/conversations":
			w.WriteHeader(422)
			_, _ = w.Write([]byte(`{"code":"InvalidPayload"}`))
		default:
			_, _ = w.Write([]byte(`{"id":"msg-ok"}`))
		}
	}))
	defer srv.Close()

	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(srv.URL), testEscalationConfig(), nil)

	sess := testSess(sm.StateEscalateToAgent)
	result, err := m.Process(context.Background(), sess, bird.InboundMessage{Phone: "+573001234567"})
	if err != nil {
		t.Fatal(err)
	}
	if result.NextState != sm.StateFallbackMenu {
		t.Fatalf("esperaba FALLBACK_MENU, got %s", result.NextState)
	}
	// 1 del pre-envío + 1 del handler + 1 de la única llamada a EscalateToAgentWithSummary
	// (con los 3 intentos de antes eran 5).
	if got := listCalls.Load(); got != 3 {
		t.Errorf("esperaba 3 lookups (sin reintentos de escalate), hubo %d", got)
	}
}
