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
	{"883210", "RESONANCIA MAGNETICA DE COLUMNA LUMBAR SIMPLE", true},
	{"873420", "RADIOGRAFIA DE MIEMBROS INFERIORES", true},
}

// Lectura de OpenAI de las pruebas: un código que no existe (883211) con el nombre de la resonancia
// lumbar; VALIDATE_OCR dejó en duda su vecino a un dígito del mismo nombre (883210).
const (
	misreadCode = "883211"
	lumbarName  = "RESONANCIA MAGNETICA DE COLUMNA LUMBAR SIMPLE"
)

const testOrderURL = "https://media.example/orden.jpg"

// El campo de CUPS de VALIDATE_OCR (lo registra handlers; este paquete no lo importa).
var registerCupsInput sync.Once

// orderSession arma la sesión de una duda de la orden: la lectura guardada (código y nombre) y los
// candidatos que VALIDATE_OCR encontró para la duda (nil = sin la clave).
func orderSession(t *testing.T, reason, code, name string, candidates ...string) *session.Session {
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
	if candidates != nil {
		list, _ := json.Marshal(candidates)
		sess.SetContext(sm.CtxAIAgentOrderCandidates, string(list))
	}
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

// La salida que pide de nuevo la foto (la registra handlers en VALIDATE_OCR; este paquete no lo importa).
var registerAskOrderAgain sync.Once

func withAskOrderAgain() {
	registerAskOrderAgain.Do(func() {
		sm.RegisterStaticReturnMenu(sm.StateValidateOCR, sm.ReturnOption{
			Label: "Pedir de nuevo la foto de la orden", Value: "pedir_orden",
			Target: sm.StateUploadMedicalOrder, NoInput: true,
		})
	})
}

// Segunda lectura NO segura: en vez de pasar a una persona sin decir
// nada, el asistente le explica y lo devuelve al bot a pedir otra foto. Solo la primera vez en el paso.
func TestLeerOrden_NotConfidentAsksForAnotherPhoto(t *testing.T) {
	withAskOrderAgain()
	notConfident := OrderReading{Code: "883210", Confident: false, Model: "m-orden"}
	t.Run("primera vez en el paso", func(t *testing.T) {
		so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, misreadCode, lumbarName, "883210")
		so.SetContext(sm.CtxAIAgentEntries, `{"VALIDATE_OCR":1,"_total":1}`)
		r, ports, _ := leerOrden(t, so, notConfident, nil)
		if len(ports.returns) != 1 || ports.returns[0].option != "pedir_orden" || ports.returns[0].values != nil {
			t.Fatalf("devolución = %+v", ports.returns)
		}
		if r.NextState != sm.StateAIAgent || !hasEvent(r, sm.EventAIAgentReturnRequested) {
			t.Fatalf("estado %s, eventos %v", r.NextState, r.Events)
		}
		// La frase sale cuando la devolución se aplica.
		if got := returnMessage(r, "pedir_orden"); got != orderPhotoAgainText || len(r.Messages) != 0 {
			t.Fatalf("mensaje = %q, enviados %d", got, len(r.Messages))
		}
	})
	t.Run("segunda vez en el paso", func(t *testing.T) {
		so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, misreadCode, lumbarName, "883210")
		so.SetContext(sm.CtxAIAgentEntries, `{"VALIDATE_OCR":2,"_total":2}`)
		r, ports, sink := leerOrden(t, so, notConfident, nil)
		assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_not_confident")
	})
	t.Run("la orden ya se leyó dos veces igual: otra foto daría lo mismo", func(t *testing.T) {
		so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, misreadCode, lumbarName, "883210")
		so.SetContext(sm.CtxAIAgentEntries, `{"VALIDATE_OCR":1,"_total":1}`)
		so.SetContext(sm.CtxOrderReading, `{"r":"en_duda","n":2}`)
		r, ports, sink := leerOrden(t, so, notConfident, nil)
		assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_not_confident")
	})
	t.Run("ilegible: una más clara sí sirve", func(t *testing.T) {
		so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, misreadCode, lumbarName, "883210")
		so.SetContext(sm.CtxAIAgentEntries, `{"VALIDATE_OCR":1,"_total":1}`)
		so.SetContext(sm.CtxOrderReading, `{"r":"ilegible","n":3}`)
		if r, _, _ := leerOrden(t, so, notConfident, nil); returnMessage(r, "pedir_orden") != orderPhotoAgainText {
			t.Fatal("se pide una foto más clara")
		}
	})
	t.Run("otra causa sigue a una persona", func(t *testing.T) {
		so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, misreadCode, lumbarName, "883210")
		so.SetContext(sm.CtxAIAgentEntries, `{"VALIDATE_OCR":1,"_total":1}`)
		r, ports, sink := leerOrden(t, so, OrderReading{}, errors.New("modelo caído"))
		assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_read_failed")
	})
	t.Run("la devolución falla", func(t *testing.T) {
		so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, misreadCode, lumbarName, "883210")
		so.SetContext(sm.CtxAIAgentEntries, `{"VALIDATE_OCR":1,"_total":1}`)
		fake := &llmtest.Fake{Responses: []llm.Response{toolCall(actionReadOrder, `{}`)}}
		a, ports, _ := newTestAgent(fake)
		ports.orderReading, ports.returnErr = notConfident, errors.New("néctar caído")
		r, err := a.Turn(context.Background(), so, textMsg("es la que tengo"))
		if err != nil {
			t.Fatal(err)
		}
		assertHandOff(t, r, sm.EscalationReasonCupsPossibleMisread)
		if len(r.Messages) != 0 && len(assistantTexts(t, r)) != 0 {
			t.Fatalf("sin devolución no sale la frase: %v", assistantTexts(t, r))
		}
	})
	if why := guardReply(orderPhotoAgainText, nil); why != "" {
		t.Fatalf("la frase fija no pasa el guard: %s", why)
	}
}

