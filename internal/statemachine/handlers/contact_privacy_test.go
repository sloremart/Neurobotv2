package handlers

import (
	"context"
	"strings"
	"testing"

	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// P-1 (pruebas del flujo completo, decisión del dueño 2026-11-30): quien escriba el documento de
// otra persona no debe ver su celular ni su correo completos. Se muestran parcialmente ocultos; el
// paciente igual reconoce si son suyos. Vale para el primer mensaje y para su reintento.
func TestContactInfo_ShownMasked(t *testing.T) {
	m := sm.NewMachine()
	m.Register(sm.StateShowContactInfo, showContactInfoHandler())
	m.Register(sm.StateConfirmContactInfo, confirmContactInfoHandler(nil))
	sess := testSess(sm.StateShowContactInfo)
	sess.Context["patient_phone"] = "3103343616"
	sess.Context["patient_email"] = "juan.perez@email.com"

	first, err := m.Process(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	sess.CurrentState = first.NextState
	retry, err := m.Process(context.Background(), sess, textM("no entiendo"))
	if err != nil {
		t.Fatal(err)
	}
	for name, res := range map[string]*sm.StateResult{"primer mensaje": first, "reintento": retry} {
		text := strings.Join(patientReads(res.Messages), "\n")
		if strings.Contains(text, "334 3616") || strings.Contains(text, "3103343616") || strings.Contains(text, "juan.perez@") {
			t.Errorf("%s: muestra el dato completo: %s", name, text)
		}
		if !strings.Contains(text, "+57 310 *** 3616") || !strings.Contains(text, "ju***@email.com") {
			t.Errorf("%s: debe mostrar «+57 310 *** 3616» y «ju***@email.com»: %s", name, text)
		}
	}
}
