package aiagent

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/llm/llmtest"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// ── puertos y almacén falsos ────────────────────────────────────────────────────────────────

type returnCall struct {
	option string
	values json.RawMessage
}

type fakePorts struct {
	mu sync.Mutex
	// owns se consulta en orden: cada llamada a HumanOwns toma la siguiente; la última se repite.
	owns       []bool
	ownsErr    error
	ownsCalls  int
	disabled   bool
	enabledErr error
	returnErr  error
	returns    []returnCall
	returnStay int64 // estancia de la última devolución
	// Segunda lectura de la orden (leer_orden).
	orderReading OrderReading
	orderErr     error
	orderReads   []string
}

func (p *fakePorts) ReturnToBot(_ context.Context, _ *session.Session, stayID int64, option string, values json.RawMessage) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.returns, p.returnStay = append(p.returns, returnCall{option, values}), stayID
	return p.returnErr
}

func (p *fakePorts) HumanOwns(context.Context, *session.Session) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	i := p.ownsCalls
	p.ownsCalls++
	if p.ownsErr != nil {
		return false, p.ownsErr
	}
	if len(p.owns) == 0 {
		return false, nil
	}
	if i >= len(p.owns) {
		i = len(p.owns) - 1
	}
	return p.owns[i], nil
}

func (p *fakePorts) Enabled(context.Context, *session.Session) (bool, error) {
	return !p.disabled, p.enabledErr
}

func (p *fakePorts) ReadOrderCode(_ context.Context, orderURL, procedureName string) (OrderReading, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.orderReads = append(p.orderReads, orderURL+"|"+procedureName)
	return p.orderReading, p.orderErr
}

// Reglas del catálogo de las pruebas: las MISMAS funciones de services sobre testCatalog.
func (p *fakePorts) ActiveProcedureName(_ context.Context, code string) (string, bool, error) {
	for _, c := range testCatalog {
		if c.code == code {
			return c.name, c.active, nil
		}
	}
	return "", false, nil
}

func (p *fakePorts) NamesConflict(read, catalog string) bool {
	return services.CupsNamesConflict(read, catalog)
}

func (p *fakePorts) SameProcedure(read, catalog string) bool {
	return services.CompareCupsNames(read, catalog) == services.CupsNamesEqual
}

func (p *fakePorts) OtherSpecialty(read, catalog string) bool {
	return services.OCRSpecialtyMismatch(read, catalog)
}

func (p *fakePorts) HasDiagnosisMarker(read string) bool { return services.HasDiagnosisMarker(read) }

// orderUsage es una lectura de la orden guardada (AddOrderUsage).
type orderUsage struct {
	model string
	input int
}

type fakeStore struct {
	mu       sync.Mutex
	full     bool
	used     int // cupo gastado del mes
	usedErr  error
	noticed  int // tope del último aviso de cupo agotado
	reserved int
	started  int
	// noID hace que Start devuelva 0 (la bitácora no abrió).
	noID     bool
	models   []string
	turns    int
	usages   []llm.Usage
	actions  []string // "nombre:resultado:detalle"
	details  []string
	finished []string
	causes   []string
	// summaries son los resúmenes de Finish no vacíos.
	summaries   []string
	messages    []string // "rol:texto"
	orderUsages []orderUsage
	// writes cuenta AddMessage, LogAction y Finish.
	writes int
}

func (s *fakeStore) Start(_ context.Context, _, _, _, _, model string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started++
	s.models = append(s.models, model)
	if s.noID {
		return 0, nil
	}
	return 77, nil
}

func (s *fakeStore) AddTurn(_ context.Context, _ int64, u llm.Usage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turns++
	s.usages = append(s.usages, u)
	return nil
}

func (s *fakeStore) LogAction(_ context.Context, _ int64, name, result, detail string, _ int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes++
	s.actions = append(s.actions, name+":"+result+":"+detail)
	s.details = append(s.details, detail)
	return nil
}

func (s *fakeStore) Finish(_ context.Context, _ int64, outcome, cause, summary string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes++
	s.finished = append(s.finished, outcome)
	s.causes = append(s.causes, cause)
	if summary != "" {
		s.summaries = append(s.summaries, summary)
	}
	return nil
}

func (s *fakeStore) AddOrderUsage(_ context.Context, _ int64, model string, u llm.Usage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.orderUsages = append(s.orderUsages, orderUsage{model, u.InputTokens})
	return nil
}

func (s *fakeStore) AddMessage(_ context.Context, _ int64, role, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes++
	s.messages = append(s.messages, role+":"+text)
	return nil
}

func (s *fakeStore) TryReserveMonth(context.Context, int) (int, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.full {
		return 0, false, nil
	}
	s.reserved++
	s.used++
	return s.used, true, nil
}

func (s *fakeStore) ClaimMonthFullNotice(_ context.Context, limit int) (bool, error) {
	first := s.noticed != limit
	s.noticed = limit
	return first, nil
}

func (s *fakeStore) MonthUsed(context.Context) (int, error) { return s.used, s.usedErr }

// ── ayudas ───────────────────────────────────────────────────────────────────────────────────

const testStep = "ASK_DOCUMENT"

func testConfig() Config {
	return Config{
		Enabled: true, Model: "modelo-prueba",
		Reasons:    []string{sm.EscalationReasonPatientAsked, "max_reintentos", "cups_posible_mala_lectura"},
		MaxEntries: 6, MaxTurns: 12, MaxDuration: 30 * time.Minute,
		TurnBudget: 2 * time.Second, MaxActionsPerTurn: 4,
	}
}

func newTestAgent(model llm.Client) (*Agent, *fakePorts, *fakeStore) {
	p, s := &fakePorts{}, &fakeStore{}
	return New(testConfig(), model, p, s), p, s
}

// agentSession es una sesión de Néctar ya dentro del asistente.
func agentSession(reason string) *session.Session {
	sess := &session.Session{ID: "sess-1", PhoneNumber: "nectar:42", CurrentState: sm.StateAIAgent}
	sess.SetContext(sm.CtxAIAgentReason, reason)
	sess.SetContext(sm.CtxAIAgentStep, testStep)
	sess.SetContext(sm.CtxAIAgentStartedAt, time.Now().Format(time.RFC3339))
	sess.SetContext(sm.CtxAIAgentTurns, "0")
	sess.SetContext(sm.CtxAIAgentConvID, "77")
	sess.SetContext(sm.CtxEscalationReason, reason)
	return sess
}

func textMsg(s string) bird.InboundMessage {
	return bird.InboundMessage{ID: "m-1", Phone: "nectar:42", MessageType: "text", Text: s}
}

func toolCall(name, args string) llm.Response {
	return llm.Response{ToolCalls: []llm.ToolCall{{ID: "c-" + name, Name: name, Args: json.RawMessage(args)}}}
}

func assistantTexts(t *testing.T, r *sm.StateResult) []string {
	t.Helper()
	var out []string
	for _, m := range r.Messages {
		tm, ok := m.(*sm.TextMessage)
		if ok && tm.Author == sm.AuthorAssistant {
			out = append(out, tm.Text)
		}
	}
	return out
}

func hasEvent(r *sm.StateResult, typ string) bool {
	for _, e := range r.Events {
		if e.Type == typ {
			return true
		}
	}
	return false
}

func clears(r *sm.StateResult, key string) bool {
	for _, k := range r.ClearCtx {
		if k == key {
			return true
		}
	}
	return false
}

// assertHandOff comprueba el pase a persona: escalación con el motivo original y la marca.
func assertHandOff(t *testing.T, r *sm.StateResult, reason string) {
	t.Helper()
	if r.NextState != sm.StateEscalateToAgent {
		t.Fatalf("NextState = %s, quiero %s", r.NextState, sm.StateEscalateToAgent)
	}
	if r.UpdateCtx[sm.CtxAIAgentHandoff] != "1" {
		t.Fatalf("falta la marca de pase a persona: %v", r.UpdateCtx)
	}
	if r.UpdateCtx[sm.CtxEscalationReason] != reason {
		t.Fatalf("motivo = %q, quiero %q", r.UpdateCtx[sm.CtxEscalationReason], reason)
	}
	if !clears(r, sm.CtxAIAgentTranscript) {
		t.Fatalf("el pase a persona debe borrar las claves del asistente: %v", r.ClearCtx)
	}
	if r.UpdateCtx[sm.CtxEscalationCount] != "" {
		t.Fatal("el asistente no toca el contador de escalaciones")
	}
}

// ── Enter ────────────────────────────────────────────────────────────────────────────────────

