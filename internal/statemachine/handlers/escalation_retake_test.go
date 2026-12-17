package handlers

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// retakeButtons devuelve los payloads del último mensaje de botones del resultado.
func retakeButtons(r *sm.StateResult) []string {
	var out []string
	for _, m := range r.Messages {
		if b, ok := m.(*sm.ButtonMessage); ok {
			out = out[:0]
			for _, btn := range b.Buttons {
				out = append(out, btn.Payload)
			}
		}
	}
	return out
}

func resultText(r *sm.StateResult) string {
	var sb strings.Builder
	for _, m := range r.Messages {
		switch v := m.(type) {
		case *sm.TextMessage:
			sb.WriteString(v.Text + "\n")
		case *sm.ButtonMessage:
			sb.WriteString(v.Text + "\n")
		case *sm.ListMessage:
			sb.WriteString(v.Body + "\n")
		}
	}
	return sb.String()
}

func escalateWithoutAgents(t *testing.T, preState, reason string) *sm.StateResult {
	t.Helper()
	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(noAgentsServer(t).URL), testEscalationConfig(), nil)
	sess := testSess(sm.StateEscalateToAgent)
	sess.ConversationID = "conv-test"
	sess.Context[sm.CtxPreAutoState] = preState
	if reason != "" {
		sess.Context[sm.CtxEscalationReason] = reason
	}
	r, err := m.Process(context.Background(), sess, bird.InboundMessage{Phone: sess.PhoneNumber, ConversationID: "conv-test"})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Orden dudosa sin asesores (el chat 669): el paciente no vuelve al menú a secas; se le ofrece
// intentar de nuevo (otra foto) o el menú.
func TestRetake_NoAgents_OrderInDoubtOffersRetry(t *testing.T) {
	r := escalateWithoutAgents(t, sm.StateValidateOCR, sm.EscalationReasonCupsPossibleMisread)
	if r.NextState != sm.StateEscalationRetake {
		t.Fatalf("NextState = %s, quería %s", r.NextState, sm.StateEscalationRetake)
	}
	got := retakeButtons(r)
	if strings.Join(got, ",") != retakeRetry+","+retakeMenu {
		t.Errorf("botones = %v, quería [%s %s]", got, retakeRetry, retakeMenu)
	}
	if r.UpdateCtx[sm.CtxRetakeTarget] != sm.StateUploadMedicalOrder {
		t.Errorf("retake_target = %q, quería %s", r.UpdateCtx[sm.CtxRetakeTarget], sm.StateUploadMedicalOrder)
	}
	if r.UpdateCtx[sm.CtxRetakeKind] != sm.RetakeKindNoAgents {
		t.Errorf("retake_kind = %q", r.UpdateCtx[sm.CtxRetakeKind])
	}
	if !strings.Contains(resultText(r), "no hay asesores disponibles") {
		t.Errorf("falta el aviso de que no hay asesores: %q", resultText(r))
	}
	if len(r.Events) == 0 || r.Events[0].Type != "escalation_no_agents" {
		t.Errorf("el evento escalation_no_agents debe seguir saliendo: %+v", r.Events)
	}
}

// Una regla del negocio (bloqueo de Sanitas) daría lo mismo al reintentar: queda como hoy.
func TestRetake_NoAgents_BusinessRuleKeepsMenu(t *testing.T) {
	r := escalateWithoutAgents(t, sm.StateValidateOCR, sm.EscalationReasonSanitasBlock)
	if r.NextState != sm.StateMainMenu {
		t.Fatalf("NextState = %s, quería MAIN_MENU", r.NextState)
	}
}

