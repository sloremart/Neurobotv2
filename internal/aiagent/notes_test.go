package aiagent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/llm/llmtest"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// El paciente dice «ya la envié» en el paso de subir la orden (caso 225): el modelo sabe que llegó, que
// se leyó y con qué resultado, sin códigos.
func TestEnter_LastOrderReadingReachesTheModel(t *testing.T) {
	enter := func(reason, step, reading string) string {
		fake := &llmtest.Fake{Responses: []llm.Response{{Text: "ok"}}}
		a, _, _ := newTestAgent(fake)
		sess := &session.Session{ID: "s", PhoneNumber: "nectar:42"}
		sess.SetContext(sm.CtxOrderReading, reading)
		if _, err := a.Enter(context.Background(), sess, sm.AIAgentEntry{Reason: reason, Step: step}, textMsg("se envió bien")); err != nil {
			t.Fatal(err)
		}
		return fake.Requests[0].Messages[0].Text
	}
	got := enter("max_reintentos", sm.StateUploadMedicalOrder, `{"r":"no_agendable","n":2}`)
	if !strings.Contains(got, "ya llegó y el bot la leyó 2 veces seguidas con el mismo resultado: no trae ningún procedimiento") {
		t.Errorf("falta la última lectura:\n%s", got)
	}
	if got = enter("cups_no_validos", "VALIDATE_OCR", `{"r":"solo_diagnostico","n":1}`); !strings.Contains(got, "la leyó una vez: trae solo códigos que no son de procedimientos") {
		t.Errorf("primera lectura:\n%s", got)
	}
	// Tras otra lectura distinta no se dice que se leyó una sola vez.
	if got = enter("cups_no_validos", "VALIDATE_OCR", `{"r":"solo_diagnostico","n":1,"h":"aa","d":true}`); strings.Contains(got, "una vez:") ||
		!strings.Contains(got, "lo de esta última lectura fue distinto de lo anterior: trae solo códigos") {
		t.Errorf("lectura distinta de la anterior:\n%s", got)
	}
	if got = enter("max_reintentos", "ASK_DOCUMENT", `{"r":"no_agendable","n":2}`); strings.Contains(got, "Última lectura") {
		t.Error("en un paso ajeno a la orden la lectura no viene al caso")
	}
}

// El archivo que trajo al asistente es el que el bot acaba de leer (caso 277): no es una foto nueva y el
// modelo no debe devolverlo a pedir la misma.
func TestEnter_FileJustReadIsNotNew(t *testing.T) {
	fake := &llmtest.Fake{Responses: []llm.Response{{Text: "ok"}, {Text: "ok"}}}
	a, _, _ := newTestAgent(fake)
	sess := &session.Session{ID: "s", PhoneNumber: "nectar:42"}
	doc := bird.InboundMessage{ID: "m", Phone: "nectar:42", MessageType: "document", DocumentURL: "https://example.test/orden.pdf"}
	r, err := a.Enter(context.Background(), sess, sm.AIAgentEntry{Reason: "ocr_sin_codigo", Step: "VALIDATE_OCR"}, doc)
	if err != nil {
		t.Fatal(err)
	}
	if got := fake.Requests[0].Messages[0].Text; !strings.Contains(got, "[el paciente envió un documento] (el bot ya lo leyó)") {
		t.Fatalf("el documento ya leído debe ir marcado:\n%s", got)
	}
	for k, v := range r.UpdateCtx {
		sess.SetContext(k, v)
	}
	sess.CurrentState = sm.StateAIAgent
	if _, err := a.Turn(context.Background(), sess, doc); err != nil {
		t.Fatal(err)
	}
	if got := fake.Requests[1].Messages[0].Text; strings.Count(got, "[el paciente envió un documento]") != 2 || strings.Count(got, "ya lo leyó") != 1 {
		t.Fatalf("uno enviado durante la conversación sí es nuevo:\n%s", got)
	}
}

// Con dos lecturas iguales no se pide otra foto, y la regla de la línea genérica manda sobre la del
// documento nuevo.
func TestInstructions_NoMorePhotosAfterSameReading(t *testing.T) {
	for _, c := range [][2]string{
		{"ocr_sin_codigo", "VALIDATE_OCR"},
		{"cups_no_validos", "VALIDATE_OCR"},
		{"max_reintentos", sm.StateUploadMedicalOrder},
		{"paciente_pidio_asesor", sm.StateUploadMedicalOrder},
	} {
		got := instructions(c[0], c[1])
		for _, want := range []string{
			"Última lectura de la orden", "no le digas que falta enviarla", "ya van dos veces o más, no le pidas otra foto", "«otra foto daría lo mismo»",
			"Si no se pudo leer, o si el código pudo leerse mal, pídele una foto más clara y completa, o el PDF", "manda un archivo nuevo o dice que tiene otra orden, devuélvelo una vez",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("%v: falta %q", c, want)
			}
		}
	}
	if strings.Contains(instructions("max_reintentos", "ASK_DOCUMENT"), "Última lectura de la orden") {
		t.Error("la regla es de la orden")
	}
	if !strings.Contains(instructions("ocr_sin_codigo", "VALIDATE_OCR"), "Esto manda aunque el último mensaje sea el archivo que el bot ya leyó") {
		t.Error("la línea genérica manda sobre la foto nueva")
	}
	if why := guardReply("Ya leímos tu orden dos veces y otra foto daría lo mismo. ¿Quieres que pase tu caso al equipo?", nil); why != "" {
		t.Errorf("la frase pedida debe pasar el guard: %s", why)
	}
}