// Un paso sin la salida que pide de nuevo la foto no la inventa: el caso va a una persona.
func TestOrderPhotoAgainOption_OnlyWhereRegistered(t *testing.T) {
	withAskOrderAgain()
	if got := orderPhotoAgainOption(nil, sm.StateValidateOCR); got != "pedir_orden" {
		t.Fatalf("VALIDATE_OCR = %q", got)
	}
	if got := orderPhotoAgainOption(nil, "PASO_SIN_MENU"); got != "" {
		t.Fatalf("paso sin menú = %q", got)
	}
	const emgStep = "PASO_EMG_PRUEBA"
	sm.RegisterStaticReturnMenu(emgStep, sm.ReturnOption{Value: "pedir_orden_emg", Target: sm.StateUploadEmgOrder, NoInput: true})
	t.Cleanup(func() { sm.UnregisterReturnStepForTest(emgStep) })
	if got := orderPhotoAgainOption(nil, emgStep); got != "pedir_orden_emg" {
		t.Fatalf("orden de EMG = %q", got)
	}
}

// El ejemplo del dueño: OpenAI leyó un código que no existe; Claude lee con seguridad el candidato
// de la duda que es ese procedimiento, y las reglas del catálogo lo aceptan: se decide.
func TestLeerOrden_DecidesWhenAllHold(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, misreadCode, lumbarName, "883210", "883101")
	r, ports, sink := leerOrden(t, so, OrderReading{Code: "883210", Confident: true}, nil)

	if r.NextState != sm.StateAIAgent || len(r.Messages) != 0 {
		t.Fatalf("la devolución la aplica el worker: estado %s, %d mensajes", r.NextState, len(r.Messages))
	}
	if len(ports.orderReads) != 1 || ports.orderReads[0] != testOrderURL+"|"+lumbarName {
		t.Fatalf("segunda lectura con la URL y el nombre leído: %v", ports.orderReads)
	}
	if len(ports.returns) != 1 || ports.returns[0].option != sm.ReturnResume ||
		string(ports.returns[0].values) != `{"dato":"883210:2"}` {
		t.Fatalf("devuelve el código de Claude por el campo de CUPS con la cantidad leída: %+v", ports.returns)
	}
	ev := sink.FindStep("asistente", "code_decided")
	if ev == nil || ev.Attrs["cups"] != "883210" {
		t.Fatalf("code_decided con el código: %+v", ev)
	}
	if !hasEvent(r, "ai_agent_return_requested") {
		t.Fatal("la devolución queda registrada")
	}
}

