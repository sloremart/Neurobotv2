package handlers

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/testutil"
)

// Recorridos de la mejora 118 con la máquina de estados completa: solo la escalación es de mentira (la sesión queda
// esperando a quien la devuelva, asistente o asesor).

type emgJourney struct {
	t    *testing.T
	m    *sm.Machine
	sess *session.Session
	url  string
}

func newEmgJourney(t *testing.T, readings ...string) *emgJourney {
	t.Helper()
	var calls int32
	srv := scriptedOCRServer(t, &calls, readings...)
	files := newMockFileServer()
	t.Cleanup(files.Close)
	n := 0
	repo := catalogRepo(emgCatalog, &n)
	m := sm.NewMachine()
	RegisterMedicalOrderHandlers(m, services.NewOCRServiceForTest(srv.URL), repo, nil, nil, nil, nil, nil)
	RegisterMedicalValidationHandlers(m, nil, services.NewAppointmentService(&testutil.MockAppointmentRepo{}, &config.Config{}), repo, nil)
	m.Register(sm.StateEscalateToAgent, func(context.Context, *session.Session, bird.InboundMessage) (*sm.StateResult, error) {
		return sm.NewResult(sm.StateEscalated), nil
	})
	return &emgJourney{t: t, m: m, sess: testSess(sm.StateUploadMedicalOrder), url: files.URL + "/orden.jpg"}
}

func (j *emgJourney) send(want string, msg bird.InboundMessage) *sm.StateResult {
	j.t.Helper()
	res := processMsg(j.t, j.m, j.sess, msg)
	persist(j.sess, res)
	if j.sess.CurrentState != want {
		j.t.Fatalf("paso = %s, quiero %s", j.sess.CurrentState, want)
	}
	return res
}

// photo envía la foto que toque en el paso en curso.
func (j *emgJourney) photo(want string) { j.t.Helper(); j.send(want, imageMsg(j.url)) }

// untilEmgOrder manda la primera orden (neuroconducción y onda F) y dice que tiene la de EMG.
func (j *emgJourney) untilEmgOrder() {
	j.t.Helper()
	j.photo(sm.StateConfirmOCRResult)
	j.send(sm.StateAskEmgOrder, emgPostback("ocr_correct"))
	j.send(sm.StateUploadEmgOrder, emgPostback("emg_order_yes"))
}

// giveBack devuelve el caso con esa salida del menú, como lo hace el worker: borra lo que la opción manda olvidar y
// retoma en su paso.
func (j *emgJourney) giveBack(value string) {
	j.t.Helper()
	for _, o := range sm.ReturnOptionsFor(j.sess, sm.StateValidateOCR) {
		if o.Value == value {
			for _, k := range o.Clear {
				delete(j.sess.Context, k)
			}
			j.sess.CurrentState = o.Target
			return
		}
	}
	j.t.Fatalf("el menú no ofrece %s", value)
}

// booked confirma lo leído y devuelve los códigos que van a la cita, con repetidos si los hay.
func (j *emgJourney) booked() []string {
	j.t.Helper()
	res := processMsg(j.t, j.m, j.sess, emgPostback("ocr_correct"))
	persist(j.sess, res)
	if s := j.sess.CurrentState; s == sm.StateAskEmgOrder || s == sm.StateEscalated {
		j.t.Fatalf("la orden no sigue a agendarse: %s", s)
	}
	var codes []string
	for _, part := range strings.Split(j.sess.GetContext("procedures_json"), `"cups_code":"`)[1:] {
		code, _, _ := strings.Cut(part, `"`)
		codes = append(codes, code)
	}
	slices.Sort(codes)
	return codes
}

var (
	emgFirstReading = `{"choices":[{"message":{"content":"{\"success\":true,\"cups\":[` +
		`{\"cups_code\":\"891509\",\"cups_name\":\"NEUROCONDUCCION\",\"quantity\":4},` +
		`{\"cups_code\":\"891514\",\"cups_name\":\"ONDA F\",\"quantity\":2}]}"}}]}`
	emgFullReading = `{"choices":[{"message":{"content":"{\"success\":true,\"cups\":[` +
		`{\"cups_code\":\"930860\",\"cups_name\":\"ELECTROMIOGRAFIA EN CADA EXTREMIDAD\",\"quantity\":1},` +
		`{\"cups_code\":\"891514\",\"cups_name\":\"ONDA F\",\"quantity\":2}]}"}}]}`
	emgMRIReading      = ocrCupsResponse("883230", "RM COLUMNA LUMBOSACRA SIMPLE")
	emgMRIDoubtReading = ocrCupsResponse("", "RM COLUMNA LUMBOSACRA DX: LUMBALGIA")
)

