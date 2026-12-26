package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Una orden de muchos renglones no cabía en 1.200 tokens y el JSON llegaba cortado (id 297, 23-dic).
func TestOrderReading_HasRoomForLongOrders(t *testing.T) {
	rec, svc := newRecordingOpenAI(t, `{"cups": []}`)
	if _, err := svc.AnalyzeImage(context.Background(), "https://example.com/orden.jpg"); err != nil {
		t.Fatal(err)
	}
	if got := rec.bodies[0]["max_tokens"]; got != float64(orderReadMaxTokens) || orderReadMaxTokens < 3000 {
		t.Errorf("max_tokens de la lectura = %v (orderReadMaxTokens = %d)", got, orderReadMaxTokens)
	}
}

// Las respuestas de una sola línea conservan su tope.
func TestShortReadings_KeepTheirLimit(t *testing.T) {
	rec, svc := newRecordingOpenAI(t, `{"cups": null, "confianza": "baja"}`)
	if _, err := svc.ChooseCupsByName(context.Background(), "RX TORAX", []CupsCandidate{{Code: "871121", Name: "RX DE TORAX"}}); err != nil {
		t.Fatal(err)
	}
	if got := rec.bodies[0]["max_tokens"]; got != float64(shortReadMaxTokens) {
		t.Errorf("max_tokens de la elección = %v, quería %d", got, shortReadMaxTokens)
	}
}

// Cortada por el tope: falla con causa propia y nunca da por buena una parte de la orden.
func TestOrderReading_TruncatedHasItsOwnCause(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"length","message":{"content":"{\"cups\":[{\"cups_code\":\"871121\""}}]}`))
	}))
	defer srv.Close()

	res, err := NewOCRServiceForTest(srv.URL).AnalyzeImage(context.Background(), "https://example.com/orden.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if res.Success || len(res.Cups) != 0 || res.Error != OCRErrorTruncated {
		t.Errorf("resultado = %+v, quería fallo con causa %q", res, OCRErrorTruncated)
	}
}

// Si la lectura conjunta de un PDF llega cortada no se cae a la primera hoja: traería una parte de la
// orden que parecería completa.
func TestAnalyzePages_TruncatedJointReadDoesNotFallBackToFirstPage(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"length","message":{"content":"{\"cups\":["}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"cups\":[{\"cups_code\":\"871121\",\"cups_name\":\"RX DE TORAX\",\"quantity\":1}]}"}}]}`))
	}))
	defer srv.Close()

	res, err := NewOCRServiceForTest(srv.URL).analyzePages(context.Background(), []string{"data:hoja1", "data:hoja2"})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || res.Success || res.Error != OCRErrorTruncated {
		t.Errorf("llamadas = %d, resultado = %+v; quería 1 llamada y causa %q", calls, res, OCRErrorTruncated)
	}
}
