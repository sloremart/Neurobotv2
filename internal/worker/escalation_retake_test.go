package worker

import (
	"context"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
	"github.com/neuro-bot/neuro-bot/internal/session"
	"github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// retakeProcessor simula la máquina: en ESCALATION_RETAKE devuelve la pregunta con botones y
// registra con qué turno y qué contexto la llamaron.
type retakeProcessor struct {
	mockMessageProcessor
	calls      int
	state      string
	text       string
	resumeTurn bool
	kind       string
}

func (p *retakeProcessor) Process(_ context.Context, sess *session.Session, msg bird.InboundMessage) (*statemachine.StateResult, error) {
	p.calls++
	p.state = sess.CurrentState
	p.text = msg.Text
	p.resumeTurn = statemachine.IsAgentResumeTurn(sess)
	p.kind = sess.GetContext(statemachine.CtxRetakeKind)
	return statemachine.NewResult(sess.CurrentState).WithButtons("¿Qué prefieres?",
		statemachine.Button{Text: "Seguir esperando", Payload: "retake_wait"}), nil
}

func retakePool(t *testing.T, open bool) (*MessageWorkerPool, *mockSessionMgmt, *mockMessageSender, *session.Session, *retakeProcessor) {
	t.Helper()
	pool, sm, sender, sess := queueExpiredPool(t)
	proc := &retakeProcessor{}
	pool.SetDependencies(sm, sender, proc)
	pool.SetRetakeOpen(func() bool { return open })
	armRetake(sess)
	return pool, sm, sender, sess, proc
}

// armRetake deja la sesión como la deja una escalación del bot (escalateHandler).
func armRetake(sess *session.Session) {
	sess.CurrentState = statemachine.StateEscalated
	sess.Context["pre_escalation_state"] = "ASK_DOCUMENT"
	sess.Context[statemachine.CtxRetakeArmed] = "1"
}

// Una escalación que no hizo el bot (la de una notificación reusa la sesión; la toma manual de un
// asesor) no se retoma, aunque queden claves de una escalación anterior: sus botones serían de otro
// trámite.
func TestQueueExpired_NotArmedClosesAsBefore(t *testing.T) {
	pool, sm, _, sess, proc := retakePool(t, true)
	sess.CurrentState = statemachine.StateNotifPending
	sess.Context[statemachine.CtxRetakeTarget] = statemachine.StateUploadMedicalOrder

	queueExpire(pool, sess)

	if proc.calls != 0 || sm.completeNoShowCalls != 1 {
		t.Errorf("no armada: cierra como hoy (preguntas=%d noShow=%d)", proc.calls, sm.completeNoShowCalls)
	}
}

func queueExpire(pool *MessageWorkerPool, sess *session.Session) {
	pool.processAgentCommand(context.Background(), AgentCommand{
		Action: "resume", Phone: sess.PhoneNumber, ReturnValue: statemachine.ReturnValueQueueExpired,
	})
}

// Néctar devuelve el caso que nadie tomó, con el centro abierto: el bot retoma con la pregunta
// («Seguir esperando», …) en vez de cerrar.
func TestQueueExpired_RetakesWithTheQuestion(t *testing.T) {
	pool, sm, sender, sess, proc := retakePool(t, true)
	var resumedAt string
	sm.resumeNoShowFn = func(_ context.Context, s *session.Session, target string) error {
		resumedAt = target
		s.Status = session.StatusActive
		s.CurrentState = target
		return nil
	}

	queueExpire(pool, sess)

	if resumedAt != statemachine.StateEscalationRetake {
		t.Fatalf("debía retomar en %s (escalación como agent_no_show), got %q", statemachine.StateEscalationRetake, resumedAt)
	}
	if proc.calls != 1 || proc.text != "__resume__" || !proc.resumeTurn {
		t.Errorf("la pregunta sale con el turno sin dato: calls=%d text=%q marca=%v", proc.calls, proc.text, proc.resumeTurn)
	}
	if proc.kind != statemachine.RetakeKindUnattended {
		t.Errorf("la pregunta debe saber que nadie tomó el caso, kind=%q", proc.kind)
	}
	if countSent(sender, "buttons") != 1 {
		t.Errorf("debía salir la pregunta con botones: %+v", sender.sent)
	}
	if sm.completeCalls+sm.completeNoShowCalls != 0 {
		t.Error("no se cierra la sesión: el bot la retoma")
	}
	if len(sender.closedConvs) != 0 {
		t.Errorf("no se cierra la conversación en Néctar: %v", sender.closedConvs)
	}
}

// Ya esperó una vez: la segunda vez se cierra como siempre (anti-bucle).
func TestQueueExpired_SecondTimeClosesAsBefore(t *testing.T) {
	pool, sm, sender, sess, proc := retakePool(t, true)
	sess.Context[statemachine.CtxRetakeWaited] = "1"

	queueExpire(pool, sess)

	if proc.calls != 0 {
		t.Error("no debe volver a preguntar")
	}
	if sm.completeNoShowCalls != 1 || len(sender.closedConvs) != 1 {
		t.Errorf("debe cerrar como hoy: noShow=%d cerradas=%v", sm.completeNoShowCalls, sender.closedConvs)
	}
}

// Con el centro cerrado nadie podría atender «Seguir esperando»: se cierra como siempre.
func TestQueueExpired_ClosedCenterClosesAsBefore(t *testing.T) {
	pool, sm, _, sess, proc := retakePool(t, false)

	queueExpire(pool, sess)

	if proc.calls != 0 || sm.completeNoShowCalls != 1 {
		t.Errorf("fuera de horario cierra como hoy: preguntas=%d noShow=%d", proc.calls, sm.completeNoShowCalls)
	}
}

// Ventana de 24 h cerrada: la pregunta no llega; sale la plantilla de siempre y se cierra.
func TestQueueExpired_WindowClosedFallsBackToTemplateAndClose(t *testing.T) {
	pool, sm, base, sess, proc := retakePool(t, true)
	base.sendErr = nectar.ErrWindowClosed
	sender := &templateSpySender{mockMessageSender: base}
	pool.SetDependencies(sm, sender, proc)

	queueExpire(pool, sess)

	if sender.tmplCalls != 1 {
		t.Errorf("debía salir la plantilla de cola vencida, got %d", sender.tmplCalls)
	}
	if sm.completeCalls != 1 {
		t.Errorf("la sesión retomada se completa, got %d", sm.completeCalls)
	}
	if len(base.closedConvs) != 1 {
		t.Errorf("la conversación se cierra en Néctar, got %v", base.closedConvs)
	}
}

// Bird: el no-show a las horas de atención también pregunta en vez de volver al paso a secas.
func TestBirdNoShow_RetakesWithTheQuestion(t *testing.T) {
	pool, sm, sender, sess := escalatedPool(t)
	proc := &retakeProcessor{}
	pool.SetDependencies(sm, sender, proc)
	pool.SetRetakeOpen(func() bool { return true })
	armRetake(sess)
	var resumedAt string
	sm.resumeNoShowFn = func(_ context.Context, s *session.Session, target string) error {
		resumedAt = target
		s.Status = session.StatusActive
		s.CurrentState = target
		return nil
	}

	pool.processAgentCommand(context.Background(), AgentCommand{Action: "no_show", Phone: sess.PhoneNumber})

	if resumedAt != statemachine.StateEscalationRetake {
		t.Fatalf("Bird retoma en la pregunta, got %q", resumedAt)
	}
	if proc.kind != statemachine.RetakeKindUnattended || countSent(sender, "buttons") != 1 {
		t.Errorf("kind=%q botones=%d", proc.kind, countSent(sender, "buttons"))
	}
}

// Bird, segunda vez: vuelve al paso como siempre.
func TestBirdNoShow_SecondTimeResumesAtStepAsBefore(t *testing.T) {
	pool, sm, sender, sess := escalatedPool(t)
	proc := &retakeProcessor{}
	pool.SetDependencies(sm, sender, proc)
	pool.SetRetakeOpen(func() bool { return true })
	sess.Context["pre_escalation_state"] = "ASK_DOCUMENT"
	sess.Context[statemachine.CtxRetakeWaited] = "1"
	var resumedAt string
	sm.resumeNoShowFn = func(_ context.Context, s *session.Session, target string) error {
		resumedAt = target
		s.Status = session.StatusActive
		s.CurrentState = target
		return nil
	}

	pool.processAgentCommand(context.Background(), AgentCommand{Action: "no_show", Phone: sess.PhoneNumber})

	if resumedAt != "ASK_DOCUMENT" {
		t.Fatalf("la segunda vez vuelve al paso, got %q", resumedAt)
	}
}
