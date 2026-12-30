package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/services"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// ASIGNACIÓN POR NOMBRE EN VALIDATE_OCR: la orden no trae código y el bot lo resuelve (cups_name.go).

// nameAssignCatalog: procedimientos reales del catálogo, con su asunto de SIESA.
var nameAssignCatalog = []domain.Procedure{
	{Code: "890264", Name: "CONSULTA DE PRIMERA VEZ POR ESPECIALISTA EN MEDICINA FÍSICA Y REHABILITACIÓN", IsActive: true},
	{Code: "890274", Name: "CONSULTA DE PRIMERA VEZ POR ESPECIALISTA EN NEUROLOGÍA", IsActive: true},
	{Code: "890374", Name: "CONSULTA DE CONTROL O DE SEGUIMIENTO POR ESPECIALISTA EN NEUROLOGÍA", IsActive: true},
	{Code: "883101", Name: "RESONANCIA NUCLEAR MAGNETICA DE CEREBRO", IsActive: true},
	{Code: "883104", Name: "RESONANCIA MAGNETICA DE CEREBRO FUNCIONAL", IsActive: true},
	{Code: "883511", Name: "RESONANCIA MAGNETICA DE RODILLA", IsActive: true},
	{Code: "883232", Name: "RESONANCIA MAGNÉTICA DE ARTICULACIÓN SACROILÍACA SIMPLE", IsActive: true},
	{Code: "883233", Name: "RESONANCIA MAGNÉTICA DE ARTICULACIÓN SACROILÍACA CON CONTRASTE", IsActive: true},
}

var nameAssignSubjects = map[string]int{"890264": 1, "890274": 8, "890374": 9}

// runNameAssign corre VALIDATE_OCR con esos CUPS y el lector guionizado.
func runNameAssign(t *testing.T, cups []services.CUPSEntry, reader *fakeCupsReader) (*sm.StateResult, *observability.CaptureSink) {
	t.Helper()
	raw, _ := json.Marshal(cups)
	sess := testSess(sm.StateValidateOCR)
	sess.SetContext("ocr_cups_json", string(raw))
	allCalls := 0
	repo := catalogRepo(nameAssignCatalog, &allCalls)
	repo.subjectTypeFn = func(_ context.Context, code string) (int, error) { return nameAssignSubjects[code], nil }
	sink := &observability.CaptureSink{}
	stop := observability.StartCapture(sink)
	var r CupsCodeReader
	if reader != nil {
		r = reader
	}
	res, err := validateOCRHandler(repo, r, nil)(context.Background(), sess, textM(""))
	stop()
	if err != nil {
		t.Fatal(err)
	}
	return res, sink
}

func noCode(name string) services.CUPSEntry { return services.CUPSEntry{Name: name, Quantity: 1} }

// assertNameDoubt: el procedimiento sin código no se asigna; la orden pasa al agente con su nombre.
func assertNameDoubt(t *testing.T, res *sm.StateResult, name string) {
	t.Helper()
	if res.NextState != sm.StateEscalateToAgent || res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonOCRNoCode {
		t.Fatalf("%q: duda al agente: %s / %q", name, res.NextState, res.UpdateCtx[sm.CtxEscalationReason])
	}
	if !strings.Contains(res.UpdateCtx[sm.CtxOCRUnreadNames], name) || !strings.Contains(res.UpdateCtx["escalation_note"], name) {
		t.Errorf("%q: el agente ve el nombre leído: %v", name, res.UpdateCtx)
	}
	if got := firstText(t, res); got != ocrUnreadEscalationText+" "+ocrUnreadPromise {
		t.Errorf("aviso de siempre al paciente: %q", got)
	}
}