func TestEnter_PresentsAndRunsFirstTurn(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{{Text: "¿Me cuentas qué número de documento tienes a mano?"}}}
	a, _, store := newTestAgent(fake)
	sess := &session.Session{ID: "sess-1", PhoneNumber: "nectar:42", CurrentState: sm.StateEscalateToAgent}
	sess.SetContext(sm.CtxLastBotMsg, "Escribe tu número de documento")
	sess.SetContext(sm.CtxAIAgentEntries, `{"ASK_DOCUMENT":1,"_total":1}`)

	r, err := a.Enter(context.Background(), sess, sm.AIAgentEntry{Reason: "max_reintentos", Step: testStep}, textMsg("no se cual es"))
	if err != nil {
		t.Fatal(err)
	}
	if r.NextState != sm.StateAIAgent {
		t.Fatalf("NextState = %s", r.NextState)
	}
	texts := assistantTexts(t, r)
	if len(texts) != 2 || texts[0] != PresentationText || !strings.Contains(texts[1], "documento") {
		t.Fatalf("mensajes = %#v", texts)
	}
	if store.reserved != 1 || store.started != 1 {
		t.Fatalf("reserva %d, inicio %d", store.reserved, store.started)
	}
	if r.UpdateCtx[sm.CtxAIAgentReason] != "max_reintentos" || r.UpdateCtx[sm.CtxAIAgentStep] != testStep ||
		r.UpdateCtx[sm.CtxAIAgentStartedAt] == "" || r.UpdateCtx[sm.CtxAIAgentConvID] != "77" {
		t.Fatalf("contexto de entrada incompleto: %v", r.UpdateCtx)
	}
	var counts map[string]int
	if err := json.Unmarshal([]byte(r.UpdateCtx[sm.CtxAIAgentEntries]), &counts); err != nil ||
		counts[testStep] != 2 || counts["_total"] != 2 {
		t.Fatalf("entradas = %s", r.UpdateCtx[sm.CtxAIAgentEntries])
	}
	if r.UpdateCtx[sm.CtxEscalationCount] != "" {
		t.Fatal("entrar al asistente no suma al tope de escalaciones")
	}
	req := fake.Requests[0]
	if req.Model != "modelo-prueba" || len(req.Tools) == 0 {
		t.Fatalf("petición = %#v", req)
	}
	for _, tool := range req.Tools {
		if len(tool.Schema) == 0 {
			t.Fatalf("la herramienta %s no tiene esquema", tool.Name)
		}
	}
	all := requestText(req)
	if !strings.Contains(all, "Escribe tu número de documento") || !strings.Contains(all, "no se cual es") {
		t.Fatalf("la transcripción sembrada no llegó al modelo: %s", all)
	}
	if !strings.Contains(r.UpdateCtx[sm.CtxAIAgentTranscript], "no se cual es") {
		t.Fatalf("transcripción guardada = %s", r.UpdateCtx[sm.CtxAIAgentTranscript])
	}
}

func TestEnter_MonthFullHandsOff(t *testing.T) {
	fake := &llmtest.Fake{}
	a, _, store := newTestAgent(fake)
	store.full = true
	sess := &session.Session{ID: "sess-1", PhoneNumber: "nectar:42", CurrentState: sm.StateEscalateToAgent}
	r, err := a.Enter(context.Background(), sess, sm.AIAgentEntry{Reason: sm.EscalationReasonPatientAsked, Step: testStep, PatientAsked: true}, textMsg("asesor"))
	if err != nil {
		t.Fatal(err)
	}
	assertHandOff(t, r, sm.EscalationReasonPatientAsked)
	if r.UpdateCtx[sm.CtxPatientAskedForAgent] != "1" {
		t.Fatal("el pase de quien pidió asesor conserva la marca")
	}
	if store.started != 0 || len(fake.Requests) != 0 {
		t.Fatal("con el mes lleno no se abre conversación ni se llama al modelo")
	}
}

func requestText(req llm.Request) string {
	var b strings.Builder
	b.WriteString(req.System)
	for _, m := range req.Messages {
		b.WriteString("\n" + m.Text)
		for _, tr := range m.ToolResults {
			b.WriteString("\n" + tr.Content)
		}
	}
	return b.String()
}

// ── Admits ───────────────────────────────────────────────────────────────────────────────────

func TestAdmits_PerStepAndTotalAndMonthly(t *testing.T) {
	a, _, store := newTestAgent(&llmtest.Fake{})
	ctx := context.Background()
	entry := sm.AIAgentEntry{Reason: "max_reintentos", Step: testStep}
	nectarSess := func(entries string) *session.Session {
		s := &session.Session{ID: "s", PhoneNumber: "nectar:42"}
		if entries != "" {
			s.SetContext(sm.CtxAIAgentEntries, entries)
		}
		return s
	}
	if !a.Admits(ctx, nectarSess(`{"ASK_DOCUMENT":1,"_total":5}`), entry) {
		t.Fatal("una entrada en el paso y 5 en total: admite")
	}
	if a.Admits(ctx, nectarSess(`{"ASK_DOCUMENT":2,"_total":2}`), entry) {
		t.Fatal("2 en el paso: no admite")
	}
	if a.Admits(ctx, nectarSess(`{"OTRO":6,"_total":6}`), entry) {
		t.Fatal("6 en total: no admite")
	}
	if a.Admits(ctx, &session.Session{ID: "s", PhoneNumber: "+573001112233"}, entry) {
		t.Fatal("Bird: no admite")
	}
	if a.Admits(ctx, nectarSess(""), sm.AIAgentEntry{Reason: "bloqueo_sanitas", Step: testStep}) {
		t.Fatal("motivo no listado: no admite")
	}
	off := New(Config{Reasons: []string{"max_reintentos"}, MaxEntries: 6}, &llmtest.Fake{}, &fakePorts{}, store)
	if off.Admits(ctx, nectarSess(""), entry) {
		t.Fatal("apagado: no admite")
	}
	if store.reserved != 0 {
		t.Fatal("Admits no tiene efectos: no reserva cupo")
	}
	// Mes lleno: Admits no reserva (sin efectos); la reserva de Enter falla y pasa a persona.
	store.full = true
	r, err := a.Enter(ctx, nectarSess(""), entry, textMsg("hola"))
	if err != nil {
		t.Fatal(err)
	}
	assertHandOff(t, r, "max_reintentos")
}

// ── Turn ─────────────────────────────────────────────────────────────────────────────────────

func TestTurn_ReturnToBotCallsPort(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{
		toolCall("devolver_al_bot", `{"opcion":"bot_reanudar","valores":{"documento":"123"}}`),
	}}
	a, ports, store := newTestAgent(fake)
	sess := agentSession("max_reintentos")
	r, err := a.Turn(context.Background(), sess, textMsg("ya lo encontré"))
	if err != nil {
		t.Fatal(err)
	}
	if len(ports.returns) != 1 || ports.returns[0].option != sm.ReturnResume ||
		string(ports.returns[0].values) != `{"documento":"123"}` {
		t.Fatalf("devolución = %#v", ports.returns)
	}
	if ports.returnStay != 77 {
		t.Fatalf("la devolución lleva su estancia: %d", ports.returnStay)
	}
	if len(r.Messages) != 0 {
		t.Fatalf("la devolución no envía mensajes: %#v", r.Messages)
	}
	if r.NextState != sm.StateAIAgent {
		t.Fatalf("la sesión espera la devolución del worker en AI_AGENT: %s", r.NextState)
	}
	// La bitácora se cierra como devuelta cuando el worker APLICA la devolución (ReturnApplied),
	// no al pedirla: el paso puede rechazarla y la conversación sigue con el asistente.
	if !hasEvent(r, "ai_agent_return_requested") || len(store.finished) != 0 {
		t.Fatalf("eventos %v, cierres %v", r.Events, store.finished)
	}
}

func TestReturnApplied_FinishesReturnedToBot(t *testing.T) {
	a, _, store := newTestAgent(&llmtest.Fake{})
	a.ReturnApplied(context.Background(), agentSession("max_reintentos"), "77", testStep, "Envíame la foto")
	if len(store.finished) != 1 || store.finished[0] != outcomeReturned {
		t.Fatalf("cierres = %v", store.finished)
	}
	// Sin id de bitácora no hay nada que cerrar.
	a.ReturnApplied(context.Background(), agentSession("max_reintentos"), "", testStep, "")
	if len(store.finished) != 1 {
		t.Fatalf("cierres = %v", store.finished)
	}
}

// disabledMsg es el mensaje virtual con que el worker avisa del 409 assistant_disabled.
func disabledMsg(text string) bird.InboundMessage {
	return bird.InboundMessage{ID: "virtual-ai-off-x-1", Phone: "nectar:42", MessageType: "text", Text: text}
}

// patientAskedSession es una estancia cuya escalación pidió el paciente.
func patientAskedSession(how string) *session.Session {
	if how == "marca" {
		sess := agentSession("max_reintentos")
		sess.SetContext(sm.CtxPatientAskedForAgent, "1")
		return sess
	}
	return agentSession(how) // un motivo pedido por el paciente (paciente_pidio_asesor, siau…)
}

func assertDisabledToPerson(t *testing.T, r *sm.StateResult, store *fakeStore, reason string) {
	t.Helper()
	if r.NextState != sm.StateEscalateToAgent {
		t.Fatalf("NextState = %s, debe ir a una persona", r.NextState)
	}
	if len(assistantTexts(t, r)) != 0 {
		t.Fatalf("nada firmado: %#v", r.Messages)
	}
	if r.UpdateCtx[sm.CtxEscalationReason] != reason || r.UpdateCtx[sm.CtxAIAgentHandoff] != "1" {
		t.Fatalf("motivo original y marca de paso a persona: %v", r.UpdateCtx)
	}
	if len(store.finished) != 1 || store.finished[0] != outcomeDisabled {
		t.Fatalf("cierres = %v", store.finished)
	}
}

// Ruling del coordinador: con Néctar apagado a mitad de la estancia, quien PIDIÓ una persona va a una
// persona (la escalación de siempre); los demás salen al menú sin firma.
func TestTurn_DisabledPatientAskedGoesToPerson(t *testing.T) {
	for _, how := range []string{"marca", sm.EscalationReasonPatientAsked, sm.EscalationReasonSIAU} {
		t.Run(how, func(t *testing.T) {
			fake := &llmtest.Fake{}
			a, ports, store := newTestAgent(fake)
			ports.disabled = true
			sess := patientAskedSession(how)
			r, err := a.Turn(context.Background(), sess, textMsg("hola"))
			if err != nil {
				t.Fatal(err)
			}
			assertDisabledToPerson(t, r, store, sess.GetContext(sm.CtxAIAgentReason))
			if len(fake.Requests) != 0 {
				t.Fatalf("sin modelo: peticiones %d", len(fake.Requests))
			}
			// Con la marca o el motivo «pidió asesor», el paso a persona lo sigue diciendo.
			if how != sm.EscalationReasonSIAU && r.UpdateCtx[sm.CtxPatientAskedForAgent] != "1" {
				t.Fatalf("pedido por el paciente: %v", r.UpdateCtx)
			}
		})
	}
}

