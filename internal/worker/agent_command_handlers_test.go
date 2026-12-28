package worker

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/session"
	"github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/testutil"
	"github.com/neuro-bot/neuro-bot/internal/tracking"
)

// escalatedPool arma un pool con una sesión ESCALADA lista para recibir comandos de agente.
func escalatedPool(t *testing.T) (*MessageWorkerPool, *mockSessionMgmt, *mockMessageSender, *session.Session) {
	t.Helper()
	sm := newMockSessionMgmt()
	sess := &session.Session{
		ID: "s1", PhoneNumber: "+573001234567", Status: session.StatusEscalated,
		ConversationID: "conv1", CurrentState: "ASK_DOCUMENT", Context: map[string]string{},
	}
	sm.findOrCreateFn = func(_ context.Context, _ string) (*session.Session, bool, error) {
		return sess, false, nil
	}
	sender := &mockMessageSender{}
	pool := NewMessageWorkerPool(1, 10)
	pool.SetDependencies(sm, sender, &mockMessageProcessor{})
	return pool, sm, sender, sess
}

func countSent(s *mockMessageSender, msgType string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, m := range s.sent {
		if m.msgType == msgType {
			n++
		}
	}
	return n
}

// TestAgentCommand_NoShow_ReturnsToBot (BUG agent no-show): el comando 'no_show' devuelve la sesión al
// bot vía ResumeFromEscalationNoShow, avisa al paciente y re-promptea el paso.
func TestAgentCommand_NoShow_ReturnsToBot(t *testing.T) {
	pool, sm, sender, sess := escalatedPool(t)
	sess.Context["pre_escalation_state"] = "ASK_DOCUMENT"
	noShowResumed := ""
	sm.resumeNoShowFn = func(_ context.Context, s *session.Session, target string) error {
		noShowResumed = target
		s.Status = session.StatusActive
		s.CurrentState = target
		return nil
	}

	pool.processAgentCommand(context.Background(), AgentCommand{Action: "no_show", Phone: "+573001234567"})

	if noShowResumed != "ASK_DOCUMENT" {
		t.Fatalf("esperaba ResumeFromEscalationNoShow a ASK_DOCUMENT, got %q", noShowResumed)
	}
	if countSent(sender, "text") < 1 {
		t.Errorf("esperaba aviso de no-show al paciente, got %d mensajes text", countSent(sender, "text"))
	}
}

// TestAgentCommand_NoShow_AppliesOnExpiredEscalated (bucle agent cmd, auditoría 2026-07-25): la sesión
// escalada VENCIDA es invisible para FindOrCreate (filtra expires_at) pero bloquea el Create →
// ErrActiveSessionExists en bucle cada 60s (el checker re-encolaba el no_show sin fin). El comando debe
// resolverse vía FindForAgentCommand (sin filtro de expiry) y aplicar el no_show a la primera.
func TestAgentCommand_NoShow_AppliesOnExpiredEscalated(t *testing.T) {
	pool, sm, sender, sess := escalatedPool(t)
	sess.Context["pre_escalation_state"] = "ASK_DOCUMENT"
	// Simular el estado real del bug: FindOrCreate NO ve la sesión (vencida) y el Create choca.
	sm.findOrCreateFn = func(_ context.Context, _ string) (*session.Session, bool, error) {
		return nil, false, session.ErrActiveSessionExists
	}
	sm.findForAgentCmdFn = func(_ context.Context, _ string) (*session.Session, error) {
		return sess, nil
	}
	noShowResumed := ""
	sm.resumeNoShowFn = func(_ context.Context, s *session.Session, target string) error {
		noShowResumed = target
		s.Status = session.StatusActive
		return nil
	}

	pool.processAgentCommand(context.Background(), AgentCommand{Action: "no_show", Phone: "+573001234567"})

	if noShowResumed != "ASK_DOCUMENT" {
		t.Fatalf("el no_show debe aplicarse sobre la escalada vencida (via FindForAgentCommand), got %q", noShowResumed)
	}
	if countSent(sender, "text") < 1 {
		t.Errorf("esperaba aviso de no-show al paciente, got %d", countSent(sender, "text"))
	}
}

// TestAgentCommand_NoShow_SkipsIfNotEscalated: guard de idempotencia — si la sesión ya no está escalada
// (el agente respondió, o ya se procesó otro no_show), no re-promptea de nuevo.
func TestAgentCommand_NoShow_SkipsIfNotEscalated(t *testing.T) {
	pool, sm, sender, sess := escalatedPool(t)
	sess.Status = session.StatusActive // ya no escalada
	called := false
	sm.resumeNoShowFn = func(_ context.Context, _ *session.Session, _ string) error { called = true; return nil }

	pool.processAgentCommand(context.Background(), AgentCommand{Action: "no_show", Phone: "+573001234567"})

	if called {
		t.Error("no debe reanudar si la sesión ya no está escalada")
	}
	if countSent(sender, "text") != 0 {
		t.Errorf("no debe enviar mensajes si se omite, got %d", countSent(sender, "text"))
	}
}

