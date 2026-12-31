package handlers

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

func wantReading(t *testing.T, sess *session.Session, result sm.OrderReadingResult, times int) {
	t.Helper()
	got, _ := sm.LastOrderReading(sess)
	if got.Result != result || got.Times != times {
		t.Fatalf("última lectura = %+v, quiero %s ×%d", got, result, times)
	}
}

// validateReading corre VALIDATE_OCR sobre la sesión con esa lectura, como el turno real.
func validateReading(t *testing.T, sess *session.Session, cups ...services.CUPSEntry) {
	t.Helper()
	raw, _ := json.Marshal(cups)
	sess.SetContext("ocr_cups_json", string(raw))
	sess.SetContext(ctxOrderFileRead, "1") // la deja quien lee el archivo
	calls := 0
	repo := catalogRepo(dxCatalog, &calls)
	repo.subjectTypeFn = func(context.Context, string) (int, error) { return 4, nil }
	res, err := validateOCRHandler(repo, nil, nil)(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	persist(sess, res)
}

// El asistente necesita saber que la orden se leyó y qué pasó: cada lectura que no sirvió queda con su
// resultado y cuántas seguidas van; una que sirve lo borra. La salida de la escalación lo conserva.
func TestOrderReading_CountsSameResult(t *testing.T) {
	sess := testSess(sm.StateValidateOCR)
	unknown := services.CUPSEntry{Code: "999999", Name: "OTRA COSA", Quantity: 1}
	validateReading(t, sess, unknown)
	wantReading(t, sess, sm.OrderNotHandled, 1)
	persist(sess, escalationDiverted(sm.StateValidateOCR, sm.EscalationReasonNoValidCups, sm.NewResult(sm.StateMainMenu)))
	validateReading(t, sess, unknown)
	wantReading(t, sess, sm.OrderNotHandled, 2)
	validateReading(t, sess, services.CUPSEntry{Code: "M518", Name: "TRASTORNO DE LOS DISCOS", Quantity: 1})
	wantReading(t, sess, sm.OrderOnlyDiagnosis, 1)
	validateReading(t, sess, services.CUPSEntry{Code: "883230", Name: "RESONANCIA NUCLEAR MAGNETICA DE COLUMNA LUMBOSACRA SIMPLE", Quantity: 1})
	if sess.CurrentState != sm.StateConfirmOCRResult || sess.GetContext(sm.CtxOrderReading) != "" {
		t.Fatalf("una lectura que sirve borra la anterior: %s %q", sess.CurrentState, sess.GetContext(sm.CtxOrderReading))
	}
}

// Un fallo nuestro (error del servicio, tiempo agotado) no dice nada de la orden: no cuenta como lectura.
func TestOrderReading_FailedReads(t *testing.T) {
	failed := func(cause string) *sm.StateResult {
		return sm.NewResult(sm.StateUploadMedicalOrder).WithContext(sm.CtxOCRFailureCause, cause)
	}
	sess := testSess(sm.StateUploadMedicalOrder)
	persist(sess, capFailedOrderReads(sess, failed("ocr_error")))
	persist(sess, capFailedOrderReads(sess, failed("ocr_timeout")))
	wantReading(t, sess, "", 0)
	persist(sess, capFailedOrderReads(sess, failed("imagen_borrosa"))) // la 3.ª escala y también la anota
	wantReading(t, sess, sm.OrderUnreadable, 1)

	sess = testSess(sm.StateUploadMedicalOrder)
	persist(sess, capFailedOrderReads(sess, failed("imagen_borrosa")))
	persist(sess, capFailedOrderReads(sess, failed("formato_no_soportado")))
	wantReading(t, sess, sm.OrderUnreadable, 2)
	persist(sess, capFailedOrderReads(sess, failed(sm.OCRFailureNoProcedures)))
	wantReading(t, sess, sm.OrderNoProcedures, 1)
}

// La foto marca que hubo lectura; validar otra vez sin archivo (CUPS de un asesor, retorno) no suma.
func TestOrderReading_OnlyCountsFiles(t *testing.T) {
	var calls int32
	ocrSrv := scriptedOCRServer(t, &calls, ocrCupsResponse("999999", "OTRA COSA"))
	fileSrv := newMockFileServer()
	defer fileSrv.Close()
	sess := testSess(sm.StateUploadMedicalOrder)
	res, err := uploadMedicalOrderHandler(services.NewOCRServiceForTest(ocrSrv.URL), nil, nil)(context.Background(), sess, imageMsg(fileSrv.URL+"/orden.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	persist(sess, res)
	repoCalls := 0
	for range 2 {
		res, err = validateOCRHandler(catalogRepo(dxCatalog, &repoCalls), nil, nil)(context.Background(), sess, textM(""))
		if err != nil {
			t.Fatal(err)
		}
		persist(sess, res)
		wantReading(t, sess, sm.OrderNotHandled, 1)
	}
}

// «Sí, correcto» cierra la orden: lo que pasó con ella no pasa a la siguiente (los dos caminos).
func TestOrderReading_ClearedWhenConfirmed(t *testing.T) {
	for name, cups := range map[string]string{
		"orden normal":                 `[{"cups_code":"883141","cups_name":"RM","quantity":1}]`,
		"solo dependientes de una EMG": `[{"cups_code":"891509","cups_name":"NEUROCONDUCCION","quantity":4}]`,
	} {
		sess := testSess(sm.StateConfirmOCRResult)
		sess.SetContext("ocr_cups_json", cups)
		sess.SetContext(sm.CtxOrderReading, `{"r":"rechazada","n":1}`)
		res, err := confirmOCRResultHandler(activeCatalogRepo(), nil, nil)(context.Background(), sess, postbackM("ocr_correct"))
		if err != nil {
			t.Fatal(err)
		}
		if !hasClear(res, sm.CtxOrderReading) {
			t.Errorf("%s: %s no borra la última lectura", name, res.NextState)
		}
	}
}

// Al terminar la sesión no queda nada de lo que recordaba el asistente.
func TestTerminated_ClearsAIAgentMemory(t *testing.T) {
	res, err := terminatedHandler()(context.Background(), testSess(sm.StateTerminated), textM(""))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range session.AIAgentMemoryKeys {
		if !hasClear(res, k) {
			t.Errorf("falta borrar %s", k)
		}
	}
}

// Agendar es otra orden, y otro documento es otra persona: lo recordado no se le puede contar.
func TestAIAgentMemory_NotCarriedToAnotherOrderOrPatient(t *testing.T) {
	if !hasClear(startAgendarFlow(sm.NewResult(sm.StateAskClientType)), sm.CtxOrderReading) {
		t.Error("empezar a agendar borra la última lectura")
	}
	clearsAll := func(r *sm.StateResult) bool {
		for _, k := range session.AIAgentMemoryKeys {
			if !hasClear(r, k) {
				return false
			}
		}
		return true
	}
	doc := func(prev, next string) *sm.StateResult {
		sess := testSess(sm.StateAskDocument)
		if prev != "" {
			sess.SetContext("patient_doc", prev)
		}
		r, err := askDocumentHandler()(context.Background(), sess, textM(next))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if !clearsAll(doc("1111", "2222")) {
		t.Error("otro documento borra la memoria")
	}
	if clearsAll(doc("1111", "1111")) || clearsAll(doc("", "1111")) {
		t.Error("el mismo documento, o el primero, la conserva")
	}
	sess := testSess(sm.StateAskDocumentType)
	sess.SetContext("patient_doc", "1111111111")
	if r, err := askDocumentTypeHandler()(context.Background(), sess, textM("2222222222")); err != nil || !clearsAll(r) {
		t.Errorf("el número escrito en el tipo también: %v", err)
	}
	sess = testSess(sm.StateConfirmIdentity)
	if r, err := confirmIdentityHandler()(context.Background(), sess, postbackM("identity_no")); err != nil || !clearsAll(r) {
		t.Errorf("«No soy yo» borra la memoria: %v", err)
	}
}

func TestOrderReading_Rejected(t *testing.T) {
	sess := testSess(sm.StateConfirmOCRResult)
	good := services.CUPSEntry{Code: "883230", Name: "RESONANCIA NUCLEAR MAGNETICA DE COLUMNA LUMBOSACRA SIMPLE", Quantity: 1}
	for i := 1; i <= 2; i++ {
		validateReading(t, sess, good)
		res, err := confirmOCRResultHandler(nil, nil, nil)(context.Background(), sess, emgPostback("ocr_incorrect"))
		if err != nil {
			t.Fatal(err)
		}
		persist(sess, res)
		wantReading(t, sess, sm.OrderRejected, i)
	}
}

// Un código que no está en el catálogo pero es uno que sí con dos cifras vecinas trocadas pudo leerse mal: otra foto
// sirve (sesiones 2d60475c y 15751b5a, 26-dic), hasta la tercera lectura igual. Con otro código ajeno al lado, no; ni
// con una sola cifra distinta: así se parecen demasiados exámenes que Neuro no hace.
func TestOrderReading_LikelyMisreadCode(t *testing.T) {
	near := services.CUPSEntry{Code: "883203", Name: "OTRA COSA", Quantity: 1} // 883230 con dos cifras trocadas
	sess := testSess(sm.StateValidateOCR)
	validateReading(t, sess, near)
	validateReading(t, sess, near)
	wantReading(t, sess, sm.OrderCodeMisread, 2)
	if last, _ := sm.LastOrderReading(sess); last.AnotherPhotoIsUseless() {
		t.Fatal("si el código pudo leerse mal, otra foto sí sirve")
	}
	validateReading(t, sess, near)
	if last, _ := sm.LastOrderReading(sess); !last.AnotherPhotoIsUseless() {
		t.Fatal("a la tercera lectura igual no se piden más fotos")
	}
	validateReading(t, sess, services.CUPSEntry{Code: "883239", Name: "OTRA COSA", Quantity: 1})
	wantReading(t, sess, sm.OrderNotHandled, 1)
	validateReading(t, sess, near, services.CUPSEntry{Code: "999999", Name: "UNA MAS", Quantity: 1})
	wantReading(t, sess, sm.OrderNotHandled, 1) // otra lectura, con otro contenido
}