// 409 a mitad de la estancia (aviso del worker): la misma decisión que con /state.
func TestTurn_DisabledOnSendMidStay(t *testing.T) {
	t.Run("motivo del bot: menú", func(t *testing.T) {
		a, _, store := newTestAgent(&llmtest.Fake{})
		r, err := a.Turn(context.Background(), agentSession("max_reintentos"), disabledMsg(sm.AIAgentDisabledText))
		if err != nil {
			t.Fatal(err)
		}
		if r.NextState != sm.StateCheckBusinessHours || len(r.Messages) != 1 || len(assistantTexts(t, r)) != 0 {
			t.Fatalf("aviso sin firma y menú: %#v", r)
		}
		if !clears(r, sm.CtxAIAgentTranscript) || len(store.finished) != 1 || store.finished[0] != outcomeDisabled {
			t.Fatalf("claves %v, cierres %v", r.ClearCtx, store.finished)
		}
	})
	t.Run("pedido por el paciente: persona", func(t *testing.T) {
		a, _, store := newTestAgent(&llmtest.Fake{})
		sess := patientAskedSession(sm.EscalationReasonPatientAsked)
		r, err := a.Turn(context.Background(), sess, disabledMsg(sm.AIAgentDisabledText))
		if err != nil {
			t.Fatal(err)
		}
		assertDisabledToPerson(t, r, store, sm.EscalationReasonPatientAsked)
	})
}

// 409 en el turno de ENTRADA: como Enter con Néctar apagado, la escalación sigue a una persona con el
// motivo original (aunque sea del bot), y la bitácora abierta se cierra como apagada.
func TestTurn_DisabledOnEntryGoesToPerson(t *testing.T) {
	a, _, store := newTestAgent(&llmtest.Fake{})
	sess := agentSession("max_reintentos")
	sess.SetContext(sm.CtxPatientAskedForAgent, "1")
	r, err := a.Turn(context.Background(), sess, disabledMsg(sm.AIAgentDisabledEntryText))
	if err != nil {
		t.Fatal(err)
	}
	assertDisabledToPerson(t, r, store, "max_reintentos")
	if r.UpdateCtx[sm.CtxPatientAskedForAgent] != "1" {
		t.Fatalf("la marca del paciente se conserva: %v", r.UpdateCtx)
	}

	a, _, store = newTestAgent(&llmtest.Fake{})
	r, _ = a.Turn(context.Background(), agentSession("max_reintentos"), disabledMsg(sm.AIAgentDisabledEntryText))
	assertDisabledToPerson(t, r, store, "max_reintentos")
}

// Una persona que ya tomó la conversación manda sobre el aviso del 409: callar.
func TestTurn_DisabledOnSendButHumanOwns(t *testing.T) {
	a, ports, _ := newTestAgent(&llmtest.Fake{})
	ports.owns = []bool{true}
	r, _ := a.Turn(context.Background(), agentSession("max_reintentos"), disabledMsg(sm.AIAgentDisabledText))
	assertSilentTakeover(t, r)
}

// 404 al enviar el texto firmado (aviso del worker): una persona tomó la conversación. Toma callada,
// sin modelo y sin consultar /state (con el asistente encendido o no).
func TestTurn_NotMineOnSendIsTakeover(t *testing.T) {
	fake := &llmtest.Fake{}
	a, ports, store := newTestAgent(fake)
	ports.owns = []bool{false}
	r, err := a.Turn(context.Background(), agentSession("max_reintentos"), disabledMsg(sm.AIAgentNotMineText))
	if err != nil {
		t.Fatal(err)
	}
	assertSilentTakeover(t, r)
	if len(fake.Requests) != 0 || len(store.finished) != 1 || store.finished[0] != outcomeHumanTookOver {
		t.Fatalf("peticiones %d, cierres %v", len(fake.Requests), store.finished)
	}
}

// La traza returned_to_bot lleva el paso al que volvió.
func TestReturnApplied_EventCarriesStep(t *testing.T) {
	sink := &observability.CaptureSink{}
	stop := observability.StartCapture(sink)
	a, _, _ := newTestAgent(&llmtest.Fake{})
	a.ReturnApplied(context.Background(), agentSession("max_reintentos"), "77", testStep, "")
	stop()
	ev := sink.FindStep("asistente", "returned_to_bot")
	if ev == nil || ev.Reason != testStep {
		t.Fatalf("returned_to_bot debe llevar el paso: %+v", ev)
	}
}

// rejectedMsg es el mensaje virtual con que el worker entrega una devolución rechazada.
func rejectedMsg() bird.InboundMessage {
	return bird.InboundMessage{
		ID: "ai-return-rejected-x-1", Phone: "nectar:42", MessageType: "text",
		Text: sm.AIAgentReturnRejectedText,
	}
}

// El primer rechazo llega al modelo como nota del sistema, en el acto, y queda en la transcripción.
func TestTurn_ReturnRejectedFeedsModel(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{{Text: "¿Me confirmas tu número de documento?"}}}
	a, _, store := newTestAgent(fake)
	sess := agentSession("max_reintentos")
	sess.SetContext(sm.CtxAIAgentReturnRejected, "El documento no es válido.")
	sess.SetContext(sm.CtxAIAgentReturnRejections, "1")

	r, err := a.Turn(context.Background(), sess, rejectedMsg())
	if err != nil {
		t.Fatal(err)
	}
	if r.NextState != sm.StateAIAgent || len(assistantTexts(t, r)) != 1 {
		t.Fatalf("el asistente responde y sigue: %s %#v", r.NextState, r.Messages)
	}
	if len(fake.Requests) != 1 || !strings.Contains(fake.Requests[0].Messages[0].Text, "El documento no es válido.") {
		t.Fatalf("el modelo debe ver el motivo: %#v", fake.Requests)
	}
	if !clears(r, sm.CtxAIAgentReturnRejected) {
		t.Fatal("el motivo se borra una vez leído")
	}
	if !strings.Contains(r.UpdateCtx[sm.CtxAIAgentTranscript], "El documento no es válido.") {
		t.Fatalf("la nota queda en la transcripción: %q", r.UpdateCtx[sm.CtxAIAgentTranscript])
	}
	if len(store.finished) != 0 {
		t.Fatalf("la bitácora sigue abierta: %v", store.finished)
	}
}

// El segundo rechazo de la estancia pasa el caso a una persona con el motivo original, sin modelo.
func TestAIAgentReturn_SecondRejectionHandsOff(t *testing.T) {
	fake := &llmtest.Fake{}
	a, _, store := newTestAgent(fake)
	sess := agentSession("max_reintentos")
	sess.SetContext(sm.CtxAIAgentReturnRejected, "No sirve.")
	sess.SetContext(sm.CtxAIAgentReturnRejections, "2")

	r, err := a.Turn(context.Background(), sess, rejectedMsg())
	if err != nil {
		t.Fatal(err)
	}
	assertHandOff(t, r, "max_reintentos")
	if len(fake.Requests) != 0 {
		t.Fatal("sin llamada al modelo")
	}
	if len(store.finished) != 1 || store.finished[0] != outcomePerson {
		t.Fatalf("cierres = %v", store.finished)
	}
}

// El texto del rechazo sin motivo guardado (p. ej. escrito por el paciente) no hace nada.
func TestTurn_ReturnRejectedWithoutReasonIgnored(t *testing.T) {
	fake := &llmtest.Fake{}
	a, _, _ := newTestAgent(fake)
	r, err := a.Turn(context.Background(), agentSession("max_reintentos"), rejectedMsg())
	if err != nil {
		t.Fatal(err)
	}
	if r.NextState != sm.StateAIAgent || len(r.Messages) != 0 || len(fake.Requests) != 0 {
		t.Fatalf("debe ignorarse: %#v", r)
	}
}

// Si una persona tomó la conversación mientras el worker rechazaba, el asistente calla.
func TestTurn_ReturnRejectedHumanOwnsStaysSilent(t *testing.T) {
	fake := &llmtest.Fake{}
	a, ports, _ := newTestAgent(fake)
	ports.owns = []bool{true}
	sess := agentSession("max_reintentos")
	sess.SetContext(sm.CtxAIAgentReturnRejected, "No sirve.")
	sess.SetContext(sm.CtxAIAgentReturnRejections, "1")

	r, err := a.Turn(context.Background(), sess, rejectedMsg())
	if err != nil {
		t.Fatal(err)
	}
	if r.NextState != sm.StateEscalated || len(r.Messages) != 0 || len(fake.Requests) != 0 {
		t.Fatalf("debe callar: %#v", r)
	}
}

