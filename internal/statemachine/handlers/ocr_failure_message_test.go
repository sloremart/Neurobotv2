package handlers

import (
	"context"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// El mensaje de fallo del OCR debe ser ACCIONABLE según la causa (§5e.2): borrosa → "buena luz/enfoque";
// tabla no detectada → "fotografía los códigos/CUPS"; formato → "JPG o PDF"; y un genérico con consejos.
func TestOCRFailureMessage_PerType(t *testing.T) {
	cases := []struct {
		reason string
		must   string // substring esperado (en minúsculas)
	}{
		{"imagen_borrosa", "borrosa"},
		{"no_table_detected", "códigos"},
		{"formato_no_soportado", "pdf"},
		{"", "consejo"},                 // genérico con consejos
		{"algo_desconocido", "consejo"}, // causa no mapeada → genérico
	}
	for _, c := range cases {
		got := strings.ToLower(ocrFailureMessage(c.reason))
		if !strings.Contains(got, c.must) {
			t.Errorf("ocrFailureMessage(%q) = %q; esperaba que contuviera %q", c.reason, got, c.must)
		}
	}
	// El genérico y los específicos deben diferir (no todos el mismo texto).
	if ocrFailureMessage("imagen_borrosa") == ocrFailureMessage("") {
		t.Error("el mensaje de borrosa no debe ser igual al genérico")
	}
}

func TestOCRFailureMessage_SuggestsPDFOrFullTable(t *testing.T) {
	timeout := ocrFailureMessage("ocr_timeout")
	want := "La lectura de tu orden tardó demasiado ⏳. Si la tienes en *PDF*, envíala así; si es foto, que se vea *toda la tabla de procedimientos* con buena luz.\n\n¿Qué deseas hacer?"
	if timeout != want {
		t.Errorf("ocr_timeout = %q", timeout)
	}
	wantDefault := "No pudimos leer los procedimientos de tu orden.\n\nConsejo: si la tienes en *PDF*, envíala así; si es foto, con *buena luz*, *enfocada* y con la *tabla de códigos* completa.\n\n¿Qué deseas hacer?"
	for _, r := range []string{"", "ocr_error", "otra"} {
		if got := ocrFailureMessage(r); got != wantDefault {
			t.Errorf("ocrFailureMessage(%q) = %q", r, got)
		}
	}
}

func failedReadResult(sess *session.Session) *sm.StateResult {
	return sm.NewResult(sess.CurrentState).
		WithButtons(ocrFailureMessage(""), sm.Button{Text: "x", Payload: "x"}).
		WithContext(sm.CtxOCRFailureCause, sm.OCRFailureNoProcedures)
}

func TestCapFailedOrderReads_WarnsOnSecondFailureOnly(t *testing.T) {
	const warning = "\n\n⚠️ Si en el próximo intento tampoco logramos leerla, te comunicaremos con un asesor."
	text := func(res *sm.StateResult) string { return res.Messages[0].(*sm.ButtonMessage).Text }

	sess := testSess(sm.StateUploadMedicalOrder)
	first := capFailedOrderReads(sess, failedReadResult(sess))
	if strings.Contains(text(first), "asesor") {
		t.Error("la 1.ª lectura fallida no debe avisar")
	}

	sess.SetContext(sm.CtxOCRFailedReads, "1")
	second := capFailedOrderReads(sess, failedReadResult(sess))
	// El aviso va antes de «¿Qué deseas hacer?»: el mensaje termina en la pregunta.
	wantSecond := strings.TrimSuffix(ocrFailureMessage(""), "\n\n¿Qué deseas hacer?") + warning + "\n\n¿Qué deseas hacer?"
	if text(second) != wantSecond {
		t.Errorf("la 2.ª debe llevar el aviso antes de la pregunta:\n got %q\nwant %q", text(second), wantSecond)
	}
	if second.NextState != sm.StateUploadMedicalOrder || len(second.Messages[0].(*sm.ButtonMessage).Buttons) != 1 {
		t.Error("el aviso no debe cambiar el estado ni los botones")
	}

	sess.SetContext(sm.CtxOCRFailedReads, "2")
	third := capFailedOrderReads(sess, failedReadResult(sess))
	if third.NextState != sm.StateEscalateToAgent {
		t.Errorf("la 3.ª sigue escalando, got %s", third.NextState)
	}
}

func TestWithWarningBeforeQuestion(t *testing.T) {
	const w = "\n\nAVISO"
	if got := withWarningBeforeQuestion("A.\n\n¿Qué deseas hacer?", w); got != "A.\n\nAVISO\n\n¿Qué deseas hacer?" {
		t.Errorf("con pregunta: %q", got)
	}
	if got := withWarningBeforeQuestion("Sin pregunta.", w); got != "Sin pregunta.\n\nAVISO" {
		t.Errorf("sin pregunta: %q", got)
	}
	if got := withWarningBeforeQuestion("¿Una sola línea?", w); got != "¿Una sola línea?\n\nAVISO" {
		t.Errorf("pregunta sin párrafo previo: %q", got)
	}
}

func TestConfirmOCRResult_IncorrectEmitsCounts(t *testing.T) {
	sess := testSess(sm.StateConfirmOCRResult)
	sess.SetContext("ocr_cups_json", `[{"cups_code":"1","cups_name":"A"},{"cups_code":"2","cups_name":"B"}]`)
	sess.SetContext("ocr_skipped_count", "3")
	sess.SetContext(ctxCupsCorrections, `[{"used":"1"}]`)
	sess.SetContext(ctxCupsNameAssignments, `[{"used":"2"},{"used":"3"}]`)
	sess.SetContext(ctxOCRSource, "pdf_text")
	res, err := confirmOCRResultHandler(&mockProcedureRepo{}, nil, nil)(context.Background(), sess, postbackM("ocr_incorrect"))
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]interface{}
	for _, e := range res.Events {
		if e.Type == "ocr_rejected" {
			data = e.Data
		}
	}
	want := map[string]interface{}{"cups_count": 2, "skipped_count": 3, "corrected_count": 1, "name_assigned_count": 2, "source": "pdf_text"}
	for k, v := range want {
		if data[k] != v {
			t.Errorf("%s = %v, want %v", k, data[k], v)
		}
	}
	sess2 := testSess(sm.StateConfirmOCRResult)
	res2, _ := confirmOCRResultHandler(&mockProcedureRepo{}, nil, nil)(context.Background(), sess2, postbackM("ocr_incorrect"))
	for _, e := range res2.Events {
		if e.Type == "ocr_rejected" && e.Data["source"] != "vision" {
			t.Errorf("source por defecto = %v", e.Data["source"])
		}
	}
}
