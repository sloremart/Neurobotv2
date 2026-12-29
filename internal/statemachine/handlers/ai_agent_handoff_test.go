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
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// PASAR A UNA PERSONA, LA RETOMA Y LA ELECCIÓN AL PEDIR ASESOR (spec
// docs/superpowers/specs/2026-12-15-agente-ia-escalacion-design.md, «Pasar a una persona»).

// detailsNectarBridge es el puente doble con las lecturas completas de Néctar: la ventana con su
// vencimiento y la disponibilidad con has_free_capacity.
type detailsNectarBridge struct {
	*fakeNectarBridge
	windowOpen    bool
	windowExpires *time.Time
	windowErr     error
	freeCapacity  *bool
	availErr      error
	windowAsks    int
	availAsks     int
}

func (b *detailsNectarBridge) Window(context.Context, int64) (bool, *time.Time, error) {
	b.windowAsks++
	return b.windowOpen, b.windowExpires, b.windowErr
}

func (b *detailsNectarBridge) Availability(context.Context, int64) (bird.NectarAvailability, error) {
	b.availAsks++
	if b.availErr != nil {
		return bird.NectarAvailability{}, b.availErr
	}
	reason := "available"
	if b.unavailable {
		reason = "none_connected"
	}
	return bird.NectarAvailability{Available: !b.unavailable, Reason: reason, HasFreeCapacity: b.freeCapacity}, nil
}

// handoffMachine arma la escalación de Néctar con las lecturas completas, el asistente dado (nil =
// apagado), los interceptores del asistente y de las palabras de escalación, y un ASK_DOCUMENT que escala.
func handoffMachine(t *testing.T, cfg *config.Config, agent sm.AIAgent) (*sm.Machine, *detailsNectarBridge) {
	t.Helper()
	client := bird.NewClientForTest("http://nectar.invalid")
	db := &detailsNectarBridge{fakeNectarBridge: &fakeNectarBridge{}}
	client.SetNectar(db)
	m := sm.NewMachine()
	RegisterEscalationHandlers(m, client, cfg, nil)
	if agent != nil {
		m.SetAIAgent(agent)
	}
	m.AddInterceptor(sm.AIAgentInterceptor(m))
	m.AddInterceptor(sm.EscalationKeywordsInterceptor())
	m.Register(sm.StateAskDocument, stuckStepHandler())
	return m, db
}

// nectarOnlyAdmits admite como el asistente real en lo que importa aquí: solo sesiones de Néctar.
func nectarOnlyAdmits(sess *session.Session, _ sm.AIAgentEntry) bool {
	return session.IsNectarSession(sess.PhoneNumber)
}

func nectarText(text string) bird.InboundMessage {
	return bird.InboundMessage{Phone: "nectar:12", ConversationID: "12", Text: text, MessageType: "text"}
}

func nectarPostback(payload string) bird.InboundMessage {
	return bird.InboundMessage{
		Phone: "nectar:12", ConversationID: "12", MessageType: "text",
		IsPostback: true, PostbackPayload: payload, Text: payload,
	}
}

