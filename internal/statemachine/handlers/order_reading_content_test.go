package handlers

import (
	"context"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/services"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Dos fotos con procedimientos distintos no son «el mismo resultado» aunque caigan en la misma categoría (mejora
// 115): otra foto sí puede servir. El orden, las mayúsculas, las tildes y los espacios no cambian lo leído.
func TestOrderReading_CountsSameContent(t *testing.T) {
	one := services.CUPSEntry{Code: "999999", Name: "Otra cosa crónica", Quantity: 1}
	two := services.CUPSEntry{Code: "999998", Name: "UNA MAS", Quantity: 1}
	sess := testSess(sm.StateValidateOCR)
	validateReading(t, sess, one)
	validateReading(t, sess, two)
	wantReading(t, sess, sm.OrderNotHandled, 1)
	if last, _ := sm.LastOrderReading(sess); last.AnotherPhotoIsUseless() {
		t.Error("con dos lecturas distintas otra foto sí puede servir")
	}
	validateReading(t, sess, one, two)
	wantReading(t, sess, sm.OrderNotHandled, 1)
	validateReading(t, sess, two, services.CUPSEntry{Code: " 999999", Name: "OTRA  COSA CRONICA ", Quantity: 1})
	wantReading(t, sess, sm.OrderNotHandled, 2)
	if last, _ := sm.LastOrderReading(sess); !last.AnotherPhotoIsUseless() {
		t.Error("dos lecturas iguales: otra foto daría lo mismo")
	}
	// Lo guardado no lleva nada de la orden en claro.
	if raw := sess.GetContext(sm.CtxOrderReading); strings.Contains(raw, "99999") || strings.Contains(strings.ToUpper(raw), "COSA") {
		t.Errorf("la lectura guardada lleva datos de la orden: %s", raw)
	}
}

// Lo mismo cuando el paciente rechaza lo leído: solo suma si rechazó lo mismo.
func TestOrderReading_RejectedOtherContent(t *testing.T) {
	sess := testSess(sm.StateConfirmOCRResult)
	for _, c := range []services.CUPSEntry{
		{Code: "883230", Name: "RESONANCIA NUCLEAR MAGNETICA DE COLUMNA LUMBOSACRA SIMPLE", Quantity: 1},
		{Code: "883231", Name: "RESONANCIA MAGNETICA DE COLUMNA LUMBAR CON CONTRASTE", Quantity: 1},
	} {
		validateReading(t, sess, c)
		res, err := confirmOCRResultHandler(nil, nil, nil)(context.Background(), sess, emgPostback("ocr_incorrect"))
		if err != nil {
			t.Fatal(err)
		}
		persist(sess, res)
		wantReading(t, sess, sm.OrderRejected, 1)
	}
}

// Lo guardado por la versión anterior (sin huella) se sigue leyendo, pero no se sabe qué decía la orden: la siguiente
// lectura con contenido empieza de nuevo. Las que no tienen contenido cuentan por su resultado, como siempre.
func TestOrderReading_StoredWithoutPrint(t *testing.T) {
	sess := testSess(sm.StateValidateOCR)
	sess.SetContext(sm.CtxOrderReading, `{"r":"no_agendable","n":2}`)
	if last, ok := sm.LastOrderReading(sess); !ok || !last.AnotherPhotoIsUseless() {
		t.Fatalf("la lectura vieja se sigue leyendo: %+v", last)
	}
	validateReading(t, sess, services.CUPSEntry{Code: "999999", Name: "OTRA COSA", Quantity: 1})
	wantReading(t, sess, sm.OrderNotHandled, 1)

	sess = testSess(sm.StateUploadMedicalOrder)
	sess.SetContext(sm.CtxOrderReading, `{"r":"sin_procedimientos","n":1}`)
	persist(sess, capFailedOrderReads(sess, sm.NewResult(sm.StateUploadMedicalOrder).
		WithContext(sm.CtxOCRFailureCause, sm.OCRFailureNoProcedures)))
	wantReading(t, sess, sm.OrderNoProcedures, 2)
}