func TestRetakeTarget(t *testing.T) {
	m := sm.NewMachine()
	noop := func(context.Context, *session.Session, bird.InboundMessage) (*sm.StateResult, error) { return nil, nil }
	m.RegisterWithConfig(sm.StateAskDocument, sm.HandlerConfig{InputType: sm.InputText, TextValidate: func(string) bool { return true }, Handler: noop})
	// Un paso de botones sin RetryPrompt solo diría «selecciona una opción», sin los botones.
	m.RegisterWithConfig(sm.StateConfirmIdentity, sm.HandlerConfig{InputType: sm.InputButton, Options: []string{"si"}, Handler: noop})
	m.RegisterWithConfig(sm.StateAskClientType, sm.HandlerConfig{
		InputType: sm.InputButton, Options: []string{"a"}, Handler: noop,
		RetryPrompt: func(*session.Session, *sm.StateResult) {},
	})
	// Un paso con handler propio (sin configuración declarativa): no se sabe si repite bien su pregunta.
	m.Register(sm.StateAskDocumentType, noop)
	cases := []struct {
		name, pre, reason string
		asked             bool
		want              string
	}{
		{"orden ilegible", sm.StateUploadMedicalOrder, sm.EscalationReasonOCRFailedReads, false, sm.StateUploadMedicalOrder},
		{"orden EMG", sm.StateUploadEmgOrder, sm.EscalationReasonOCRFailedReads, false, sm.StateUploadEmgOrder},
		{"cantidad", sm.StateValidateOCR, sm.EscalationReasonQuantityOutOfRange, false, sm.StateUploadMedicalOrder},
		{"pidió asesor en un paso con pregunta", sm.StateAskDocument, sm.EscalationReasonPatientAsked, true, sm.StateAskDocument},
		{"marca de que lo pidió sin motivo", sm.StateAskDocument, "", true, sm.StateAskDocument},
		{"reintentos agotados", sm.StateAskDocument, sm.EscalationReasonMaxRetries, false, sm.StateAskDocument},
		{"paso no registrado", "PASO_X", sm.EscalationReasonMaxRetries, false, ""},
		{"paso automático", sm.StateValidateOCR, sm.EscalationReasonMaxRetries, false, ""},
		{"desde el menú", sm.StateMainMenu, sm.EscalationReasonPatientAsked, true, ""},
		{"regla del negocio", sm.StateAskDocument, sm.EscalationReasonSanitasBlock, false, ""},
		{"motivo vacío sin pedirlo", sm.StateAskDocument, "", false, ""},
		{"SIAU", sm.StateMainMenu, sm.EscalationReasonSIAU, true, ""},
		{"botones sin RetryPrompt", sm.StateConfirmIdentity, sm.EscalationReasonMaxRetries, false, ""},
		{"botones con RetryPrompt", sm.StateAskClientType, sm.EscalationReasonMaxRetries, false, sm.StateAskClientType},
		{"handler propio", sm.StateAskDocumentType, sm.EscalationReasonPatientAsked, true, ""},
	}
	for _, c := range cases {
		if got := retakeTarget(m, nil, c.pre, c.reason, c.asked); got != c.want {
			t.Errorf("%s: retakeTarget = %q, quería %q", c.name, got, c.want)
		}
	}
}

func retakeMachine(t *testing.T) *sm.Machine {
	t.Helper()
	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(noAgentsServer(t).URL), testEscalationConfig(), nil)
	return m
}

func retakeSess(kind, target string) *session.Session {
	sess := testSess(sm.StateEscalationRetake)
	sess.ConversationID = "conv-test"
	sess.Context[sm.CtxRetakeKind] = kind
	if target != "" {
		sess.Context[sm.CtxRetakeTarget] = target
	}
	return sess
}

// «Intentar de nuevo» en la orden pide otra foto en el paso de subirla.
func TestRetake_RetryOrderAsksForAnotherPhoto(t *testing.T) {
	m := retakeMachine(t)
	sess := retakeSess(sm.RetakeKindNoAgents, sm.StateUploadMedicalOrder)
	r, err := m.Process(context.Background(), sess, postbackM(retakeRetry))
	if err != nil {
		t.Fatal(err)
	}
	if r.NextState != sm.StateUploadMedicalOrder {
		t.Fatalf("NextState = %s", r.NextState)
	}
	if !strings.Contains(resultText(r), "foto o PDF") {
		t.Errorf("debe pedir otra foto: %q", resultText(r))
	}
}

