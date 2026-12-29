package worker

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
	"github.com/neuro-bot/neuro-bot/internal/nectar"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	"github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/tracking"
)

// Devolución del asistente virtual con IA: el comando entra por el MISMO camino que el retorno de
// un asesor (validación y despacho), pero sin nada de lo que supone una persona: ni el tope de
// escalaciones, ni avisos o cierres en Néctar, ni la fila de escalations. Un rechazo vuelve al
// asistente, no a una persona.

const (
	aiTestStep  = "PASO_DEL_ASISTENTE_7"
	aiFieldStep = "PASO_CON_CAMPO_7"
	aiCupsStep  = "PASO_CON_CUPS_7"
)

// registerFieldStep registra un paso de prueba que ofrece campo al que devuelve.
func registerFieldStep(t *testing.T, step string, in statemachine.ReturnInput) {
	t.Helper()
	statemachine.RegisterReturnInput(step, in)
	t.Cleanup(func() { statemachine.UnregisterReturnStepForTest(step) })
}

// sideEffectSender cuenta lo que en Néctar es un efecto de una persona: desasignar y cerrar.
type sideEffectSender struct {
	*mockMessageSender
	mu        sync.Mutex
	unassigns int
}

func (s *sideEffectSender) UnassignFeedItem(phone, conv string, closed bool) error {
	s.mu.Lock()
	s.unassigns++
	s.mu.Unlock()
	return s.mockMessageSender.UnassignFeedItem(phone, conv, closed)
}

type appliedCall struct {
	sessionID, convID, step, message string
	ctxErr                           error
}

type fakeReturnHook struct{ calls []appliedCall }

func (h *fakeReturnHook) ReturnApplied(ctx context.Context, sess *session.Session, convID, step, message string) {
	h.calls = append(h.calls, appliedCall{sess.ID, convID, step, message, ctx.Err()})
}

type aiReturnFixture struct {
	pool      *MessageWorkerPool
	sm        *mockSessionMgmt
	sender    *sideEffectSender
	sess      *session.Session
	machine   *mockMessageProcessor
	hook      *fakeReturnHook
	processed []bird.InboundMessage
	saves     []string
	resumes   int
}

// aiAgentFixture deja una sesión de Néctar ACTIVA en AI_AGENT, con la estancia del asistente, la
// escalación que lo trajo y el tope de escalaciones a medias. SaveState aplica el contexto como el
// gestor real (primero borra, después pone).
func aiAgentFixture(t *testing.T, step string) *aiReturnFixture {
	t.Helper()
	f := &aiReturnFixture{hook: &fakeReturnHook{}}
	f.sm = newMockSessionMgmt()
	f.sess = &session.Session{
		ID: "s-ai", PhoneNumber: testNectarPhone, Status: session.StatusActive,
		ConversationID: "12", CurrentState: statemachine.StateAIAgent, Context: map[string]string{
			"escalation_note":                    "nota vieja de una orden",
			statemachine.CtxAIAgentStep:          step,
			statemachine.CtxAIAgentReason:        "max_reintentos",
			statemachine.CtxAIAgentTranscript:    `[{"r":"paciente","t":"hola"}]`,
			statemachine.CtxAIAgentConvID:        "77",
			statemachine.CtxAIAgentTurns:         "1",
			statemachine.CtxAIAgentEntries:       `{"` + step + `":1,"_total":1}`,
			statemachine.CtxEscalationReason:     "max_reintentos",
			statemachine.CtxPatientAskedForAgent: "1",
			statemachine.CtxEscalationCount:      "2",
		},
	}
	f.sm.findForAgentCmdFn = func(context.Context, string) (*session.Session, error) { return f.sess, nil }
	f.sm.saveFn = func(_ context.Context, s *session.Session, state string, update map[string]string, clearKeys []string) error {
		f.saves = append(f.saves, state)
		s.CurrentState = state
		for _, k := range clearKeys {
			delete(s.Context, k)
		}
		for k, v := range update {
			s.SetContext(k, v)
		}
		return nil
	}
	f.sm.resumeFn = func(_ context.Context, s *session.Session, target string) error {
		f.resumes++
		s.Status = session.StatusActive
		s.CurrentState = target
		return nil
	}
	f.machine = &mockMessageProcessor{
		processFn: func(_ context.Context, s *session.Session, msg bird.InboundMessage) (*statemachine.StateResult, error) {
			f.processed = append(f.processed, msg)
			return &statemachine.StateResult{NextState: s.CurrentState}, nil
		},
	}
	f.sender = &sideEffectSender{mockMessageSender: &mockMessageSender{}}
	f.pool = NewMessageWorkerPool(1, 10)
	f.pool.SetDependencies(f.sm, f.sender, f.machine)
	f.pool.SetAIAgentReturnHook(f.hook)
	return f
}