func processMsg(t *testing.T, m *sm.Machine, sess *session.Session, msg bird.InboundMessage) *sm.StateResult {
	t.Helper()
	res, err := m.Process(context.Background(), sess, msg)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// saveResult deja la sesión como la dejaría SaveState: primero lo que se borra, después lo que se pone.
func saveResult(sess *session.Session, r *sm.StateResult) {
	for _, k := range r.ClearCtx {
		delete(sess.Context, k)
	}
	for k, v := range r.UpdateCtx {
		sess.SetContext(k, v)
	}
	sess.CurrentState = r.NextState
}

func buttonTitles(r *sm.StateResult) []string {
	var out []string
	for _, m := range r.Messages {
		if b, ok := m.(*sm.ButtonMessage); ok {
			out = out[:0]
			for _, btn := range b.Buttons {
				out = append(out, btn.Text)
			}
		}
	}
	return out
}

// handedOffSession es una sesión de Néctar que el asistente acaba de pasar a una persona desde ASK_DOCUMENT.
func handedOffSession() *session.Session {
	sess := stuckSession()
	sess.SetContext(sm.CtxAIAgentHandoff, "1")
	return sess
}

// Pasar a una persona sin asesores: en vez del menú de siempre, la pregunta de retoma con el asistente.
func TestHandoff_NoAgentsOffersAssistantRetake(t *testing.T) {
	agent := &fakeAIAgent{admitsFn: nectarOnlyAdmits}
	m, db := handoffMachine(t, testEscalationConfig(), agent)
	db.unavailable = true

	res := processMsg(t, m, handedOffSession(), nectarText("hola"))

	if res.NextState != sm.StateEscalationRetake {
		t.Fatalf("NextState = %s, quiero %s", res.NextState, sm.StateEscalationRetake)
	}
	if got := retakeButtons(res); !slices.Equal(got, []string{retakeAIAgent, retakeMenu}) {
		t.Fatalf("botones = %v", got)
	}
	if agent.enterCalls != 0 || len(db.escalations) != 0 {
		t.Fatalf("ni entra al asistente ni escala: %d %d", agent.enterCalls, len(db.escalations))
	}
	if res.UpdateCtx[sm.CtxRetakeOrigin] != sm.StateAskDocument ||
		res.UpdateCtx[sm.CtxRetakeReason] != sm.EscalationReasonMaxRetries {
		t.Fatalf("la retoma guarda el paso y el motivo: %v", res.UpdateCtx)
	}
	if agent.lastEntry.Step != sm.StateAskDocument || agent.lastEntry.Reason != sm.EscalationReasonMaxRetries {
		t.Fatalf("Admits con la entrada real: %+v", agent.lastEntry)
	}

	// Sin admisión del asistente y sin reintento útil: el desvío de siempre.
	agent2 := &fakeAIAgent{admitsFn: func(*session.Session, sm.AIAgentEntry) bool { return false }}
	m2, db2 := handoffMachine(t, testEscalationConfig(), agent2)
	db2.unavailable = true
	res2 := processMsg(t, m2, handedOffSession(), nectarText("hola"))
	if res2.NextState != sm.StateMainMenu {
		t.Fatalf("sin asistente ni reintento queda el menú de siempre: %s", res2.NextState)
	}
}

// La cola para la apertura solo vale si la apertura cae dentro de la ventana de 24 h de Néctar.
func TestHandoff_QueueOnlyWithinWindow(t *testing.T) {
	agent := &fakeAIAgent{admitsFn: nectarOnlyAdmits}
	night := at(2026, 10, 27, 18, 30) // martes de noche: la cola aplica

	fits := at(2026, 10, 28, 20, 0)
	m, db := handoffMachine(t, nextDayConfig(), agent)
	db.unavailable = true
	db.windowOpen, db.windowExpires = true, &fits
	var res *sm.StateResult
	withTime(night, func() { res = processMsg(t, m, handedOffSession(), nectarText("hola")) })
	if res.NextState != sm.StateEscalated || len(db.escalations) != 1 {
		t.Fatalf("con la apertura dentro de la ventana se encola: %s %d", res.NextState, len(db.escalations))
	}

	short := at(2026, 10, 28, 1, 0)
	m2, db2 := handoffMachine(t, nextDayConfig(), agent)
	db2.unavailable = true
	db2.windowOpen, db2.windowExpires = true, &short
	withTime(night, func() { res = processMsg(t, m2, handedOffSession(), nectarText("hola")) })
	if res.NextState != sm.StateEscalationRetake || len(db2.escalations) != 0 {
		t.Fatalf("la ventana vence antes de abrir: no se encola: %s %d", res.NextState, len(db2.escalations))
	}
	if !slices.Contains(retakeButtons(res), retakeAIAgent) {
		t.Fatalf("se ofrece el asistente: %v", retakeButtons(res))
	}

	// Sin el asistente de por medio, la cola no mira la ventana: como hoy.
	m3, db3 := handoffMachine(t, nextDayConfig(), nil)
	db3.unavailable = true
	db3.windowOpen, db3.windowExpires = true, &short
	withTime(night, func() { res = processMsg(t, m3, nectarSession(true), nectarText("hola")) })
	if res.NextState != sm.StateEscalated || db3.windowAsks != 0 {
		t.Fatalf("sin hand-off del asistente la cola es la de hoy: %s, %d lecturas", res.NextState, db3.windowAsks)
	}
}

// Sin dato de la ventana (error) no se ofrece la cola.
func TestHandoff_QueueHiddenWithoutWindowData(t *testing.T) {
	agent := &fakeAIAgent{admitsFn: nectarOnlyAdmits}
	m, db := handoffMachine(t, nextDayConfig(), agent)
	db.unavailable = true
	db.windowErr = errors.New("néctar caído")
	var res *sm.StateResult
	withTime(at(2026, 10, 27, 18, 30), func() { res = processMsg(t, m, handedOffSession(), nectarText("hola")) })
	if res.NextState != sm.StateEscalationRetake || len(db.escalations) != 0 {
		t.Fatalf("sin dato de ventana no hay cola: %s %d", res.NextState, len(db.escalations))
	}
	if db.windowAsks != 1 {
		t.Fatalf("se lee la ventana una vez: %d", db.windowAsks)
	}
}

// Hay asesor: el asistente pasa el caso y se escala como hoy, con su resumen en la nota del sobre.
func TestHandoff_AvailableEscalatesWithSummaryNote(t *testing.T) {
	const summary = "Resumen del asistente: no encuentra el número de su documento."
	agent := &fakeAIAgent{
		admitsFn: nectarOnlyAdmits,
		turnFn: func(sess *session.Session, _ bird.InboundMessage) (*sm.StateResult, error) {
			sess.CurrentState = sm.StateAskDocument
			return sm.NewResult(sm.StateEscalateToAgent).
				WithEscalationText("", sm.EscalationNoticeText).
				WithClearCtx(sm.AIAgentFlowKeys()...).
				WithContext(sm.CtxAIAgentHandoff, "1").
				WithContext(sm.CtxEscalationReason, sm.EscalationReasonMaxRetries).
				WithContext("escalation_note", summary), nil
		},
	}
	m, db := handoffMachine(t, testEscalationConfig(), agent)
	sess := nectarSession(false)
	sess.CurrentState = sm.StateAIAgent
	sess.SetContext(sm.CtxAIAgentStep, sm.StateAskDocument)

	res := processMsg(t, m, sess, nectarText("quiero hablar con alguien"))

	if res.NextState != sm.StateEscalated || len(db.escalations) != 1 {
		t.Fatalf("debe escalar a una persona: %s %d", res.NextState, len(db.escalations))
	}
	if !strings.Contains(db.escalations[0].Summary, summary) {
		t.Fatalf("el resumen del asistente viaja en el sobre: %q", db.escalations[0].Summary)
	}
	if agent.enterCalls != 0 {
		t.Fatal("el caso que viene del asistente no se le vuelve a ofrecer")
	}
	if db.availAsks != 0 {
		t.Fatal("pasar a persona no pregunta la elección al paciente")
	}
}

// unattendedRetakeSess es la sesión que el worker retoma porque la cola venció sin asesor.
func unattendedRetakeSess(target string) *session.Session {
	sess := nectarSession(false)
	sess.CurrentState = sm.StateEscalationRetake
	sess.SetContext(sm.CtxRetakeKind, sm.RetakeKindUnattended)
	sess.SetContext("pre_escalation_state", sm.StateAskDocument)
	sess.SetContext(sm.CtxRetakeReason, sm.EscalationReasonMaxRetries)
	if target != "" {
		sess.SetContext(sm.CtxRetakeTarget, target)
	}
	return sess
}

// Cola vencida: la retoma ofrece también el asistente, y elegirlo entra con el motivo guardado.
func TestRetake_QueueExpiredOffersAssistant(t *testing.T) {
	agent := &fakeAIAgent{admitsFn: nectarOnlyAdmits}
	m, _ := handoffMachine(t, testEscalationConfig(), agent)
	sess := unattendedRetakeSess("")
	sess.SetContext(sm.CtxAgentResumeTurn, "1")

	res := processMsg(t, m, sess, nectarText("__resume__"))
	if got := retakeButtons(res); !slices.Equal(got, []string{retakeAIAgent, retakeWait, retakeMenu}) {
		t.Fatalf("botones = %v", got)
	}

	sess = unattendedRetakeSess("")
	res = processMsg(t, m, sess, nectarPostback(retakeAIAgent))
	if res.NextState != sm.StateAIAgent || agent.enterCalls != 1 {
		t.Fatalf("entra al asistente: %s, %d entradas", res.NextState, agent.enterCalls)
	}
	want := sm.AIAgentEntry{Reason: sm.EscalationReasonMaxRetries, Step: sm.StateAskDocument}
	if agent.lastEntry != want {
		t.Fatalf("entrada %+v, quiero %+v", agent.lastEntry, want)
	}
	for _, k := range sm.RetakeKeys {
		if !hasClear(res, k) {
			t.Errorf("la retoma se suelta al entrar: falta borrar %s", k)
		}
	}
	if res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonMaxRetries {
		t.Fatalf("el motivo queda para un pase posterior a persona: %v", res.UpdateCtx)
	}
	if _, ok := res.UpdateCtx[sm.CtxEscalationCount]; ok {
		t.Fatal("entrar al asistente no suma al tope")
	}

	// Si Enter pasa a persona en el acto, la escalación sigue en el mismo turno desde el paso real.
	agent2 := &fakeAIAgent{admitsFn: nectarOnlyAdmits, enterFn: func(_ *session.Session, e sm.AIAgentEntry) (*sm.StateResult, error) {
		return handOffResult(e), nil
	}}
	m2, db2 := handoffMachine(t, testEscalationConfig(), agent2)
	res = processMsg(t, m2, unattendedRetakeSess(""), nectarPostback(retakeAIAgent))
	if res.NextState != sm.StateEscalated || len(db2.escalations) != 1 {
		t.Fatalf("hand-off en el acto escala: %s %d", res.NextState, len(db2.escalations))
	}
	if res.UpdateCtx["pre_escalation_state"] != sm.StateAskDocument {
		t.Fatalf("el paso del asesor es el real, no la retoma: %v", res.UpdateCtx["pre_escalation_state"])
	}
}

// Sin admisión, el asistente no se ofrece y su botón viejo no entra.
func TestRetake_AssistantOptionHiddenWhenNotAdmitted(t *testing.T) {
	agent := &fakeAIAgent{admitsFn: func(*session.Session, sm.AIAgentEntry) bool { return false }}
	m, _ := handoffMachine(t, testEscalationConfig(), agent)
	sess := unattendedRetakeSess("")
	sess.SetContext(sm.CtxAgentResumeTurn, "1")
	res := processMsg(t, m, sess, nectarText("__resume__"))
	if slices.Contains(retakeButtons(res), retakeAIAgent) {
		t.Fatalf("sin admisión no se ofrece: %v", retakeButtons(res))
	}
	res = processMsg(t, m, unattendedRetakeSess(""), nectarPostback(retakeAIAgent))
	if res.NextState != sm.StateEscalationRetake || agent.enterCalls != 0 {
		t.Fatalf("el botón viejo repite la pregunta: %s, %d entradas", res.NextState, agent.enterCalls)
	}

	// Asistente apagado: la retoma de siempre.
	m2, _ := handoffMachine(t, testEscalationConfig(), nil)
	sess = unattendedRetakeSess("")
	sess.SetContext(sm.CtxAgentResumeTurn, "1")
	res = processMsg(t, m2, sess, nectarText("__resume__"))
	if got := retakeButtons(res); !slices.Equal(got, []string{retakeWait, retakeMenu}) {
		t.Fatalf("apagado, como hoy: %v", got)
	}
}

// WhatsApp admite 3 botones de 20 caracteres: con todo, el menú se cae (escribir «menú» sigue valiendo).
func TestRetake_ButtonsNeverExceedThree(t *testing.T) {
	agent := &fakeAIAgent{admitsFn: nectarOnlyAdmits}
	m, _ := handoffMachine(t, testEscalationConfig(), agent)
	m.Register(sm.StateUploadMedicalOrder, stuckStepHandler())
	sess := unattendedRetakeSess(sm.StateUploadMedicalOrder)
	sess.SetContext(sm.CtxAgentResumeTurn, "1")
	res := processMsg(t, m, sess, nectarText("__resume__"))
	got := retakeButtons(res)
	if !slices.Equal(got, []string{retakeAIAgent, retakeRetry, retakeWait}) {
		t.Fatalf("botones = %v", got)
	}
	for _, title := range buttonTitles(res) {
		if n := len([]rune(title)); n > 20 {
			t.Errorf("%q tiene %d caracteres (máx. 20)", title, n)
		}
	}
}

// askingSess es una sesión de Néctar en ASK_DOCUMENT donde el paciente escribe «asesor».
func askingSess() *session.Session {
	return stuckSession()
}

// «asesor» con asesor disponible: dos botones (asistente ya o esperar a una persona), sin escalar.
func TestAsesorWord_AvailableShowsTwoButtons(t *testing.T) {
	agent := &fakeAIAgent{admitsFn: nectarOnlyAdmits}
	m, db := handoffMachine(t, testEscalationConfig(), agent)
	sess := askingSess()

	res := processMsg(t, m, sess, nectarText("asesor"))

	if res.NextState != sm.StateEscalationRetake {
		t.Fatalf("NextState = %s", res.NextState)
	}
	if got := retakeButtons(res); !slices.Equal(got, []string{askAIAgent, askPerson}) {
		t.Fatalf("botones = %v", got)
	}
	for _, title := range buttonTitles(res) {
		if n := len([]rune(title)); n > 20 {
			t.Errorf("%q tiene %d caracteres (máx. 20)", title, n)
		}
	}
	if !strings.Contains(resultText(res), "puede tardar") {
		t.Errorf("sin has_free_capacity el texto avisa que puede tardar: %q", resultText(res))
	}
	if agent.enterCalls != 0 || len(db.escalations) != 0 || len(db.texts()) != 0 {
		t.Fatalf("ni entra, ni escala, ni sale el aviso de conexión: %d %d %v", agent.enterCalls, len(db.escalations), db.texts())
	}
	if !agent.lastEntry.PatientAsked || agent.lastEntry.Reason != sm.EscalationReasonPatientAsked {
		t.Fatalf("es el paciente pidiendo una persona: %+v", agent.lastEntry)
	}
	if hasClear(res, sm.CtxPatientAskedForAgent) || hasClear(res, sm.CtxEscalationReason) {
		t.Fatal("la marca del paciente y el motivo se conservan")
	}

	// «Esperar a un asesor»: la escalación de siempre, desde el paso real y sin el asistente.
	saveResult(sess, res)
	res = processMsg(t, m, sess, nectarPostback(askPerson))
	if res.NextState != sm.StateEscalated || len(db.escalations) != 1 {
		t.Fatalf("esperar = escalar como hoy: %s %d", res.NextState, len(db.escalations))
	}
	if db.escalations[0].Reason != nectar.ReasonPatientAskedForHuman {
		t.Fatalf("motivo del sobre: %q", db.escalations[0].Reason)
	}
	if res.UpdateCtx["pre_escalation_state"] != sm.StateAskDocument {
		t.Fatalf("paso del asesor: %q", res.UpdateCtx["pre_escalation_state"])
	}
	if agent.enterCalls != 0 {
		t.Fatal("eligió persona: el asistente no entra")
	}

	// «Asistente virtual»: entra con la marca del paciente.
	free := true
	agent2 := &fakeAIAgent{admitsFn: nectarOnlyAdmits}
	m2, db2 := handoffMachine(t, testEscalationConfig(), agent2)
	db2.freeCapacity = &free
	sess2 := askingSess()
	res = processMsg(t, m2, sess2, nectarText("asesor"))
	if strings.Contains(resultText(res), "puede tardar") {
		t.Errorf("con alguien libre no se avisa demora: %q", resultText(res))
	}
	saveResult(sess2, res)
	res = processMsg(t, m2, sess2, nectarPostback(askAIAgent))
	if res.NextState != sm.StateAIAgent || agent2.enterCalls != 1 {
		t.Fatalf("entra al asistente: %s %d", res.NextState, agent2.enterCalls)
	}
	want := sm.AIAgentEntry{Reason: sm.EscalationReasonPatientAsked, Step: sm.StateAskDocument, PatientAsked: true}
	if agent2.lastEntry != want {
		t.Fatalf("entrada %+v, quiero %+v", agent2.lastEntry, want)
	}
	if res.UpdateCtx[sm.CtxPatientAskedForAgent] != "1" {
		t.Fatalf("la marca del paciente sigue para un pase posterior: %v", res.UpdateCtx)
	}

	// Volver a escribir «asesor» en la elección es esperar a una persona.
	m3, db3 := handoffMachine(t, testEscalationConfig(), &fakeAIAgent{admitsFn: nectarOnlyAdmits})
	sess3 := askingSess()
	saveResult(sess3, processMsg(t, m3, sess3, nectarText("asesor")))
	res = processMsg(t, m3, sess3, nectarText("asesor"))
	if res.NextState != sm.StateEscalated || len(db3.escalations) != 1 {
		t.Fatalf("insistir = esperar: %s %d", res.NextState, len(db3.escalations))
	}
	if res.UpdateCtx["pre_escalation_state"] != sm.StateAskDocument {
		t.Fatalf("el asesor ve el paso real, no la pregunta: %q", res.UpdateCtx["pre_escalation_state"])
	}
}

// «asesor» sin asesor disponible: entra directo al asistente.
func TestAsesorWord_NoAgentsEntersAssistant(t *testing.T) {
	agent := &fakeAIAgent{admitsFn: nectarOnlyAdmits}
	m, db := handoffMachine(t, testEscalationConfig(), agent)
	db.unavailable = true

	res := processMsg(t, m, askingSess(), nectarText("asesor"))

	if res.NextState != sm.StateAIAgent || agent.enterCalls != 1 {
		t.Fatalf("entra directo: %s %d", res.NextState, agent.enterCalls)
	}
	if !agent.lastEntry.PatientAsked || agent.lastEntry.Reason != sm.EscalationReasonPatientAsked {
		t.Fatalf("entrada: %+v", agent.lastEntry)
	}
	if slices.Contains(messageTexts(res), sm.EscalationNoticeText) {
		t.Fatalf("el aviso de conexión no sale: %v", messageTexts(res))
	}
}

// Bird: «asesor» sigue exactamente como hoy (ni elección ni lecturas de Néctar).
func TestAsesorWord_BirdUnchanged(t *testing.T) {
	agent := &fakeAIAgent{admitsFn: nectarOnlyAdmits}
	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(noAgentsServer(t).URL), testEscalationConfig(), nil)
	m.SetAIAgent(agent)
	m.AddInterceptor(sm.AIAgentInterceptor(m))
	m.AddInterceptor(sm.EscalationKeywordsInterceptor())
	m.Register(sm.StateAskDocument, stuckStepHandler())
	sess := testSess(sm.StateAskDocument)
	sess.ConversationID = "conv-test"

	res, err := m.Process(context.Background(), sess, bird.InboundMessage{
		Phone: sess.PhoneNumber, ConversationID: "conv-test", Text: "asesor", MessageType: "text",
	})
	if err != nil {
		t.Fatal(err)
	}
	if agent.enterCalls != 0 || res.NextState == sm.StateEscalationRetake && slices.Contains(retakeButtons(res), askAIAgent) {
		t.Fatalf("Bird no ofrece el asistente: %s %v", res.NextState, retakeButtons(res))
	}
	// Como hoy sin asesores en Bird: el aviso y el menú.
	if res.NextState != sm.StateMainMenu {
		t.Fatalf("NextState = %s", res.NextState)
	}
}

