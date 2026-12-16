package handlers

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// LA FOTO DE LA ORDEN PARA EL ASISTENTE (leer_orden). VALIDATE_OCR borra ocr_order_url al salir, y la
// cadena de la máquina aplica ese borrado en memoria ANTES de correr ESCALATE_TO_AGENT: la escalación
// ya no la ve. Por eso VALIDATE_OCR la deja, solo en memoria y solo en el turno, en
// CtxAIAgentOrderURLTurn cuando escala por posible mala lectura, y la escalación la copia a
// CtxAIAgentOrderURL únicamente si el asistente toma el caso.

// misreadCups es una orden de un solo procedimiento cuyo nombre leído contradice el de su código
// (primera vez frente a control): VALIDATE_OCR escala con cups_posible_mala_lectura sin pedir lecturas.
func misreadCups() string {
	raw, _ := json.Marshal([]services.CUPSEntry{{Code: "890274", Name: "CONSULTA DE CONTROL NEUROLOGIA", Quantity: 1}})
	return string(raw)
}

// validateOCRMachine es aiAgentMachine con el VALIDATE_OCR real y una sesión de Néctar en ese paso.
func validateOCRMachine(t *testing.T, agent sm.AIAgent) (*sm.Machine, *session.Session) {
	t.Helper()
	m, _, _ := aiAgentMachine(t, agent)
	calls := 0
	m.Register(sm.StateValidateOCR, validateOCRHandler(catalogRepo(resolveCatalog, &calls), nil, nil))
	sess := nectarSession(false)
	sess.CurrentState = sm.StateValidateOCR
	sess.SetContext("ocr_cups_json", misreadCups())
	sess.SetContext(ctxOCROrderURL, testOrderURL)
	return m, sess
}

func TestValidateOCR_MisreadKeepsOrderURLOnlyForTheTurn(t *testing.T) {
	sess := testSess(sm.StateValidateOCR)
	sess.SetContext("ocr_cups_json", misreadCups())
	sess.SetContext(ctxOCROrderURL, testOrderURL)
	calls := 0
	res, err := validateOCRHandler(catalogRepo(resolveCatalog, &calls), nil, nil)(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateEscalateToAgent || res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonCupsPossibleMisread {
		t.Fatalf("escala por posible mala lectura: %s %v", res.NextState, res.UpdateCtx)
	}
	if got := sess.GetContext(sm.CtxAIAgentOrderURLTurn); got != testOrderURL {
		t.Fatalf("la foto queda en memoria para la escalación del turno: %q", got)
	}
	if _, ok := res.UpdateCtx[sm.CtxAIAgentOrderURLTurn]; ok {
		t.Fatal("la marca del turno nunca se guarda")
	}
	if _, ok := res.UpdateCtx[sm.CtxAIAgentOrderURL]; ok {
		t.Fatal("VALIDATE_OCR no guarda la foto: solo la copia la escalación si entra el asistente")
	}
}

// Otra salida de VALIDATE_OCR (aquí, la lectura ilegible) no deja la foto, y borra la de un turno viejo.
func TestValidateOCR_OtherExitDropsOrderURLTurn(t *testing.T) {
	sess := testSess(sm.StateValidateOCR)
	sess.SetContext("ocr_cups_json", "no es json")
	sess.SetContext(ctxOCROrderURL, testOrderURL)
	sess.SetContext(sm.CtxAIAgentOrderURLTurn, "https://media.example/vieja.jpg")
	calls := 0
	if _, err := validateOCRHandler(catalogRepo(resolveCatalog, &calls), nil, nil)(context.Background(), sess, textM("")); err != nil {
		t.Fatal(err)
	}
	if got := sess.GetContext(sm.CtxAIAgentOrderURLTurn); got != "" {
		t.Fatalf("sin posible mala lectura no hay foto para el asistente: %q", got)
	}
}

// La cadena real: VALIDATE_OCR escala, la escalación ve la foto en memoria y, como el asistente toma
// el caso, la copia a CtxAIAgentOrderURL antes de Enter (el primer turno ya puede pedir leer_orden) y
// la guarda con la estancia.
func TestEscalate_MisreadCopiesOrderURLForTheAssistant(t *testing.T) {
	var seen string
	agent := &fakeAIAgent{enterFn: func(sess *session.Session, e sm.AIAgentEntry) (*sm.StateResult, error) {
		seen = sess.GetContext(sm.CtxAIAgentOrderURL)
		return enteredResult(e), nil
	}}
	m, sess := validateOCRMachine(t, agent)

	res := processOrFail(t, m, sess)

	if res.NextState != sm.StateAIAgent || agent.lastEntry.Reason != sm.EscalationReasonCupsPossibleMisread {
		t.Fatalf("entra al asistente con la duda de la orden: %s %+v", res.NextState, agent.lastEntry)
	}
	if seen != testOrderURL {
		t.Fatalf("Enter ve la foto: %q", seen)
	}
	if res.UpdateCtx[sm.CtxAIAgentOrderURL] != testOrderURL {
		t.Fatalf("la foto se guarda con la estancia: %v", res.UpdateCtx)
	}
	if _, ok := res.UpdateCtx[ctxOCROrderURL]; ok || !hasClear(res, ctxOCROrderURL) {
		t.Fatal("ocr_order_url sigue borrándose como siempre")
	}
	if _, ok := res.UpdateCtx[sm.CtxAIAgentOrderURLTurn]; ok {
		t.Fatal("la marca del turno nunca se guarda")
	}
}

// Sin asistente (apagado o que no lo admite), la escalación es la de hoy: la foto no se guarda.
func TestEscalate_MisreadWithoutAssistantDoesNotKeepOrderURL(t *testing.T) {
	for name, agent := range map[string]sm.AIAgent{
		"sin asistente": nil,
		"no lo admite":  &fakeAIAgent{admitsFn: func(*session.Session, sm.AIAgentEntry) bool { return false }},
	} {
		m, sess := validateOCRMachine(t, agent)
		res := processOrFail(t, m, sess)
		if res.NextState == sm.StateAIAgent {
			t.Fatalf("%s: no entra al asistente", name)
		}
		if _, ok := res.UpdateCtx[sm.CtxAIAgentOrderURL]; ok {
			t.Fatalf("%s: la foto no se guarda", name)
		}
		if _, ok := res.UpdateCtx[sm.CtxAIAgentOrderURLTurn]; ok {
			t.Fatalf("%s: la marca del turno nunca se guarda", name)
		}
	}
}

// Una escalación por otro motivo no lleva la foto aunque una marca vieja siguiera en memoria.
func TestEscalate_OtherReasonDoesNotCopyOrderURL(t *testing.T) {
	var seen string
	agent := &fakeAIAgent{enterFn: func(sess *session.Session, e sm.AIAgentEntry) (*sm.StateResult, error) {
		seen = sess.GetContext(sm.CtxAIAgentOrderURL)
		return enteredResult(e), nil
	}}
	m, _, _ := aiAgentMachine(t, agent)
	sess := stuckSession()
	sess.SetContext(sm.CtxAIAgentOrderURLTurn, testOrderURL)

	res := processOrFail(t, m, sess)

	if res.NextState != sm.StateAIAgent {
		t.Fatalf("entra al asistente: %s", res.NextState)
	}
	if seen != "" || res.UpdateCtx[sm.CtxAIAgentOrderURL] != "" {
		t.Fatalf("otro motivo no lleva la foto: enter=%q ctx=%v", seen, res.UpdateCtx)
	}
}