// Un código activo y sin contradicción, pero que no es candidato de la duda: persona.
func TestLeerOrden_NotACandidateHandsOff(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, misreadCode, lumbarName, "883210")
	r, ports, sink := leerOrden(t, so, OrderReading{Code: "883101", Confident: true}, nil)
	assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_not_candidate")
}

// Sin candidatos de la duda (p. ej. la guarda de contradicción) leer_orden no puede decidir: la acción se
// rechaza, sin pagar la segunda lectura, y el modelo elige otra (antes cortaba a una persona sin decirle nada
// al paciente, aunque acabara de contestar la duda).
func TestLeerOrden_NoCandidatesLetsTheModelChoose(t *testing.T) {
	for name, cands := range map[string][]string{"sin clave": nil, "lista vacía": {}} {
		so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, misreadCode, lumbarName, cands...)
		fake := &llmtest.Fake{Responses: []llm.Response{toolCall(actionReadOrder, `{}`), {Text: "¿Es primera vez o control?"}}}
		a, ports, _ := newTestAgent(fake)
		r, err := a.Turn(context.Background(), so, textMsg("es control"))
		if err != nil {
			t.Fatal(err)
		}
		if len(ports.orderReads) != 0 || len(ports.returns) != 0 {
			t.Fatalf("%s: no se paga la lectura ni se devuelve: %+v %+v", name, ports.orderReads, ports.returns)
		}
		if r.NextState == sm.StateEscalateToAgent {
			t.Fatalf("%s: no debía cortar a una persona", name)
		}
		if len(fake.Requests) != 2 {
			t.Fatalf("%s: el modelo debía poder elegir otra acción: %d llamadas", name, len(fake.Requests))
		}
	}
}

// Rechazar leer_orden sin candidatos no es un error del modelo (el prompt se la ofrece): no gasta el tope de
// acciones inválidas del turno.
func TestLeerOrden_NoCandidatesIsNotAnInvalidAction(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, misreadCode, lumbarName)
	fake := &llmtest.Fake{Responses: []llm.Response{
		toolCall(actionReadOrder, `{}`), toolCall(actionReadOrder, `{}`), {Text: "¿Es primera vez o control?"},
	}}
	a, _, _ := newTestAgent(fake)
	r, err := a.Turn(context.Background(), so, textMsg("es control"))
	if err != nil || r.NextState == sm.StateEscalateToAgent {
		t.Fatalf("no debía cortar a una persona: %+v %v", r, err)
	}
}

// Un candidato que solo se parece por prefijo (singular/plural: unilateral frente a bilateral) no es
// el mismo procedimiento: VALIDATE_OCR tampoco lo corrige. Persona.
func TestLeerOrden_PrefixOnlyCandidateHandsOff(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, "873429", "RADIOGRAFIA DE MIEMBRO INFERIOR", "873420")
	r, ports, sink := leerOrden(t, so, OrderReading{Code: "873420", Confident: true}, nil)
	assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_name_not_equal")
}

// Claude lee el mismo código de OpenAI, el que falló las reglas: no es candidato, persona.
func TestLeerOrden_SameFailingCodeHandsOff(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, misreadCode, lumbarName, "883210")
	r, ports, sink := leerOrden(t, so, OrderReading{Code: misreadCode, Confident: true}, nil)
	assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_not_candidate")
}