func TestValidateOCR_NoCodeEqualNameIsAssigned(t *testing.T) {
	reader := &fakeCupsReader{choice: "883104"}
	res, sink := runNameAssign(t, []services.CUPSEntry{noCode("RM DE RODILLA")}, reader)
	if res.NextState != sm.StateConfirmOCRResult {
		t.Fatalf("estado = %s", res.NextState)
	}
	if got := validatedCodes(t, res); !slices.Equal(got, []string{"883511"}) {
		t.Errorf("CUPS = %v", got)
	}
	if reader.choiceCalls != 0 {
		t.Error("un nombre igual no necesita el modelo")
	}
	if ev := sink.FindStep("agendar", "cups_asignado_nombre"); ev == nil || ev.Reason != services.CupsNameViaEqual {
		t.Errorf("flow_event de la asignación: %+v", ev)
	}
	var list []cupsCorrection
	_ = json.Unmarshal([]byte(res.UpdateCtx[ctxCupsNameAssignments]), &list)
	if len(list) != 1 || list[0].Used != "883511" || list[0].Name != "RM DE RODILLA" {
		t.Errorf("asignación anotada para el agente: %+v", list)
	}
}

func TestValidateOCR_NoCodeModelHighConfidenceAssigns(t *testing.T) {
	reader := &fakeCupsReader{choice: "883101"}
	res, _ := runNameAssign(t, []services.CUPSEntry{noCode("RNM CEREBRAL SIMPLE")}, reader)
	if got := validatedCodes(t, res); !slices.Equal(got, []string{"883101"}) {
		t.Fatalf("CUPS = %v (estado %s)", got, res.NextState)
	}
	if reader.choiceCalls != 1 || len(reader.lastCandidates) == 0 {
		t.Errorf("el modelo ve la lista corta: %+v", reader)
	}
}

func TestValidateOCR_NoCodeModelChoiceThatContradictsIsADoubt(t *testing.T) {
	reader := &fakeCupsReader{choice: "883104"} // FUNCIONAL, que la orden no dice
	res, _ := runNameAssign(t, []services.CUPSEntry{noCode("RNM CEREBRAL SIMPLE")}, reader)
	assertNameDoubt(t, res, "RNM CEREBRAL SIMPLE")
}

func TestValidateOCR_NoCodeMediumConfidenceIsADoubt(t *testing.T) {
	reader := &fakeCupsReader{choice: ""} // el lector devuelve "" sin confianza alta
	res, _ := runNameAssign(t, []services.CUPSEntry{noCode("RNM CEREBRAL SIMPLE")}, reader)
	assertNameDoubt(t, res, "RNM CEREBRAL SIMPLE")
	if !strings.Contains(res.UpdateCtx["escalation_note"], "883101") {
		t.Errorf("la nota trae los candidatos: %q", res.UpdateCtx["escalation_note"])
	}
}

// Sin ningún candidato no es duda (como el paso 4 de H5): se descarta como hoy, no escala la orden y
// queda anotado para el agente por si la orden escala por otro motivo.
func TestValidateOCR_NoCodeWithoutCandidatesIsDiscardedAndNoted(t *testing.T) {
	res, _ := runNameAssign(t, []services.CUPSEntry{
		{Code: "883511", Name: "RM RODILLA", Quantity: 1},
		noCode("COLONOSCOPIA TOTAL"),
	}, &fakeCupsReader{choice: "883101"})
	if res.NextState != sm.StateConfirmOCRResult {
		t.Fatalf("no escala la orden: %s / %q", res.NextState, res.UpdateCtx[sm.CtxEscalationReason])
	}
	if got := validatedCodes(t, res); !slices.Equal(got, []string{"883511"}) {
		t.Errorf("CUPS = %v", got)
	}
	if res.UpdateCtx["ocr_skipped_count"] != "1" {
		t.Errorf("se omite como hoy: %q", res.UpdateCtx["ocr_skipped_count"])
	}
	if res.UpdateCtx[sm.CtxOCRUnreadNames] != "COLONOSCOPIA TOTAL" {
		t.Errorf("queda anotado para el agente: %q", res.UpdateCtx[sm.CtxOCRUnreadNames])
	}
}

// Si la orden se queda sin ningún CUPS, se aplica la escalación de siempre de la orden sin código.
func TestValidateOCR_OnlyNoCodeWithoutCandidatesEscalatesAsBefore(t *testing.T) {
	res, _ := runNameAssign(t, []services.CUPSEntry{noCode("COLONOSCOPIA TOTAL")}, nil)
	assertNameDoubt(t, res, "COLONOSCOPIA TOTAL")
}

