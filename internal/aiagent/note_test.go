package aiagent

import (
	"context"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/llm/llmtest"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

const noteText = "Procedimiento leído: RESONANCIA DE RODILLA; candidatos 883101, 883102"

func enterWithNote(t *testing.T, reason, note string) (*llmtest.Fake, *sm.StateResult, *session.Session) {
	t.Helper()
	fake := &llmtest.Fake{Responses: []llm.Response{{Text: "¿Me cuentas más?"}}}
	a, _, _ := newTestAgent(fake)
	sess := &session.Session{ID: "sess-1", PhoneNumber: "nectar:42", CurrentState: sm.StateEscalateToAgent}
	sess.SetContext("escalation_note", note)
	r, err := a.Enter(context.Background(), sess, sm.AIAgentEntry{Reason: reason, Step: testStep}, bird.InboundMessage{ID: "m", Phone: "nectar:42", MessageType: "text", Text: "hola"})
	if err != nil {
		t.Fatal(err)
	}
	return fake, r, sess
}

func TestEnter_OrderReasonSendsNoteOnce(t *testing.T) {
	fake, r, _ := enterWithNote(t, "cups_posible_mala_lectura", noteText)
	if n := strings.Count(requestText(fake.Requests[0]), noteText); n != 1 {
		t.Fatalf("la nota debe ir una vez, fue %d", n)
	}
	if strings.Contains(fake.Requests[0].System, noteText) {
		t.Fatal("la nota no va en el prompt de sistema")
	}
	if r.UpdateCtx[sm.CtxAIAgentNote] != noteText {
		t.Fatalf("nota guardada = %q", r.UpdateCtx[sm.CtxAIAgentNote])
	}
}

func TestEnter_NonOrderReasonDoesNotSendNote(t *testing.T) {
	fake, r, _ := enterWithNote(t, "max_reintentos", noteText)
	if strings.Contains(requestText(fake.Requests[0]), noteText) || r.UpdateCtx[sm.CtxAIAgentNote] != "" {
		t.Fatal("fuera de la orden no se envía la nota")
	}
}

func TestEnter_LongNoteCapped(t *testing.T) {
	long := strings.Repeat("ñandú ", 300)
	_, r, _ := enterWithNote(t, "ocr_sin_codigo", long)
	got := r.UpdateCtx[sm.CtxAIAgentNote]
	if n := len([]rune(got)); n == 0 || n > maxNoteRunes {
		t.Fatalf("largo %d", n)
	}
	if got != strings.TrimSpace(got) || !strings.HasPrefix(long, got) {
		t.Fatalf("corte limpio: %q", got)
	}
}

func TestTurn_NoteSurvivesOverwrittenEscalationNote(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{{Text: "ok"}}}
	a, _, _ := newTestAgent(fake)
	sess := agentSession("cups_posible_mala_lectura")
	sess.SetContext(sm.CtxAIAgentNote, noteText)
	sess.SetContext("escalation_note", "otra cosa")
	if _, err := a.Turn(context.Background(), sess, textMsg("sí")); err != nil {
		t.Fatal(err)
	}
	text := requestText(fake.Requests[0])
	if strings.Count(text, noteText) != 1 || strings.Contains(text, "otra cosa") {
		t.Fatalf("la nota de la entrada debe seguir: %s", text)
	}
}

func TestTurn_NoteClearedOnExit(t *testing.T) {
	a, _, _ := newTestAgent(&llmtest.Fake{})
	sess := agentSession("cups_posible_mala_lectura")
	sess.SetContext(sm.CtxAIAgentNote, noteText)
	r, err := a.Turn(context.Background(), sess, textMsg("menú"))
	if err != nil {
		t.Fatal(err)
	}
	if !clears(r, sm.CtxAIAgentNote) {
		t.Fatal("la nota se borra al salir")
	}
}

func TestInstructions_NoteLineOnlyForOrderReasons(t *testing.T) {
	if !strings.Contains(instructions("ocr_sin_codigo", "VALIDATE_OCR"), "nota interna") {
		t.Error("en la orden se explica la nota")
	}
	if strings.Contains(instructions("max_reintentos", "ASK_DOCUMENT"), "nota interna") {
		t.Error("fuera de la orden no")
	}
}