// Asistente apagado: «asesor» en Néctar escala como hoy, sin leer la disponibilidad completa.
func TestAsesorWord_DisabledUnchanged(t *testing.T) {
	m, db := handoffMachine(t, testEscalationConfig(), nil)
	res := processMsg(t, m, askingSess(), nectarText("asesor"))
	if res.NextState != sm.StateEscalated || len(db.escalations) != 1 {
		t.Fatalf("escala como hoy: %s %d", res.NextState, len(db.escalations))
	}
	if db.availAsks != 0 || db.windowAsks != 0 {
		t.Fatalf("sin asistente no hay lecturas nuevas: %d %d", db.availAsks, db.windowAsks)
	}
}

// «Hablar con agente» de la orden sin asesores: con el asistente, entra (antes: «no hay agentes»).
func TestAsesorWord_OrderAgentButtonNoAgentsEntersAssistant(t *testing.T) {
	build := func(agent sm.AIAgent) *sm.Machine {
		client := bird.NewClientForTest("http://nectar.invalid")
		db := &detailsNectarBridge{fakeNectarBridge: &fakeNectarBridge{unavailable: true}}
		client.SetNectar(db)
		m := sm.NewMachine()
		RegisterEscalationHandlers(m, client, testEscalationConfig(), nil)
		if agent != nil {
			m.SetAIAgent(agent)
		}
		m.Register(sm.StateUploadMedicalOrder, uploadMedicalOrderHandlerFor(m, nil, client, nil))
		return m
	}
	orderSess := func() *session.Session {
		sess := nectarSession(false)
		sess.CurrentState = sm.StateUploadMedicalOrder
		return sess
	}

	agent := &fakeAIAgent{admitsFn: nectarOnlyAdmits}
	res := processMsg(t, build(agent), orderSess(), nectarPostback("escalate_agent"))
	if res.NextState != sm.StateAIAgent || agent.enterCalls != 1 {
		t.Fatalf("entra al asistente: %s %d", res.NextState, agent.enterCalls)
	}
	want := sm.AIAgentEntry{Reason: sm.EscalationReasonOCRAskedForAgent, Step: sm.StateUploadMedicalOrder, PatientAsked: true}
	if agent.lastEntry != want {
		t.Fatalf("entrada %+v, quiero %+v", agent.lastEntry, want)
	}

	// Asistente apagado: como hoy, «no hay agentes» en el mismo paso.
	res = processMsg(t, build(nil), orderSess(), nectarPostback("escalate_agent"))
	if res.NextState != sm.StateUploadMedicalOrder || !strings.Contains(resultText(res), "no hay agentes") {
		t.Fatalf("apagado, como hoy: %s %q", res.NextState, resultText(res))
	}
}