func TestValidateOCR_InterconsultaOnlySeesFirstVisitConsults(t *testing.T) {
	reader := &fakeCupsReader{choice: "890274"}
	cup := noCode("CONSULTA NEUROLOGIA ADULTOS")
	cup.IsInterconsulta = true
	res, _ := runNameAssign(t, []services.CUPSEntry{cup}, reader)
	for _, c := range reader.lastCandidates {
		if c.Code != "890264" && c.Code != "890274" {
			t.Errorf("una interconsulta solo ve consultas de primera vez: %+v", reader.lastCandidates)
		}
	}
	if got := validatedCodes(t, res); !slices.Equal(got, []string{"890274"}) {
		t.Errorf("CUPS = %v (estado %s)", got, res.NextState)
	}
}

// Transparencia: lo asignado por nombre muestra el nombre del catálogo y el de la orden.
func TestValidateOCR_ConfirmationShowsTheOrderName(t *testing.T) {
	res, _ := runNameAssign(t, []services.CUPSEntry{
		{Code: "883101", Name: "RNM CEREBRO", Quantity: 1},
		noCode("RM DE RODILLA"),
	}, nil)
	text := ""
	for _, m := range res.Messages {
		if b, ok := m.(*sm.ButtonMessage); ok {
			text = b.Text
		}
	}
	if !strings.Contains(text, "*RESONANCIA MAGNETICA DE RODILLA* (en tu orden: «RM DE RODILLA»)") {
		t.Errorf("el asignado muestra el nombre de la orden: %q", text)
	}
	if strings.Contains(text, "en tu orden: «RNM CEREBRO»") {
		t.Errorf("un CUPS con código se muestra como hoy: %q", text)
	}
}

// Guarda 4: un CUPS con código cuyo nombre leído CONTRADICE el del catálogo es duda; una abreviatura no.
func TestValidateOCR_CodedCupsWhoseNameContradictsIsADoubt(t *testing.T) {
	res, sink := runNameAssign(t, []services.CUPSEntry{
		{Code: "883232", Name: "RM SACROILIACAS CON CONTRASTE", Quantity: 1},
	}, nil)
	if res.NextState != sm.StateEscalateToAgent || res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonCupsPossibleMisread {
		t.Fatalf("contradicción → duda: %s / %q", res.NextState, res.UpdateCtx[sm.CtxEscalationReason])
	}
	if !strings.Contains(res.UpdateCtx["escalation_note"], "883232") || sink.FindStep("agendar", "cups_duda") == nil {
		t.Errorf("la nota y el evento de la duda: %v", res.UpdateCtx)
	}

	res, _ = runNameAssign(t, []services.CUPSEntry{
		{Code: "883101", Name: "RNM CEREBRAL", Quantity: 1},
		{Code: "883233", Name: "RM SACROILIACA C/C", Quantity: 1},
	}, nil)
	if res.NextState != sm.StateConfirmOCRResult {
		t.Errorf("una abreviatura no escala: %s / %q", res.NextState, res.UpdateCtx[sm.CtxEscalationReason])
	}
}