// «Intentar de nuevo» en un paso con pregunta lo ejecuta con el turno sin dato (`__resume__`),
// para que repita su pregunta sin gastar un intento.
func TestRetake_RetryRepromptsTheStep(t *testing.T) {
	m := retakeMachine(t)
	var gotText string
	var resumeTurn bool
	m.Register(sm.StateAskDocument, func(_ context.Context, s *session.Session, msg bird.InboundMessage) (*sm.StateResult, error) {
		gotText = msg.Text
		resumeTurn = sm.IsAgentResumeTurn(s)
		return sm.NewResult(sm.StateAskDocument).WithText("¿Cuál es tu número de documento?"), nil
	})
	sess := retakeSess(sm.RetakeKindNoAgents, sm.StateAskDocument)
	r, err := m.Process(context.Background(), sess, postbackM(retakeRetry))
	if err != nil {
		t.Fatal(err)
	}
	if gotText != "__resume__" || !resumeTurn {
		t.Errorf("el paso debía recibir el turno sin dato: texto %q, marca %v", gotText, resumeTurn)
	}
	if r.NextState != sm.StateAskDocument || !strings.Contains(resultText(r), "documento") {
		t.Errorf("debía repetir la pregunta del paso: %s %q", r.NextState, resultText(r))
	}
	if !containsStr(r.ClearCtx, sm.CtxRetakeTarget) {
		t.Errorf("al salir debe soltar las claves del paso: %v", r.ClearCtx)
	}
}

func TestRetake_MenuGoesToMainMenu(t *testing.T) {
	m := retakeMachine(t)
	r, err := m.Process(context.Background(), retakeSess(sm.RetakeKindNoAgents, sm.StateUploadMedicalOrder), postbackM(retakeMenu))
	if err != nil {
		t.Fatal(err)
	}
	if r.NextState != sm.StateMainMenu {
		t.Fatalf("NextState = %s", r.NextState)
	}
}

// Nadie tomó el caso: «Seguir esperando» vuelve a escalar con el mismo motivo y la misma nota.
func TestRetake_WaitReescalatesOnceWithReasonAndNote(t *testing.T) {
	m := sm.NewMachine()
	var gotReason, gotNote, gotPre string
	m.Register(sm.StateEscalateToAgent, func(_ context.Context, s *session.Session, _ bird.InboundMessage) (*sm.StateResult, error) {
		gotReason = s.GetContext(sm.CtxEscalationReason)
		gotNote = s.GetContext("escalation_note")
		gotPre = s.GetContext(sm.CtxPreAutoState)
		return sm.NewResult(sm.StateEscalated), nil
	})
	m.Register(sm.StateEscalationRetake, escalationRetakeHandler(m, testEscalationConfig()))

	sess := retakeSess(sm.RetakeKindUnattended, sm.StateUploadMedicalOrder)
	sess.Context[sm.CtxRetakeReason] = sm.EscalationReasonCupsPossibleMisread
	sess.Context[sm.CtxRetakeNote] = "leído 090226"
	sess.Context["pre_escalation_state"] = sm.StateValidateOCR
	r, err := m.Process(context.Background(), sess, postbackM(retakeWait))
	if err != nil {
		t.Fatal(err)
	}
	if r.NextState != sm.StateEscalated {
		t.Fatalf("NextState = %s", r.NextState)
	}
	if gotReason != sm.EscalationReasonCupsPossibleMisread || gotNote != "leído 090226" {
		t.Errorf("motivo %q nota %q", gotReason, gotNote)
	}
	if gotPre != sm.StateValidateOCR {
		t.Errorf("el paso para el asesor debe ser el original, no %q", gotPre)
	}
	if r.UpdateCtx[sm.CtxRetakeWaitTurn] != "1" {
		t.Errorf("el turno de espera debe llegar a la escalación")
	}
}

// La única espera se gasta solo si el caso de verdad quedó en cola: si al volver a escalar no hay
// asesores, «Seguir esperando» no queda usado.
func TestRetake_WaitDivertedDoesNotSpendTheWait(t *testing.T) {
	m := retakeMachine(t)
	sess := retakeSess(sm.RetakeKindUnattended, sm.StateUploadMedicalOrder)
	sess.Context[sm.CtxRetakeReason] = sm.EscalationReasonCupsPossibleMisread
	sess.Context["pre_escalation_state"] = sm.StateValidateOCR
	r, err := m.Process(context.Background(), sess, postbackM(retakeWait))
	if err != nil {
		t.Fatal(err)
	}
	if r.NextState == sm.StateEscalated {
		t.Fatal("sin asesores no se escala")
	}
	if r.UpdateCtx[sm.CtxRetakeWaited] == "1" {
		t.Error("la espera no se gasta si el caso no quedó en cola")
	}
}

