package handlers

import (
	"context"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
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

// Cada dato del renglón cuenta por sí solo; repetir un renglón no cambia lo leído.
func TestOrderReading_WhatChangesTheContent(t *testing.T) {
	base := services.CUPSEntry{Code: "999999", Name: "OTRA COSA", Quantity: 1}
	for name, tc := range map[string]struct {
		next  []services.CUPSEntry
		times int
	}{
		"solo el código":       {[]services.CUPSEntry{{Code: "999998", Name: "OTRA COSA", Quantity: 1}}, 1},
		"solo el nombre":       {[]services.CUPSEntry{{Code: "999999", Name: "OTRA", Quantity: 1}}, 1},
		"solo la cantidad":     {[]services.CUPSEntry{{Code: "999999", Name: "OTRA COSA", Quantity: 2}}, 1},
		"solo la otra hoja":    {[]services.CUPSEntry{{Code: "999999", Name: "OTRA COSA", Quantity: 1, ReadDoubtWith: "OTRAS COSAS"}}, 1},
		"sin cantidad es una":  {[]services.CUPSEntry{{Code: "999999", Name: "OTRA COSA"}}, 2},
		"el renglón, repetido": {[]services.CUPSEntry{base, base}, 2},
		"exactamente lo mismo": {[]services.CUPSEntry{base}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			sess := testSess(sm.StateValidateOCR)
			validateReading(t, sess, base)
			validateReading(t, sess, tc.next...)
			wantReading(t, sess, sm.OrderNotHandled, tc.times)
		})
	}
}

// «No, corregir» compara también los renglones pendientes que se le mostraron.
func TestOrderReading_RejectedCountsPendingLines(t *testing.T) {
	const cups = `[{"cups_code":"883230","cups_name":"RESONANCIA","quantity":1}]`
	sess := testSess(sm.StateConfirmOCRResult)
	reject := func(pending string, times int) {
		t.Helper()
		sess.CurrentState = sm.StateConfirmOCRResult
		sess.SetContext("ocr_cups_json", cups)
		sess.SetContext(ctxOCRPendingLines, pending)
		res, err := confirmOCRResultHandler(nil, nil, nil)(context.Background(), sess, emgPostback("ocr_incorrect"))
		if err != nil {
			t.Fatal(err)
		}
		persist(sess, res)
		wantReading(t, sess, sm.OrderRejected, times)
	}
	reject(`[{"nombre":"RX RODILLA"}]`, 1)
	reject(`[{"nombre":"RX RODILLA"}]`, 2)
	reject(`[{"nombre":"RX TOBILLO"}]`, 1)
	reject("", 1)
}

// La sesión recuerda que la última lectura fue distinta de la anterior, sin afirmarlo de lo guardado sin huella.
func TestOrderReading_DiffersFromPrevious(t *testing.T) {
	differs := func(sess *session.Session) bool {
		last, _ := sm.LastOrderReading(sess)
		return last.Differs
	}
	one := services.CUPSEntry{Code: "999999", Name: "OTRA COSA", Quantity: 1}
	two := services.CUPSEntry{Code: "999998", Name: "UNA MAS", Quantity: 1}
	sess := testSess(sm.StateValidateOCR)
	validateReading(t, sess, one)
	if differs(sess) {
		t.Error("la primera no es distinta de nada")
	}
	validateReading(t, sess, two)
	if !differs(sess) {
		t.Error("la segunda fue distinta")
	}
	validateReading(t, sess, two)
	if differs(sess) {
		t.Error("la tercera fue igual a la segunda")
	}
	sess = testSess(sm.StateValidateOCR)
	sess.SetContext(sm.CtxOrderReading, `{"r":"no_agendable","n":1}`)
	validateReading(t, sess, one)
	if differs(sess) {
		t.Error("de lo guardado sin huella no se sabe qué decía")
	}
}
