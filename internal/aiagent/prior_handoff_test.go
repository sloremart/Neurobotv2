package aiagent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/llm/llmtest"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// braked deja la sesión como la deja la escalación cuando no había asesores.
func braked(t *testing.T, sess *session.Session, r *sm.StateResult) {
	t.Helper()
	pass := r.UpdateCtx[sm.CtxAIAgentHandoffTalk]
	if pass == "" {
		t.Fatal("el pase a persona no dejó lo hablado")
	}
	for _, k := range r.ClearCtx {
		delete(sess.Context, k)
	}
	sess.SetContext(sm.CtxAIAgentPriorHandoff, pass)
	sess.CurrentState = sm.StateEscalationRetake
}

// Un pase que nadie tomó y el paciente vuelve (casos 223-224, 259-261): el modelo recibe el resumen y
// lo que contestó, en el mensaje y no en el sistema, en la entrada y en los turnos que siguen.
func TestPriorHandoff_ReachesTheModelOnReentry(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{
		{Text: "¿Es con contraste o sin contraste?"},
		toolCall("pasar_a_persona", `{"resumen":"Resonancia de rodilla con contraste, falta el código"}`),
		{Text: "En ese momento no había asesores. ¿Seguimos por aquí?"},
		{Text: "Listo."},
	}}
	a, _, _ := newTestAgent(fake)
	sess := agentSession("max_reintentos")
	r, err := a.Turn(context.Background(), sess, textMsg("mi orden es de rodilla"))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range r.UpdateCtx {
		sess.SetContext(k, v)
	}
	if r, err = a.Turn(context.Background(), sess, textMsg("con contraste")); err != nil {
		t.Fatal(err)
	}
	assertHandOff(t, r, "max_reintentos")
	braked(t, sess, r)

	a.now = func() time.Time { return time.Now().Add(12 * time.Minute) }
	r, err = a.Enter(context.Background(), sess, sm.AIAgentEntry{Reason: "max_reintentos", Step: testStep}, postbackMsg(sm.AIAgentChoicePayloadRetake))
	if err != nil {
		t.Fatal(err)
	}
	req := fake.Requests[2]
	msg := req.Messages[0].Text
	for _, want := range []string{"hace 12 minutos", "no había asesores", "Resonancia de rodilla con contraste", "paciente: con contraste", "No le preguntes de nuevo"} {
		if !strings.Contains(msg, want) {
			t.Errorf("falta %q en el mensaje al modelo:\n%s", want, msg)
		}
	}
	if strings.Contains(req.System, "rodilla") {
		t.Error("lo del paciente no va en el prompt de sistema")
	}
	if clears(r, sm.CtxAIAgentPriorHandoff) {
		t.Error("la memoria dura toda la estancia")
	}
	for k, v := range r.UpdateCtx {
		sess.SetContext(k, v)
	}
	sess.CurrentState = sm.StateAIAgent
	if _, err := a.Turn(context.Background(), sess, textMsg("ok")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fake.Requests[3].Messages[0].Text, "Resonancia de rodilla con contraste") {
		t.Error("la nota sigue en los turnos siguientes")
	}
}

// Pedir «asesor» no deja resumen: se recuerda lo hablado, y el resumen de un pase previo no se pierde.
func TestPriorHandoff_KeepsEarlierPass(t *testing.T) {
	a, _, _ := newTestAgent(&llmtest.Fake{})
	sess := agentSession(sm.EscalationReasonPatientAsked)
	sess.SetContext(sm.CtxAIAgentPriorHandoff, `{"at":"2026-12-22T10:00:00-05:00","summary":"Quiere un certificado","said":[{"r":"paciente","t":"un certificado"}]}`)
	sess.SetContext(sm.CtxAIAgentTranscript, `[{"r":"asistente","t":"¿Qué necesitas?"},{"r":"paciente","t":"lo mismo"}]`)
	r, err := a.Turn(context.Background(), sess, textMsg("asesor"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Quiere un certificado", "un certificado", "lo mismo"} {
		if !strings.Contains(r.UpdateCtx[sm.CtxAIAgentHandoffTalk], want) {
			t.Errorf("falta %q en %s", want, r.UpdateCtx[sm.CtxAIAgentHandoffTalk])
		}
	}
}

// Sin conversación (cupo lleno, Néctar apagado) no hay nada que recordar.
func TestPriorHandoff_NothingWithoutConversation(t *testing.T) {
	a, _, store := newTestAgent(&llmtest.Fake{})
	store.full = true
	sess := &session.Session{ID: "s", PhoneNumber: "nectar:42"}
	r, err := a.Enter(context.Background(), sess, sm.AIAgentEntry{Reason: "max_reintentos", Step: testStep}, textMsg("hola"))
	if err != nil {
		t.Fatal(err)
	}
	if r.UpdateCtx[sm.CtxAIAgentHandoffTalk] != "" {
		t.Fatal("no se guarda un pase sin conversación")
	}
}

// Una persona que toma la conversación deja la memoria sin uso.
func TestPriorHandoff_ClearedOnTakeover(t *testing.T) {
	a, ports, _ := newTestAgent(&llmtest.Fake{})
	ports.owns = []bool{true}
	r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola"))
	if err != nil {
		t.Fatal(err)
	}
	if !clears(r, sm.CtxAIAgentPriorHandoff) {
		t.Fatal("la toma de una persona borra la memoria del pase")
	}
}