// La escalación entregada deja la marca de que la retoma es suya; si venía de «Seguir esperando»,
// gasta la única espera.
func TestRetake_DeliveredEscalationArmsTheRetake(t *testing.T) {
	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(agentsAvailableServer(t).URL), testEscalationConfig(), nil)
	sess := testSess(sm.StateEscalateToAgent)
	sess.ConversationID = "conv-test"
	sess.Context[sm.CtxPreAutoState] = sm.StateValidateOCR
	sess.Context[sm.CtxEscalationReason] = sm.EscalationReasonCupsPossibleMisread
	sess.Context[sm.CtxRetakeWaitTurn] = "1"
	r, err := m.Process(context.Background(), sess, bird.InboundMessage{Phone: sess.PhoneNumber, ConversationID: "conv-test"})
	if err != nil {
		t.Fatal(err)
	}
	if r.NextState != sm.StateEscalated {
		t.Fatalf("NextState = %s", r.NextState)
	}
	if r.UpdateCtx[sm.CtxRetakeArmed] != "1" || r.UpdateCtx[sm.CtxRetakeTarget] != sm.StateUploadMedicalOrder {
		t.Errorf("armada=%q destino=%q", r.UpdateCtx[sm.CtxRetakeArmed], r.UpdateCtx[sm.CtxRetakeTarget])
	}
	if r.UpdateCtx[sm.CtxRetakeWaited] != "1" {
		t.Error("la espera entregada gasta la única espera")
	}
}

// Fuera de horario el «no hay asesores» sigue como siempre (aviso del horario y menú), aunque el
// gate lo rotule no_agents (Bird de noche no tiene presencia).
func TestRetake_NoAgentsOutOfHoursKeepsMenu(t *testing.T) {
	old := nowFunc
	nowFunc = func() time.Time { return time.Date(2026, 8, 12, 4, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { nowFunc = old })
	cfg := testEscalationConfig()
	cfg.TestingAlwaysOpen = false
	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(noAgentsServer(t).URL), cfg, nil)
	sess := testSess(sm.StateEscalateToAgent)
	sess.ConversationID = "conv-test"
	sess.Context[sm.CtxPreAutoState] = sm.StateValidateOCR
	sess.Context[sm.CtxEscalationReason] = sm.EscalationReasonCupsPossibleMisread
	r, err := m.Process(context.Background(), sess, bird.InboundMessage{Phone: sess.PhoneNumber, ConversationID: "conv-test"})
	if err != nil {
		t.Fatal(err)
	}
	if r.NextState != sm.StateMainMenu {
		t.Fatalf("fuera de horario, como siempre: NextState = %s", r.NextState)
	}
}

func TestRetake_UnattendedShowsWaitOnlyOnce(t *testing.T) {
	m := retakeMachine(t)
	sess := retakeSess(sm.RetakeKindUnattended, sm.StateUploadMedicalOrder)
	sess.Context[sm.CtxAgentResumeTurn] = "1"
	r, err := m.Process(context.Background(), sess, textM("__resume__"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(retakeButtons(r), ",") != retakeRetry+","+retakeWait+","+retakeMenu {
		t.Errorf("botones = %v", retakeButtons(r))
	}
	if !strings.Contains(resultText(r), "Ningún asesor") {
		t.Errorf("texto = %q", resultText(r))
	}

	sess = retakeSess(sm.RetakeKindUnattended, "")
	sess.Context[sm.CtxRetakeWaited] = "1"
	r, err = m.Process(context.Background(), sess, postbackM(retakeWait))
	if err != nil {
		t.Fatal(err)
	}
	if r.NextState != sm.StateEscalationRetake {
		t.Fatalf("la segunda espera no se ofrece: NextState = %s", r.NextState)
	}
	if strings.Join(retakeButtons(r), ",") != retakeMenu {
		t.Errorf("sin reintento ni espera solo queda el menú: %v", retakeButtons(r))
	}
}

func TestRetake_FreeTextRepeatsTheQuestion(t *testing.T) {
	m := retakeMachine(t)
	r, err := m.Process(context.Background(), retakeSess(sm.RetakeKindNoAgents, sm.StateUploadMedicalOrder), textM("hola?"))
	if err != nil {
		t.Fatal(err)
	}
	if r.NextState != sm.StateEscalationRetake || len(retakeButtons(r)) != 2 {
		t.Errorf("debe repetir la pregunta: %s %v", r.NextState, retakeButtons(r))
	}
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}
