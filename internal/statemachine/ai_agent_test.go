package statemachine

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/session"
)

// fakeAIAgent registra las llamadas a Turn y responde con un resultado fijo en AI_AGENT.
type fakeAIAgent struct {
	turns []bird.InboundMessage
}

func (f *fakeAIAgent) Admits(context.Context, *session.Session, AIAgentEntry) bool { return true }

func (f *fakeAIAgent) Offerable(context.Context, *session.Session, AIAgentEntry) bool { return true }

func (f *fakeAIAgent) Enter(context.Context, *session.Session, AIAgentEntry, bird.InboundMessage) (*StateResult, error) {
	return NewResult(StateAIAgent), nil
}

func (f *fakeAIAgent) Turn(_ context.Context, _ *session.Session, msg bird.InboundMessage) (*StateResult, error) {
	f.turns = append(f.turns, msg)
	return NewResult(StateAIAgent).WithText("respuesta del asistente"), nil
}

// activeRecovery es una capa de recuperación IA siempre activa que cuenta sus llamadas.
type activeRecovery struct{ handled int }

func (r *activeRecovery) Active(*session.Session) bool { return true }

func (r *activeRecovery) Handle(context.Context, *session.Session, bird.InboundMessage) (*StateResult, bool) {
	r.handled++
	return NewResult(StateMainMenu), true
}

func (r *activeRecovery) TryStart(context.Context, *session.Session, bird.InboundMessage, string) (*StateResult, bool) {
	return nil, false
}

// aiAgentMachine arma una máquina con los interceptores reales y un paso de escalación falso que
// anota lo que vio (el paso de origen y el motivo).
func aiAgentMachine(agent AIAgent) (*Machine, *map[string]string) {
	m := NewMachine()
	RegisterInterceptors(m)
	m.SetAIAgent(agent)
	seen := map[string]string{}
	m.Register(StateEscalateToAgent, func(_ context.Context, sess *session.Session, _ bird.InboundMessage) (*StateResult, error) {
		seen["pre"] = sess.GetContext(CtxPreAutoState)
		seen["reason"] = sess.GetContext(CtxEscalationReason)
		seen["asked"] = sess.GetContext(CtxPatientAskedForAgent)
		seen["handoff"] = sess.GetContext(CtxAIAgentHandoff)
		for _, k := range AIAgentFlowKeys() {
			if k != CtxAIAgentHandoff && sess.GetContext(k) != "" {
				seen["leftover"] = k
			}
		}
		return NewResult(StateEscalated), nil
	})
	m.Register(StateEscalated, func(context.Context, *session.Session, bird.InboundMessage) (*StateResult, error) {
		return NewResult(StateEscalated), nil
	})
	m.Register(StateMainMenu, func(context.Context, *session.Session, bird.InboundMessage) (*StateResult, error) {
		return NewResult(StateMainMenu).WithText("menú"), nil
	})
	return m, &seen
}

func TestAIAgentInterceptor_NilAgentIsNoop(t *testing.T) {
	ctx := context.Background()

	// Agente puesto pero la sesión está en otro paso: no intercepta.
	m := NewMachine()
	agent := &fakeAIAgent{}
	m.SetAIAgent(agent)
	if r, ok := AIAgentInterceptor(m)(ctx, newSess(StateAskDocument), textMsg("hola")); ok || r != nil {
		t.Fatalf("otro paso: interceptó (%v)", r)
	}
	if len(agent.turns) != 0 {
		t.Fatalf("Turn llamado %d veces fuera de AI_AGENT", len(agent.turns))
	}

	// Sin agente y fuera de AI_AGENT: tampoco.
	m2 := NewMachine()
	if m2.AIAgent() != nil {
		t.Fatal("una máquina nueva debe arrancar sin asistente")
	}
	if r, ok := AIAgentInterceptor(m2)(ctx, newSess(StateAskDocument), textMsg("hola")); ok || r != nil {
		t.Fatalf("sin agente: interceptó (%v)", r)
	}
}

