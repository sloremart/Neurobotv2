package aiagent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/llm/llmtest"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// testCatalog es el catálogo de las pruebas de leer_orden (fakePorts.ActiveProcedureName).
var testCatalog = []struct {
	code, name string
	active     bool
}{
	{"883101", "RESONANCIA MAGNETICA DE CEREBRO", true},
	{"890274", "CONSULTA DE PRIMERA VEZ POR ESPECIALISTA EN NEUROLOGIA", true},
	{"881431", "ECOGRAFIA OBSTETRICA TRANSABDOMINAL", true},
	{"883102", "RESONANCIA MAGNETICA DE SILLA TURCA", false},
}

const testOrderURL = "https://media.example/orden.jpg"

// El campo de CUPS de VALIDATE_OCR (lo registra handlers; este paquete no lo importa).
var registerCupsInput sync.Once

func orderSession(t *testing.T, reason, code, name string) *session.Session {
	t.Helper()
	registerCupsInput.Do(func() {
		sm.RegisterReturnInput(sm.StateValidateOCR, sm.ReturnInput{
			Kind: sm.InputKindText, Label: "CUPS", Required: true, Command: sm.ReturnCommandCups,
		})
	})
	sess := agentSession(reason)
	sess.SetContext(sm.CtxAIAgentStep, sm.StateValidateOCR)
	sess.SetContext(sm.CtxAIAgentOrderURL, testOrderURL)
	sess.SetContext(sm.CtxEscalationReason, reason)
	raw, _ := json.Marshal([]map[string]interface{}{{"cups_code": code, "cups_name": name, "quantity": 2}})
	sess.SetContext("ocr_cups_json", string(raw))
	return sess
}

// leerOrden corre un turno en que el modelo pide leer_orden; devuelve el resultado, los puertos y
// los flow_events.
func leerOrden(t *testing.T, so *session.Session, reading OrderReading, readErr error) (*sm.StateResult, *fakePorts, *observability.CaptureSink) {
	t.Helper()
	fake := &llmtest.Fake{Responses: []llm.Response{toolCall(actionReadOrder, `{}`)}}
	a, ports, _ := newTestAgent(fake)
	ports.orderReading, ports.orderErr = reading, readErr
	sink := &observability.CaptureSink{}
	stop := observability.StartCapture(sink)
	r, err := a.Turn(context.Background(), so, textMsg("es la que tengo en la mano"))
	stop()
	if err != nil {
		t.Fatal(err)
	}
	return r, ports, sink
}

// assertOrderHandOff: pasó a una persona con la causa, sin devolver al bot ni decidir código.
func assertOrderHandOff(t *testing.T, r *sm.StateResult, ports *fakePorts, sink *observability.CaptureSink, reason, cause string) {
	t.Helper()
	assertHandOff(t, r, reason)
	if len(ports.returns) != 0 {
		t.Fatalf("no devuelve al bot: %+v", ports.returns)
	}
	if sink.FindStep("asistente", "code_decided") != nil {
		t.Fatal("sin decisión no hay code_decided")
	}
	if ev := sink.FindStep("asistente", "handed_to_person"); ev == nil || ev.Reason != cause {
		t.Fatalf("causa del pase a persona = %+v, quiero %q", ev, cause)
	}
}

func TestLeerOrden_DecidesWhenAllHold(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, "883101", "RESONANCIA MAGNETICA DE CEREBRO")
	r, ports, sink := leerOrden(t, so, OrderReading{Code: "883101", Confident: true}, nil)

	if r.NextState != sm.StateAIAgent || len(r.Messages) != 0 {
		t.Fatalf("la devolución la aplica el worker: estado %s, %d mensajes", r.NextState, len(r.Messages))
	}
	if len(ports.orderReads) != 1 || ports.orderReads[0] != testOrderURL+"|RESONANCIA MAGNETICA DE CEREBRO" {
		t.Fatalf("segunda lectura con la URL y el nombre leído: %v", ports.orderReads)
	}
	if len(ports.returns) != 1 || ports.returns[0].option != sm.ReturnResume ||
		string(ports.returns[0].values) != `{"dato":"883101:2"}` {
		t.Fatalf("devuelve por el campo de CUPS con la cantidad leída: %+v", ports.returns)
	}
	ev := sink.FindStep("asistente", "code_decided")
	if ev == nil || ev.Attrs["cups"] != "883101" {
		t.Fatalf("code_decided con el código: %+v", ev)
	}
	if !hasEvent(r, "ai_agent_return_requested") {
		t.Fatal("la devolución queda registrada")
	}
}

func TestLeerOrden_DifferentCodeHandsOff(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, "883101", "RESONANCIA MAGNETICA DE CEREBRO")
	r, ports, sink := leerOrden(t, so, OrderReading{Code: "883102", Confident: true}, nil)
	assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_different_code")
}

