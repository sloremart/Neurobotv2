package bird

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// Escalación de contactos con nombre de usuario (WhatsApp con número oculto). Validado en vivo
// (2026-11-28, canal de producción): el username se resuelve a su BSUID (`whatsapp_<portfolio>` =
// `CO.1…`); POST /conversations con esa key/valor responde 409 ContactAlreadyInConversation con
// details.conversationId. Con identifierKey=whatsappusername Bird responde 422 siempre.

const testBsuidKey = "whatsapp_193596046348777"

// bsuidContactJSON es la ficha del contacto que devuelve el PATCH de resolución.
func bsuidContactJSON(value string) string {
	return `{"id":"contact-1","featuredIdentifiers":[{"key":"whatsappusername","value":"usuario1"},` +
		`{"key":"` + testBsuidKey + `","value":"` + value + `"}]}`
}

func TestResolveBsuid_RecordsAlias(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PATCH" && strings.Contains(r.URL.Path, "/contacts/identifiers/whatsappusername/usuario1") {
			_, _ = w.Write([]byte(bsuidContactJSON("CO.1abc")))
			return
		}
		w.WriteHeader(404)
	}))
	defer srv.Close()

	c := NewClientForTest(srv.URL)
	if _, _, err := c.resolveBsuid(context.Background(), "usuario1"); err != nil {
		t.Fatalf("resolveBsuid: %v", err)
	}
	// El webhook cachea la conversación bajo el BSUID (identificador del participante).
	c.CacheConversationID("CO.1abc", "conv-1")
	if got := c.GetCachedConversationID("usuario1"); got != "conv-1" {
		t.Errorf("el username debe ver la conversación de su BSUID: got %q", got)
	}
}

func TestGetCachedConversationID_E164Unchanged(t *testing.T) {
	c := NewClientForTest("http://unused")
	phone := "+573001234567"
	// Un alias para un E.164 (no debería existir) no se consulta nunca.
	c.mu.Lock()
	c.bsuidAlias = map[string]string{phone: "CO.1zzz"}
	c.mu.Unlock()
	c.CacheConversationID("CO.1zzz", "conv-alias")
	if got := c.GetCachedConversationID(phone); got != "" {
		t.Errorf("E.164 solo mira convCache[phone]: got %q", got)
	}
	c.CacheConversationID(phone, "conv-phone")
	if got := c.GetCachedConversationID(phone); got != "conv-phone" {
		t.Errorf("got %q, want conv-phone", got)
	}
}

func TestCreateConversationForPhone_UsernameUsesBsuid(t *testing.T) {
	var gotParticipant map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "PATCH" && strings.Contains(r.URL.Path, "/contacts/identifiers/whatsappusername/usuario1"):
			_, _ = w.Write([]byte(bsuidContactJSON("CO.1abc")))
		case r.Method == "POST" && r.URL.Path == "/workspaces/ws-test/conversations":
			var payload struct {
				Participants []map[string]interface{} `json:"participants"`
			}
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &payload)
			if len(payload.Participants) == 1 {
				gotParticipant = payload.Participants[0]
			}
			w.WriteHeader(409)
			_, _ = w.Write([]byte(`{"code":"ContactAlreadyInConversation","details":{"conversationId":"conv-9"}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	c := NewClientForTest(srv.URL)
	id, err := c.CreateConversationForPhone(context.Background(), "usuario1")
	if err != nil {
		t.Fatalf("no esperaba error: %v", err)
	}
	if id != "conv-9" {
		t.Errorf("got %q, want conv-9", id)
	}
	if gotParticipant["identifierKey"] != testBsuidKey || gotParticipant["identifierValue"] != "CO.1abc" {
		t.Errorf("el participante debe ir por el BSUID: %v", gotParticipant)
	}
	if got := c.GetCachedConversationID("usuario1"); got != "conv-9" {
		t.Errorf("cache del username: got %q, want conv-9", got)
	}
}

func TestCreateConversationForPhone_UsernameNoBsuidNoPost(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/conversations") {
			posts.Add(1)
			w.WriteHeader(201)
			_, _ = w.Write([]byte(`{"id":"conv-x"}`))
			return
		}
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"code":"NotFound"}`))
	}))
	defer srv.Close()

	c := NewClientForTest(srv.URL)
	if _, err := c.CreateConversationForPhone(context.Background(), "usuario1"); err == nil {
		t.Fatal("sin BSUID debe devolver error")
	}
	if posts.Load() != 0 {
		t.Errorf("sin BSUID no debe haber POST a /conversations, hubo %d", posts.Load())
	}
}

func TestLookupConversationByPhone_UsernameMatchesBsuid(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "PATCH" && strings.Contains(r.URL.Path, "/contacts/identifiers/whatsappusername/usuario1"):
			_, _ = w.Write([]byte(bsuidContactJSON("CO.1abc")))
		case r.Method == "GET" && r.URL.Path == "/workspaces/ws-test/conversations":
			_, _ = w.Write([]byte(`{"results":[` +
				`{"id":"conv-otro","featuredParticipants":[{"identifierValue":"CO.1abcd"}]},` +
				`{"id":"conv-bsuid","featuredParticipants":[{"identifierKey":"` + testBsuidKey + `","identifierValue":"CO.1abc"}]}` +
				`]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	c := NewClientForTest(srv.URL)
	id, err := c.LookupConversationByPhone("usuario1")
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if id != "conv-bsuid" {
		t.Errorf("got %q, want conv-bsuid", id)
	}
}

func TestEscalateToAgent_EmptyConversationIsSentinel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer srv.Close()

	c := NewClientForTest(srv.URL)
	_, _, err := c.EscalateToAgent(context.Background(), "", "+573001234567", "t", "T", "P", "")
	if err == nil || err.Error() != "empty conversation ID" {
		t.Fatalf("el mensaje no cambia: got %v", err)
	}
	if !errors.Is(err, ErrEmptyConversationID) {
		t.Errorf("debe ser el centinela ErrEmptyConversationID: got %v", err)
	}
}