// Ronda 4 (R4-I2): un CUPS con código cuyo nombre menciona el contraste de una forma que no se entiende va
// al agente con su propia nota, aunque el catálogo de ese código no diga nada del contraste.
func TestValidateOCR_CodedCupsWithUnclearContrastIsADoubt(t *testing.T) {
	for _, name := range []string{"RM CEREBRO CONTRASTE N/A", "RM CEREBRO SIMPLE O CONTRASTADO", "RM CEREBRO C/X"} {
		res, sink := runNameAssign(t, []services.CUPSEntry{{Code: "883101", Name: name, Quantity: 1}}, nil)
		if res.NextState != sm.StateEscalateToAgent || res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonCupsPossibleMisread {
			t.Fatalf("%q: contraste dudoso → duda: %s / %q", name, res.NextState, res.UpdateCtx[sm.CtxEscalationReason])
		}
		note := res.UpdateCtx["escalation_note"]
		if !strings.Contains(note, "883101") || !strings.Contains(note, "contraste") {
			t.Errorf("%q: la nota dice que el contraste no se entendió: %q", name, note)
		}
		if ev := sink.FindStep("agendar", "cups_duda"); ev == nil || ev.Reason != "contraste_dudoso" {
			t.Errorf("%q: evento cups_duda con el motivo del contraste: %+v", name, ev)
		}
	}
	// El sin código con el contraste dudoso también es duda, con sus candidatos.
	res, _ := runNameAssign(t, []services.CUPSEntry{noCode("RNM CEREBRAL CONTRASTE N/A")}, &fakeCupsReader{choice: "883101"})
	assertNameDoubt(t, res, "RNM CEREBRAL CONTRASTE N/A")
	if !strings.Contains(res.UpdateCtx["escalation_note"], "883101") {
		t.Errorf("la nota trae los candidatos: %q", res.UpdateCtx["escalation_note"])
	}
}

// Ronda 4 (R4-I1): el lado en corto no deja a la EMG sin candidatos. «TAC TORAX» + «EMG MMII D» asigna las
// dos; nada queda «omitido» sin agente.
func TestValidateOCR_LimbStudyWithSideIsAssignedNotSkipped(t *testing.T) {
	cat := []domain.Procedure{
		{Code: "879301", Name: "TOMOGRAFIA AXIAL COMPUTADA DE TORAX", IsActive: true},
		{Code: "930860", Name: "ELECTROMIOGRAFÍIA EN CADA EXTREMIDAD (UNO O MAS MUSCULOS)", IsActive: true},
		{Code: "891509", Name: "NEUROCONDUCCION (CADA NERVIO)", IsActive: true},
	}
	for _, names := range [][]string{{"TAC TORAX", "EMG MMII D"}, {"TAC TORAX", "EMG MIEMBRO SUPERIOR DERECHO"}, {"TAC TORAX", "ELECTROMIOGRAFIA MMSS IZQ"}} {
		var cups []services.CUPSEntry
		for _, n := range names {
			cups = append(cups, noCode(n))
		}
		raw, _ := json.Marshal(cups)
		sess := testSess(sm.StateValidateOCR)
		sess.SetContext("ocr_cups_json", string(raw))
		calls := 0
		res, err := validateOCRHandler(catalogRepo(cat, &calls), &fakeCupsReader{choice: "930860"}, nil)(context.Background(), sess, textM(""))
		if err != nil {
			t.Fatal(err)
		}
		if res.NextState != sm.StateConfirmOCRResult {
			t.Fatalf("%v: %s / %q", names, res.NextState, res.UpdateCtx[sm.CtxEscalationReason])
		}
		if got := validatedCodes(t, res); len(got) != 2 {
			t.Errorf("%v: CUPS = %v, quiero los dos", names, got)
		}
		if res.UpdateCtx["ocr_skipped_count"] != "0" {
			t.Errorf("%v: omitidos = %q", names, res.UpdateCtx["ocr_skipped_count"])
		}
	}
}

// Un descartado sin código queda anotado aunque la orden escale por otro motivo (aquí, el tope B-10).
func TestValidateOCR_DiscardedNoCodeIsNotedWhenTheOrderEscalatesForAnotherReason(t *testing.T) {
	res, _ := runNameAssign(t, []services.CUPSEntry{
		{Code: "883511", Name: "RM RODILLA", Quantity: services.MaxCupsQuantity + 1},
		noCode("COLONOSCOPIA TOTAL"),
	}, nil)
	if res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonQuantityOutOfRange {
		t.Fatalf("escala por el tope: %q", res.UpdateCtx[sm.CtxEscalationReason])
	}
	if res.UpdateCtx[sm.CtxOCRUnreadNames] != "COLONOSCOPIA TOTAL" {
		t.Errorf("el agente ve el descartado: %q", res.UpdateCtx[sm.CtxOCRUnreadNames])
	}
}

