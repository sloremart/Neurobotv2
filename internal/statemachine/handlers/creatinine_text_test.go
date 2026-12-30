package handlers

import (
	"context"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

func TestCreatinineFromText(t *testing.T) {
	for text, want := range map[string]float64{
		"0.96 mg/dL": 0.96, "1 mg/dl": 1,
		"Creatividad 0.83":                        0.83, // id 376, 24-dic
		"creatinina: 0,83 mg/dL":                  0.83,
		"Creatinina en sangre 1.1mg/dl":           1.1,
		"Mi resultado es 0.7":                     0.7,
		"Creatinina sérica .......... 0.96 mg/dL": 0.96,
		"Es 0.96.":     0.96,
		"creatinina 1": 1, "me dio 1.2": 1.2,
	} {
		if got, ok := creatinineFromText(text); !ok || got != want {
			t.Errorf("%q = %v, %v; quería %v", text, got, ok, want)
		}
	}
	// Con otra palabra, otro número u otra unidad no se sabe si es la creatinina: se vuelve a preguntar.
	for _, text := range []string{
		"", "abc", "No", "creatinina", "0", "31", "-0.9", "creatinina -0.9", "creatinina 83 umol/L", "creatinina 73.4 umol/L",
		"creatinina 0.83 o 0.93", "0.83 1.2", "creatinina 0.83 tomada el 05/12/2026", "05/12/2026",
		"peso 1.70", "tengo 45 años", "no es 0.83", "tasa de filtración 0.9", "creatinina en orina 1.2",
		"depuración de creatinina 1.2", "creatinina 0.8.3", "creatinina 1,000.5", "creatinina 0.5-1.2", "creatinina < 0.5",
		"el examen es de 15", "El examen es el 28", "Examen el 1", "examen es el 5.12", "creatinina el 5.12", "resultado 1", "creatinuria 1.2",
	} {
		if got, ok := creatinineFromText(text); ok {
			t.Errorf("%q se leyó como %v", text, got)
		}
	}
}

func TestSaysNoCreatinine(t *testing.T) {
	for _, text := range []string{"No", "no.", "No tengo", "no lo tengo", "No la tengo todavía", "Aún no", "todavia no", "No me lo he hecho", "no tengo ese examen", "Sin resultado", "ninguno"} {
		if !saysNoCreatinine(text) {
			t.Errorf("%q: no se reconoció", text)
		}
	}
	for _, text := range []string{"", "0.96", "no 0.96", "no entiendo", "no sé", "no entiendo el resultado", "si lo tengo", "No tengo dudas", "no tengo cómo leerlo"} {
		if saysNoCreatinine(text) {
			t.Errorf("%q se tomó como que no lo tiene", text)
		}
	}
}

func creatinineTurn(t *testing.T, sess *session.Session, msg bird.InboundMessage) *sm.StateResult {
	t.Helper()
	res, err := gfrCreatinineHandler()(context.Background(), sess, msg)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// El número escrito con más texto se acepta y el paciente ve lo que se entendió; el número solo sigue igual.
func TestGfrCreatinine_ShowsWhatItUnderstood(t *testing.T) {
	res := creatinineTurn(t, testSess(sm.StateGfrCreatinine), textM("Creatividad 0.83"))
	if res.NextState != sm.StateGfrExamDate || res.UpdateCtx["gfr_creatinine"] != "0.83" || !strings.HasPrefix(resultText(res), "Creatinina: *0.83 mg/dL*.") {
		t.Errorf("resultado = %+v", res)
	}
	res = creatinineTurn(t, testSess(sm.StateGfrCreatinine), textM("0.96"))
	if resultText(res) != examDateQuestion+"\n" {
		t.Errorf("mensaje = %q", resultText(res))
	}
}

// «No» no es un valor mal escrito: se dice qué hacer sin gastar intento, y solo una vez. Nunca sigue sin el dato.
func TestGfrCreatinine_WithoutResultHasAnExit(t *testing.T) {
	sess := testSess(sm.StateGfrCreatinine)
	res := creatinineTurn(t, sess, textM("No"))
	if res.NextState != sm.StateGfrCreatinine || sess.RetryCount != 0 {
		t.Fatalf("next = %s, intentos = %d", res.NextState, sess.RetryCount)
	}
	buttons, ok := res.Messages[0].(*sm.ButtonMessage)
	if !ok || buttons.Text != creatinineMissingText || len(buttons.Buttons) != 1 || buttons.Buttons[0].Payload != "menu" {
		t.Fatalf("mensaje = %+v", res.Messages[0])
	}
	if _, saved := res.UpdateCtx["gfr_creatinine"]; saved {
		t.Error("guardó una creatinina que el paciente no dio")
	}

	sess.SetContext(ctxCreatinineHelpShown, res.UpdateCtx[ctxCreatinineHelpShown])
	res = creatinineTurn(t, sess, textM("No"))
	if res.NextState != sm.StateGfrCreatinine || sess.RetryCount != 1 {
		t.Errorf("segundo «No»: next = %s, intentos = %d", res.NextState, sess.RetryCount)
	}
	if res = creatinineTurn(t, sess, textM("0.9")); res.NextState != sm.StateGfrExamDate {
		t.Errorf("con el número: next = %s", res.NextState)
	}
}

// Los interceptores no miran los botones: el paso atiende el suyo.
func TestGfrCreatinine_MenuButton(t *testing.T) {
	res := creatinineTurn(t, testSess(sm.StateGfrCreatinine), postbackM("menu"))
	// Como «menú»: sin borrar todo quedaban la orden y la recuperación IA de este paso.
	if res.NextState != sm.StateCheckBusinessHours || !hasClear(res, "__all__") {
		t.Errorf("next = %s, borra %v", res.NextState, res.ClearCtx)
	}
}

// La letra O por un cero vale solo donde no puede ser otra cosa: el cero de antes del decimal o los decimales.
func TestCreatinineFromText_LetterOAsZero(t *testing.T) {
	for text, want := range map[string]float64{
		"O .97": 0.97, "o.97": 0.97, "O,9": 0.9, "0.9O": 0.9, "0,9o": 0.9, "1,O": 1, "1.O5": 1.05, "O.9O": 0.9, "1.OO": 1,
		"creatinina O .97": 0.97, "Creatinina: O.97 mg/dL": 0.97, "me dio 1.O": 1, "0.9O mg/dl": 0.9, "O.97.": 0.97,
	} {
		if got, ok := creatinineFromText(text); !ok || got != want {
			t.Errorf("%q = %v, %v; quería %v", text, got, ok, want)
		}
	}
	for _, text := range []string{
		"o", "O", "no", "1 o 2", "0.9 o 1.2", "0.9 o .97", "0.9o1.2", "0.9o1", "1o.9", "1o2", "0o9", "1O", "1O.5", "O9", "OO.9", "O.O",
		"o . 97", "O. 97", ".O", "no .97", "-O.9", "<O.9", "O.97 umol/L", "O.97 1.2", "0.9O o 1.O", "peso 1.7O", "creatinina en orina O.9",
		"examen es el O.12", "O9/12/2026", "O.9.7", "0.96 mg/dl o .97",
	} {
		if got, ok := creatinineFromText(text); ok {
			t.Errorf("%q se leyó como %v", text, got)
		}
	}
}

// Quien escribió la letra O ve el número que se entendió.
func TestGfrCreatinine_LetterOShowsWhatItUnderstood(t *testing.T) {
	res := creatinineTurn(t, testSess(sm.StateGfrCreatinine), textM("O .97"))
	if res.NextState != sm.StateGfrExamDate || res.UpdateCtx["gfr_creatinine"] != "0.97" || !strings.HasPrefix(resultText(res), "Creatinina: *0.97 mg/dL*.") {
		t.Errorf("resultado = %+v", res)
	}
}
