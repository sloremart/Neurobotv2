package handlers

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// fakeAIAgent es un asistente de prueba: Admits y Enter los decide cada prueba.
type fakeAIAgent struct {
	admitsFn    func(*session.Session, sm.AIAgentEntry) bool
	enterFn     func(*session.Session, sm.AIAgentEntry) (*sm.StateResult, error)
	turnFn      func(*session.Session, bird.InboundMessage) (*sm.StateResult, error)
	admitsCalls int
	enterCalls  int
	lastEntry   sm.AIAgentEntry
	// disabled es Néctar sin assistant_enabled: Admits sigue igual, pero no se ofrece.
	disabled bool
}

func (f *fakeAIAgent) Offerable(ctx context.Context, sess *session.Session, e sm.AIAgentEntry) bool {
	return f.Admits(ctx, sess, e) && !f.disabled
}

func (f *fakeAIAgent) Admits(_ context.Context, sess *session.Session, e sm.AIAgentEntry) bool {
	f.admitsCalls++
	f.lastEntry = e
	if f.admitsFn == nil {
		return true
	}
	return f.admitsFn(sess, e)
}

func (f *fakeAIAgent) Enter(_ context.Context, sess *session.Session, e sm.AIAgentEntry, _ bird.InboundMessage) (*sm.StateResult, error) {
	f.enterCalls++
	f.lastEntry = e
	if f.enterFn == nil {
		return enteredResult(e), nil
	}
	return f.enterFn(sess, e)
}

func (f *fakeAIAgent) Turn(_ context.Context, sess *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
	if f.turnFn == nil {
		return sm.NewResult(sm.StateAIAgent), nil
	}
	return f.turnFn(sess, msg)
}

// enteredResult imita la entrada real: AI_AGENT con la presentación, la estancia y el contador.
func enteredResult(e sm.AIAgentEntry) *sm.StateResult {
	return sm.NewResult(sm.StateAIAgent).
		WithText("Soy el asistente virtual de Neuro.").
		WithContext(sm.CtxAIAgentEntries, `{"`+e.Step+`":1,"_total":1}`).
		WithContext(sm.CtxAIAgentReason, e.Reason).
		WithContext(sm.CtxAIAgentStep, e.Step).
		WithEvent("ai_agent_entered", map[string]interface{}{"reason": e.Reason, "step": e.Step})
}

// handOffResult imita el hand-off inmediato de Enter (Néctar apagado, mes lleno, modelo caído).
func handOffResult(e sm.AIAgentEntry) *sm.StateResult {
	return sm.NewResult(sm.StateEscalateToAgent).
		WithEscalationText("", sm.EscalationNoticeText).
		WithClearCtx(sm.AIAgentFlowKeys()...).
		WithContext(sm.CtxAIAgentHandoff, "1").
		WithContext(sm.CtxAIAgentEntries, `{"`+e.Step+`":1,"_total":1}`).
		WithContext(sm.CtxEscalationReason, e.Reason).
		WithEvent("ai_agent_entered", map[string]interface{}{"reason": e.Reason, "step": e.Step}).
		WithEvent("ai_agent_handed_to_person", map[string]interface{}{"cause": "disabled", "step": e.Step})
}

// stuckStepHandler es un paso que agota sus reintentos: escala con el aviso de siempre.
func stuckStepHandler() sm.StateHandler {
	return func(context.Context, *session.Session, bird.InboundMessage) (*sm.StateResult, error) {
		return sm.NewResult(sm.StateEscalateToAgent).
			WithText(sm.EscalationNoticeText).
			WithContext(sm.CtxEscalationReason, sm.EscalationReasonMaxRetries), nil
	}
}

// aiAgentMachine arma la escalación de Néctar con recuperación espía, el asistente dado y un paso
// ASK_DOCUMENT que escala.
func aiAgentMachine(t *testing.T, agent sm.AIAgent) (*sm.Machine, *fakeNectarBridge, *spyRecovery) {
	t.Helper()
	m, nb := nectarMachine(t, testEscalationConfig(), nil)
	rec := &spyRecovery{}
	m.SetRecoveryCoordinator(rec)
	if agent != nil {
		m.SetAIAgent(agent)
	}
	m.Register(sm.StateAskDocument, stuckStepHandler())
	return m, nb, rec
}