// El nombre de la orden va en una línea y acotado.
func TestOCRSummary_OrderNameIsOneLine(t *testing.T) {
	cups := []services.CUPSEntry{{Code: "1", Name: "RM", OrderName: "RM DE\nRODILLA *DERECHA* " + strings.Repeat("X", 80), Quantity: 1}}
	msgs := ocrSummaryMessages("", cups, 0)
	bm, ok := msgs[0].(*sm.ButtonMessage)
	if len(msgs) != 1 || !ok {
		t.Fatalf("una lista corta va en un solo mensaje con botones: %+v", msgs)
	}
	if strings.Contains(bm.Text, "RODILLA *DERECHA*\n") || strings.Count(bm.Text, "\n") != 4 {
		t.Errorf("el nombre de la orden va en una línea: %q", bm.Text)
	}
	if !strings.Contains(bm.Text, "…»)") {
		t.Errorf("el nombre de la orden se acota con «…»: %q", bm.Text)
	}
}

// Tope de llamadas extra al modelo por orden: una orden con muchos procedimientos dudosos no pasa de
// maxExtraModelCallsPerOrder entre elecciones por nombre y segundas lecturas. Los que faltan van a un
// agente por el camino de duda de siempre, con su nota.
func TestValidateOCR_ExtraModelCallsAreCappedPerOrder(t *testing.T) {
	reader := &fakeCupsReader{code: "", choice: ""}
	var cups []services.CUPSEntry
	unknown := []string{"999991", "999992", "999993", "999994"}
	for _, code := range unknown {
		cups = append(cups, services.CUPSEntry{Code: code, Name: "RESONANCIA MAGNETICA DE RODILLA", Quantity: 1})
	}
	for range 4 {
		cups = append(cups, noCode("RNM CEREBRAL SIMPLE"))
	}
	res, _, _ := runValidateWith(t, nameAssignCatalog, cups, testOrderURL, reader)

	if got := reader.calls + reader.choiceCalls; got != maxExtraModelCallsPerOrder {
		t.Fatalf("llamadas extra al modelo = %d (lecturas %d, elecciones %d), tope %d",
			got, reader.calls, reader.choiceCalls, maxExtraModelCallsPerOrder)
	}
	if res.NextState != sm.StateEscalateToAgent {
		t.Fatalf("la orden va a un agente: %s", res.NextState)
	}
	note := res.UpdateCtx["escalation_note"]
	for _, code := range unknown {
		if !strings.Contains(note, code) {
			t.Errorf("la nota trae la duda de %s, también los que no alcanzaron llamada: %q", code, note)
		}
	}
	if n := strings.Count(note, "RNM CEREBRAL SIMPLE"); n != 4 {
		t.Errorf("la nota trae los 4 procedimientos sin código: %d", n)
	}
}

// Con el tope alcanzado, un código sin ningún procedimiento de nombre parecido se descarta como con la
// lectura (que no podía corregirlo ni dejarlo en duda): no es duda y no gasta llamada.
func TestValidateOCR_CapReachedWithoutCandidatesDiscards(t *testing.T) {
	reader := &fakeCupsReader{choice: ""}
	var cups []services.CUPSEntry
	for range maxExtraModelCallsPerOrder {
		cups = append(cups, noCode("RNM CEREBRAL SIMPLE"))
	}
	cups = append(cups, services.CUPSEntry{Code: "999999", Name: "COLONOSCOPIA TOTAL", Quantity: 1})
	res, _, _ := runValidateWith(t, nameAssignCatalog, cups, testOrderURL, reader)

	if reader.choiceCalls != maxExtraModelCallsPerOrder || reader.calls != 0 {
		t.Fatalf("elecciones=%d lecturas=%d", reader.choiceCalls, reader.calls)
	}
	// Puede figurar como código omitido (información para el asesor), nunca como duda de lectura.
	if strings.Contains(res.UpdateCtx["escalation_note"], "el OCR leyó 999999") {
		t.Errorf("sin candidatos no es duda: %q", res.UpdateCtx["escalation_note"])
	}
}