// La EMG queda en duda y el paciente manda una resonancia: se agenda sola, elija lo que elija quien devuelve el caso.
func TestEmgJourney_OtherOrderAfterDoubt(t *testing.T) {
	for _, option := range []string{"pedir_orden_emg", "pedir_orden"} {
		t.Run(option, func(t *testing.T) {
			j := newEmgJourney(t, emgFirstReading, emgDoubtReading, emgMRIReading)
			j.untilEmgOrder()
			j.photo(sm.StateEscalated)
			j.giveBack(option)
			j.photo(sm.StateConfirmOCRResult)
			for _, k := range emgDepKeys {
				if v := j.sess.GetContext(k); v != "" {
					t.Errorf("%s sigue guardada: %s", k, v)
				}
			}
			if got := j.booked(); !slices.Equal(got, []string{"883230"}) {
				t.Errorf("se agenda %v, quiero solo la resonancia", got)
			}
			if got := j.sess.GetContext("cups_code"); got != "883230" {
				t.Errorf("cups_code = %s", got)
			}
		})
	}
}

// La foto buena de la EMG se agenda con lo de la primera orden, y lo que traen las dos sale una vez.
func TestEmgJourney_GoodEmgAfterDoubt(t *testing.T) {
	j := newEmgJourney(t, emgFirstReading, emgDoubtReading, emgFullReading)
	j.untilEmgOrder()
	j.photo(sm.StateEscalated)
	j.giveBack("pedir_orden_emg")
	j.photo(sm.StateConfirmOCRResult)
	if strings.Contains(j.sess.GetContext("ocr_cups_json"), "first_order") {
		t.Errorf("la marca de la primera orden no sale de la validación: %s", j.sess.GetContext("ocr_cups_json"))
	}
	if got := j.booked(); !slices.Equal(got, []string{"891509", "891514", "930860"}) {
		t.Errorf("se agenda %v", got)
	}
}

// Con la primera foto de la EMG, sin duda previa, también sale una vez lo repetido.
func TestEmgJourney_FirstEmgPhoto(t *testing.T) {
	j := newEmgJourney(t, emgFirstReading, emgFullReading)
	j.untilEmgOrder()
	j.photo(sm.StateConfirmOCRResult)
	if got := j.booked(); !slices.Equal(got, []string{"891509", "891514", "930860"}) {
		t.Errorf("se agenda %v", got)
	}
}

// Sin duda previa la foto de otra orden se une, como siempre: el bot vuelve a preguntar por la de EMG.
func TestEmgJourney_OtherOrderWithoutDoubt(t *testing.T) {
	j := newEmgJourney(t, emgFirstReading, emgMRIReading)
	j.untilEmgOrder()
	j.photo(sm.StateConfirmOCRResult)
	j.send(sm.StateAskEmgOrder, emgPostback("ocr_correct"))
	if raw := j.sess.GetContext("ocr_cups_json"); !strings.Contains(raw, "891514") || !strings.Contains(raw, "883230") {
		t.Errorf("la orden debía seguir unida: %s", raw)
	}
}

// Lo guardado se conserva mientras no haya una foto que se lea bien: ilegible, en duda o de otra orden en duda.
func TestEmgJourney_KeepsFirstOrderUntilReadable(t *testing.T) {
	j := newEmgJourney(t, emgFirstReading, emgDoubtReading, `{"choices":[{"message":{"content":"{\"success\":false,\"error\":\"no_legible\",\"cups\":[]}"}}]}`,
		emgMRIDoubtReading, emgDoubtReading, emgFullReading)
	j.untilEmgOrder()
	j.photo(sm.StateEscalated)
	j.giveBack("pedir_orden_emg")
	j.photo(sm.StateUploadEmgOrder) // ilegible
	for range 2 {                   // la resonancia en duda y otra vez la EMG en duda
		j.photo(sm.StateEscalated)
		j.giveBack("pedir_orden_emg")
	}
	j.photo(sm.StateConfirmOCRResult)
	if got := j.booked(); !slices.Equal(got, []string{"891509", "891514", "930860"}) {
		t.Errorf("se agenda %v", got)
	}
}