// misreadHandoffAgent pasa el caso a una persona desde la orden (UPLOAD_MEDICAL_ORDER, orden dudosa,
// con su resumen); Enter lo pasa a persona en el acto (Néctar lo apagó, mes lleno) y Admits sigue en true.
func misreadHandoffAgent(summary string) *fakeAIAgent {
	return &fakeAIAgent{
		admitsFn: nectarOnlyAdmits,
		turnFn: func(sess *session.Session, _ bird.InboundMessage) (*sm.StateResult, error) {
			sess.CurrentState = sm.StateUploadMedicalOrder
			return sm.NewResult(sm.StateEscalateToAgent).
				WithEscalationText("", sm.EscalationNoticeText).
				WithClearCtx(sm.AIAgentFlowKeys()...).
				WithContext(sm.CtxAIAgentHandoff, "1").
				WithContext(sm.CtxEscalationReason, sm.EscalationReasonCupsPossibleMisread).
				WithContext("escalation_note", summary), nil
		},
		enterFn: func(_ *session.Session, e sm.AIAgentEntry) (*sm.StateResult, error) {
			return handOffResult(e), nil
		},
	}
}

func inAIAgentAtOrder() *session.Session {
	sess := nectarSession(false)
	sess.CurrentState = sm.StateAIAgent
	sess.SetContext(sm.CtxAIAgentStep, sm.StateUploadMedicalOrder)
	return sess
}