func aiReturn(option string, values string) AgentCommand {
	cmd := AgentCommand{
		Action: "resume", Phone: testNectarPhone, Source: SourceAIAgent, AIAgentTurns: "1", AIAgentConvID: "77",
		ReturnV1: &nectar.V1Return{Option: option},
	}
	if values != "" {
		cmd.ReturnV1.Values = json.RawMessage(values)
	}
	return cmd
}

func (f *aiReturnFixture) assertLeftAssistant(t *testing.T) {
	t.Helper()
	for _, k := range slices.Concat(statemachine.AIAgentFlowKeys(), statemachine.EscalationCaseKeys()) {
		if f.sess.GetContext(k) != "" {
			t.Fatalf("la devolución aplicada debe borrar %s", k)
		}
	}
	if f.sess.GetContext("escalation_note") != "" {
		t.Fatal("la devolución aplicada borra la nota de la escalación (si no, una orden futura la mostraría)")
	}
	if f.sess.GetContext(statemachine.CtxAIAgentEntries) == "" {
		t.Fatal("el contador de entradas al asistente se conserva")
	}
	if len(f.hook.calls) != 1 || f.hook.calls[0].convID != "77" || f.hook.calls[0].step == "" {
		t.Fatalf("la bitácora se cierra como devuelta al aplicar, con su id y su paso: %#v", f.hook.calls)
	}
}

func (f *aiReturnFixture) assertStillWithAssistant(t *testing.T) {
	t.Helper()
	if f.sess.CurrentState != statemachine.StateAIAgent {
		t.Fatalf("un rechazo deja la sesión con el asistente, está en %s", f.sess.CurrentState)
	}
	if f.sess.GetContext(statemachine.CtxAIAgentTranscript) == "" {
		t.Fatal("un rechazo conserva la transcripción")
	}
	if len(f.hook.calls) != 0 {
		t.Fatalf("un rechazo no cierra la bitácora como devuelta: %#v", f.hook.calls)
	}
	if f.resumes != 0 {
		t.Fatal("un rechazo del asistente no re-escala a una persona")
	}
}

// Una opción válida del menú hace exactamente lo mismo que con un asesor: mismo destino y mismo
// mensaje al flujo.
func TestAIAgentReturn_AppliesSameValidation(t *testing.T) {
	statemachine.RegisterStaticReturnMenu(aiTestStep,
		statemachine.ReturnOption{Label: "Seguir", Value: "seguir", Target: "OTRO_PASO", Data: "dato_de_la_opcion"})
	t.Cleanup(func() { statemachine.UnregisterReturnStepForTest(aiTestStep) })

	// Con un asesor.
	pool, _, _, hsess, resumedTo, processed := returnSession(t, aiTestStep)
	asNectar(hsess)
	pool.processAgentCommand(context.Background(), AgentCommand{
		Action: "resume", Phone: hsess.PhoneNumber, ReturnV1: &nectar.V1Return{Option: "seguir"},
	})

	// Con el asistente.
	f := aiAgentFixture(t, aiTestStep)
	f.pool.processAgentCommand(context.Background(), aiReturn("seguir", ""))

	if f.sess.CurrentState != *resumedTo || *resumedTo != "OTRO_PASO" {
		t.Fatalf("destino: asistente %q, asesor %q", f.sess.CurrentState, *resumedTo)
	}
	if len(f.processed) != 1 {
		t.Fatalf("un solo turno del bot, got %d", len(f.processed))
	}
	got := f.processed[0]
	if got.Text != processed.Text || got.IsPostback != processed.IsPostback || got.PostbackPayload != processed.PostbackPayload {
		t.Fatalf("mensaje al flujo: asistente %#v, asesor %#v", got, *processed)
	}
	f.assertLeftAssistant(t)
}