func TestTurn_UnknownOptionGetsErrorThenHandsOff(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{
		toolCall("devolver_al_bot", `{"opcion":"no_existe"}`),
		toolCall("devolver_al_bot", `{"opcion":"tampoco"}`),
	}}
	a, ports, _ := newTestAgent(fake)
	r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola"))
	if err != nil {
		t.Fatal(err)
	}
	if len(ports.returns) != 0 {
		t.Fatal("una opción desconocida no llega al puerto")
	}
	if len(fake.Requests) != 2 {
		t.Fatalf("peticiones = %d", len(fake.Requests))
	}
	second := fake.Requests[1].Messages
	last := second[len(second)-1]
	if len(last.ToolResults) != 1 || !last.ToolResults[0].IsError {
		t.Fatalf("la segunda petición debe llevar el error: %#v", last)
	}
	assertHandOff(t, r, "max_reintentos")
	if !hasEvent(r, "ai_agent_model_error") {
		t.Fatalf("eventos = %v", r.Events)
	}
}

func TestTurn_InvalidJSONTwiceHandsOff(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{
		toolCall("pasar_a_persona", `{roto`),
		toolCall("accion_inventada", `{}`),
	}}
	a, _, _ := newTestAgent(fake)
	r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola"))
	if err != nil {
		t.Fatal(err)
	}
	assertHandOff(t, r, "max_reintentos")
}

func TestTurn_MenuExitsAndClearsKeys(t *testing.T) {
	fake := &llmtest.Fake{}
	a, _, store := newTestAgent(fake)
	sess := agentSession("max_reintentos")
	sess.SetContext(sm.CtxAIAgentEntries, `{"ASK_DOCUMENT":1,"_total":1}`)
	r, err := a.Turn(context.Background(), sess, textMsg("  Menú "))
	if err != nil {
		t.Fatal(err)
	}
	if r.NextState != sm.StateCheckBusinessHours {
		t.Fatalf("NextState = %s (el menú se muestra pasando por el horario)", r.NextState)
	}
	for _, k := range sm.AIAgentFlowKeys() {
		if !clears(r, k) {
			t.Fatalf("no borra %s", k)
		}
	}
	if clears(r, sm.CtxAIAgentEntries) || clears(r, "__all__") {
		t.Fatal("el contador de entradas se conserva")
	}
	if len(fake.Requests) != 0 || len(store.finished) != 1 || store.finished[0] != outcomeEnded {
		t.Fatalf("peticiones %d, cierres %v", len(fake.Requests), store.finished)
	}
}

func TestTurn_AsesorWordHandsOffWithoutModel(t *testing.T) {
	for _, word := range []string{"asesor", "quiero una persona", "HUMANO!"} {
		fake := &llmtest.Fake{}
		a, _, _ := newTestAgent(fake)
		r, err := a.Turn(context.Background(), agentSession(sm.EscalationReasonPatientAsked), textMsg(word))
		if err != nil {
			t.Fatal(err)
		}
		if len(fake.Requests) != 0 {
			t.Fatalf("%q: el modelo no debe recibir petición", word)
		}
		assertHandOff(t, r, sm.EscalationReasonPatientAsked)
		if r.UpdateCtx[sm.CtxPatientAskedForAgent] != "1" {
			t.Fatalf("%q: marca de paciente que pidió asesor", word)
		}
	}
}

func TestTurn_NotMineOnSendStopsTurn(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{toolCall("devolver_al_bot", `{"opcion":"bot_reanudar"}`)}}
	a, ports, store := newTestAgent(fake)
	ports.returnErr = ErrNotMine
	r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("listo"))
	if err != nil {
		t.Fatal(err)
	}
	assertSilentTakeover(t, r)
	if len(store.finished) != 1 || store.finished[0] != outcomeHumanTookOver {
		t.Fatalf("cierres = %v", store.finished)
	}
}

func assertSilentTakeover(t *testing.T, r *sm.StateResult) {
	t.Helper()
	if len(r.Messages) != 0 {
		t.Fatalf("no debe salir nada: %#v", r.Messages)
	}
	if r.NextState != sm.StateEscalated {
		t.Fatalf("NextState = %s", r.NextState)
	}
	if r.UpdateCtx["pre_escalation_state"] != testStep {
		t.Fatalf("pre_escalation_state = %q", r.UpdateCtx["pre_escalation_state"])
	}
	if !clears(r, sm.CtxAIAgentTranscript) || !hasEvent(r, "ai_agent_human_took_over") {
		t.Fatalf("claves %v, eventos %v", r.ClearCtx, r.Events)
	}
}

func TestTurn_HumanOwnsStaysSilent(t *testing.T) {
	t.Run("antes del modelo", func(t *testing.T) {
		fake := &llmtest.Fake{}
		a, ports, _ := newTestAgent(fake)
		ports.owns = []bool{true}
		r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola"))
		if err != nil {
			t.Fatal(err)
		}
		assertSilentTakeover(t, r)
		if len(fake.Requests) != 0 {
			t.Fatal("no se llama al modelo")
		}
	})
	t.Run("404 al consultar", func(t *testing.T) {
		a, ports, _ := newTestAgent(&llmtest.Fake{})
		ports.ownsErr = ErrNotMine
		r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola"))
		if err != nil {
			t.Fatal(err)
		}
		assertSilentTakeover(t, r)
	})
	t.Run("tomada mientras el modelo respondía", func(t *testing.T) {
		fake := &llmtest.Fake{Responses: []llm.Response{{Text: "Claro, te ayudo."}}}
		a, ports, _ := newTestAgent(fake)
		ports.owns = []bool{false, true}
		r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola"))
		if err != nil {
			t.Fatal(err)
		}
		if len(fake.Requests) != 1 {
			t.Fatal("el modelo sí respondió")
		}
		assertSilentTakeover(t, r)
	})
}

func TestTurn_DisabledLeavesToMenuUnsigned(t *testing.T) {
	for name, set := range map[string]func(*fakePorts){
		"apagado": func(p *fakePorts) { p.disabled = true },
		"error":   func(p *fakePorts) { p.enabledErr = errors.New("caído") },
	} {
		t.Run(name, func(t *testing.T) {
			fake := &llmtest.Fake{}
			a, ports, store := newTestAgent(fake)
			set(ports)
			r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola"))
			if err != nil {
				t.Fatal(err)
			}
			if r.NextState != sm.StateCheckBusinessHours || len(fake.Requests) != 0 {
				t.Fatalf("NextState %s, peticiones %d", r.NextState, len(fake.Requests))
			}
			if len(r.Messages) != 1 || len(assistantTexts(t, r)) != 0 {
				t.Fatalf("un aviso SIN firma del asistente: %#v", r.Messages)
			}
			if !clears(r, sm.CtxAIAgentTranscript) || store.finished[0] != outcomeDisabled {
				t.Fatalf("claves %v, cierres %v", r.ClearCtx, store.finished)
			}
		})
	}
}

func TestTurn_VirtualMessageIgnored(t *testing.T) {
	for _, msg := range []bird.InboundMessage{
		{ID: "agent-resume-x-1", Text: "__resume__"},
		{ID: "virtual-x-1", Text: "hola"},
		{ID: "agent-cmd-x-1", Text: "algo"},
		{ID: "m-9", Text: "__resume__"},
	} {
		fake := &llmtest.Fake{}
		a, ports, _ := newTestAgent(fake)
		r, err := a.Turn(context.Background(), agentSession("max_reintentos"), msg)
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Messages) != 0 || r.NextState != sm.StateAIAgent || len(fake.Requests) != 0 || ports.ownsCalls != 0 {
			t.Fatalf("%#v: debe ignorarse (%#v)", msg, r)
		}
	}
}

func TestTurn_ModelUnavailableHandsOff(t *testing.T) {
	fake := &llmtest.Fake{Err: llm.ErrUnavailable}
	a, _, store := newTestAgent(fake)
	r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola"))
	if err != nil {
		t.Fatal(err)
	}
	assertHandOff(t, r, "max_reintentos")
	if !hasEvent(r, "ai_agent_model_error") || store.finished[0] != outcomeError {
		t.Fatalf("eventos %v, cierres %v", r.Events, store.finished)
	}
	if len(r.Messages) != 1 || len(assistantTexts(t, r)) != 0 {
		t.Fatalf("el aviso de pase a persona va sin firma: %#v", r.Messages)
	}
}

// slowModel no responde hasta que vence el plazo.
type slowModel struct{}

func (slowModel) Complete(ctx context.Context, _ llm.Request) (llm.Response, error) {
	<-ctx.Done()
	return llm.Response{}, llm.ErrUnavailable
}

func TestTurn_ModelSlowHandsOff(t *testing.T) {
	cfg := testConfig()
	cfg.TurnBudget = 50 * time.Millisecond
	a := New(cfg, slowModel{}, &fakePorts{}, &fakeStore{})
	start := time.Now()
	r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola"))
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("el plazo del turno no cortó")
	}
	assertHandOff(t, r, "max_reintentos")
}

func TestTurn_ResumesFromStoredTranscript(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{{Text: "Perfecto, sigamos."}}}
	a, _, _ := newTestAgent(fake)
	sess := agentSession("max_reintentos")
	tr := transcript(nil).add(roleBot, "Escribe tu documento").add(rolePatient, "lo tengo en la casa").
		add(roleAssistant, "Tranquilo, ¿lo tienes en una foto?")
	sess.SetContext(sm.CtxAIAgentTranscript, tr.encode())

	r, err := a.Turn(context.Background(), sess, textMsg("sí, ya lo busco"))
	if err != nil {
		t.Fatal(err)
	}
	all := requestText(fake.Requests[0])
	for _, want := range []string{"lo tengo en la casa", "¿lo tienes en una foto?", "sí, ya lo busco"} {
		if !strings.Contains(all, want) {
			t.Fatalf("la petición no incluye %q:\n%s", want, all)
		}
	}
	if got := assistantTexts(t, r); len(got) != 1 || got[0] != "Perfecto, sigamos." {
		t.Fatalf("respuesta = %#v", got)
	}
	saved := loadTranscriptRaw(r.UpdateCtx[sm.CtxAIAgentTranscript])
	if len(saved) != 5 || saved[4].Role != roleAssistant {
		t.Fatalf("transcripción guardada = %#v", saved)
	}
	if r.UpdateCtx[sm.CtxAIAgentTurns] != "1" {
		t.Fatalf("turnos = %q", r.UpdateCtx[sm.CtxAIAgentTurns])
	}
}