// Un hand-off en el acto de Enter (Néctar lo apagó, mes lleno) no vuelve a ofrecer el asistente: si
// no, «Asistente virtual» → hand-off → sin asesores → la misma pregunta, sin fin.
func TestHandoff_ImmediateHandoffBreaksTheAssistantLoop(t *testing.T) {
	agent := misreadHandoffAgent("Resumen del asistente: dudas con el código.")
	m, db := handoffMachine(t, testEscalationConfig(), agent)
	m.Register(sm.StateUploadMedicalOrder, stuckStepHandler())
	db.unavailable = true
	sess := inAIAgentAtOrder()

	res := processMsg(t, m, sess, nectarText("no me sirve"))
	if !slices.Contains(retakeButtons(res), retakeAIAgent) {
		t.Fatalf("la primera retoma ofrece el asistente: %v", retakeButtons(res))
	}
	saveResult(sess, res)

	res = processMsg(t, m, sess, nectarPostback(retakeAIAgent))
	if agent.enterCalls != 1 {
		t.Fatalf("una entrada: %d", agent.enterCalls)
	}
	if res.NextState != sm.StateEscalationRetake || slices.Contains(retakeButtons(res), retakeAIAgent) {
		t.Fatalf("la segunda retoma no ofrece el asistente: %s %v", res.NextState, retakeButtons(res))
	}
	if _, ok := res.UpdateCtx[sm.CtxAIAgentEnterHandoff]; ok {
		t.Fatal("la marca del hand-off en el acto es del turno: no se guarda")
	}
	saveResult(sess, res)
	res = processMsg(t, m, sess, nectarText("hola"))
	if slices.Contains(retakeButtons(res), retakeAIAgent) {
		t.Fatalf("tampoco al repetir la pregunta: %v", retakeButtons(res))
	}
}