// Un dato escrito válido se inyecta como con un asesor, en el paso de origen del asistente.
func TestAIAgentReturn_WrittenValueInjected(t *testing.T) {
	registerFieldStep(t, aiFieldStep, statemachine.ReturnInput{})
	f := aiAgentFixture(t, aiFieldStep)
	f.machine.returnInput = statemachine.ReturnInputResult{Written: true, Value: "1234567890"}

	f.pool.processAgentCommand(context.Background(),
		aiReturn(statemachine.ReturnResume, `{"documento":"1234567890"}`))

	if f.sess.CurrentState != aiFieldStep {
		t.Fatalf("se retoma en el paso de origen, got %s", f.sess.CurrentState)
	}
	if len(f.processed) != 1 || f.processed[0].Text != "1234567890" {
		t.Fatalf("el dato entra al flujo tal cual: %#v", f.processed)
	}
	f.assertLeftAssistant(t)
}

// El tope de escalaciones NO se reinicia: no atendió una persona.
func TestAIAgentReturn_KeepsEscalationCap(t *testing.T) {
	f := aiAgentFixture(t, "ASK_DOCUMENT")
	f.pool.processAgentCommand(context.Background(), aiReturn(statemachine.ReturnResume, ""))

	if f.sess.GetContext(statemachine.CtxEscalationCount) != "2" {
		t.Fatalf("el tope sigue igual, got %q", f.sess.GetContext(statemachine.CtxEscalationCount))
	}
	if len(f.processed) != 1 {
		t.Fatalf("la devolución se aplicó: %#v", f.processed)
	}
}

// Ni desasignar, ni cerrar, ni notas internas, ni la fila de escalations (ResumeFromEscalation),
// ni acuses «Hemos retomado»: con el bot sin persona, nada de eso existe.
func TestAIAgentReturn_NoNectarSideEffects(t *testing.T) {
	f := aiAgentFixture(t, "ASK_DOCUMENT")
	f.pool.processAgentCommand(context.Background(), aiReturn(statemachine.ReturnResume, ""))

	if f.sender.unassigns != 0 || len(f.sender.closedConvs) != 0 || countSent(f.sender.mockMessageSender, "internal") != 0 {
		t.Fatalf("efectos en Néctar: unassign=%d close=%v internal=%d",
			f.sender.unassigns, f.sender.closedConvs, countSent(f.sender.mockMessageSender, "internal"))
	}
	if len(sentTexts(f.sender.mockMessageSender)) != 0 {
		t.Fatalf("el paciente no recibe acuse de retorno: %v", sentTexts(f.sender.mockMessageSender))
	}
	if f.resumes != 0 || f.sm.completeCalls != 0 {
		t.Fatalf("la fila de escalations no se toca: resumes=%d complete=%d", f.resumes, f.sm.completeCalls)
	}
	if len(f.processed) != 1 || f.processed[0].Text != "__resume__" {
		t.Fatalf("sin dato, el paso se re-pregunta: %#v", f.processed)
	}
	f.assertLeftAssistant(t)
}

// Un dato rechazado no re-escala: la sesión sigue con el asistente, con el motivo para él.
func TestAIAgentReturn_RejectedGoesBackToAgent(t *testing.T) {
	registerFieldStep(t, aiFieldStep, statemachine.ReturnInput{})
	f := aiAgentFixture(t, aiFieldStep)
	f.machine.returnInput = statemachine.ReturnInputResult{Written: true, Value: "x", Problem: "El documento no es válido."}

	f.pool.processAgentCommand(context.Background(),
		aiReturn(statemachine.ReturnResume, `{"documento":"x"}`))

	f.assertStillWithAssistant(t)
	if f.sess.GetContext(statemachine.CtxAIAgentReturnRejected) != "El documento no es válido." {
		t.Fatalf("el motivo queda para el asistente: %q", f.sess.GetContext(statemachine.CtxAIAgentReturnRejected))
	}
	if f.sess.GetContext(statemachine.CtxAIAgentReturnRejections) != "1" {
		t.Fatalf("rechazos = %q", f.sess.GetContext(statemachine.CtxAIAgentReturnRejections))
	}
	if len(f.processed) != 1 || f.processed[0].Text != statemachine.AIAgentReturnRejectedText {
		t.Fatalf("el asistente atiende el rechazo en el acto: %#v", f.processed)
	}
	if f.sess.GetContext(statemachine.CtxEscalationCount) != "2" {
		t.Fatal("un rechazo tampoco toca el tope")
	}
}