func TestAIAgentInterceptor_RoutesTurn(t *testing.T) {
	for _, text := range []string{"tengo una duda", "asesor", "ayuda", "quiero hablar con un humano"} {
		t.Run(text, func(t *testing.T) {
			agent := &fakeAIAgent{}
			m, _ := aiAgentMachine(agent)
			rec := &activeRecovery{}
			m.SetRecoveryCoordinator(rec)
			sess := newSess(StateAIAgent)
			sess.SetContext(CtxLastBotMsg, "¿Cuál es tu documento?")

			result, err := m.Process(context.Background(), sess, textMsg(text))
			if err != nil {
				t.Fatalf("Process: %v", err)
			}
			if len(agent.turns) != 1 {
				t.Fatalf("Turn llamado %d veces, esperaba 1", len(agent.turns))
			}
			if rec.handled != 0 {
				t.Fatal("la recuperación IA no debe correr en AI_AGENT")
			}
			if result.NextState != StateAIAgent {
				t.Fatalf("NextState = %s, esperaba AI_AGENT (ni escalación ni «ayuda»)", result.NextState)
			}
			if len(result.Messages) != 1 || OutboundText(result.Messages[0]) != "respuesta del asistente" {
				t.Fatalf("mensajes = %v", result.Messages)
			}
		})
	}
}

func TestAIAgentInterceptor_UnsupportedMediaRunsFirst(t *testing.T) {
	agent := &fakeAIAgent{}
	m, _ := aiAgentMachine(agent)
	sess := newSess(StateAIAgent)

	result, err := m.Process(context.Background(), sess, typedMsg("audio"))
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	if len(agent.turns) != 0 {
		t.Fatal("un audio no debe llegar al asistente")
	}
	if result.NextState != StateAIAgent {
		t.Fatalf("NextState = %s", result.NextState)
	}
	if len(result.Events) == 0 || result.Events[0].Type != "unsupported_message" {
		t.Fatalf("esperaba el aviso de siempre (unsupported_message), eventos = %v", result.Events)
	}
}

func TestAIAgentInterceptor_ImageReachesTurn(t *testing.T) {
	for _, kind := range []string{"image", "document"} {
		t.Run(kind, func(t *testing.T) {
			agent := &fakeAIAgent{}
			m, _ := aiAgentMachine(agent)
			sess := newSess(StateAIAgent)
			msg := typedMsg(kind)
			msg.ImageURL = "https://example.test/orden.jpg"
			msg.DocumentURL = "https://example.test/orden.pdf"

			if _, err := m.Process(context.Background(), sess, msg); err != nil {
				t.Fatalf("Process: %v", err)
			}
			if len(agent.turns) != 1 || agent.turns[0].MessageType != kind {
				t.Fatalf("Turn = %v, esperaba la %s", agent.turns, kind)
			}
			if len(StashedOrderURLs(sess)) != 0 {
				t.Fatal("la imagen no debe guardarse como orden fuera de contexto")
			}
		})
	}
}

func TestAIAgentInterceptor_AgentRemovedEscalates(t *testing.T) {
	m, seen := aiAgentMachine(nil)
	sess := newSess(StateAIAgent)
	sess.SetContext(CtxAIAgentReason, EscalationReasonPatientAsked)
	sess.SetContext(CtxAIAgentStep, StateAskDocument)
	sess.SetContext(CtxAIAgentTranscript, `[{"role":"user","text":"hola"}]`)
	sess.SetContext(CtxAIAgentTurns, "3")
	sess.SetContext(CtxAIAgentEntries, `{"ASK_DOCUMENT":1,"_total":1}`)

	result, err := m.Process(context.Background(), sess, textMsg("sigo esperando"))
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	if result.NextState != StateEscalated {
		t.Fatalf("NextState = %s, esperaba pasar por ESCALATE_TO_AGENT hasta ESCALATED", result.NextState)
	}
	if (*seen)["pre"] != StateAskDocument {
		t.Errorf("paso de origen = %q, esperaba %s (el retorno del asesor vuelve ahí)", (*seen)["pre"], StateAskDocument)
	}
	if (*seen)["reason"] != EscalationReasonPatientAsked {
		t.Errorf("motivo = %q", (*seen)["reason"])
	}
	if (*seen)["asked"] != "1" {
		t.Errorf("el paciente pidió el asesor: falta la marca")
	}
	if k := (*seen)["leftover"]; k != "" {
		t.Errorf("la escalación vio la clave %s del asistente", k)
	}
	if (*seen)["handoff"] != "1" {
		t.Error("la escalación de respaldo debe ver la marca de pase a persona (no se le vuelve a ofrecer al asistente)")
	}
	if result.UpdateCtx[CtxAIAgentHandoff] != "1" {
		t.Errorf("la marca de pase a persona debe quedar puesta en la sesión: %v", result.UpdateCtx)
	}
	for _, k := range AIAgentFlowKeys() {
		if !slices.Contains(result.ClearCtx, k) {
			t.Errorf("el resultado no borra %s", k)
		}
	}
	if slices.Contains(result.ClearCtx, CtxAIAgentEntries) {
		t.Error("las entradas del asistente no se borran al salir")
	}
	if sess.GetContext(CtxAIAgentEntries) == "" {
		t.Error("las entradas del asistente desaparecieron de la sesión")
	}
	if len(result.Messages) == 0 || OutboundText(result.Messages[0]) != EscalationNoticeText {
		t.Errorf("esperaba el aviso de siempre al escalar, mensajes = %v", result.Messages)
	}
}