// El resumen del asistente sobrevive a la retoma: «Intentar de nuevo» lo devuelve para la persona.
func TestHandoff_RetakeKeepsAssistantSummary(t *testing.T) {
	const summary = "Resumen del asistente: dudas con el código."
	m, db := handoffMachine(t, testEscalationConfig(), misreadHandoffAgent(summary))
	m.Register(sm.StateUploadMedicalOrder, stuckStepHandler())
	db.unavailable = true
	sess := inAIAgentAtOrder()

	res := processMsg(t, m, sess, nectarText("no me sirve"))
	if res.UpdateCtx[sm.CtxRetakeNote] != summary {
		t.Fatalf("la retoma guarda la nota: %q", res.UpdateCtx[sm.CtxRetakeNote])
	}
	saveResult(sess, res)
	res = processMsg(t, m, sess, nectarPostback(retakeRetry))
	if res.UpdateCtx["escalation_note"] != summary {
		t.Fatalf("«Intentar de nuevo» devuelve la nota: %v", res.UpdateCtx)
	}
}

// De noche, la pregunta tras el hand-off conserva el horario de atención.
func TestHandoff_OutOfHoursRetakeKeepsHours(t *testing.T) {
	cfg := nextDayConfig()
	hours := cfg.Hours().DescribeEmphasized()
	if hours == "" {
		t.Fatal("la configuración de prueba debe tener horario")
	}
	m, db := handoffMachine(t, cfg, &fakeAIAgent{admitsFn: nectarOnlyAdmits})
	db.unavailable = true
	sess := handedOffSession()
	var res *sm.StateResult
	withTime(at(2026, 10, 27, 22, 0), func() { res = processMsg(t, m, sess, nectarText("hola")) })
	if res.NextState != sm.StateEscalationRetake || !strings.Contains(resultText(res), hours) {
		t.Fatalf("la pregunta lleva el horario: %s %q", res.NextState, resultText(res))
	}
	saveResult(sess, res)
	withTime(at(2026, 10, 27, 22, 5), func() { res = processMsg(t, m, sess, nectarText("?")) })
	if !strings.Contains(resultText(res), hours) {
		t.Fatalf("también al repetirla: %q", resultText(res))
	}
}