func TestLeerOrden_NotConfidentHandsOff(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, "883101", "RESONANCIA MAGNETICA DE CEREBRO")
	r, ports, sink := leerOrden(t, so, OrderReading{Code: "883101", Confident: false}, nil)
	assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_not_confident")
}

func TestLeerOrden_InactiveCodeHandsOff(t *testing.T) {
	for _, code := range []string{"883102", "883109"} { // inactivo; fuera del catálogo
		so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, code, "RESONANCIA MAGNETICA DE SILLA TURCA")
		r, ports, sink := leerOrden(t, so, OrderReading{Code: code, Confident: true}, nil)
		assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_not_active")
		if len(ports.orderReads) != 0 {
			t.Fatalf("%s: sin código agendable no se paga la segunda lectura", code)
		}
	}
}

func TestLeerOrden_ConflictHandsOff(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, "890274", "CONSULTA DE CONTROL NEUROLOGIA")
	r, ports, sink := leerOrden(t, so, OrderReading{Code: "890274", Confident: true}, nil)
	assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_names_conflict")
}

func TestLeerOrden_OtherSpecialtyHandsOff(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, "881431", "ECOGRAFIA OBSTETRICA TRANSABDOMINAL TRASLUCENCIA")
	r, ports, sink := leerOrden(t, so, OrderReading{Code: "881431", Confident: true}, nil)
	assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_other_specialty")
}

func TestLeerOrden_DiagnosisMarkerHandsOff(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, "883101", "RESONANCIA MAGNETICA DE CEREBRO DX: CEFALEA")
	r, ports, sink := leerOrden(t, so, OrderReading{Code: "883101", Confident: true}, nil)
	assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_diagnosis_written")
	for _, ev := range sink.Events() {
		raw, _ := json.Marshal(ev)
		if strings.Contains(string(raw), "CEFALEA") {
			t.Fatalf("el diagnóstico no va a la traza: %s", raw)
		}
	}
}

func TestLeerOrden_OtherReasonHandsOff(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonOCRNoCode, "883101", "RESONANCIA MAGNETICA DE CEREBRO")
	so.SetContext("escalation_note", "candidatos de la orden")
	r, ports, sink := leerOrden(t, so, OrderReading{Code: "883101", Confident: true}, nil)
	assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonOCRNoCode, "order_not_decidable")
	if len(ports.orderReads) != 0 {
		t.Fatal("en otro motivo no se lee la orden")
	}
	if clears(r, "escalation_note") || r.UpdateCtx["escalation_note"] != "" {
		t.Fatal("la nota con los candidatos se conserva tal cual")
	}
}

func TestLeerOrden_NoURLHandsOff(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, "883101", "RESONANCIA MAGNETICA DE CEREBRO")
	delete(so.Context, sm.CtxAIAgentOrderURL)
	r, ports, sink := leerOrden(t, so, OrderReading{Code: "883101", Confident: true}, nil)
	assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_no_url")
	if len(ports.orderReads) != 0 {
		t.Fatal("sin la foto no hay segunda lectura")
	}
}

func TestLeerOrden_DownloadFailsHandsOff(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, "883101", "RESONANCIA MAGNETICA DE CEREBRO")
	r, ports, sink := leerOrden(t, so, OrderReading{}, errors.New("descarga caída"))
	assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_read_failed")
}

// Con varios procedimientos en la orden no se sabe cuál es el dudoso: persona.
func TestLeerOrden_SeveralProceduresHandsOff(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, "883101", "RESONANCIA MAGNETICA DE CEREBRO")
	so.SetContext("ocr_cups_json", `[{"cups_code":"883101","cups_name":"RESONANCIA MAGNETICA DE CEREBRO","quantity":1},`+
		`{"cups_code":"890274","cups_name":"CONSULTA PRIMERA VEZ NEUROLOGIA","quantity":1}]`)
	r, ports, sink := leerOrden(t, so, OrderReading{Code: "883101", Confident: true}, nil)
	assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_not_one_procedure")
}

// La URL de la orden es clave de la estancia: se borra con las demás al salir.
func TestLeerOrden_OrderURLIsAStayKey(t *testing.T) {
	found := false
	for _, k := range sm.AIAgentFlowKeys() {
		found = found || k == sm.CtxAIAgentOrderURL
	}
	if !found {
		t.Fatal("CtxAIAgentOrderURL debe estar en AIAgentFlowKeys")
	}
}

// leer_orden solo se declara en los motivos de la orden.
func TestTools_ReadOrderOnlyForOrderReasons(t *testing.T) {
	has := func(reason string) bool {
		for _, tool := range tools(reason) {
			if tool.Name == actionReadOrder {
				return true
			}
		}
		return false
	}
	if !has(sm.EscalationReasonCupsPossibleMisread) || !has(sm.EscalationReasonOCRNoCode) {
		t.Fatal("en los motivos de la orden se declara leer_orden")
	}
	if has(sm.EscalationReasonMaxRetries) {
		t.Fatal("fuera de los motivos de la orden no se declara")
	}
}