func TestAIAgentInterceptor_AgentRemovedWithoutStepFallsBackToMainMenu(t *testing.T) {
	m, seen := aiAgentMachine(nil)
	sess := newSess(StateAIAgent)
	sess.SetContext(CtxAIAgentReason, EscalationReasonMaxRetries)

	if _, err := m.Process(context.Background(), sess, textMsg("hola")); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if (*seen)["pre"] != StateMainMenu {
		t.Errorf("sin paso guardado el origen debe ser el menú principal, fue %q", (*seen)["pre"])
	}
	if (*seen)["reason"] != EscalationReasonMaxRetries {
		t.Errorf("motivo = %q", (*seen)["reason"])
	}
	if (*seen)["asked"] != "" {
		t.Error("max_reintentos no es un pedido del paciente")
	}
}

// El mensaje virtual de una devolución rechazada llega al asistente tal cual: ningún interceptor
// anterior ni la traducción de títulos escritos (typed_reply) lo toman, aunque la sesión guarde
// los botones del paso de origen.
func TestAIAgentReturnRejectedText_ReachesTurnUnchanged(t *testing.T) {
	agent := &fakeAIAgent{}
	m, _ := aiAgentMachine(agent)
	rec := &activeRecovery{}
	m.SetRecoveryCoordinator(rec)
	sess := newSess(StateAIAgent)
	sess.SetContext(CtxShownButtons, `{"state":"ASK_DOCUMENT","buttons":{"confirmar":"confirm"}}`)
	msg := bird.InboundMessage{ID: "ai-return-rejected-x-1", MessageType: "text", Text: AIAgentReturnRejectedText}

	if _, err := m.Process(context.Background(), sess, msg); err != nil {
		t.Fatal(err)
	}
	if len(agent.turns) != 1 {
		t.Fatalf("Turn llamado %d veces", len(agent.turns))
	}
	got := agent.turns[0]
	if got.Text != AIAgentReturnRejectedText || got.IsPostback || got.MessageType != "text" {
		t.Fatalf("el mensaje cambió: %#v", got)
	}
	if rec.handled != 0 {
		t.Fatal("la recuperación IA no lo ve")
	}
}

func TestAIAgentEntryCount(t *testing.T) {
	cases := []struct {
		name, raw, step string
		inStep, total   int
	}{
		{"ausente", "", StateAskDocument, 0, 0},
		{"roto", "{no es json", StateAskDocument, 0, 0},
		{"con valores", `{"ASK_DOCUMENT":2,"SHOW_SLOTS":1,"_total":3}`, StateAskDocument, 2, 3},
		{"otro paso", `{"ASK_DOCUMENT":2,"_total":2}`, StateShowSlots, 0, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sess := newSess(StateAskDocument)
			if c.raw != "" {
				sess.SetContext(CtxAIAgentEntries, c.raw)
			}
			in, total := AIAgentEntryCount(sess, c.step)
			if in != c.inStep || total != c.total {
				t.Fatalf("got (%d,%d), want (%d,%d)", in, total, c.inStep, c.total)
			}
		})
	}
}