// El segundo rechazo de la misma estancia llega al asistente con el contador en 2 (él pasa el caso
// a una persona: TestAIAgentReturn_SecondRejectionHandsOff en aiagent).
func TestAIAgentReturn_SecondRejectionCounts(t *testing.T) {
	registerFieldStep(t, aiFieldStep, statemachine.ReturnInput{})
	f := aiAgentFixture(t, aiFieldStep)
	f.sess.SetContext(statemachine.CtxAIAgentReturnRejections, "1")
	f.machine.returnInput = statemachine.ReturnInputResult{Written: true, Value: "x", Problem: "No sirve."}

	f.pool.processAgentCommand(context.Background(), aiReturn(statemachine.ReturnResume, `{"documento":"x"}`))

	if f.sess.GetContext(statemachine.CtxAIAgentReturnRejections) != "2" {
		t.Fatalf("rechazos = %q", f.sess.GetContext(statemachine.CtxAIAgentReturnRejections))
	}
	f.assertStillWithAssistant(t)
}

// Opciones que solo una persona decide (cerrar, reiniciar), opciones que no son del paso y datos en
// un paso sin campo: rechazo, nunca cierre ni reinicio ni reanudación sin decisión.
func TestAIAgentReturn_InvalidChoicesRejected(t *testing.T) {
	for name, cmd := range map[string]AgentCommand{
		"cerrar":       aiReturn(statemachine.ReturnClose, ""),
		"reiniciar":    aiReturn(statemachine.ReturnReset, ""),
		"desconocida":  aiReturn("no_existe", ""),
		"cola_vencida": aiReturn(statemachine.ReturnValueQueueExpired, ""),
		"sin_campo":    aiReturn(statemachine.ReturnResume, `{"dato":"x"}`),
	} {
		t.Run(name, func(t *testing.T) {
			f := aiAgentFixture(t, aiTestStep)
			f.pool.processAgentCommand(context.Background(), cmd)
			f.assertStillWithAssistant(t)
			if f.sess.GetContext(statemachine.CtxAIAgentReturnRejected) == "" {
				t.Fatal("falta el motivo del rechazo")
			}
			if f.sm.completeCalls != 0 || len(f.sender.closedConvs) != 0 {
				t.Fatal("el asistente no cierra la conversación")
			}
		})
	}
}

// Los CUPS escritos van a VALIDATE_OCR como con un asesor, sin notas internas ni desasignar.
func TestAIAgentReturn_WrittenCupsGoesToValidateOCR(t *testing.T) {
	registerFieldStep(t, aiCupsStep, statemachine.ReturnInput{Command: statemachine.ReturnCommandCups})
	f := aiAgentFixture(t, aiCupsStep)
	f.machine.returnInput = statemachine.ReturnInputResult{
		Written: true, Value: "883141:1", Command: statemachine.ReturnCommandCups,
	}

	f.pool.processAgentCommand(context.Background(), aiReturn(statemachine.ReturnResume, `{"cups":"883141:1"}`))

	if f.sess.CurrentState != statemachine.StateValidateOCR {
		t.Fatalf("los CUPS se validan en VALIDATE_OCR, got %s", f.sess.CurrentState)
	}
	var cups []services.CUPSEntry
	if err := json.Unmarshal([]byte(f.sess.GetContext("ocr_cups_json")), &cups); err != nil || len(cups) != 1 || cups[0].Code != "883141" {
		t.Fatalf("ocr_cups_json = %q", f.sess.GetContext("ocr_cups_json"))
	}
	if countSent(f.sender.mockMessageSender, "internal") != 0 || f.sender.unassigns != 0 {
		t.Fatal("sin notas internas ni desasignar")
	}
	if len(f.processed) != 1 {
		t.Fatalf("un turno en VALIDATE_OCR: %#v", f.processed)
	}
	f.assertLeftAssistant(t)
}

// CUPS con un problema (cantidad fuera de rango) vuelven al asistente con el motivo.
func TestAIAgentReturn_BadCupsRejected(t *testing.T) {
	registerFieldStep(t, aiCupsStep, statemachine.ReturnInput{Command: statemachine.ReturnCommandCups})
	f := aiAgentFixture(t, aiCupsStep)
	f.machine.returnInput = statemachine.ReturnInputResult{
		Written: true, Value: "883141:500", Command: statemachine.ReturnCommandCups,
	}
	f.pool.processAgentCommand(context.Background(), aiReturn(statemachine.ReturnResume, `{"cups":"883141:500"}`))
	f.assertStillWithAssistant(t)
	if f.sess.GetContext(statemachine.CtxAIAgentReturnRejected) == "" {
		t.Fatal("falta el motivo del rechazo")
	}
}