func TestAgentCommand_Close(t *testing.T) {
	pool, sm, sender, _ := escalatedPool(t)
	completeCalled := false
	sm.completeFn = func(_ context.Context, s *session.Session) error {
		completeCalled = true
		s.Status = session.StatusCompleted
		return nil
	}

	pool.processAgentCommand(context.Background(), AgentCommand{Action: "close", Phone: "+573001234567"})

	if !completeCalled {
		t.Error("expected Complete to be called on /bot cerrar")
	}
	if countSent(sender, "text") == 0 {
		t.Error("expected a goodbye text to the patient")
	}
}

// M4 (re-análisis): al cerrar por agente debe emitirse session_completed (además de escalation_closed),
// para que el StatCard 'Completadas' y avg_session_duration coincidan con el donut por status.
func TestAgentCommand_Close_EmitsSessionCompleted(t *testing.T) {
	pool, sm, _, _ := escalatedPool(t)
	sm.completeFn = func(_ context.Context, s *session.Session) error {
		s.Status = session.StatusCompleted
		return nil
	}
	store := &mockEventStoreWorker{}
	pool.SetTracker(tracking.NewEventTracker(store))

	pool.processAgentCommand(context.Background(), AgentCommand{Action: "close", Phone: "+573001234567"})

	store.mu.Lock()
	defer store.mu.Unlock()
	var hasCompleted, hasClosed bool
	for _, e := range store.insertedEvents {
		switch e.EventType {
		case "session_completed":
			hasCompleted = true
		case "escalation_closed":
			hasClosed = true
		}
	}
	if !hasCompleted {
		t.Error("handleAgentClose debe emitir session_completed")
	}
	if !hasClosed {
		t.Error("handleAgentClose debe seguir emitiendo escalation_closed")
	}
}

func TestAgentCommand_Reset(t *testing.T) {
	pool, sm, sender, _ := escalatedPool(t)
	var resumeTarget string
	sm.resumeFn = func(_ context.Context, s *session.Session, target string) error {
		resumeTarget = target
		s.Status = session.StatusActive
		s.CurrentState = target
		return nil
	}

	pool.processAgentCommand(context.Background(), AgentCommand{Action: "reset", Phone: "+573001234567"})

	if resumeTarget != statemachine.StateCheckBusinessHours {
		t.Errorf("expected reset to resume at GREETING, got %q", resumeTarget)
	}
	if countSent(sender, "text") == 0 {
		t.Error("expected a text notifying the patient of the restart")
	}
}

func TestAgentCommand_ResumeWithData(t *testing.T) {
	pool, sm, sender, _ := escalatedPool(t)
	var resumeTarget string
	sm.resumeFn = func(_ context.Context, s *session.Session, target string) error {
		resumeTarget = target
		s.Status = session.StatusActive
		s.CurrentState = target
		return nil
	}
	processed := false
	pool.machine = &mockMessageProcessor{
		processFn: func(_ context.Context, _ *session.Session, _ bird.InboundMessage) (*statemachine.StateResult, error) {
			processed = true
			return &statemachine.StateResult{NextState: "MAIN_MENU"}, nil
		},
	}

	pool.processAgentCommand(context.Background(), AgentCommand{
		Action: "resume", State: "ASK_DOCUMENT", Data: "1234567890", Phone: "+573001234567",
	})

	if resumeTarget != "ASK_DOCUMENT" {
		t.Errorf("expected resume target ASK_DOCUMENT, got %q", resumeTarget)
	}
	if !processed {
		t.Error("expected the injected data to be processed by the state machine")
	}
	if countSent(sender, "text") == 0 {
		t.Error("expected a text to the patient on resume")
	}
}

func TestAgentCommand_Info(t *testing.T) {
	pool, _, sender, _ := escalatedPool(t)

	pool.processAgentCommand(context.Background(), AgentCommand{Action: "info", Phone: "+573001234567"})

	if countSent(sender, "internal") == 0 {
		t.Fatal("expected an internal (agent-only) info message")
	}
	sender.mu.Lock()
	defer sender.mu.Unlock()
	found := false
	for _, m := range sender.sent {
		if m.msgType == "internal" && strings.Contains(m.text, "Info de sesion") {
			found = true
		}
	}
	if !found {
		t.Error("expected the info message to contain the session summary")
	}
}

