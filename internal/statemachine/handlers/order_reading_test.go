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

func TestOrderReading_UnreadableAndRejected(t *testing.T) {
	var calls int32
	ocrSrv := scriptedOCRServer(t, &calls, "error")
	fileSrv := newMockFileServer()
	defer fileSrv.Close()
	upload := uploadMedicalOrderHandler(services.NewOCRServiceForTest(ocrSrv.URL), nil, nil)
	sess := testSess(sm.StateUploadMedicalOrder)
	for i := 1; i <= 3; i++ {
		res, err := upload(context.Background(), sess, imageMsg(fileSrv.URL+"/orden.jpg"))
		if err != nil {
			t.Fatal(err)
		}
		persist(sess, res)
		wantReading(t, sess, sm.OrderUnreadable, i)
	}

	sess = testSess(sm.StateConfirmOCRResult)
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