// Un nombre de otra hoja parecido solo por prefijo al de la hoja 1 (unilateral o bilateral) es duda: va
// al agente como posible mala lectura, sin asignarle código aunque el catálogo lo tenga igual.
func TestValidateOCR_ReadDoubtGoesToAgentWithoutAssignment(t *testing.T) {
	reader := &fakeCupsReader{}
	cups := []services.CUPSEntry{
		{Code: "890274", Name: "CONSULTA DE PRIMERA VEZ POR ESPECIALISTA EN NEUROLOGIA", Quantity: 1},
		{Name: "RESONANCIA MAGNETICA DE CEREBRO", Quantity: 1, ReadDoubtWith: "RESONANCIA MAGNETICA DE CEREBROS"},
	}
	res, _, _ := runValidate(t, cups, "", reader)

	if res.NextState != sm.StateEscalateToAgent ||
		res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonCupsPossibleMisread {
		t.Fatalf("debe escalar como posible mala lectura: %s %v", res.NextState, res.UpdateCtx)
	}
	note := res.UpdateCtx["escalation_note"]
	if !strings.Contains(note, "«RESONANCIA MAGNETICA DE CEREBRO»") || !strings.Contains(note, "«RESONANCIA MAGNETICA DE CEREBROS»") {
		t.Fatalf("la nota nombra las dos lecturas: %q", note)
	}
	if res.UpdateCtx[sm.CtxOCRUnreadNames] != "RESONANCIA MAGNETICA DE CEREBRO" {
		t.Fatalf("queda como procedimiento sin código en el resumen: %q", res.UpdateCtx[sm.CtxOCRUnreadNames])
	}
	if reader.choiceCalls != 0 {
		t.Fatalf("no se gasta el modelo: %d llamadas", reader.choiceCalls)
	}
}

// Una interconsulta que dice control o seguimiento no es una primera vez: ve todo el catálogo. Si dice las dos
// cosas, es duda.
func TestValidateOCR_InterconsultaOfFollowUpSeesTheWholeCatalog(t *testing.T) {
	interconsulta := func(name string) []services.CUPSEntry {
		cup := noCode(name)
		cup.IsInterconsulta = true
		return []services.CUPSEntry{cup}
	}
	for name, want := range map[string]string{
		"CONSULTA DE CONTROL POR NEUROLOGÍA": "890374",
		"NEUROLOGIA CONTROL":                 "890374",
		"Seguimiento por neurología":         "890374",
		"NEUROLOGIA":                         "890274",
		"CONSULTA PRIMERA VEZ NEUROLOGIA":    "890274",
	} {
		res, _ := runNameAssign(t, interconsulta(name), nil)
		if res.NextState != sm.StateConfirmOCRResult {
			t.Errorf("%q: estado %s, nota %q", name, res.NextState, res.UpdateCtx["escalation_note"])
		} else if got := validatedCodes(t, res); !slices.Equal(got, []string{want}) {
			t.Errorf("%q: CUPS = %v, quería %s", name, got, want)
		}
	}

	const both = "CONSULTA PRIMERA VEZ O CONTROL NEUROLOGIA"
	res, _ := runNameAssign(t, interconsulta(both), &fakeCupsReader{choice: "890374"})
	assertNameDoubt(t, res, both)
	for _, code := range []string{"890274", "890374"} {
		if note := res.UpdateCtx["escalation_note"]; !strings.Contains(note, code) {
			t.Errorf("la nota debe traer %s: %q", code, note)
		}
	}
}

// «Valoración y seguimiento» suele ser una primera remisión: no se sabe cuál de las dos es.
func TestValidateOCR_InterconsultaOfAssessmentAndFollowUpIsADoubt(t *testing.T) {
	for _, name := range []string{
		"VALORACION Y SEGUIMIENTO POR NEUROLOGIA", "Valoración y control por neurología", "VALORAR Y CONTROL NEUROLOGIA",
	} {
		cup := noCode(name)
		cup.IsInterconsulta = true
		reader := &fakeCupsReader{choice: "890374"}
		res, _ := runNameAssign(t, []services.CUPSEntry{cup}, reader)
		assertNameDoubt(t, res, name)
		for _, code := range []string{"890274", "890374"} {
			if note := res.UpdateCtx["escalation_note"]; !strings.Contains(note, code) {
				t.Errorf("%q: la nota debe traer %s: %q", name, code, note)
			}
		}
	}
}