func TestTurn_CapsByTurnsAndMinutes(t *testing.T) {
	t.Run("turnos", func(t *testing.T) {
		fake := &llmtest.Fake{}
		a, _, store := newTestAgent(fake)
		sess := agentSession("max_reintentos")
		sess.SetContext(sm.CtxAIAgentTurns, "12")
		r, err := a.Turn(context.Background(), sess, textMsg("hola"))
		if err != nil {
			t.Fatal(err)
		}
		assertHandOff(t, r, "max_reintentos")
		if len(fake.Requests) != 0 || !hasEvent(r, "ai_agent_cap_reached") || store.finished[0] != outcomeCap {
			t.Fatalf("peticiones %d, eventos %v, cierres %v", len(fake.Requests), r.Events, store.finished)
		}
	})
	t.Run("minutos", func(t *testing.T) {
		fake := &llmtest.Fake{}
		a, _, _ := newTestAgent(fake)
		sess := agentSession("max_reintentos")
		sess.SetContext(sm.CtxAIAgentStartedAt, time.Now().Add(-31*time.Minute).Format(time.RFC3339))
		r, err := a.Turn(context.Background(), sess, textMsg("hola"))
		if err != nil {
			t.Fatal(err)
		}
		assertHandOff(t, r, "max_reintentos")
		if len(fake.Requests) != 0 {
			t.Fatal("al tope no se llama al modelo")
		}
	})
}

// El tope de minutos es para una conversación seguida. Quien vuelve tras un silencio más largo que el
// tope (contestó «Hola» a los 55 minutos) empieza otro tramo: el asistente le
// responde y el reloj arranca de nuevo. Sin silencio largo, el tope corta como siempre.
func TestTurn_MinutesCapRestartsAfterLongSilence(t *testing.T) {
	ago := func(d time.Duration) string { return time.Now().Add(-d).Format(time.RFC3339) }
	t.Run("vuelve tras el silencio", func(t *testing.T) {
		fake := &llmtest.Fake{Responses: []llm.Response{{Text: "Hola, sigamos."}}}
		a, _, _ := newTestAgent(fake)
		sess := agentSession("max_reintentos")
		sess.SetContext(sm.CtxAIAgentStartedAt, ago(55*time.Minute))
		sess.SetContext(sm.CtxAIAgentLastTurnAt, ago(54*time.Minute))
		r, err := a.Turn(context.Background(), sess, textMsg("Hola"))
		if err != nil {
			t.Fatal(err)
		}
		if len(fake.Requests) != 1 || r.NextState != sm.StateAIAgent || hasEvent(r, "ai_agent_cap_reached") {
			t.Fatalf("debía responder el asistente: peticiones %d, estado %s, eventos %v", len(fake.Requests), r.NextState, r.Events)
		}
		started, err := time.Parse(time.RFC3339, r.UpdateCtx[sm.CtxAIAgentStartedAt])
		if err != nil || time.Since(started) > time.Minute {
			t.Fatalf("el reloj no arrancó de nuevo: %q", r.UpdateCtx[sm.CtxAIAgentStartedAt])
		}
		if r.UpdateCtx[sm.CtxAIAgentLastTurnAt] == "" {
			t.Fatal("falta la hora del último turno")
		}
	})
	t.Run("vuelve y el turno acaba en devolución", func(t *testing.T) {
		// Si el paso rechaza la devolución, el tramo nuevo no se pierde: la hora queda guardada.
		fake := &llmtest.Fake{Responses: []llm.Response{toolCall(actionReturnToBot, `{"opcion":"bot_reanudar"}`)}}
		a, _, _ := newTestAgent(fake)
		sess := agentSession("max_reintentos")
		sess.SetContext(sm.CtxAIAgentStartedAt, ago(55*time.Minute))
		sess.SetContext(sm.CtxAIAgentLastTurnAt, ago(54*time.Minute))
		r, err := a.Turn(context.Background(), sess, textMsg("Hola"))
		if err != nil {
			t.Fatal(err)
		}
		started, err := time.Parse(time.RFC3339, r.UpdateCtx[sm.CtxAIAgentStartedAt])
		if err != nil || time.Since(started) > time.Minute {
			t.Fatalf("el reloj no quedó guardado: %q", r.UpdateCtx[sm.CtxAIAgentStartedAt])
		}
	})
	t.Run("conversación seguida", func(t *testing.T) {
		fake := &llmtest.Fake{}
		a, _, _ := newTestAgent(fake)
		sess := agentSession("max_reintentos")
		sess.SetContext(sm.CtxAIAgentStartedAt, ago(31*time.Minute))
		sess.SetContext(sm.CtxAIAgentLastTurnAt, ago(5*time.Minute))
		r, err := a.Turn(context.Background(), sess, textMsg("hola"))
		if err != nil {
			t.Fatal(err)
		}
		assertHandOff(t, r, "max_reintentos")
		if len(fake.Requests) != 0 {
			t.Fatal("al tope no se llama al modelo")
		}
	})
}

func TestTurn_PassToPersonCarriesSummary(t *testing.T) {
	long := strings.Repeat("é", 600)
	fake := &llmtest.Fake{Responses: []llm.Response{toolCall("pasar_a_persona", `{"resumen":"`+long+`"}`)}}
	a, _, _ := newTestAgent(fake)
	r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola"))
	if err != nil {
		t.Fatal(err)
	}
	assertHandOff(t, r, "max_reintentos")
	if n := len([]rune(r.UpdateCtx["escalation_note"])); n != maxSummaryRunes {
		t.Fatalf("resumen de %d runas, quiero %d", n, maxSummaryRunes)
	}
}

func TestTurn_TerminarGoesToMenu(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{toolCall("terminar", `{}`)}}
	a, _, _ := newTestAgent(fake)
	r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("gracias, eso era"))
	if err != nil {
		t.Fatal(err)
	}
	if r.NextState != sm.StateCheckBusinessHours || !clears(r, sm.CtxAIAgentTranscript) {
		t.Fatalf("resultado = %#v", r)
	}
}

func TestTurn_SeeReturnMenuFeedsModel(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{
		toolCall("ver_menu_retorno", `{}`),
		{Text: "Listo, sigamos con tu documento."},
	}}
	a, _, _ := newTestAgent(fake)
	if _, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola")); err != nil {
		t.Fatal(err)
	}
	second := fake.Requests[1].Messages
	last := second[len(second)-1]
	if len(last.ToolResults) != 1 || !strings.Contains(last.ToolResults[0].Content, sm.ReturnResume) {
		t.Fatalf("el menú de retorno no volvió al modelo: %#v", last)
	}
}

func TestTurn_GuardRetriesOnceThenHandsOff(t *testing.T) {
	t.Run("corrige", func(t *testing.T) {
		fake := &llmtest.Fake{Responses: []llm.Response{{Text: "Tu cita quedó agendada"}, {Text: "Sigamos con tu documento."}}}
		a, _, _ := newTestAgent(fake)
		r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola"))
		if err != nil {
			t.Fatal(err)
		}
		if got := assistantTexts(t, r); len(got) != 1 || got[0] != "Sigamos con tu documento." {
			t.Fatalf("respuesta = %#v", got)
		}
	})
	t.Run("insiste", func(t *testing.T) {
		fake := &llmtest.Fake{Responses: []llm.Response{{Text: "Llama al 3001112233"}, {Text: "Escribe a a@b.co"}}}
		a, _, _ := newTestAgent(fake)
		r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola"))
		if err != nil {
			t.Fatal(err)
		}
		assertHandOff(t, r, "max_reintentos")
		if len(assistantTexts(t, r)) != 0 {
			t.Fatal("nada filtrado sale al paciente")
		}
	})
}

func TestTurn_PassToPersonKeepsStepNote(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{toolCall("pasar_a_persona", `{"resumen":"No coincide el lado"}`)}}
	a, _, _ := newTestAgent(fake)
	sess := agentSession("cups_posible_mala_lectura")
	sess.SetContext("escalation_note", "Candidatos: 883101, 883102")
	r, err := a.Turn(context.Background(), sess, textMsg("dice derecha"))
	if err != nil {
		t.Fatal(err)
	}
	note := r.UpdateCtx["escalation_note"]
	if !strings.HasPrefix(note, "Candidatos: 883101, 883102") || !strings.Contains(note, "No coincide el lado") {
		t.Fatalf("nota = %q", note)
	}
}