// Un comando del asistente para una sesión que ya no está con él (una persona la tomó, el paciente
// pidió el menú) se descarta sin tocar nada.
func TestAIAgentReturn_StaleSessionIgnored(t *testing.T) {
	for name, mutate := range map[string]func(*session.Session){
		"otro_paso": func(s *session.Session) { s.CurrentState = "MAIN_MENU" },
		"escalada": func(s *session.Session) {
			s.Status = session.StatusEscalated
			s.CurrentState = statemachine.StateEscalated
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := aiAgentFixture(t, "ASK_DOCUMENT")
			mutate(f.sess)
			before := f.sess.CurrentState
			f.pool.processAgentCommand(context.Background(), aiReturn(statemachine.ReturnResume, ""))
			if len(f.saves) != 0 || len(f.processed) != 0 || f.resumes != 0 || len(f.hook.calls) != 0 {
				t.Fatalf("debe descartarse: saves=%v processed=%d resumes=%d hook=%v",
					f.saves, len(f.processed), f.resumes, f.hook.calls)
			}
			if f.sess.CurrentState != before {
				t.Fatal("la sesión no cambia")
			}
		})
	}
}

// Un comando sin Source (un asesor) hace lo de siempre: retoma por ResumeFromEscalation y reinicia
// el tope de escalaciones.
func TestHumanReturn_Unchanged(t *testing.T) {
	pool, sm, _, sess, resumedTo, processed := returnSession(t, "ASK_DOCUMENT")
	asNectar(sess)
	sess.Context[statemachine.CtxEscalationCount] = "2"
	saved := 0
	sm.saveFn = func(_ context.Context, s *session.Session, state string, _ map[string]string, clearKeys []string) error {
		saved++
		s.CurrentState = state
		for _, k := range clearKeys {
			delete(s.Context, k)
		}
		return nil
	}
	pool.SetAIAgentReturnHook(&fakeReturnHook{})

	pool.processAgentCommand(context.Background(), AgentCommand{
		Action: "resume", Phone: sess.PhoneNumber, ReturnV1: &nectar.V1Return{Option: statemachine.ReturnResume},
	})

	if *resumedTo != "ASK_DOCUMENT" || processed.Text != "__resume__" {
		t.Fatalf("retorno del asesor: %q %#v", *resumedTo, *processed)
	}
	if sess.GetContext(statemachine.CtxEscalationCount) != "" {
		t.Fatal("con un asesor el tope se reinicia, como siempre")
	}
}

// ── Revisión de T7 ───────────────────────────────────────────────────────────────────────────

// El puerto encola mientras el turno del asistente tiene el candado: un comando sin fila del WAL
// que no lo consigue se reencola en memoria (antes se perdía en silencio).
func TestAIAgentReturn_LockMissRequeued(t *testing.T) {
	f := aiAgentFixture(t, "ASK_DOCUMENT")
	f.pool.lockTimeout = 20 * time.Millisecond
	if err := f.sm.PhoneMutex().Lock(context.Background(), testNectarPhone); err != nil {
		t.Fatal(err)
	}
	f.pool.processAgentCommand(context.Background(), aiReturn(statemachine.ReturnResume, ""))
	f.sm.PhoneMutex().Unlock(testNectarPhone)

	select {
	case cmd := <-f.pool.agentCmds:
		if cmd.Source != SourceAIAgent || cmd.aiFirstLockMiss.IsZero() {
			t.Fatalf("se reencola el mismo comando con su primer fallo: %#v", cmd)
		}
	default:
		t.Fatal("la devolución del asistente debe reencolarse")
	}
	if len(f.processed) != 0 {
		t.Fatal("sin candado no se aplica nada")
	}
}

// Pasado el mismo tope que los mensajes del WAL (maxPhoneLockWait) deja de reencolarse.
func TestAIAgentReturn_LockMissGivesUpAfterBound(t *testing.T) {
	f := aiAgentFixture(t, "ASK_DOCUMENT")
	f.pool.lockTimeout = 20 * time.Millisecond
	if err := f.sm.PhoneMutex().Lock(context.Background(), testNectarPhone); err != nil {
		t.Fatal(err)
	}
	cmd := aiReturn(statemachine.ReturnResume, "")
	cmd.aiFirstLockMiss = time.Now().Add(-maxPhoneLockWait - time.Second)
	f.pool.processAgentCommand(context.Background(), cmd)
	f.sm.PhoneMutex().Unlock(testNectarPhone)

	if len(f.pool.agentCmds) != 0 {
		t.Fatal("pasado el tope no se reencola")
	}
}