// Un «código» de menos de seis cifras que no está en el catálogo es una mala lectura: el procedimiento va por su nombre.
func TestValidateOCR_ShortCodeIsReadAsNoCode(t *testing.T) {
	coded := func(code, name string) []services.CUPSEntry {
		return []services.CUPSEntry{{Code: code, Name: name, Quantity: 1}}
	}
	for _, code := range []string{"87910", "1609", "87910-2", "88.31.0"} {
		res, _ := runNameAssign(t, coded(code, "RM DE RODILLA"), nil)
		if res.NextState != sm.StateConfirmOCRResult {
			t.Errorf("%s: estado %s, nota %q", code, res.NextState, res.UpdateCtx["escalation_note"])
		} else if got := validatedCodes(t, res); !slices.Equal(got, []string{"883511"}) {
			t.Errorf("%s: CUPS = %v", code, got)
		}
	}

	// Sin asignación segura, el asesor ve el nombre, los candidatos y el código leído.
	const doubtful = "RM ARTICULACION SACROILIACA CONTRASTE?"
	res, _ := runNameAssign(t, coded("1609", doubtful), nil)
	assertNameDoubt(t, res, doubtful)
	if note := res.UpdateCtx["escalation_note"]; !strings.Contains(note, "1609 ("+omittedShort+")") {
		t.Errorf("la nota debe traer el código leído: %q", note)
	}
	res, _ = runNameAssign(t, coded("87910", "COLONOSCOPIA TOTAL"), nil)
	if res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonOCRNoCode ||
		!strings.Contains(res.UpdateCtx[sm.CtxOCRUnreadNames], "COLONOSCOPIA TOTAL") {
		t.Errorf("sin candidatos: %q, nombres %q", res.UpdateCtx[sm.CtxEscalationReason], res.UpdateCtx[sm.CtxOCRUnreadNames])
	}

	// Seis cifras, o sin nombre que buscar: como siempre.
	for _, cups := range [][]services.CUPSEntry{coded("170606", "RM DE RODILLA"), coded("87910", "")} {
		res, _ := runNameAssign(t, cups, nil)
		note := res.UpdateCtx["escalation_note"]
		if res.NextState != sm.StateEscalateToAgent || !strings.Contains(note, cups[0].Code+" ("+omittedUnknown+")") && !strings.Contains(note, "POSIBLE MALA LECTURA") {
			t.Errorf("%s: %s / %q", cups[0].Code, res.NextState, note)
		}
	}
}

// Los códigos cortos del catálogo son reales, activos o no; y si el catálogo no contesta no se sabe si lo son.
func TestValidateOCR_RealShortCodesAreKept(t *testing.T) {
	catalog := seedCatalog(t)
	short := 0
	for _, p := range catalog {
		if len(p.Code) >= 6 {
			continue
		}
		short++
		if p.IsActive {
			t.Errorf("%s: la semilla trae inactivos los códigos cortos", p.Code)
		}
		if got := omittedNote(t, catalog, services.CUPSEntry{Code: p.Code, Name: p.Name}); !strings.Contains(got, p.Code+" (código inactivo en el catálogo") &&
			!strings.Contains(got, p.Code+" ("+firmNote) {
			t.Errorf("%s: %q", p.Code, got)
		}
	}
	if short < 7 {
		t.Errorf("solo %d códigos cortos en la semilla", short)
	}

	calls := 0
	repo := catalogRepo(catalog, &calls)
	repo.findByCodeFn = func(context.Context, string) (*domain.Procedure, error) { return nil, errors.New("caída") }
	if got := validateNote(t, repo, services.CUPSEntry{Code: "29102", Name: "Neuroconduccion (cada nervio)"}); !strings.Contains(got, "29102") {
		t.Errorf("sin catálogo: %q", got)
	}
}