func TestAgentCommand_Cups(t *testing.T) {
	pool, sm, sender, sess := escalatedPool(t)
	var resumeTarget string
	sm.resumeFn = func(_ context.Context, s *session.Session, target string) error {
		resumeTarget = target
		s.Status = session.StatusActive
		s.CurrentState = target
		return nil
	}

	pool.processAgentCommand(context.Background(), AgentCommand{
		Action: "cups", Data: "883141:1 930810:2", Phone: "+573001234567",
	})

	if resumeTarget != statemachine.StateValidateOCR {
		t.Errorf("expected resume to VALIDATE_OCR, got %q", resumeTarget)
	}
	if !strings.Contains(sess.Context["ocr_cups_json"], "883141") {
		t.Errorf("expected injected CUPS in session context, got %q", sess.Context["ocr_cups_json"])
	}
	if countSent(sender, "internal") == 0 {
		t.Error("expected an internal summary of injected CUPS")
	}
}

// `/bot cups` en Bird con una cantidad por encima del tope se le rechaza al agente, igual que el
// campo de CUPS de Néctar: nota interna con el motivo, la sesión sigue escalada y no se inyecta nada.
func TestAgentCommand_CupsQuantityAboveMaxIsRejected(t *testing.T) {
	pool, sm, sender, sess := escalatedPool(t)
	resumed := false
	sm.resumeFn = func(_ context.Context, _ *session.Session, _ string) error { resumed = true; return nil }

	pool.processAgentCommand(context.Background(), AgentCommand{
		Action: "cups", Data: "883141:1 930810:150", Phone: "+573001234567",
	})

	if resumed {
		t.Error("con la cantidad fuera de rango la sesión no se retoma")
	}
	if got := sess.Context["ocr_cups_json"]; got != "" {
		t.Errorf("no se inyecta nada, got %q", got)
	}
	if n := countSent(sender, "text"); n != 0 {
		t.Errorf("al paciente no le llega nada, got %d", n)
	}
	const want = "La cantidad máxima por CUPS es 100 (930810 tiene 150)."
	sender.mu.Lock()
	defer sender.mu.Unlock()
	found := false
	for _, m := range sender.sent {
		found = found || (m.msgType == "internal" && m.text == want)
	}
	if !found {
		t.Errorf("el agente recibe %q como nota interna, got %+v", want, sender.sent)
	}
}

func TestIsBotInterstitialMessage(t *testing.T) {
	botMsgs := []string{
		"Te voy a conectar con un agente. Un momento por favor...",
		"Hemos retomado tu atención. Continuamos con tu proceso.",
		"Tu consulta ha sido resuelta. Gracias por comunicarte con nosotros!",
		"Tu mensaje anterior está siendo procesado. Por favor espera un momento antes de enviar otro mensaje.",
	}
	for _, m := range botMsgs {
		if !IsBotInterstitialMessage(m) {
			t.Errorf("expected bot interstitial detected: %q", m)
		}
	}
	agentMsgs := []string{
		"Hola, soy Lorena del call center, ¿en qué le ayudo?",
		"Su cita quedó para el martes a las 10am",
		"",
	}
	for _, m := range agentMsgs {
		if IsBotInterstitialMessage(m) {
			t.Errorf("agent message wrongly flagged as bot: %q", m)
		}
	}
}

func TestAgentCommand_NotEscalated_NoOp(t *testing.T) {
	sm := newMockSessionMgmt()
	active := &session.Session{ID: "s2", PhoneNumber: "+573001234567", Status: session.StatusActive, Context: map[string]string{}}
	sm.findOrCreateFn = func(_ context.Context, _ string) (*session.Session, bool, error) {
		return active, false, nil
	}
	resumed := false
	sm.resumeFn = func(_ context.Context, _ *session.Session, _ string) error { resumed = true; return nil }
	sender := &mockMessageSender{}
	pool := NewMessageWorkerPool(1, 10)
	pool.SetDependencies(sm, sender, &mockMessageProcessor{})

	pool.processAgentCommand(context.Background(), AgentCommand{Action: "close", Phone: "+573001234567"})

	if resumed {
		t.Error("agent command on a non-escalated session must be a no-op")
	}
	if countSent(sender, "text") != 0 {
		t.Error("expected no messages for a non-escalated session")
	}
}

