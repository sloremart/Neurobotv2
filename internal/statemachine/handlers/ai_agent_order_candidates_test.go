package handlers

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// LOS CANDIDATOS DE LA DUDA PARA EL ASISTENTE (leer_orden, regla del dueño 2026-12-15). Cuando
// VALIDATE_OCR escala por posible mala lectura, deja en memoria y solo en el turno
// (CtxAIAgentOrderCandidatesTurn) los códigos candidatos que puso en la nota del agente; la escalación
// los copia a CtxAIAgentOrderCandidates únicamente si el asistente toma el caso, como la foto.

// candidatesCups es una orden de un solo procedimiento con un código que no existe y el nombre de una
// consulta del catálogo que no está a un dígito: duda con candidatos (890274), sin segunda lectura.
func candidatesCups() string {
	raw, _ := json.Marshal([]services.CUPSEntry{{Code: "890999", Name: "CONSULTA PRIMERA VEZ NEUROLOGIA", Quantity: 1}})
	return string(raw)
}

func TestValidateOCR_MisreadKeepsCandidatesOnlyForTheTurn(t *testing.T) {
	sess := testSess(sm.StateValidateOCR)
	sess.SetContext("ocr_cups_json", candidatesCups())
	sess.SetContext(ctxOCROrderURL, testOrderURL)
	calls := 0
	res, err := validateOCRHandler(catalogRepo(resolveCatalog, &calls), nil, nil)(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateEscalateToAgent || res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonCupsPossibleMisread {
		t.Fatalf("escala por posible mala lectura: %s %v", res.NextState, res.UpdateCtx)
	}
	if got := sess.GetContext(sm.CtxAIAgentOrderCandidatesTurn); got != `["890274"]` {
		t.Fatalf("los candidatos quedan en memoria para la escalación del turno: %q", got)
	}
	for _, k := range []string{sm.CtxAIAgentOrderCandidatesTurn, sm.CtxAIAgentOrderCandidates} {
		if _, ok := res.UpdateCtx[k]; ok {
			t.Fatalf("VALIDATE_OCR no guarda %s: solo la escalación copia los candidatos", k)
		}
	}
}

// La guarda de contradicción (sin candidatos) y las demás salidas no dejan candidatos, y borran los de
// un turno viejo.
func TestValidateOCR_NoCandidatesOrOtherExitDropsCandidatesTurn(t *testing.T) {
	for name, cups := range map[string]string{"guarda sin candidatos": misreadCups(), "lectura ilegible": "no es json"} {
		sess := testSess(sm.StateValidateOCR)
		sess.SetContext("ocr_cups_json", cups)
		sess.SetContext(ctxOCROrderURL, testOrderURL)
		sess.SetContext(sm.CtxAIAgentOrderCandidatesTurn, `["111111"]`)
		calls := 0
		if _, err := validateOCRHandler(catalogRepo(resolveCatalog, &calls), nil, nil)(context.Background(), sess, textM("")); err != nil {
			t.Fatal(err)
		}
		if got := sess.GetContext(sm.CtxAIAgentOrderCandidatesTurn); got != "" {
			t.Fatalf("%s: sin candidatos de esta duda no queda nada: %q", name, got)
		}
	}
}

// La cadena real: el asistente toma el caso y ve los candidatos desde Enter; se guardan con la
// estancia (clave de AIAgentFlowKeys, que borran todas las salidas).
func TestEscalate_MisreadCopiesCandidatesForTheAssistant(t *testing.T) {
	var seen string
	agent := &fakeAIAgent{enterFn: func(sess *session.Session, e sm.AIAgentEntry) (*sm.StateResult, error) {
		seen = sess.GetContext(sm.CtxAIAgentOrderCandidates)
		return enteredResult(e), nil
	}}
	m, sess := validateOCRMachine(t, agent)
	sess.SetContext("ocr_cups_json", candidatesCups())

	res := processOrFail(t, m, sess)

	if res.NextState != sm.StateAIAgent || agent.lastEntry.Reason != sm.EscalationReasonCupsPossibleMisread {
		t.Fatalf("entra al asistente con la duda de la orden: %s %+v", res.NextState, agent.lastEntry)
	}
	if seen != `["890274"]` || res.UpdateCtx[sm.CtxAIAgentOrderCandidates] != `["890274"]` {
		t.Fatalf("Enter ve los candidatos y se guardan: enter=%q ctx=%v", seen, res.UpdateCtx)
	}
	if _, ok := res.UpdateCtx[sm.CtxAIAgentOrderCandidatesTurn]; ok {
		t.Fatal("la marca del turno nunca se guarda")
	}
}

// Si el asistente pasa el caso a una persona en el acto, los candidatos se borran con la estancia.
func TestEscalate_MisreadHandOffClearsCandidates(t *testing.T) {
	agent := &fakeAIAgent{enterFn: func(_ *session.Session, _ sm.AIAgentEntry) (*sm.StateResult, error) {
		return sm.NewResult(sm.StateEscalateToAgent).WithClearCtx(sm.AIAgentFlowKeys()...), nil
	}}
	m, sess := validateOCRMachine(t, agent)
	sess.SetContext("ocr_cups_json", candidatesCups())

	res := processOrFail(t, m, sess)

	if res.NextState == sm.StateAIAgent {
		t.Fatalf("el caso va a una persona: %s", res.NextState)
	}
	if _, ok := res.UpdateCtx[sm.CtxAIAgentOrderCandidates]; ok || !hasClear(res, sm.CtxAIAgentOrderCandidates) {
		t.Fatalf("los candidatos se borran con la estancia: %v", res.UpdateCtx)
	}
}

// Sin asistente, VALIDATE_OCR y la escalación son las de hoy: mismo mensaje, misma nota, nada nuevo
// guardado.
func TestEscalate_MisreadWithoutAssistantKeepsTodayFlow(t *testing.T) {
	m, sess := validateOCRMachine(t, nil)
	sess.SetContext("ocr_cups_json", candidatesCups())

	res := processOrFail(t, m, sess)

	if res.NextState == sm.StateAIAgent {
		t.Fatal("no entra al asistente")
	}
	for _, k := range []string{sm.CtxAIAgentOrderCandidates, sm.CtxAIAgentOrderCandidatesTurn} {
		if _, ok := res.UpdateCtx[k]; ok {
			t.Fatalf("%s no se guarda", k)
		}
	}
	// La sesión no guarda el contexto en memoria (solo UpdateCtx): la marca del turno no llega a la BD.
	// La nota y los mensajes son exactamente los de antes.
	want := cupsDoubtNote(services.CUPSEntry{Code: "890999", Name: "CONSULTA PRIMERA VEZ NEUROLOGIA"},
		resolveCatalog[:1])
	if got := res.UpdateCtx["escalation_note"]; got != want {
		t.Fatalf("la nota del agente es la de siempre:\n%q\nquiero\n%q", got, want)
	}
	// Los mensajes al paciente, tal cual: la aclaración de la recuperación IA falsa de la máquina de
	// prueba y el aviso de siempre de la orden que no se pudo procesar.
	wantMsgs := []string{"aclaración", orderUnprocessableEscalationText + " " + orderUnprocessablePromise}
	var gotMsgs []string
	for _, msg := range res.Messages {
		text, ok := msg.(*sm.TextMessage)
		if !ok {
			t.Fatalf("mensaje inesperado: %#v", msg)
		}
		gotMsgs = append(gotMsgs, text.Text)
	}
	if !slices.Equal(gotMsgs, wantMsgs) {
		t.Fatalf("mensajes al paciente = %q, quiero %q", gotMsgs, wantMsgs)
	}
}
