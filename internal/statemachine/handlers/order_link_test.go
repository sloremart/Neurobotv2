package handlers

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// ORDEN COMO ENLACE: el bot no abre enlaces; dice cómo adjuntar el archivo, sin cambiar los reintentos.

const orderLink = "https://ejemplo.com/s/orden-secreta"

func particularSession() *session.Session {
	sess := testSess(sm.StateAskMedicalOrder)
	sess.SetContext("entity_category", "PARTICULAR")
	sess.SetContext("_prompted_has_order", "1")
	return sess
}

// assertNoLinkLeak: ni los eventos ni el contexto guardan el enlace.
func assertNoLinkLeak(t *testing.T, res *sm.StateResult) {
	t.Helper()
	raw, err := json.Marshal([]interface{}{res.Events, res.UpdateCtx})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "orden-secreta") {
		t.Errorf("el enlace quedó guardado: %s", raw)
	}
}

func TestOrderLink_ExplainsHowToAttach(t *testing.T) {
	steps := map[string]struct {
		handler sm.StateHandler
		sess    func() *session.Session
	}{
		"ASK":    {askMedicalOrderHandler(nil, nil, nil, nil), particularSession},
		"UPLOAD": {uploadMedicalOrderHandler(nil, nil, nil), func() *session.Session { return testSess(sm.StateUploadMedicalOrder) }},
		"EMG":    {uploadEmgOrderHandler(nil, nil, nil), func() *session.Session { return testSess(sm.StateUploadEmgOrder) }},
	}
	run := func(h sm.StateHandler, sess *session.Session, msg bird.InboundMessage) *sm.StateResult {
		res, err := h(context.Background(), sess, msg)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	for name, s := range steps {
		linkSess, textSess := s.sess(), s.sess()
		for turn := 1; turn <= 3; turn++ {
			link, plain := run(s.handler, linkSess, textM("mi orden "+orderLink)), run(s.handler, textSess, textM("ya la envié"))
			if link.NextState != plain.NextState || linkSess.RetryCount != textSess.RetryCount || len(link.Events) != len(plain.Events) {
				t.Fatalf("%s turno %d: cambia el flujo: %s/%d y %s/%d", name, turn, link.NextState, linkSess.RetryCount, plain.NextState, textSess.RetryCount)
			}
			assertNoLinkLeak(t, link)
			got := messagesText(link)
			if link.NextState == sm.StateEscalateToAgent {
				if got != messagesText(plain) {
					t.Errorf("%s: el último intento no cambia: %q", name, got)
				}
				break
			}
			for _, want := range []string{"No puedo abrir enlaces", "PDF", "foto", "en este mismo chat"} {
				if !strings.Contains(got, want) {
					t.Errorf("%s: falta %q en %q", name, want, got)
				}
			}
			if strings.Contains(messagesText(plain), "enlaces") {
				t.Errorf("%s: un texto sin enlace sigue como siempre", name)
			}
		}
	}
}

func TestOrderLink_AskStepKeepsQuestionAndButtons(t *testing.T) {
	res, err := askMedicalOrderHandler(nil, nil, nil, nil)(context.Background(), particularSession(), textM(orderLink))
	if err != nil {
		t.Fatal(err)
	}
	b, ok := res.Messages[0].(*sm.ButtonMessage)
	if !ok || len(res.Messages) != 1 || len(b.Buttons) != 2 || !strings.Contains(b.Text, "¿Cuentas con una *orden médica*") {
		t.Fatalf("la pregunta y sus botones siguen: %+v", res.Messages)
	}
}

// Un archivo con un enlace en el pie de foto sigue siendo un archivo.
func TestOrderLink_CaptionDoesNotCount(t *testing.T) {
	msg := imageMsg("")
	msg.Text = orderLink
	for _, h := range []sm.StateHandler{uploadMedicalOrderHandler(nil, nil, nil), uploadEmgOrderHandler(nil, nil, nil)} {
		res, err := h(context.Background(), testSess(sm.StateUploadMedicalOrder), msg)
		if err != nil {
			t.Fatal(err)
		}
		if got := messagesText(res); strings.Contains(got, "enlaces") || !strings.Contains(got, "No pudimos obtener el archivo") {
			t.Errorf("pie de foto: %q", got)
		}
	}
}