// Una devolución pedida antes del último turno del asistente (el paciente escribió y el asistente
// ya respondió otra cosa) llega vieja y se descarta.
func TestAIAgentReturn_StaleTurnDropped(t *testing.T) {
	sink := &observability.CaptureSink{}
	stop := observability.StartCapture(sink)
	f := aiAgentFixture(t, "ASK_DOCUMENT")
	cmd := aiReturn(statemachine.ReturnResume, "")
	cmd.AIAgentTurns = "0"
	f.pool.processAgentCommand(context.Background(), cmd)
	stop()

	if len(f.saves) != 0 || len(f.processed) != 0 || len(f.hook.calls) != 0 {
		t.Fatalf("debe descartarse: saves=%v processed=%d hook=%v", f.saves, len(f.processed), f.hook.calls)
	}
	if sink.FindStep("asistente", "return_dropped") == nil {
		t.Fatal("falta la traza return_dropped")
	}
}

// Dos mensajes seguidos dejan dos devoluciones de la misma estancia. La primera se aplica; si el caso vuelve al
// asistente antes de la segunda, esta es de la estancia anterior y no toca la nueva, aunque el número de turnos
// coincida (conv. 577 y 578, 29-dic-2026).
func TestAIAgentReturn_FromPreviousStayDropped(t *testing.T) {
	for _, turns := range []string{"", "1"} {
		sink := &observability.CaptureSink{}
		stop := observability.StartCapture(sink)
		f := aiAgentFixture(t, "ASK_DOCUMENT")
		f.sess.SetContext(statemachine.CtxAIAgentConvID, "78")
		f.sess.SetContext(statemachine.CtxAIAgentTurns, turns)
		cmd := aiReturn(statemachine.ReturnResume, "")
		cmd.AIAgentTurns = turns
		f.pool.processAgentCommand(context.Background(), cmd)
		stop()

		f.assertStillWithAssistant(t)
		if ev := sink.FindStep("asistente", "return_dropped"); ev == nil || ev.Reason != "previous_stay" {
			t.Fatalf("falta la traza return_dropped de la estancia anterior: %+v", ev)
		}
	}
}

// El destino sale SOLO del menú del paso de origen: un State, Data o ClearCtx que traiga el comando
// no cuenta.
func TestAIAgentReturn_ForgedCommandFieldsIgnored(t *testing.T) {
	f := aiAgentFixture(t, "ASK_DOCUMENT")
	f.sess.SetContext("patient_doc", "guardado")
	cmd := aiReturn(statemachine.ReturnResume, "")
	cmd.State = "OTRO_PASO"
	cmd.Data = "dato_inventado"
	cmd.DataIsPostback = true
	cmd.ClearCtx = []string{"patient_doc"}
	f.pool.processAgentCommand(context.Background(), cmd)

	if f.sess.CurrentState != "ASK_DOCUMENT" {
		t.Fatalf("el destino es el paso de origen, got %s", f.sess.CurrentState)
	}
	if len(f.processed) != 1 || f.processed[0].Text != "__resume__" || f.processed[0].IsPostback {
		t.Fatalf("sin dato del comando: %#v", f.processed)
	}
	if f.sess.GetContext("patient_doc") != "guardado" {
		t.Fatal("el ClearCtx del comando no se aplica")
	}
}