func TestAIAgentFlowKeys_ExcludesEntries(t *testing.T) {
	keys := AIAgentFlowKeys()
	if slices.Contains(keys, CtxAIAgentEntries) {
		t.Fatal("AIAgentFlowKeys no debe incluir las entradas: no se borran al salir")
	}
	want := []string{
		CtxAIAgentReason, CtxAIAgentStep, CtxAIAgentTranscript, CtxAIAgentStartedAt, CtxAIAgentTurns,
		CtxAIAgentConvID, CtxAIAgentOrderURL, CtxAIAgentOrderCandidates, CtxAIAgentHandoff, CtxAIAgentReturnRejected,
		CtxAIAgentReturnRejections, CtxAIAgentNote, CtxAIAgentLastTurnAt, CtxAIAgentHandoffTalk, CtxAIAgentReturnMessage, CtxAIAgentUnpresented,
		CtxAIAgentUnattended,
	}
	for _, k := range want {
		if !slices.Contains(keys, k) {
			t.Errorf("falta %s", k)
		}
	}
	if len(keys) != len(want) {
		t.Errorf("AIAgentFlowKeys = %v", keys)
	}
	if CtxAIAgentEntries != "ai_agent_entries" || CtxAIAgentHandoff != "ai_agent_handoff" {
		t.Error("los literales de las claves son contrato")
	}
}

func TestAIAgentState_IsInteractive(t *testing.T) {
	if StateAIAgent != "AI_AGENT" {
		t.Fatalf("StateAIAgent = %q", StateAIAgent)
	}
	if IsAutomatic(StateAIAgent) {
		t.Fatal("AI_AGENT espera al paciente: debe ser interactivo")
	}
	if _, ok := stateTypes[StateAIAgent]; !ok {
		t.Fatal("AI_AGENT debe estar declarado en stateTypes")
	}
}

func TestTextMessage_AuthorZeroValue(t *testing.T) {
	r := NewResult(StateMainMenu).WithText("hola")
	tm, ok := r.Messages[0].(*TextMessage)
	if !ok || tm.Author != "" {
		t.Fatalf("WithText debe dejar Author vacío: %#v", r.Messages[0])
	}
	if AuthorAssistant != "assistant" {
		t.Fatalf("AuthorAssistant = %q", AuthorAssistant)
	}
}

// Con el asistente, un audio recibe un solo aviso que pide escribir y repite la pregunta que quedó pendiente.
func TestAIAgentInterceptor_AudioAsksToWriteAndRepeatsTheQuestion(t *testing.T) {
	const question = "Entiendo. ¿Qué examen dice tu orden?"
	const audio = "No puedo escuchar audios. Escríbeme tu respuesta en texto, por favor."
	const other = "No puedo abrir ese tipo de mensaje. Escríbeme tu respuesta en texto, por favor."
	for _, c := range []struct{ kind, last, want string }{
		{"audio", question, audio + "\n\n" + question},
		{"sticker", question, other + "\n\n" + question},
		// El aviso anterior no se apila.
		{"audio", audio + "\n\n" + question, audio + "\n\n" + question},
		{"audio", other + "\n\n" + question, audio + "\n\n" + question},
		// Sin pregunta, o recortada al guardarla, solo el aviso.
		{"audio", "", audio},
		{"audio", audio, audio},
		{"audio", "Quedo atento.", audio},
		{"audio", "¿" + strings.Repeat("a", LastBotMsgMaxRunes-2) + "?", audio},
	} {
		agent := &fakeAIAgent{}
		m, _ := aiAgentMachine(agent)
		sess := newSess(StateAIAgent)
		sess.SetContext(CtxAIAgentTurns, "3")
		if c.last != "" {
			sess.SetContext(CtxLastBotMsg, c.last)
		}
		result, err := m.Process(context.Background(), sess, typedMsg(c.kind))
		if err != nil {
			t.Fatal(err)
		}
		if len(agent.turns) != 0 || result.NextState != StateAIAgent || result.UpdateCtx[CtxAIAgentTurns] != "" {
			t.Errorf("%s: no gasta un turno: %s %v", c.kind, result.NextState, result.UpdateCtx)
		}
		if len(result.Messages) != 1 || OutboundText(result.Messages[0]) != c.want {
			t.Errorf("%s tras %.40q: %d mensajes, %q", c.kind, c.last, len(result.Messages), OutboundText(result.Messages[0]))
		}
	}
}