// Los motivos «siempre humano» del spec (sección «Qué motivos toma el asistente») no entran nunca,
// aunque AI_AGENT_REASONS los liste por error.
func TestAdmits_AlwaysHumanReasonsDeniedEvenIfConfigured(t *testing.T) {
	ctx := context.Background()
	for _, reason := range []string{
		sm.EscalationReasonSanitasBlock, sm.EscalationReasonNoCoverage, sm.EscalationReasonPolicy,
		sm.EscalationReasonSoatEntity, sm.EscalationReasonParticularLiga, sm.EscalationReasonMedicationError,
		sm.EscalationReasonMedicationIntravenous, sm.EscalationReasonNoEntities, sm.EscalationReasonEntityUnresolved,
		sm.EscalationReasonEmgConsolidationFailed, sm.EscalationReasonSleepStudy, sm.EscalationReasonResultsName,
		sm.EscalationReasonAgentInputRejected, sm.EscalationReasonBotDisabled,
		sm.EscalationReasonNotifNoResponse, sm.EscalationReasonNotifSystemFailure, sm.EscalationReasonNotifFreeText,
		sm.EscalationReasonNotifSiesaPending, sm.EscalationReasonRescheduleNoProcedure, sm.EscalationReasonRescheduleNoSlots,
	} {
		cfg := testConfig()
		cfg.Reasons = append(cfg.Reasons, reason)
		a := New(cfg, &llmtest.Fake{}, &fakePorts{}, &fakeStore{})
		sess := &session.Session{ID: "s", PhoneNumber: "nectar:42"}
		if a.Admits(ctx, sess, sm.AIAgentEntry{Reason: reason, Step: testStep}) {
			t.Errorf("%s es «siempre humano»: no admite aunque esté configurado", reason)
		}
	}
	// Un motivo elegible configurado sigue entrando.
	a, _, _ := newTestAgent(&llmtest.Fake{})
	if !a.Admits(ctx, &session.Session{ID: "s", PhoneNumber: "nectar:42"}, sm.AIAgentEntry{Reason: "max_reintentos", Step: testStep}) {
		t.Fatal("max_reintentos configurado: admite")
	}
}

// escalationCaseSession es una sesión en el asistente con lo que describe la escalación que lo trajo.
func escalationCaseSession() (*session.Session, []string) {
	sess := agentSession(sm.EscalationReasonSIAU)
	keys := []string{
		sm.CtxEscalationReason, sm.CtxPatientAskedForAgent, sm.CtxEscalationLastInput,
		sm.CtxEscalationWaitingListID, sm.CtxOCRFailureCause, sm.CtxOCRUnreadNames, sm.CtxOCRFailedReads,
	}
	for _, k := range keys {
		if sess.GetContext(k) == "" {
			sess.SetContext(k, "1")
		}
	}
	return sess, keys
}

// Salir del asistente SIN persona («menú», Néctar lo apagó, despedida) cierra la escalación: lo que
// la describía se borra, o la siguiente que dispare el bot se leería como pedida por el paciente.
func TestTurn_LeaveToMenuClearsEscalationKeys(t *testing.T) {
	for name, run := range map[string]func(*Agent, *fakePorts, *session.Session) (*sm.StateResult, error){
		"menu": func(a *Agent, _ *fakePorts, s *session.Session) (*sm.StateResult, error) {
			return a.Turn(context.Background(), s, textMsg("menú"))
		},
		"disabled": func(a *Agent, p *fakePorts, s *session.Session) (*sm.StateResult, error) {
			p.disabled = true
			// Una escalación del bot: la pedida por el paciente va a una persona (ruling del coordinador,
			// TestTurn_DisabledPatientAskedGoesToPerson).
			s.SetContext(sm.CtxAIAgentReason, "max_reintentos")
			delete(s.Context, sm.CtxPatientAskedForAgent)
			return a.Turn(context.Background(), s, textMsg("hola"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, ports, _ := newTestAgent(&llmtest.Fake{})
			sess, keys := escalationCaseSession()
			r, err := run(a, ports, sess)
			if err != nil {
				t.Fatal(err)
			}
			for _, k := range keys {
				if !clears(r, k) {
					t.Errorf("%s: la salida sin persona borra %s: %v", name, k, r.ClearCtx)
				}
			}
			if clears(r, sm.CtxAIAgentEntries) {
				t.Error("el contador de entradas se conserva")
			}
		})
	}
}

// Una persona tomó la conversación: la escalación del asistente terminó; lo que la describía se borra.
func TestTurn_TakeoverClearsEscalationKeys(t *testing.T) {
	a, ports, _ := newTestAgent(&llmtest.Fake{})
	ports.owns = []bool{true}
	sess, keys := escalationCaseSession()
	r, err := a.Turn(context.Background(), sess, textMsg("hola"))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if !clears(r, k) {
			t.Errorf("la toma de una persona borra %s: %v", k, r.ClearCtx)
		}
	}
}

// El paso a una persona los conserva: la escalación que sigue los necesita.
func TestTurn_HandOffKeepsEscalationKeys(t *testing.T) {
	a, _, _ := newTestAgent(&llmtest.Fake{})
	sess, keys := escalationCaseSession()
	r, err := a.Turn(context.Background(), sess, textMsg("quiero hablar con un asesor"))
	if err != nil {
		t.Fatal(err)
	}
	if r.NextState != sm.StateEscalateToAgent {
		t.Fatalf("debe pasar a una persona: %s", r.NextState)
	}
	for _, k := range keys {
		if clears(r, k) {
			t.Errorf("el paso a una persona conserva %s", k)
		}
	}
}

// Los avisos del worker solo valen con su id de mensaje virtual: el paciente que escribe el texto
// literal es un mensaje más y lo atiende el modelo.
func TestTurn_TypedMarkersAreNormalText(t *testing.T) {
	for _, marker := range []string{sm.AIAgentDisabledText, sm.AIAgentDisabledEntryText, sm.AIAgentReturnRejectedText, sm.AIAgentNotMineText} {
		t.Run(marker, func(t *testing.T) {
			fake := &llmtest.Fake{Responses: []llm.Response{{Text: "¿En qué te ayudo?"}}}
			a, _, store := newTestAgent(fake)
			sess := agentSession("max_reintentos")
			sess.SetContext(sm.CtxAIAgentReturnRejected, "El documento no es válido.")
			r, err := a.Turn(context.Background(), sess, textMsg(marker))
			if err != nil {
				t.Fatal(err)
			}
			if r.NextState != sm.StateAIAgent || len(fake.Requests) != 1 || len(store.finished) != 0 {
				t.Fatalf("NextState %s, peticiones %d, cierres %v", r.NextState, len(fake.Requests), store.finished)
			}
			if !strings.Contains(requestText(fake.Requests[0]), marker) {
				t.Fatal("el texto del paciente entra a la conversación como suyo")
			}
			if strings.Contains(requestText(fake.Requests[0]), "no aceptó la devolución") {
				t.Fatal("no es un rechazo de devolución")
			}
		})
	}
}

// Offerable: lo que admite Y Néctar tiene encendido; apagado, error o 404 de GET …/state = no se ofrece.
func TestOfferable_RequiresNectarEnabled(t *testing.T) {
	entry := sm.AIAgentEntry{Reason: "max_reintentos", Step: testStep}
	sess := func() *session.Session {
		return &session.Session{ID: "sess-1", PhoneNumber: "nectar:42", CurrentState: testStep}
	}
	for name, tc := range map[string]struct {
		set  func(*fakePorts)
		want bool
	}{
		"encendido": {func(*fakePorts) {}, true},
		"apagado":   {func(p *fakePorts) { p.disabled = true }, false},
		"error":     {func(p *fakePorts) { p.enabledErr = errors.New("502") }, false},
		"404":       {func(p *fakePorts) { p.enabledErr = ErrNotMine }, false},
	} {
		t.Run(name, func(t *testing.T) {
			a, ports, _ := newTestAgent(&llmtest.Fake{})
			tc.set(ports)
			if !a.Admits(context.Background(), sess(), entry) {
				t.Fatal("Admits no mira a Néctar")
			}
			if got := a.Offerable(context.Background(), sess(), entry); got != tc.want {
				t.Fatalf("Offerable = %v, quiero %v", got, tc.want)
			}
		})
	}
}

// ── costo y pensamiento ──────────────────────────────────────────────────────────────────────

// El nivel de razonamiento de la configuración va en cada llamada del turno.
func TestTurn_SendsEffort(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{toolCall("ver_menu_retorno", `{}`), {Text: "Sigamos."}}}
	cfg := testConfig()
	cfg.Effort = "low"
	a := New(cfg, fake, &fakePorts{}, &fakeStore{})
	if _, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola")); err != nil {
		t.Fatal(err)
	}
	for i, req := range fake.Requests {
		if req.Effort != "low" {
			t.Fatalf("llamada %d: effort %q", i, req.Effort)
		}
	}
}

// El turno del asistente vuelve al modelo con sus bloques tal como llegaron (pensamiento con firma),
// tanto tras una acción como tras un texto que el filtro rechazó.
func TestTurn_PassesThinkingBlocksBack(t *testing.T) {
	thinking := json.RawMessage(`{"type":"thinking","thinking":"","signature":"firma"}`)
	first := toolCall("ver_menu_retorno", `{}`)
	first.Raw = []json.RawMessage{thinking, json.RawMessage(`{"type":"tool_use","id":"c-ver_menu_retorno","name":"ver_menu_retorno","input":{}}`)}
	guarded := llm.Response{Text: "Tu cita quedó agendada", Raw: []json.RawMessage{thinking, json.RawMessage(`{"type":"text","text":"Tu cita quedó agendada"}`)}}
	fake := &llmtest.Fake{Responses: []llm.Response{first, guarded, {Text: "Sigamos con tu documento."}}}
	a, _, _ := newTestAgent(fake)
	if _, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola")); err != nil {
		t.Fatal(err)
	}
	if len(fake.Requests) != 3 {
		t.Fatalf("llamadas = %d", len(fake.Requests))
	}
	second := fake.Requests[1].Messages
	if asst := second[len(second)-2]; asst.Role != "assistant" || len(asst.Raw) != 2 || string(asst.Raw[0]) != string(thinking) {
		t.Fatalf("tras la acción: %#v", asst)
	}
	third := fake.Requests[2].Messages
	if asst := third[len(third)-2]; asst.Role != "assistant" || len(asst.Raw) != 2 || string(asst.Raw[0]) != string(thinking) {
		t.Fatalf("tras el filtro: %#v", asst)
	}
}