// El mensaje virtual del rechazo no es del paciente: no va a chat_events, no cuenta como actividad
// del paciente y no pisa CtxLastBotMsg (que queda con lo que respondió el asistente).
func TestAIAgentReturn_RejectionNotPatientInput(t *testing.T) {
	registerFieldStep(t, aiFieldStep, statemachine.ReturnInput{})
	f := aiAgentFixture(t, aiFieldStep)
	store := &mockEventStoreWorker{}
	f.pool.SetTracker(tracking.NewEventTracker(store))
	touches := 0
	f.sm.touchPatientFn = func(context.Context, *session.Session) error { touches++; return nil }
	f.machine.returnInput = statemachine.ReturnInputResult{Written: true, Value: "x", Problem: "No sirve."}
	f.machine.processFn = func(_ context.Context, s *session.Session, msg bird.InboundMessage) (*statemachine.StateResult, error) {
		f.processed = append(f.processed, msg)
		return statemachine.NewResult(s.CurrentState).WithText("respuesta del asistente"), nil
	}

	f.pool.processAgentCommand(context.Background(), aiReturn(statemachine.ReturnResume, `{"dato":"x"}`))

	if touches != 0 {
		t.Fatal("el rechazo no es actividad del paciente")
	}
	store.mu.Lock()
	all := slices.Concat(store.insertedEvents, store.batchEvents)
	store.mu.Unlock()
	raw, _ := json.Marshal(all)
	if strings.Contains(string(raw), statemachine.AIAgentReturnRejectedText) || strings.Contains(string(raw), "No sirve.") {
		t.Fatalf("chat_events no lleva el marcador ni el motivo: %s", raw)
	}
	if f.sess.GetContext(statemachine.CtxLastBotMsg) != "respuesta del asistente" {
		t.Fatalf("CtxLastBotMsg = %q", f.sess.GetContext(statemachine.CtxLastBotMsg))
	}
}

// Si el turno del asistente falla, el motivo guardado se borra: no queda un rechazo pendiente que
// nadie atendió.
func TestAIAgentReturn_RejectionProcessFailureClearsReason(t *testing.T) {
	registerFieldStep(t, aiFieldStep, statemachine.ReturnInput{})
	f := aiAgentFixture(t, aiFieldStep)
	f.machine.returnInput = statemachine.ReturnInputResult{Written: true, Value: "x", Problem: "No sirve."}
	f.machine.processFn = func(context.Context, *session.Session, bird.InboundMessage) (*statemachine.StateResult, error) {
		return nil, errors.New("falló")
	}

	f.pool.processAgentCommand(context.Background(), aiReturn(statemachine.ReturnResume, `{"dato":"x"}`))

	if f.sess.GetContext(statemachine.CtxAIAgentReturnRejected) != "" {
		t.Fatal("el motivo no puede quedar guardado sin que nadie lo atendiera")
	}
	if f.sess.CurrentState != statemachine.StateAIAgent {
		t.Fatalf("sigue con el asistente, got %s", f.sess.CurrentState)
	}
}

// Reiniciar es de persona, pero terminar deja al paciente en el menú principal: el motivo del rechazo
// se lo dice al asistente, para que no pase a una persona algo que el bot resuelve.
func TestAIAgentReturn_ResetRejectionPointsToEnd(t *testing.T) {
	f := aiAgentFixture(t, aiTestStep)
	f.pool.processAgentCommand(context.Background(), aiReturn(statemachine.ReturnReset, ""))
	f.assertStillWithAssistant(t)
	got := f.sess.GetContext(statemachine.CtxAIAgentReturnRejected)
	if !strings.Contains(got, "menú principal, usa terminar") {
		t.Fatalf("el rechazo de reiniciar no ofrece la salida al menú: %q", got)
	}
	// Cerrar no tiene esa salida.
	f = aiAgentFixture(t, aiTestStep)
	f.pool.processAgentCommand(context.Background(), aiReturn(statemachine.ReturnClose, ""))
	if strings.Contains(f.sess.GetContext(statemachine.CtxAIAgentReturnRejected), "menú principal") {
		t.Fatal("cerrar no lleva al menú")
	}
}

// La frase del asistente sale al APLICAR la devolución, firmada y antes de lo que envía el paso. Si la
// devolución se descarta porque el paciente escribió en ese instante (caso 254), no le llega: prometía algo
// que ya no iba a pasar.
func TestAIAgentReturn_MessageOnlyWhenApplied(t *testing.T) {
	const phrase = "Necesito que me envíes de nuevo la foto de tu orden."
	fixture := func() *aiReturnFixture {
		f := aiAgentFixture(t, "ASK_DOCUMENT")
		f.sess.SetContext(statemachine.CtxAIAgentReturnMessage, `{"option":"bot_reanudar","text":"`+phrase+`"}`)
		f.machine.processFn = func(_ context.Context, s *session.Session, _ bird.InboundMessage) (*statemachine.StateResult, error) {
			return statemachine.NewResult(s.CurrentState).WithText("Escribe tu documento"), nil
		}
		return f
	}
	f := fixture()
	f.pool.processAgentCommand(context.Background(), aiReturn(statemachine.ReturnResume, ""))
	if got := sentTexts(f.sender.mockMessageSender); !slices.Equal(got, []string{phrase, "Escribe tu documento"}) {
		t.Fatalf("enviados = %q", got)
	}
	if len(f.hook.calls) != 1 || f.hook.calls[0].message != phrase {
		t.Fatalf("la bitácora registra lo que salió: %+v", f.hook.calls)
	}
	f.assertLeftAssistant(t)

	f = fixture()
	cmd := aiReturn(statemachine.ReturnResume, "")
	cmd.AIAgentTurns = "0" // el asistente ya respondió otra cosa
	f.pool.processAgentCommand(context.Background(), cmd)
	if got := sentTexts(f.sender.mockMessageSender); len(got) != 0 {
		t.Fatalf("una devolución descartada no envía nada: %q", got)
	}
}