// assertSameAsOff comprueba que, con el asistente encendido en el bot pero apagado en Néctar
// (assistant_enabled=false), el paciente ve exactamente lo de hoy: mismo resultado completo (estado,
// textos, botones, contexto y eventos) y la misma escalación que sin asistente.
func assertSameAsOff(t *testing.T, off, on *sm.StateResult, offEsc, onEsc int) {
	t.Helper()
	if !reflect.DeepEqual(off, on) {
		t.Fatalf("debe ser idéntico a sin asistente:\nsin: %s %q %v\ncon: %s %q %v",
			off.NextState, resultText(off), buttonTitles(off), on.NextState, resultText(on), buttonTitles(on))
	}
	if offEsc != onEsc {
		t.Fatalf("escalaciones: sin asistente %d, apagado en Néctar %d", offEsc, onEsc)
	}
}

// disabledInNectar es el asistente encendido en el bot (admite el caso) con Néctar sin assistant_enabled.
func disabledInNectar() *fakeAIAgent {
	return &fakeAIAgent{admitsFn: nectarOnlyAdmits, disabled: true}
}

// I1: «asesor» con asesores disponibles y el asistente apagado en Néctar: la escalación de hoy, sin la
// elección «Asistente virtual / Esperar a un asesor».
func TestOffer_DisabledInNectar_AsesorWordAsToday(t *testing.T) {
	mOff, dbOff := handoffMachine(t, testEscalationConfig(), nil)
	off := processMsg(t, mOff, askingSess(), nectarText("asesor"))
	agent := disabledInNectar()
	mOn, dbOn := handoffMachine(t, testEscalationConfig(), agent)
	on := processMsg(t, mOn, askingSess(), nectarText("asesor"))
	assertSameAsOff(t, off, on, len(dbOff.escalations), len(dbOn.escalations))
	if agent.enterCalls != 0 {
		t.Fatal("el asistente no entra")
	}
}

// I1: retomas sin asesores con el asistente apagado en Néctar: ni el botón «Asistente virtual» ni el
// menú desplazado.
func TestOffer_DisabledInNectar_NoAgentsRetakeAsToday(t *testing.T) {
	t.Run("pase a persona sin asesores", func(t *testing.T) {
		mOff, dbOff := handoffMachine(t, testEscalationConfig(), nil)
		dbOff.unavailable = true
		off := processMsg(t, mOff, handedOffSession(), nectarText("hola"))
		mOn, dbOn := handoffMachine(t, testEscalationConfig(), disabledInNectar())
		dbOn.unavailable = true
		on := processMsg(t, mOn, handedOffSession(), nectarText("hola"))
		assertSameAsOff(t, off, on, len(dbOff.escalations), len(dbOn.escalations))
	})
	t.Run("cola vencida", func(t *testing.T) {
		sess := func() *session.Session {
			s := unattendedRetakeSess("")
			s.SetContext(sm.CtxAgentResumeTurn, "1")
			return s
		}
		mOff, _ := handoffMachine(t, testEscalationConfig(), nil)
		off := processMsg(t, mOff, sess(), nectarText("__resume__"))
		mOn, _ := handoffMachine(t, testEscalationConfig(), disabledInNectar())
		on := processMsg(t, mOn, sess(), nectarText("__resume__"))
		assertSameAsOff(t, off, on, 0, 0)
		if slices.Contains(retakeButtons(on), retakeAIAgent) {
			t.Fatalf("sin el asistente en Néctar no se ofrece: %v", retakeButtons(on))
		}
	})
}

// I1: «Hablar con agente» de la orden sin asesores con el asistente apagado en Néctar: «no hay
// agentes» en el mismo paso, como hoy.
func TestOffer_DisabledInNectar_OrderAgentButtonAsToday(t *testing.T) {
	build := func(agent sm.AIAgent) *sm.Machine {
		client := bird.NewClientForTest("http://nectar.invalid")
		client.SetNectar(&detailsNectarBridge{fakeNectarBridge: &fakeNectarBridge{unavailable: true}})
		m := sm.NewMachine()
		RegisterEscalationHandlers(m, client, testEscalationConfig(), nil)
		if agent != nil {
			m.SetAIAgent(agent)
		}
		m.Register(sm.StateUploadMedicalOrder, uploadMedicalOrderHandlerFor(m, nil, client, nil))
		return m
	}
	orderSess := func() *session.Session {
		sess := nectarSession(false)
		sess.CurrentState = sm.StateUploadMedicalOrder
		return sess
	}
	off := processMsg(t, build(nil), orderSess(), nectarPostback("escalate_agent"))
	agent := disabledInNectar()
	on := processMsg(t, build(agent), orderSess(), nectarPostback("escalate_agent"))
	assertSameAsOff(t, off, on, 0, 0)
	if agent.enterCalls != 0 {
		t.Fatal("el asistente no entra")
	}
}