// stuckSession es una sesión de Néctar en ASK_DOCUMENT (el paso que escala).
func stuckSession() *session.Session {
	sess := nectarSession(false)
	sess.CurrentState = sm.StateAskDocument
	return sess
}

func processOrFail(t *testing.T, m *sm.Machine, sess *session.Session) *sm.StateResult {
	t.Helper()
	res, err := m.Process(context.Background(), sess, nectarMsg())
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func messageTexts(res *sm.StateResult) []string {
	var out []string
	for _, msg := range res.Messages {
		if tm, ok := msg.(*sm.TextMessage); ok {
			out = append(out, tm.Text)
		}
	}
	return out
}

// El asistente entra antes de la recuperación IA y del gate de asesores: ni una ni otro se
// consultan, el aviso de conexión no sale y la entrada no suma al tope de escalaciones.
func TestEscalate_EntersAIAgentBeforeRecoveryAndGate(t *testing.T) {
	agent := &fakeAIAgent{}
	m, nb, rec := aiAgentMachine(t, agent)
	nb.unavailable = true // el gate desviaría si llegara a consultarse

	res := processOrFail(t, m, stuckSession())

	if res.NextState != sm.StateAIAgent {
		t.Fatalf("debe quedar con el asistente, got %s", res.NextState)
	}
	if rec.called {
		t.Fatal("con el asistente entrando, la recuperación IA no corre")
	}
	if nb.availableCalls != 0 || len(nb.escalations) != 0 {
		t.Fatalf("ni disponibilidad ni escalación: %d consultas, %d escalaciones", nb.availableCalls, len(nb.escalations))
	}
	want := sm.AIAgentEntry{Reason: sm.EscalationReasonMaxRetries, Step: sm.StateAskDocument}
	if agent.lastEntry != want {
		t.Fatalf("entrada: %+v, quiero %+v", agent.lastEntry, want)
	}
	if slices.Contains(messageTexts(res), sm.EscalationNoticeText) {
		t.Fatalf("el aviso de conexión no sale al entrar al asistente: %v", messageTexts(res))
	}
	if _, ok := res.UpdateCtx[sm.CtxEscalationCount]; ok {
		t.Fatal("entrar al asistente no suma al tope de escalaciones")
	}
	if res.UpdateCtx[sm.CtxAIAgentStep] != sm.StateAskDocument || hasClear(res, sm.CtxAIAgentStep) {
		t.Fatalf("la estancia se conserva: ctx=%v clear=%v", res.UpdateCtx, res.ClearCtx)
	}
	if hasClear(res, sm.CtxEscalationReason) {
		t.Fatal("el motivo de la escalación se conserva hasta su salida real (hand-off a una persona)")
	}
}

// El paso guardado es el real: con el paciente pidiendo la persona, PatientAsked viaja.
func TestEscalate_EntryCarriesPatientAsked(t *testing.T) {
	agent := &fakeAIAgent{}
	m, _, _ := aiAgentMachine(t, agent)
	sess := stuckSession()
	sess.SetContext(sm.CtxPatientAskedForAgent, "1")
	processOrFail(t, m, sess)
	if !agent.lastEntry.PatientAsked || agent.lastEntry.Step != sm.StateAskDocument {
		t.Fatalf("entrada: %+v", agent.lastEntry)
	}
}

// A la tercera vez en el mismo paso (dos entradas ya) el asistente no admite y la escalación sigue
// como hoy, a una persona.
func TestEscalate_ThirdTimeSameStepGoesToPerson(t *testing.T) {
	agent := &fakeAIAgent{admitsFn: func(sess *session.Session, e sm.AIAgentEntry) bool {
		inStep, _ := sm.AIAgentEntryCount(sess, e.Step)
		return inStep < 2
	}}
	m, _, rec := aiAgentMachine(t, agent)
	sess := stuckSession()
	sess.SetContext(sm.CtxAIAgentEntries, `{"ASK_DOCUMENT":2,"_total":2}`)

	res := processOrFail(t, m, sess)

	if agent.enterCalls != 0 {
		t.Fatal("sin admisión no se entra")
	}
	// Como hoy: la recuperación IA tiene su oportunidad y, sin ella, una persona.
	if !rec.called {
		t.Fatal("la escalación sigue como hoy (recuperación IA)")
	}
	m2, nb2, _ := aiAgentMachine(t, agent)
	m2.SetRecoveryCoordinator(nil)
	sess2 := stuckSession()
	sess2.SetContext(sm.CtxAIAgentEntries, `{"ASK_DOCUMENT":2,"_total":2}`)
	res2 := processOrFail(t, m2, sess2)
	if res2.NextState != sm.StateEscalated || len(nb2.escalations) != 1 {
		t.Fatalf("debe escalar a una persona: %s %d", res2.NextState, len(nb2.escalations))
	}
	if hasClear(res, sm.CtxAIAgentEntries) {
		t.Fatal("el contador de entradas no se borra")
	}
}

// Si el caso viene del asistente (CtxAIAgentHandoff), va a una persona sin ofrecérselo otra vez, y
// la marca se borra al salir para que una escalación posterior pueda ofrecerlo.
func TestEscalate_HandoffFlagSkipsAgent(t *testing.T) {
	agent := &fakeAIAgent{}
	m, nb, rec := aiAgentMachine(t, agent)
	sess := nectarSession(false)
	sess.SetContext(sm.CtxPreAutoState, sm.StateAskDocument)
	sess.SetContext(sm.CtxAIAgentHandoff, "1")

	res := processOrFail(t, m, sess)

	if agent.admitsCalls != 0 || agent.enterCalls != 0 {
		t.Fatal("con la marca del asistente no se le ofrece el caso")
	}
	if rec.called {
		t.Fatal("tampoco la recuperación IA")
	}
	if res.NextState != sm.StateEscalated || len(nb.escalations) != 1 {
		t.Fatalf("a una persona: %s %d", res.NextState, len(nb.escalations))
	}
	if !hasClear(res, sm.CtxAIAgentHandoff) {
		t.Fatalf("la marca se borra en la salida entregada: %v", res.ClearCtx)
	}
}

// La marca también se borra en una salida desviada (sin asesores).
func TestEscalate_HandoffFlagClearedOnDivertedExit(t *testing.T) {
	m, nb, _ := aiAgentMachine(t, &fakeAIAgent{})
	nb.unavailable = true
	sess := nectarSession(false)
	sess.SetContext(sm.CtxPreAutoState, sm.StateAskDocument)
	sess.SetContext(sm.CtxAIAgentHandoff, "1")

	res := processOrFail(t, m, sess)

	if !hasEvent(res, "escalation_no_agents") {
		t.Fatalf("debe desviarse: %+v", res.Events)
	}
	if !hasClear(res, sm.CtxAIAgentHandoff) {
		t.Fatalf("la marca se borra en la salida desviada: %v", res.ClearCtx)
	}
}

// Sin asistente la escalación es la de hoy: igual a la de un asistente que no admite.
func TestEscalate_NilAgentUnchanged(t *testing.T) {
	run := func(agent sm.AIAgent) (*sm.StateResult, *fakeNectarBridge, *spyRecovery) {
		m, nb, rec := aiAgentMachine(t, agent)
		return processOrFail(t, m, stuckSession()), nb, rec
	}
	without, nbWithout, recWithout := run(nil)
	declining, nbDeclining, _ := run(&fakeAIAgent{admitsFn: func(*session.Session, sm.AIAgentEntry) bool { return false }})

	if !recWithout.called {
		t.Fatal("sin asistente la recuperación IA corre como hoy")
	}
	if without.NextState != declining.NextState ||
		!reflect.DeepEqual(messageTexts(without), messageTexts(declining)) ||
		!reflect.DeepEqual(without.UpdateCtx, declining.UpdateCtx) ||
		!reflect.DeepEqual(without.ClearCtx, declining.ClearCtx) ||
		!reflect.DeepEqual(nbWithout.events, nbDeclining.events) {
		t.Fatalf("sin asistente:\n%+v\ncon asistente que no admite:\n%+v", without, declining)
	}
}

// Sin recuperación IA tampoco cambia nada: sin asistente escala a una persona como hoy.
func TestEscalate_NilAgentEscalatesAsToday(t *testing.T) {
	m, nb := nectarMachine(t, testEscalationConfig(), nil)
	m.Register(sm.StateAskDocument, stuckStepHandler())
	res := processOrFail(t, m, stuckSession())
	if res.NextState != sm.StateEscalated || len(nb.escalations) != 1 {
		t.Fatalf("a una persona como hoy: %s %d", res.NextState, len(nb.escalations))
	}
}

// Un dato del agente que no sirvió lo corrige un agente: el asistente no entra.
func TestEscalate_AgentInputRejectionSkipsAgent(t *testing.T) {
	agent := &fakeAIAgent{}
	m, nb, _ := aiAgentMachine(t, agent)
	sess := nectarSession(false)
	sess.SetContext(sm.CtxPreAutoState, sm.StateAskDocument)
	raw, err := sm.EncodeRejection(sm.PersistedRejection{Reason: "documento inválido", Attempt: 1, Echo: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	sess.SetContext(sm.CtxAgentInputRejection, raw)

	res := processOrFail(t, m, sess)

	if agent.admitsCalls != 0 || agent.enterCalls != 0 {
		t.Fatal("el asistente no entra sobre un dato rechazado del agente")
	}
	if res.NextState != sm.StateEscalated || len(nb.escalations) != 1 {
		t.Fatalf("a una persona: %s %d", res.NextState, len(nb.escalations))
	}
}

// «Seguir esperando» pidió volver a la cola: el asistente no entra.
func TestEscalate_RetakeWaitSkipsAgent(t *testing.T) {
	agent := &fakeAIAgent{}
	m, _, _ := aiAgentMachine(t, agent)
	sess := nectarSession(false)
	sess.SetContext(sm.CtxPreAutoState, sm.StateAskDocument)
	sess.SetContext(sm.CtxRetakeWaitTurn, "1")
	processOrFail(t, m, sess)
	if agent.admitsCalls != 0 {
		t.Fatal("el asistente no entra cuando el paciente eligió seguir esperando")
	}
}

// El paso guardado nunca es AI_AGENT ni la propia escalación: sin paso real no se entra.
func TestEscalate_NoRealStepSkipsAgent(t *testing.T) {
	for _, pre := range []string{sm.StateAIAgent, sm.StateEscalated, sm.StateEscalateToAgent} {
		agent := &fakeAIAgent{}
		m, _, _ := aiAgentMachine(t, agent)
		sess := nectarSession(false)
		sess.SetContext(sm.CtxPreAutoState, pre)
		processOrFail(t, m, sess)
		if agent.admitsCalls != 0 {
			t.Fatalf("pre=%s: sin paso real el asistente no entra", pre)
		}
	}
}

// El tope de 3 escalaciones corre antes que el asistente.
func TestEscalate_CapStillFirst(t *testing.T) {
	agent := &fakeAIAgent{}
	m, _, _ := aiAgentMachine(t, agent)
	sess := stuckSession()
	sess.SetContext(sm.CtxPatientAskedForAgent, "1")
	sess.SetContext(sm.CtxEscalationCount, "3")

	res := processOrFail(t, m, sess)

	if res.NextState != sm.StateFallbackMenu || !hasEvent(res, "escalation_cap_reached") {
		t.Fatalf("el tope corta primero: %s %+v", res.NextState, res.Events)
	}
	if agent.admitsCalls != 0 {
		t.Fatal("tras el tope no se consulta al asistente")
	}
}

// Si Enter pasa el caso a una persona en el acto (Néctar lo apagó, mes lleno, modelo caído), la
// escalación sigue la de siempre en la misma llamada: sin recuperación IA, con un solo aviso, el
// contador de entradas guardado, los eventos del asistente y la marca borrada al salir.
func TestEscalate_EnterHandOffContinuesEscalation(t *testing.T) {
	agent := &fakeAIAgent{enterFn: func(_ *session.Session, e sm.AIAgentEntry) (*sm.StateResult, error) {
		return handOffResult(e), nil
	}}
	m, nb, rec := aiAgentMachine(t, agent)
	sess := stuckSession()
	sess.SetContext(sm.CtxPatientAskedForAgent, "1")

	res := processOrFail(t, m, sess)

	if rec.called {
		t.Fatal("tras el hand-off del asistente no corre la recuperación IA")
	}
	if res.NextState != sm.StateEscalated || len(nb.escalations) != 1 {
		t.Fatalf("debe escalar a una persona: %s %d", res.NextState, len(nb.escalations))
	}
	// Los mismos mensajes que la escalación sin asistente: el aviso de Enter no se suma al de siempre.
	base, nbBase := nectarMachine(t, testEscalationConfig(), nil)
	base.Register(sm.StateAskDocument, stuckStepHandler())
	baseSess := stuckSession()
	baseSess.SetContext(sm.CtxPatientAskedForAgent, "1")
	baseRes := processOrFail(t, base, baseSess)
	if !reflect.DeepEqual(messageTexts(res), messageTexts(baseRes)) || !reflect.DeepEqual(nb.texts(), nbBase.texts()) {
		t.Fatalf("mensajes: %v / puente %v; sin asistente: %v / puente %v",
			messageTexts(res), nb.texts(), messageTexts(baseRes), nbBase.texts())
	}
	if res.UpdateCtx[sm.CtxAIAgentEntries] == "" {
		t.Fatalf("el contador de entradas se guarda: %v", res.UpdateCtx)
	}
	if _, ok := res.UpdateCtx[sm.CtxAIAgentHandoff]; ok || !hasClear(res, sm.CtxAIAgentHandoff) {
		t.Fatalf("la marca se borra al salir: ctx=%v clear=%v", res.UpdateCtx, res.ClearCtx)
	}
	if !hasEvent(res, "ai_agent_handed_to_person") || !hasEvent(res, "escalated_to_agent") {
		t.Fatalf("eventos del asistente y de la escalación: %+v", res.Events)
	}
	if res.UpdateCtx[sm.CtxEscalationCount] != "1" {
		t.Fatalf("la escalación a la persona suma una vez al tope: %v", res.UpdateCtx[sm.CtxEscalationCount])
	}
}

// Un error de Enter tampoco deja al paciente sin escalación: sigue la de siempre, sin recuperación IA.
func TestEscalate_EnterErrorContinuesEscalation(t *testing.T) {
	agent := &fakeAIAgent{enterFn: func(*session.Session, sm.AIAgentEntry) (*sm.StateResult, error) {
		return nil, errors.New("store caído")
	}}
	m, nb, rec := aiAgentMachine(t, agent)

	res := processOrFail(t, m, stuckSession())

	if rec.called {
		t.Fatal("tras un error del asistente no corre la recuperación IA")
	}
	if res.NextState != sm.StateEscalated || len(nb.escalations) != 1 {
		t.Fatalf("debe escalar a una persona: %s %d", res.NextState, len(nb.escalations))
	}
	if !hasClear(res, sm.CtxAIAgentHandoff) {
		t.Fatalf("la marca se borra al salir: %v", res.ClearCtx)
	}
}

// «menú» estando en AI_AGENT sale al menú: se borran la transcripción y las claves de la estancia,
// pero el contador de entradas se conserva (Review Focus 5).
func TestMenuFromAIAgent_KeepsEntries(t *testing.T) {
	agent := &fakeAIAgent{turnFn: func(*session.Session, bird.InboundMessage) (*sm.StateResult, error) {
		// La salida real de Turn ante «menú» (aiagent.leaveToMenu).
		return sm.NewResult(sm.StateCheckBusinessHours).WithClearCtx(sm.AIAgentFlowKeys()...), nil
	}}
	m := sm.NewMachine()
	sm.RegisterInterceptors(m)
	m.SetAIAgent(agent)
	RegisterGreetingHandlers(m, sampleConfig(), nil)

	sess := nectarSession(false)
	sess.CurrentState = sm.StateAIAgent
	sess.SetContext(sm.CtxAIAgentEntries, `{"ASK_DOCUMENT":1,"_total":1}`)
	sess.SetContext(sm.CtxAIAgentTranscript, `[{"r":"patient","t":"hola"}]`)
	msg := nectarMsg()
	msg.Text = "menú"

	res, err := m.Process(context.Background(), sess, msg)
	if err != nil {
		t.Fatal(err)
	}
	if hasClear(res, "__all__") || hasClear(res, sm.CtxAIAgentEntries) {
		t.Fatalf("el contador de entradas no se borra: %v", res.ClearCtx)
	}
	if !hasClear(res, sm.CtxAIAgentTranscript) {
		t.Fatalf("la transcripción se borra: %v", res.ClearCtx)
	}
	if sess.GetContext(sm.CtxAIAgentEntries) == "" {
		t.Fatal("el contador sigue en la sesión")
	}
}

// Entrar al asistente no borra lo que describe la escalación: si después pasa a una persona, el
// resumen sigue llevando lo último que escribió el paciente, los procedimientos sin código, la causa
// del fallo de lectura y la lista de espera; el contador de lecturas fallidas no se reinicia; y la
// marca de «el paciente pidió la persona» llega a Néctar aunque el motivo sea otro (siau).
func TestEscalate_EntryKeepsEscalationKeysForLaterHandOff(t *testing.T) {
	agent := &fakeAIAgent{turnFn: func(_ *session.Session, _ bird.InboundMessage) (*sm.StateResult, error) {
		// El hand-off real de Turn (aiagent.handOff) con el motivo guardado.
		return sm.NewResult(sm.StateEscalateToAgent).
			WithEscalationText("", sm.EscalationNoticeText).
			WithClearCtx(sm.AIAgentFlowKeys()...).
			WithContext(sm.CtxAIAgentHandoff, "1").
			WithContext(sm.CtxEscalationReason, sm.EscalationReasonSIAU), nil
	}}
	m, nb, _ := aiAgentMachine(t, agent)

	keep := map[string]string{
		sm.CtxEscalationLastInput:     "no sé qué número poner",
		sm.CtxEscalationWaitingListID: "4321",
		sm.CtxOCRFailureCause:         "timeout",
		sm.CtxOCRUnreadNames:          "RM RODILLA",
		sm.CtxOCRFailedReads:          "2",
		sm.CtxPatientAskedForAgent:    "1",
	}
	stored := map[string]string{
		sm.CtxPreAutoState:     sm.StateAskDocument,
		sm.CtxEscalationReason: sm.EscalationReasonSIAU,
	}
	for k, v := range keep {
		stored[k] = v
	}

	// Turno 1: la escalación entra al asistente.
	res := escalateTurn(t, m, stored)
	if res.NextState != sm.StateAIAgent {
		t.Fatalf("debe entrar al asistente: %s", res.NextState)
	}
	for k, v := range keep {
		if stored[k] != v {
			t.Errorf("entrar al asistente debe conservar %s (quedó %q)", k, stored[k])
		}
	}

	// Turno 2: el asistente pasa el caso a una persona (los interceptores, desde aquí: en el turno 1
	// la palabra «asesor» del mensaje de prueba reescribiría el motivo y la marca).
	sm.RegisterInterceptors(m)
	sess := nectarSession(false)
	sess.CurrentState = sm.StateAIAgent
	sess.Context = stored
	msg := nectarMsg()
	msg.Text = "quiero poner una queja"
	if _, err := m.Process(context.Background(), sess, msg); err != nil {
		t.Fatal(err)
	}
	if len(nb.escalations) != 1 {
		t.Fatalf("debe escalar a una persona: %d", len(nb.escalations))
	}
	esc := nb.escalations[0]
	if esc.Reason != "patient_asked_for_human" {
		t.Errorf("el paciente pidió la persona: reason=%q", esc.Reason)
	}
	for _, want := range []string{"no sé qué número poner", "RM RODILLA", "timeout", "4321"} {
		if !strings.Contains(esc.Summary, want) {
			t.Errorf("el resumen lleva %q:\n%s", want, esc.Summary)
		}
	}
}

// El asistente sabe al entrar si hay asesores: por lo que la escalación ya consultó o, en SIAU, por la misma
// pregunta que hará el gate. Solo dura ese turno, y no se consulta de más en los demás motivos.
func TestEscalate_EntryKnowsIfThereAreAgents(t *testing.T) {
	for name, c := range map[string]struct {
		reason      string
		asked       bool
		unavailable bool
		want        string
		calls       int
	}{
		"siau con asesores":        {sm.EscalationReasonSIAU, true, false, "1", 1},
		"siau sin asesores":        {sm.EscalationReasonSIAU, true, true, "0", 1},
		"pidió asesor y no hay":    {sm.EscalationReasonPatientAsked, true, true, "0", 0},
		"atascado: no se consulta": {sm.EscalationReasonMaxRetries, false, true, "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			got := "sin entrar"
			agent := &fakeAIAgent{enterFn: func(sess *session.Session, e sm.AIAgentEntry) (*sm.StateResult, error) {
				got = sess.GetContext(sm.CtxAIAgentAgentsTurn)
				return enteredResult(e), nil
			}}
			m, nb := handoffMachine(t, testEscalationConfig(), agent)
			nb.unavailable = c.unavailable
			m.Register(sm.StateAskDocument, func(context.Context, *session.Session, bird.InboundMessage) (*sm.StateResult, error) {
				r := sm.NewResult(sm.StateEscalateToAgent).WithContext(sm.CtxEscalationReason, c.reason)
				if c.asked {
					r.WithContext(sm.CtxPatientAskedForAgent, "1")
				}
				return r, nil
			})
			sess := stuckSession()
			res := processMsg(t, m, sess, nectarText("hola"))
			if got != c.want || nb.availableCalls != c.calls {
				t.Fatalf("asesores = %q (%d consultas), quiero %q (%d)", got, nb.availableCalls, c.want, c.calls)
			}
			if _, saved := res.UpdateCtx[sm.CtxAIAgentAgentsTurn]; saved || sess.GetContext(sm.CtxAIAgentAgentsTurn) != "" {
				t.Fatal("el dato es solo de ese turno")
			}
		})
	}
}

// Cerca del cierre o con el centro cerrado, el gate encola el caso para el próximo día hábil: el asistente lo
// sabe con la misma decisión del gate, para pasarlo en vez de decir que no hay asesores (22-dic, 17:54).
func TestEscalate_EntryKnowsTheCaseWillBeQueued(t *testing.T) {
	bogota := time.FixedZone("America/Bogota", -5*3600)
	margin := time.Date(2026, 12, 22, 17, 54, 0, 0, bogota) // martes, 6 minutos antes de cerrar
	night := time.Date(2026, 12, 22, 20, 0, 0, 0, bogota)   // martes, cerrado
	weekend := time.Date(2026, 12, 26, 15, 0, 0, 0, bogota) // sábado, cerrado hasta el lunes
	for name, c := range map[string]struct {
		now         time.Time
		reason      string
		unavailable bool
		windowOpen  bool
		want        string
	}{
		"siau en el margen":                         {margin, sm.EscalationReasonSIAU, true, true, sm.AIAgentAgentsNextDay},
		"siau de noche":                             {night, sm.EscalationReasonSIAU, false, true, sm.AIAgentAgentsNextDay},
		"pidió asesor y no hay":                     {margin, sm.EscalationReasonPatientAsked, true, true, sm.AIAgentAgentsNextDay},
		"botón de la orden":                         {margin, sm.EscalationReasonOCRAskedForAgent, true, true, sm.AIAgentAgentsNextDay},
		"la ventana de 24 h no alcanza":             {margin, sm.EscalationReasonSIAU, true, false, sm.AIAgentAgentsNone},
		"asesores conectados, sin apertura cercana": {weekend, sm.EscalationReasonSIAU, false, true, sm.AIAgentAgentsNone},
	} {
		t.Run(name, func(t *testing.T) {
			got := "sin entrar"
			agent := &fakeAIAgent{enterFn: func(sess *session.Session, e sm.AIAgentEntry) (*sm.StateResult, error) {
				got = sess.GetContext(sm.CtxAIAgentAgentsTurn)
				return handOffResult(e), nil
			}}
			m, nb := handoffMachine(t, nextDayConfig(), agent)
			nb.unavailable, nb.windowOpen = c.unavailable, c.windowOpen
			expires := c.now.Add(23 * time.Hour)
			nb.windowExpires = &expires
			m.Register(sm.StateAskDocument, func(context.Context, *session.Session, bird.InboundMessage) (*sm.StateResult, error) {
				return sm.NewResult(sm.StateEscalateToAgent).
					WithContext(sm.CtxEscalationReason, c.reason).
					WithContext(sm.CtxPatientAskedForAgent, "1"), nil
			})
			withTime(c.now, func() { processMsg(t, m, stuckSession(), nectarText("hola")) })
			if got != c.want {
				t.Fatalf("asesores = %q, quiero %q", got, c.want)
			}
			// Lo que se le dijo es lo que pasa: el asistente lo pasó en el acto y el gate decidió igual.
			if queued := len(nb.escalations) == 1; queued != (c.want == sm.AIAgentAgentsNextDay) {
				t.Fatalf("encolado = %v con la nota %q", queued, got)
			}
		})
	}
}