// Un rechazo del modelo o una respuesta cortada por el tope de tokens no llega al paciente ni
// ejecuta acciones: pasa a una persona.
func TestTurn_RefusalAndMaxTokensHandOff(t *testing.T) {
	for _, tc := range []struct {
		name string
		resp llm.Response
	}{
		{"rechazo vacío", llm.Response{StopReason: llm.StopRefusal}},
		{"rechazo a medias", llm.Response{StopReason: llm.StopRefusal, Text: "Claro, te"}},
		{"tope de tokens", llm.Response{StopReason: llm.StopMaxTokens, Text: "Sigamos con tu docu"}},
		{"tope con acción", llm.Response{StopReason: llm.StopMaxTokens, ToolCalls: []llm.ToolCall{{ID: "c1", Name: "devolver_al_bot", Args: json.RawMessage(`{"opcion":"C`)}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &llmtest.Fake{Responses: []llm.Response{tc.resp}}
			a, ports, _ := newTestAgent(fake)
			r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola"))
			if err != nil {
				t.Fatal(err)
			}
			assertHandOff(t, r, "max_reintentos")
			if len(assistantTexts(t, r)) != 0 || len(ports.returns) != 0 || len(fake.Requests) != 1 {
				t.Fatalf("mensajes %#v, devoluciones %v, llamadas %d", r.Messages, ports.returns, len(fake.Requests))
			}
			if !hasEvent(r, "ai_agent_model_error") {
				t.Fatalf("eventos %v", r.Events)
			}
		})
	}
}

// La bitácora recibe el uso completo, con los tokens de la caché.
func TestTurn_StoresCacheUsage(t *testing.T) {
	u := llm.Usage{InputTokens: 40, OutputTokens: 9, CacheWriteTokens: 1800, CacheReadTokens: 0}
	fake := &llmtest.Fake{Responses: []llm.Response{{Text: "Sigamos.", Usage: u}}}
	a, _, store := newTestAgent(fake)
	if _, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola")); err != nil {
		t.Fatal(err)
	}
	if len(store.usages) != 1 || store.usages[0] != u {
		t.Fatalf("uso guardado = %+v", store.usages)
	}
}

// ── bitácora: mensajes, bloqueados, causa y tiempos ─────────────────────────────────────────

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// enterSession es una sesión escalada que entra al asistente con el último mensaje del bot.
func enterSession() *session.Session {
	sess := &session.Session{ID: "sess-1", PhoneNumber: "nectar:42", CurrentState: sm.StateEscalateToAgent}
	sess.SetContext(sm.CtxLastBotMsg, "Escribe tu número de documento")
	return sess
}

// La entrada siembra el último mensaje del bot y el del paciente; la respuesta registra la
// presentación (la antepone Enter) y luego el texto del asistente, en ese orden.
func TestRecords_EnterReplyOrder(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{{Text: "¿Tienes tu documento a mano?"}}}
	a, _, store := newTestAgent(fake)
	if _, err := a.Enter(context.Background(), enterSession(), sm.AIAgentEntry{Reason: "max_reintentos", Step: testStep}, textMsg("no se cual es")); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"bot:Escribe tu número de documento",
		"paciente:no se cual es",
		"bot:" + PresentationText,
		"asistente:¿Tienes tu documento a mano?",
	}
	if !equalStrings(store.messages, want) {
		t.Fatalf("mensajes = %#v\nquiero %#v", store.messages, want)
	}
	if !equalStrings(store.models, []string{"modelo-prueba"}) {
		t.Fatalf("modelo de Start = %v", store.models)
	}
}

// Una respuesta con un precio inventado no sale: queda como «bloqueado» con su porqué y una acción
// «bloqueado» con la categoría; la segunda respuesta sí sale.
func TestRecords_GuardBlockedThenReply(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{
		{Text: "La consulta tiene un precio de 50 mil"}, {Text: "Sigamos con tu documento."},
	}}
	a, _, store := newTestAgent(fake)
	if _, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola")); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"paciente:hola",
		"bloqueado:(promesa o precio («precio»)) La consulta tiene un precio de 50 mil",
		"asistente:Sigamos con tu documento.",
	}
	if !equalStrings(store.messages, want) {
		t.Fatalf("mensajes = %#v\nquiero %#v", store.messages, want)
	}
	if !containsString(store.actions, "bloqueado:guard:precio") || !containsString(store.actions, "turno:ok:2") {
		t.Fatalf("acciones = %v", store.actions)
	}
}

// Si una persona tomó la conversación al responder, no sale nada y no se registra nada de la respuesta.
func TestRecords_NothingLoggedOnTakeoverAtReply(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{{Text: "¿Tienes tu documento a mano?"}}}
	a, ports, store := newTestAgent(fake)
	ports.owns = []bool{true}
	r, err := a.Enter(context.Background(), enterSession(), sm.AIAgentEntry{Reason: "max_reintentos", Step: testStep}, textMsg("no se cual es"))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Messages) != 0 {
		t.Fatalf("nada sale al paciente: %#v", r.Messages)
	}
	for _, m := range store.messages {
		if m == "bot:"+PresentationText || strings.HasPrefix(m, "asistente:") {
			t.Fatalf("se registró un mensaje que no salió: %#v", store.messages)
		}
	}
	if !equalStrings(store.causes, []string{"human_took_over"}) {
		t.Fatalf("causas = %v", store.causes)
	}
}

// Dos respuestas filtradas: persona con la causa «guard».
func TestRecords_DoubleGuardCauseIsGuard(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{{Text: "Llama al 3001112233"}, {Text: "Escribe a a@b.co"}}}
	a, _, store := newTestAgent(fake)
	if _, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola")); err != nil {
		t.Fatal(err)
	}
	if !equalStrings(store.causes, []string{"guard"}) || !equalStrings(store.finished, []string{outcomeError}) {
		t.Fatalf("causas %v, cierres %v", store.causes, store.finished)
	}
	if !containsString(store.actions, "bloqueado:guard:número que no está en la conversación") ||
		!containsString(store.actions, "bloqueado:guard:enlace") {
		t.Fatalf("acciones = %v", store.actions)
	}
}

// El «mensaje» de pasar_a_persona que no pasa el guard queda como «bloqueado»; el resumen se guarda.
func TestRecords_HandOffMessageBlocked(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{
		toolCall(actionHandOff, `{"resumen":"Necesita ayuda con el documento","mensaje":"Llama al 3001112233"}`),
	}}
	a, _, store := newTestAgent(fake)
	r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola"))
	if err != nil {
		t.Fatal(err)
	}
	if len(assistantTexts(t, r)) != 0 {
		t.Fatal("el mensaje filtrado no sale")
	}
	if !containsString(store.messages, "bloqueado:(número que no está en la conversación) Llama al 3001112233") {
		t.Fatalf("mensajes = %#v", store.messages)
	}
	if !containsString(store.actions, "bloqueado:guard:número que no está en la conversación") {
		t.Fatalf("acciones = %v", store.actions)
	}
	if !equalStrings(store.summaries, []string{"Necesita ayuda con el documento"}) || !equalStrings(store.causes, []string{"assistant"}) {
		t.Fatalf("resúmenes %v, causas %v", store.summaries, store.causes)
	}
}

// Cada converse deja una fila «turno» con el número de llamadas al modelo.
func TestRecords_TurnRowPerConverse(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{{Text: "Sigamos."}}}
	a, _, store := newTestAgent(fake)
	if _, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("hola")); err != nil {
		t.Fatal(err)
	}
	if !containsString(store.actions, "turno:ok:1") {
		t.Fatalf("acciones = %v", store.actions)
	}
}

// devolver_al_bot guarda la opción como detalle.
func TestRecords_ReturnOptionDetail(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{toolCall(actionReturnToBot, `{"opcion":"bot_reanudar"}`)}}
	a, _, store := newTestAgent(fake)
	if _, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("ya lo encontré")); err != nil {
		t.Fatal(err)
	}
	if !containsString(store.actions, actionReturnToBot+":ok:"+sm.ReturnResume) {
		t.Fatalf("acciones = %v", store.actions)
	}
}

// «menú» queda registrado como mensaje del paciente antes de salir; la causa es «menu».
func TestRecords_PatientMessageBeforeMenuExit(t *testing.T) {
	a, _, store := newTestAgent(&llmtest.Fake{})
	if _, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("menú")); err != nil {
		t.Fatal(err)
	}
	if n := len(store.messages); n == 0 || store.messages[n-1] != "paciente:menú" {
		t.Fatalf("mensajes = %#v", store.messages)
	}
	if !equalStrings(store.causes, []string{"menu"}) {
		t.Fatalf("causas = %v", store.causes)
	}
}

// Sin id de la bitácora no se escribe nada, y el paciente recibe lo mismo que con id.
func TestRecords_NoStoreWritesWithoutConvID(t *testing.T) {
	run := func(noID bool) (*sm.StateResult, *fakeStore) {
		fake := &llmtest.Fake{Responses: []llm.Response{{Text: "Precio de 5 pesos"}, {Text: "¿Tienes tu documento a mano?"}}}
		a, _, store := newTestAgent(fake)
		store.noID = noID
		r, err := a.Enter(context.Background(), enterSession(), sm.AIAgentEntry{Reason: "max_reintentos", Step: testStep}, textMsg("no se cual es"))
		if err != nil {
			t.Fatal(err)
		}
		return r, store
	}
	withID, storeWith := run(false)
	withoutID, storeWithout := run(true)
	if storeWithout.writes != 0 || storeWithout.turns != 0 {
		t.Fatalf("sin id: %d escrituras, %d turnos", storeWithout.writes, storeWithout.turns)
	}
	if storeWith.writes == 0 {
		t.Fatal("con id sí se escribe")
	}
	if !equalStrings(assistantTexts(t, withID), assistantTexts(t, withoutID)) || len(withID.Messages) != len(withoutID.Messages) {
		t.Fatalf("mensajes distintos: %#v vs %#v", withID.Messages, withoutID.Messages)
	}
}