// La segunda vez en el paso que la lectura no sale segura, el caso va a una persona.
func TestLeerOrden_NotConfidentHandsOff(t *testing.T) {
	for _, reading := range []OrderReading{{Code: "883210"}, {Confident: true}} { // dudosa; segura sin código
		so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, misreadCode, lumbarName, "883210")
		so.SetContext(sm.CtxAIAgentEntries, `{"VALIDATE_OCR":2,"_total":2}`)
		r, ports, sink := leerOrden(t, so, reading, nil)
		assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_not_confident")
	}
}

// El código de Claude es candidato pero hoy no se agenda (el catálogo cambió desde la duda): persona.
func TestLeerOrden_InactiveCodeHandsOff(t *testing.T) {
	for _, code := range []string{"883102", "883109"} { // inactivo; fuera del catálogo
		so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, misreadCode, "RESONANCIA MAGNETICA DE SILLA TURCA", code)
		r, ports, sink := leerOrden(t, so, OrderReading{Code: code, Confident: true}, nil)
		assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_not_active")
	}
}

func TestLeerOrden_ConflictHandsOff(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, "890284", "CONSULTA DE CONTROL NEUROLOGIA", "890274")
	r, ports, sink := leerOrden(t, so, OrderReading{Code: "890274", Confident: true}, nil)
	assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_names_conflict")
}

func TestLeerOrden_OtherSpecialtyHandsOff(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, "881432", "ECOGRAFIA OBSTETRICA TRANSABDOMINAL TRASLUCENCIA", "881431")
	r, ports, sink := leerOrden(t, so, OrderReading{Code: "881431", Confident: true}, nil)
	assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_other_specialty")
}

func TestLeerOrden_DiagnosisMarkerHandsOff(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, misreadCode, lumbarName+" DX: CEFALEA", "883210")
	r, ports, sink := leerOrden(t, so, OrderReading{Code: "883210", Confident: true}, nil)
	assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_diagnosis_written")
	if len(ports.orderReads) != 0 {
		t.Fatal("con diagnóstico escrito no se paga la segunda lectura")
	}
	for _, ev := range sink.Events() {
		raw, _ := json.Marshal(ev)
		if strings.Contains(string(raw), "CEFALEA") {
			t.Fatalf("el diagnóstico no va a la traza: %s", raw)
		}
	}
}

// Con otro motivo de la orden leer_orden no existe: es una acción desconocida (error para el modelo,
// que puede seguir), no un pase a una persona sin haber leído nada.
func TestLeerOrden_OtherReasonIsUnknownAction(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonOCRNoCode, misreadCode, lumbarName, "883210")
	so.SetContext("escalation_note", "candidatos de la orden")
	fake := &llmtest.Fake{Responses: []llm.Response{
		toolCall(actionReadOrder, `{}`),
		{Text: "¿Me confirmas qué estudio es?"},
	}}
	a, ports, _ := newTestAgent(fake)
	r, err := a.Turn(context.Background(), so, textMsg("es la que tengo en la mano"))
	if err != nil {
		t.Fatal(err)
	}
	if r.NextState != sm.StateAIAgent || hasEvent(r, "ai_agent_handed_to_person") {
		t.Fatalf("no pasa a persona por pedir leer_orden: estado %s, eventos %v", r.NextState, r.Events)
	}
	if got := assistantTexts(t, r); len(got) != 1 {
		t.Fatalf("el modelo siguió y respondió: %v", got)
	}
	if len(ports.orderReads) != 0 || len(ports.returns) != 0 {
		t.Fatal("en otro motivo no se lee la orden ni se devuelve")
	}
	if len(fake.Requests) != 2 {
		t.Fatalf("segunda llamada al modelo con el error de la acción: %d", len(fake.Requests))
	}
	last := fake.Requests[1].Messages[len(fake.Requests[1].Messages)-1]
	if len(last.ToolResults) != 1 || !last.ToolResults[0].IsError || !strings.Contains(last.ToolResults[0].Content, "acción desconocida") {
		t.Fatalf("resultado de la acción = %+v", last.ToolResults)
	}
}