// Plan 43: el cierre por conversacion_resuelta guarda quién cerró y quién escaló ANTES de completar
// la sesión (Complete cierra la escalación abierta y después SetResolution ya no la encontraría).
func TestAgentCommand_CloseResolved_SavesResolutionBeforeComplete(t *testing.T) {
	pool, sm, _, _ := escalatedPool(t)

	pool.processAgentCommand(context.Background(), AgentCommand{
		Action: "close", Phone: "+573001234567", Reason: CloseReasonResolved,
		ResolvedBy: "agente:8", EscalatedBy: "bot",
	})

	if len(sm.resolutionCalls) != 1 || sm.resolutionCalls[0] != "agente:8|bot" {
		t.Fatalf("SetResolution con las etiquetas, got %v", sm.resolutionCalls)
	}
	if len(sm.calls) != 2 || sm.calls[0] != "resolution" || sm.calls[1] != "complete" {
		t.Fatalf("SetResolution debe ir antes de Complete, got %v", sm.calls)
	}
}

func TestAgentCommand_CloseResolved_ResolutionFailureStillCloses(t *testing.T) {
	pool, sm, _, _ := escalatedPool(t)
	sm.resolutionFn = func(_, _ string) error { return errors.New("db caída") }

	pool.processAgentCommand(context.Background(), AgentCommand{
		Action: "close", Phone: "+573001234567", Reason: CloseReasonResolved, ResolvedBy: "agente:8",
	})

	if sm.completeCalls != 1 {
		t.Fatalf("el cierre sigue aunque falle guardar la autoría, completeCalls=%d", sm.completeCalls)
	}
}

// Los cierres que no vienen de conversacion_resuelta (menú de retornos, comando de Bird) o que no
// traen etiquetas no escriben nada.
func TestAgentCommand_Close_WithoutResolvedNoticeDoesNotSaveResolution(t *testing.T) {
	pool, sm, _, _ := escalatedPool(t)
	pool.processAgentCommand(context.Background(), AgentCommand{Action: "close", Phone: "+573001234567"})
	pool, sm2, _, _ := escalatedPool(t)
	pool.processAgentCommand(context.Background(), AgentCommand{
		Action: "close", Phone: "+573001234567", Reason: CloseReasonResolved,
	})
	if len(sm.resolutionCalls) != 0 || len(sm2.resolutionCalls) != 0 {
		t.Fatalf("no debe guardar autoría: %v %v", sm.resolutionCalls, sm2.resolutionCalls)
	}
}

// I3: si algún día Néctar emite motivo=cola_vencida en conversacion_resuelta, el cierre marca
// «el asesor no contestó» (CompleteAsNoShow) y no un cierre normal; la autoría se guarda antes.
func TestAgentCommand_CloseResolved_QueueExpiredCompletesAsNoShow(t *testing.T) {
	pool, sm, _, _ := escalatedPool(t)

	pool.processAgentCommand(context.Background(), AgentCommand{
		Action: "close", Phone: "+573001234567", Reason: CloseReasonQueueExpired, ResolvedBy: "sistema",
	})

	if sm.completeNoShowCalls != 1 || sm.completeCalls != 0 {
		t.Fatalf("esperaba CompleteAsNoShow=1 y Complete=0, got %d / %d", sm.completeNoShowCalls, sm.completeCalls)
	}
	if len(sm.calls) != 2 || sm.calls[0] != "resolution" || sm.calls[1] != "complete_no_show" {
		t.Fatalf("SetResolution debe ir antes de CompleteAsNoShow, got %v", sm.calls)
	}
}

// Un «Resolver» del agente (motivo centinela) sigue siendo un cierre normal.
func TestAgentCommand_CloseResolved_WithoutQueueExpiredUsesComplete(t *testing.T) {
	pool, sm, _, _ := escalatedPool(t)

	pool.processAgentCommand(context.Background(), AgentCommand{
		Action: "close", Phone: "+573001234567", Reason: CloseReasonResolved,
	})

	if sm.completeCalls != 1 || sm.completeNoShowCalls != 0 {
		t.Fatalf("esperaba Complete=1 y CompleteAsNoShow=0, got %d / %d", sm.completeCalls, sm.completeNoShowCalls)
	}
}

// Caso real (28-dic): el asesor escribió 811121 por 871121. Se le devuelve a él; al paciente no le llega nada.
func TestAgentCommand_UnknownCupsIsRejected(t *testing.T) {
	pool, sm, sender, sess := escalatedPool(t)
	pool.procedureRepo = &testutil.MockProcedureRepo{}
	resumed := false
	sm.resumeFn = func(_ context.Context, _ *session.Session, _ string) error { resumed = true; return nil }

	pool.processAgentCommand(context.Background(), AgentCommand{Action: "cups", Data: "811121", Phone: "+573001234567"})

	if resumed || sess.Context["ocr_cups_json"] != "" || countSent(sender, "text") != 0 {
		t.Errorf("no se inyecta ni se escribe al paciente: %v %q", resumed, sess.Context["ocr_cups_json"])
	}
	if countSent(sender, "internal") == 0 {
		t.Error("el asesor recibe el motivo")
	}
}