// Los motivos de los estudios especiales van siempre a una persona.
func TestAlwaysHumanReasons_SpecialStudies(t *testing.T) {
	for _, r := range []string{sm.EscalationReasonSpecialStudiesMultiple, sm.EscalationReasonEEGQuantity} {
		if !slices.Contains(alwaysHumanReasons, r) {
			t.Errorf("%q debe estar en alwaysHumanReasons", r)
		}
	}
}

// devolver_al_bot puede llevar «mensaje» (opcional): si pasa el guard queda guardado para que el worker lo
// envíe al APLICAR la devolución; si se descarta (caso 254: el paciente escribió en el mismo segundo), no se
// le prometió nada. Si no pasa o no viene, la devolución sigue igual sin él.
func TestTurn_ReturnToBotMessage(t *testing.T) {
	cases := []struct {
		name, args, want string
	}{
		{"valido", `{"opcion":"bot_reanudar","mensaje":"Envíame de nuevo la foto de tu orden para leerla"}`, "Envíame de nuevo la foto de tu orden para leerla"},
		{"bloqueado por el guard", `{"opcion":"bot_reanudar","mensaje":"El precio es bajo"}`, ""},
		{"vacio", `{"opcion":"bot_reanudar","mensaje":""}`, ""},
		{"sin mensaje", `{"opcion":"bot_reanudar"}`, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := &llmtest.Fake{Responses: []llm.Response{toolCall(actionReturnToBot, c.args)}}
			a, ports, store := newTestAgent(fake)
			r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("ya mandé la foto"))
			if err != nil {
				t.Fatal(err)
			}
			if len(ports.returns) != 1 || ports.returns[0].option != sm.ReturnResume {
				t.Fatalf("la devolución se pide igual: %#v", ports.returns)
			}
			if r.NextState != sm.StateAIAgent || !hasEvent(r, "ai_agent_return_requested") {
				t.Fatalf("estado %s, eventos %v", r.NextState, r.Events)
			}
			if len(r.Messages) != 0 {
				t.Fatalf("en este turno no sale nada: %#v", r.Messages)
			}
			if got := returnMessage(r, sm.ReturnResume); got != c.want {
				t.Fatalf("mensaje guardado = %q, quiero %q", got, c.want)
			}
			if c.want == "" {
				if !clears(r, sm.CtxAIAgentReturnMessage) {
					t.Fatal("sin mensaje se borra el de una devolución anterior")
				}
				return
			}
			// Aún no le llegó al paciente: ni la transcripción ni la bitácora lo dan por dicho.
			if strings.Contains(r.UpdateCtx[sm.CtxAIAgentTranscript], c.want) || slices.Contains(store.messages, roleAssistant+":"+c.want) {
				t.Fatalf("la frase aún no salió: %s %v", r.UpdateCtx[sm.CtxAIAgentTranscript], store.messages)
			}
		})
	}
}

// returnMessage es la frase que el resultado deja para cuando se aplique la devolución.
func returnMessage(r *sm.StateResult, option string) string {
	s := &session.Session{}
	s.SetContext(sm.CtxAIAgentReturnMessage, r.UpdateCtx[sm.CtxAIAgentReturnMessage])
	if m := sm.AIAgentReturnMessage(s, option); m != nil {
		return m.Text
	}
	return ""
}

// Si la devolución de la entrada no se aplicó, el paciente aún no sabe con quién habla: la presentación sale
// con la primera respuesta que sí le llega, y solo con esa.
func TestTurn_PresentationNotLostWithDroppedReturn(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{
		toolCall(actionReturnToBot, `{"opcion":"bot_reanudar"}`), {Text: "¿Qué examen es?"}, {Text: "Listo."},
	}}
	a, _, _ := newTestAgent(fake)
	sess := &session.Session{ID: "s", PhoneNumber: "nectar:42"}
	step := func(r *sm.StateResult, err error) *sm.StateResult {
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range r.ClearCtx {
			delete(sess.Context, k)
		}
		for k, v := range r.UpdateCtx {
			sess.SetContext(k, v)
		}
		sess.CurrentState = r.NextState
		return r
	}
	step(a.Enter(context.Background(), sess, sm.AIAgentEntry{Reason: "max_reintentos", Step: testStep}, textMsg("hola")))
	if got := assistantTexts(t, step(a.Turn(context.Background(), sess, textMsg("Ex")))); len(got) != 2 || got[0] != PresentationText {
		t.Fatalf("falta la presentación: %q", got)
	}
	if got := assistantTexts(t, step(a.Turn(context.Background(), sess, textMsg("cerebro")))); len(got) != 1 {
		t.Fatalf("la presentación sale una vez: %q", got)
	}
}

// En el turno de entrada la frase lleva delante la presentación: es lo primero que el paciente lee de él.
func TestEnter_ReturnMessageCarriesPresentation(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{toolCall(actionReturnToBot, `{"opcion":"bot_reanudar","mensaje":"Sigamos con tu documento"}`)}}
	a, ports, _ := newTestAgent(fake)
	r, err := a.Enter(context.Background(), &session.Session{ID: "s", PhoneNumber: "nectar:42"},
		sm.AIAgentEntry{Reason: "max_reintentos", Step: testStep}, textMsg("hola"))
	if err != nil {
		t.Fatal(err)
	}
	if got := returnMessage(r, sm.ReturnResume); got != PresentationText+"\n\nSigamos con tu documento" || len(r.Messages) != 0 {
		t.Fatalf("mensaje = %q, enviados %d", got, len(r.Messages))
	}
	// En la entrada la sesión aún no tiene estancia: la devolución lleva la recién abierta.
	if ports.returnStay != 77 {
		t.Fatalf("estancia = %d", ports.returnStay)
	}
}

// Una respuesta nueva deja sin efecto la frase de una devolución que ya no se aplicará.
func TestTurn_ReplyDropsPendingReturnMessage(t *testing.T) {
	a, _, _ := newTestAgent(&llmtest.Fake{Responses: []llm.Response{{Text: "¿Qué examen es?"}}})
	r, err := a.Turn(context.Background(), agentSession("max_reintentos"), textMsg("Ex"))
	if err != nil {
		t.Fatal(err)
	}
	if !clears(r, sm.CtxAIAgentReturnMessage) {
		t.Fatal("la frase pendiente se borra")
	}
}

// devolver_al_bot declara «mensaje» como campo opcional.
func TestTools_ReturnToBotDeclaresOptionalMessage(t *testing.T) {
	for _, tool := range tools("max_reintentos") {
		if tool.Name != actionReturnToBot {
			continue
		}
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		}
		if err := json.Unmarshal(tool.Schema, &schema); err != nil {
			t.Fatal(err)
		}
		if _, ok := schema.Properties["mensaje"]; !ok {
			t.Error("devolver_al_bot no declara mensaje")
		}
		if slices.Contains(schema.Required, "mensaje") {
			t.Error("mensaje debe ser opcional")
		}
	}
}

// Con el paso en la ocupación, «asesora de ventas» es la respuesta que el paciente le da al asistente.
func TestTurn_OccupationIsNotARequestForAPerson(t *testing.T) {
	for text, person := range map[string]bool{"asesora de ventas": false, "quiero hablar con un asesor": true, "asesora": true} {
		fake := &llmtest.Fake{Responses: []llm.Response{{Text: "Listo."}}}
		a, _, _ := newTestAgent(fake)
		sess := agentSession("max_reintentos")
		sess.SetContext(sm.CtxAIAgentStep, sm.StateRegOccupation)
		r, err := a.Turn(context.Background(), sess, textMsg(text))
		if err != nil {
			t.Fatal(err)
		}
		if got := r.NextState == sm.StateEscalateToAgent; got != person || (len(fake.Requests) == 0) != person {
			t.Errorf("%q: pasa a persona = %v, llamadas = %d", text, got, len(fake.Requests))
		}
	}
}

// «Persona» también puede ser parte de la ocupación, pero solo en ese paso.
func TestAsksForPerson_OccupationWithPersonas(t *testing.T) {
	for _, text := range []string{
		"cuidadora de personas mayores", "Cuidador de una persona mayor", "cuido personas", "transporte de personas",
		"trabajo con personas con discapacidad", "soy asesora de personas naturales", "Hogar",
	} {
		if asksForPerson(sm.StateRegOccupation, text) {
			t.Errorf("%q es una ocupación", text)
		}
		if text != "Hogar" && !asksForPerson(sm.StateRegAddress, text) {
			t.Errorf("%q: en los demás pasos, igual que siempre", text)
		}
	}
	for _, text := range []string{
		"quiero hablar con una persona", "una persona por favor", "persona", "páseme con una persona real", "necesito que me atienda una persona",
		"cuidadora, pero quiero hablar con una persona", "ama de casa, una persona por favor", "¿no hay personas ahí?",
	} {
		if !asksForPerson(sm.StateRegOccupation, text) {
			t.Errorf("%q pide una persona", text)
		}
	}
}