func TestLeerOrden_NoURLHandsOff(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, misreadCode, lumbarName, "883210")
	delete(so.Context, sm.CtxAIAgentOrderURL)
	r, ports, sink := leerOrden(t, so, OrderReading{Code: "883210", Confident: true}, nil)
	assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_no_url")
	if len(ports.orderReads) != 0 {
		t.Fatal("sin la foto no hay segunda lectura")
	}
}

func TestLeerOrden_DownloadFailsHandsOff(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, misreadCode, lumbarName, "883210")
	r, ports, sink := leerOrden(t, so, OrderReading{}, errors.New("descarga caída"))
	assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_read_failed")
}

// Con varios procedimientos en la orden no se sabe cuál es el dudoso: persona.
func TestLeerOrden_SeveralProceduresHandsOff(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, "883101", "RESONANCIA MAGNETICA DE CEREBRO", "883210")
	so.SetContext("ocr_cups_json", `[{"cups_code":"883101","cups_name":"RESONANCIA MAGNETICA DE CEREBRO","quantity":1},`+
		`{"cups_code":"890274","cups_name":"CONSULTA PRIMERA VEZ NEUROLOGIA","quantity":1}]`)
	r, ports, sink := leerOrden(t, so, OrderReading{Code: "883101", Confident: true}, nil)
	assertOrderHandOff(t, r, ports, sink, sm.EscalationReasonCupsPossibleMisread, "order_not_one_procedure")
}

// La URL de la orden y los candidatos de la duda son claves de la estancia: se borran con las demás
// al salir.
func TestLeerOrden_OrderURLIsAStayKey(t *testing.T) {
	for _, key := range []string{sm.CtxAIAgentOrderURL, sm.CtxAIAgentOrderCandidates} {
		found := false
		for _, k := range sm.AIAgentFlowKeys() {
			found = found || k == key
		}
		if !found {
			t.Fatalf("%s debe estar en AIAgentFlowKeys", key)
		}
	}
}

// leer_orden solo se declara con la posible mala lectura: con los demás motivos de la orden
// (ocr_sin_codigo, cups_no_validos...) siempre pasaría a una persona sin leer nada.
func TestTools_ReadOrderOnlyForMisread(t *testing.T) {
	has := func(reason string) bool {
		for _, tool := range tools(reason) {
			if tool.Name == actionReadOrder {
				return true
			}
		}
		return false
	}
	if !has(sm.EscalationReasonCupsPossibleMisread) {
		t.Fatal("con la posible mala lectura se declara leer_orden")
	}
	for _, reason := range []string{"ocr_sin_codigo", "cups_no_validos", sm.EscalationReasonMaxRetries} {
		if has(reason) {
			t.Fatalf("%s no declara leer_orden", reason)
		}
	}
}

// La segunda lectura se cobra aunque no sea segura: su uso queda en la bitácora con su modelo.
func TestReadOrder_UsageStoredEvenWhenNotConfident(t *testing.T) {
	so := orderSession(t, sm.EscalationReasonCupsPossibleMisread, misreadCode, lumbarName, "883210")
	fake := &llmtest.Fake{Responses: []llm.Response{toolCall(actionReadOrder, `{}`)}}
	a, ports, store := newTestAgent(fake)
	ports.orderReading = OrderReading{Code: "883210", Model: "m-orden", Usage: llm.Usage{InputTokens: 9}}
	if _, err := a.Turn(context.Background(), so, textMsg("es la que tengo")); err != nil {
		t.Fatal(err)
	}
	if len(store.orderUsages) != 1 || store.orderUsages[0] != (orderUsage{"m-orden", 9}) {
		t.Fatalf("lecturas de la orden = %+v", store.orderUsages)
	}
}