// Una orden de EMG nueva empieza sin la duda de la anterior.
func TestEmgJourney_NewEmgOrderForgetsDoubt(t *testing.T) {
	j := newEmgJourney(t, emgFirstReading, emgMRIReading)
	j.photo(sm.StateConfirmOCRResult)
	j.send(sm.StateAskEmgOrder, emgPostback("ocr_correct"))
	j.sess.SetContext(ctxEmgOrderDoubted, "1")
	j.send(sm.StateUploadEmgOrder, emgPostback("emg_order_yes"))
	if v := j.sess.GetContext(ctxEmgOrderDoubted); v != "" {
		t.Errorf("la duda de otra orden sigue: %s", v)
	}
}

// Una resonancia con un renglón propio en duda sigue sin lo de la EMG: el pendiente se le avisa como en toda orden.
func TestEmgJourney_OtherOrderWithPendingLine(t *testing.T) {
	partial := `{"choices":[{"message":{"content":"{\"success\":true,\"cups\":[` +
		`{\"cups_code\":\"883230\",\"cups_name\":\"RM COLUMNA LUMBOSACRA SIMPLE\",\"quantity\":1},` +
		`{\"cups_code\":\"\",\"cups_name\":\"RX RODILLA DX: ARTROSIS\",\"quantity\":1}]}"}}]}`
	j := newEmgJourney(t, emgFirstReading, emgDoubtReading, partial)
	j.untilEmgOrder()
	// Lo que no se leyó de la primera orden tampoco pasa a la otra.
	j.sess.SetContext(ctxEmgDepUnread, "EXAMEN DE LA PRIMERA")
	j.sess.SetContext(ctxOCRPendingLines, `[{"nombre":"PENDIENTE DE LA PRIMERA"}]`)
	j.photo(sm.StateEscalated)
	j.giveBack("pedir_orden_emg")
	j.photo(sm.StateConfirmOCRResult)
	left := j.sess.GetContext(sm.CtxOCRUnreadNames) + j.sess.GetContext(ctxOCRPendingLines)
	if strings.Contains(left, "PRIMERA") || !strings.Contains(left, "RODILLA") {
		t.Errorf("pendientes = %s, quiero solo los de esta orden", left)
	}
	if got := j.booked(); !slices.Equal(got, []string{"883230"}) {
		t.Errorf("se agenda %v", got)
	}
}

// Con lo de la primera orden guardado el menú ofrece las dos fotos, primero la de EMG; sin nada guardado, solo «la
// orden».
func TestValidateOCRMenu_BothPhotoOptions(t *testing.T) {
	returnMenuMachine()
	photoOptions := func(sess *session.Session) (values []string, last sm.ReturnOption) {
		for _, o := range sm.ReturnOptionsFor(sess, sm.StateValidateOCR) {
			if strings.HasPrefix(o.Value, "pedir_orden") {
				values, last = append(values, o.Value), o
			}
		}
		return values, last
	}
	sess := testSess(sm.StateValidateOCR)
	if got, _ := photoOptions(sess); !slices.Equal(got, []string{"pedir_orden"}) {
		t.Errorf("sin EMG en curso: %v", got)
	}
	sess.SetContext(ctxEmgDepCups, emgFirstOrder)
	got, other := photoOptions(sess)
	if !slices.Equal(got, []string{"pedir_orden_emg", "pedir_orden"}) {
		t.Fatalf("con la EMG en duda: %v", got)
	}
	if other.Target != sm.StateUploadMedicalOrder || !other.NoInput || !slices.Equal(other.Clear, emgDepKeys) {
		t.Errorf("otra orden = %+v", other)
	}
	if !strings.Contains(other.Label, "OTRA orden") {
		t.Errorf("el rótulo no dice que es otra orden: %q", other.Label)
	}
}