// Una frase guardada para otra opción no es de esta devolución: no sale.
func TestAIAgentReturn_MessageOfAnotherOptionNotSent(t *testing.T) {
	f := aiAgentFixture(t, "ASK_DOCUMENT")
	f.sess.SetContext(statemachine.CtxAIAgentReturnMessage, `{"option":"pedir_orden","text":"Envíame la foto."}`)
	f.pool.processAgentCommand(context.Background(), aiReturn(statemachine.ReturnResume, ""))
	if got := sentTexts(f.sender.mockMessageSender); len(got) != 0 || f.hook.calls[0].message != "" {
		t.Fatalf("enviados = %q, bitácora %+v", got, f.hook.calls)
	}
}

// Si el paso falla, el paciente recibe el aviso de error de siempre (nunca silencio) y la bitácora no dice
// que se le envió la frase.
func TestAIAgentReturn_StepErrorTellsThePatient(t *testing.T) {
	f := aiAgentFixture(t, "ASK_DOCUMENT")
	f.sess.SetContext(statemachine.CtxAIAgentReturnMessage, `{"option":"bot_reanudar","text":"Sigamos con tu documento."}`)
	f.machine.processFn = func(context.Context, *session.Session, bird.InboundMessage) (*statemachine.StateResult, error) {
		if len(f.hook.calls) != 0 {
			t.Error("la bitácora se cierra después del turno del paso")
		}
		return nil, errors.New("siesa caída")
	}
	f.pool.processAgentCommand(context.Background(), aiReturn(statemachine.ReturnResume, ""))
	if got := sentTexts(f.sender.mockMessageSender); !slices.Equal(got, []string{stepErrorText}) {
		t.Fatalf("enviados = %q", got)
	}
	if len(f.hook.calls) != 1 || f.hook.calls[0].message != "" {
		t.Fatalf("bitácora: %+v", f.hook.calls)
	}
}

// Un paso lento puede vencer el plazo del turno: la bitácora se cierra igual.
func TestAIAgentReturn_LogClosedAfterDeadline(t *testing.T) {
	f := aiAgentFixture(t, "ASK_DOCUMENT")
	ctx, cancel := context.WithCancel(context.Background())
	f.machine.processFn = func(_ context.Context, s *session.Session, _ bird.InboundMessage) (*statemachine.StateResult, error) {
		cancel()
		return statemachine.NewResult(s.CurrentState), nil
	}
	f.pool.processAIAgentReturn(ctx, f.sess, aiReturn(statemachine.ReturnResume, ""))
	if len(f.hook.calls) != 1 || f.hook.calls[0].ctxErr != nil {
		t.Fatalf("cierre con el plazo vencido: %+v", f.hook.calls)
	}
}

// La frase que llevaba la presentación cuenta como presentado; sin ella, no.
func TestAIAgentReturn_MarksPresented(t *testing.T) {
	for intro, want := range map[string]string{`"intro":"Soy el asistente virtual.",`: "1", "": ""} {
		f := aiAgentFixture(t, "ASK_DOCUMENT")
		f.sess.SetContext(statemachine.CtxAIAgentReturnMessage, `{"option":"bot_reanudar",`+intro+`"text":"Sigamos."}`)
		f.pool.processAgentCommand(context.Background(), aiReturn(statemachine.ReturnResume, ""))
		if got := f.sess.GetContext(statemachine.CtxAIAgentPresented); got != want {
			t.Errorf("con %q: presentado = %q", intro, got)
		}
	}
}