// Aplicarse un medicamento va por la opción de medicamentos (casos 264 y 266: se le pedía la orden, que
// volvía a salir sin procedimientos válidos).
func TestInstructions_MedicationGoesToItsOption(t *testing.T) {
	for _, c := range stabilityCases {
		got := instructions(c[0], c[1])
		for _, want := range []string{"no le pidas la orden ni otra foto", "opción de medicamentos", "elija «Aplicar medicamentos»", "no lo mandes de nuevo: pásalo a una persona"} {
			if !strings.Contains(got, want) {
				t.Errorf("%v: falta %q", c, want)
			}
		}
	}
	if strings.Contains(instructions("paciente_pidio_asesor", sm.StateOutOfHoursMenu), "Aplicar medicamentos") {
		t.Error("fuera de horario ese menú no trae medicamentos")
	}
	if why := guardReply("Eso va por la opción de medicamentos. Te dejo en el menú principal para que elijas «Aplicar medicamentos».", nil); why != "" {
		t.Errorf("la frase debe pasar el guard: %s", why)
	}
}

// Quien ya pasó por medicamentos y no está en el listado (caso 278) no vuelve: el modelo lo sabe.
func TestSessionNotes_MedicationAlreadyTried(t *testing.T) {
	sess := &session.Session{}
	if got := sessionNotes(sess, "ocr_sin_codigo", "VALIDATE_OCR", time.Now()); got != "" {
		t.Fatalf("sin nada que contar, sin notas: %q", got)
	}
	for result, want := range map[string]string{
		sm.MedicationNotListed: "no está en el listado", sm.MedicationNotAuthorized: "no tiene autorización vigente",
		sm.MedicationNotCovered: "su entidad no tiene ese servicio aquí",
	} {
		sess.SetContext(sm.CtxMedicationResult, result)
		if got := sessionNotes(sess, "ocr_sin_codigo", "VALIDATE_OCR", time.Now()); !strings.Contains(got, "ya pasó por la opción de medicamentos") || !strings.Contains(got, want) {
			t.Errorf("%s: %q", result, got)
		}
	}
}

// Quien esperó a un asesor que no llegó: el asistente lo sabe en cada turno, con lo que esperó y la nota del caso.
func TestSessionNotes_UnattendedWait(t *testing.T) {
	note := func(reason string, w sm.UnattendedWait) string {
		sess := &session.Session{ID: "s", PhoneNumber: "nectar:42"}
		sess.SetContext(sm.CtxAIAgentUnattended, w.Encode())
		return sessionNotes(sess, reason, "ASK_DOCUMENT", time.Now())
	}
	for _, c := range []struct {
		w    sm.UnattendedWait
		want string
	}{
		{sm.UnattendedWait{Minutes: 47}, "esperó unos 47 minutos a un asesor y ninguno alcanzó a atenderlo."},
		{sm.UnattendedWait{Minutes: 150}, "esperó unas 3 horas a un asesor"},
		{sm.UnattendedWait{Minutes: 60}, "esperó cerca de una hora a un asesor"},
		{sm.UnattendedWait{}, "esperó a un asesor y ninguno alcanzó a atenderlo."},
	} {
		if got := note("max_reintentos", c.w); !strings.Contains(got, "Espera sin respuesta: el paciente "+c.want) {
			t.Errorf("%+v: %q", c.w, got)
		}
	}
	w := sm.UnattendedWait{Minutes: 47, Note: "no se puede «tramitar»\npor aquí"}
	if got := note("max_reintentos", w); !strings.Contains(got, `Lo que se le dejó al asesor: «no se puede "tramitar" / por aquí».`) {
		t.Errorf("falta la nota del caso: %q", got)
	}
	// En los motivos de la orden la nota ya va aparte.
	if got := note("cups_no_validos", w); strings.Contains(got, "Lo que se le dejó") {
		t.Errorf("nota repetida: %q", got)
	}
	if got := sessionNotes(&session.Session{ID: "s"}, "max_reintentos", "ASK_DOCUMENT", time.Now()); got != "" {
		t.Errorf("sin espera no hay nota: %q", got)
	}
}

func TestInstructions_UnattendedWait(t *testing.T) {
	got := instructions("max_reintentos", "ASK_DOCUMENT")
	if !strings.Contains(got, "«Espera sin respuesta»: ") {
		t.Error("falta la regla de la espera sin respuesta")
	}
}

// El asistente se llama Samuel: «estoy segura» no.
func TestInstructions_SpeaksOfItselfInMasculine(t *testing.T) {
	if got := instructions("max_reintentos", "ASK_DOCUMENT"); !strings.Contains(got, "«estoy seguro», nunca «segura»") {
		t.Error("falta la regla del género al hablar de sí mismo")
	}
}