// «Hablar con agente» de la orden de la EMG (UPLOAD_EMG_ORDER) se comporta como el de la orden
// médica: sin asesores y con el asistente ofrecible, entra al asistente con el motivo de la EMG; con
// el asistente apagado en Néctar, exactamente lo de hoy. La EMG no necesita el atajo de la orden
// (aiAgentTakesAskedEscalation): su botón escala siempre, sin volver a mirar los asesores, y la
// escalación le ofrece el caso al asistente antes del gate.
func TestAsesorWord_EmgOrderAgentButton(t *testing.T) {
	build := func(agent sm.AIAgent) (*sm.Machine, *detailsNectarBridge) {
		client := bird.NewClientForTest("http://nectar.invalid")
		db := &detailsNectarBridge{fakeNectarBridge: &fakeNectarBridge{unavailable: true}}
		client.SetNectar(db)
		m := sm.NewMachine()
		RegisterEscalationHandlers(m, client, testEscalationConfig(), nil)
		if agent != nil {
			m.SetAIAgent(agent)
		}
		m.Register(sm.StateUploadEmgOrder, uploadEmgOrderHandler(nil, client, nil))
		return m, db
	}
	emgSess := func() *session.Session {
		sess := nectarSession(false)
		sess.CurrentState = sm.StateUploadEmgOrder
		return sess
	}

	agent := &fakeAIAgent{admitsFn: nectarOnlyAdmits}
	m, _ := build(agent)
	res := processMsg(t, m, emgSess(), nectarPostback("escalate_agent"))
	if res.NextState != sm.StateAIAgent || agent.enterCalls != 1 {
		t.Fatalf("entra al asistente: %s %d", res.NextState, agent.enterCalls)
	}
	want := sm.AIAgentEntry{Reason: sm.EscalationReasonEmgAskedForAgent, Step: sm.StateUploadEmgOrder, PatientAsked: true}
	if agent.lastEntry != want {
		t.Fatalf("entrada %+v, quiero %+v", agent.lastEntry, want)
	}

	mOff, dbOff := build(nil)
	off := processMsg(t, mOff, emgSess(), nectarPostback("escalate_agent"))
	disabled := disabledInNectar()
	mOn, dbOn := build(disabled)
	on := processMsg(t, mOn, emgSess(), nectarPostback("escalate_agent"))
	assertSameAsOff(t, off, on, len(dbOff.escalations), len(dbOn.escalations))
	if disabled.enterCalls != 0 {
		t.Fatal("apagado en Néctar: el asistente no entra")
	}
}

// Quien esperó sin que nadie lo atendiera y elige el asistente: este recibe cuánto esperó y la nota que tenía el
// asesor, que también queda para un pase posterior.
func TestRetake_UnattendedTellsTheAssistantAboutTheWait(t *testing.T) {
	const note = "Resumen del asistente: por aquí no se puede tramitar."
	agent := &fakeAIAgent{admitsFn: nectarOnlyAdmits}
	var seen sm.UnattendedWait
	agent.enterFn = func(s *session.Session, _ sm.AIAgentEntry) (*sm.StateResult, error) {
		seen, _ = sm.LastUnattendedWait(s)
		return sm.NewResult(sm.StateAIAgent), nil
	}
	m, _ := handoffMachine(t, testEscalationConfig(), agent)
	resumed := time.Now().Add(-5 * time.Minute)
	escalated := resumed.Add(-47 * time.Minute)
	sess := unattendedRetakeSess("")
	sess.SetContext(sm.CtxRetakeNote, note)
	sess.EscalatedAt, sess.ResumedAt = &escalated, &resumed

	res := processMsg(t, m, sess, nectarPostback(retakeAIAgent))
	if want := (sm.UnattendedWait{Minutes: 47, Note: note}); seen != want {
		t.Fatalf("al entrar ve %+v, quiero %+v", seen, want)
	}
	if !slices.Contains(sm.AIAgentFlowKeys(), sm.CtxAIAgentUnattended) {
		t.Fatal("se borra al terminar la estancia: no se repite en la siguiente")
	}
	if res.UpdateCtx[sm.CtxAIAgentUnattended] == "" || res.UpdateCtx["escalation_note"] != note {
		t.Fatalf("la espera y la nota se guardan para los turnos siguientes: %v", res.UpdateCtx)
	}

	// Sin las horas, sin duración. En las otras preguntas de la retoma nadie esperó.
	sess = unattendedRetakeSess("")
	processMsg(t, m, sess, nectarPostback(retakeAIAgent))
	if w, ok := sm.LastUnattendedWait(sess); !ok || w.Minutes != 0 {
		t.Fatalf("sin las horas: %+v %v", w, ok)
	}
	sess = unattendedRetakeSess("")
	sess.SetContext(sm.CtxRetakeKind, sm.RetakeKindNoAgents)
	if res = processMsg(t, m, sess, nectarPostback(retakeAIAgent)); res.UpdateCtx[sm.CtxAIAgentUnattended] != "" {
		t.Fatal("sin asesores no hubo espera")
	}
}
