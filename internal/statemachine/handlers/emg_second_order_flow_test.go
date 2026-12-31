package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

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
	last *sm.StateResult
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
	ocr := services.NewOCRServiceForTest(srv.URL)
	m.AddInterceptor(PhotoAppendInterceptor(ocr))
	RegisterMedicalOrderHandlers(m, ocr, repo, nil, nil, nil, nil, nil)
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
	j.last = res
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

// toldFirstOrderLeft dice si «¿Es correcto?» avisa de que la primera orden no queda agendada, en un solo envío.
func (j *emgJourney) toldFirstOrderLeft() bool {
	j.t.Helper()
	if len(j.last.Messages) != 1 {
		j.t.Fatalf("mensajes = %d, quiero uno", len(j.last.Messages))
	}
	bm, ok := j.last.Messages[0].(*sm.ButtonMessage)
	if !ok || utf8.RuneCountInString(bm.Text) > maxButtonBodyRunes {
		j.t.Fatalf("mensaje = %+v", j.last.Messages[0])
	}
	return strings.Contains(bm.Text, firstOrderLeftNotice)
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
			// Solo se avisa a quien no eligió mandar otra orden: la foto que esperaba el bot era la de EMG.
			if told := j.toldFirstOrderLeft(); told != (option == "pedir_orden_emg") {
				t.Errorf("aviso de la primera orden = %v", told)
			}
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

// ordersReading es una lectura con esos renglones (código, nombre y cantidad).
func ordersReading(t *testing.T, cups ...services.CUPSEntry) string {
	t.Helper()
	content, err := json.Marshal(map[string]any{"success": true, "cups": cups})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": string(content)}}}})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// Dos renglones parecidos de órdenes distintas son dos estudios: quedan los dos, tras una duda o con la primera foto.
func TestEmgJourney_SimilarLinesStay(t *testing.T) {
	nc := services.CUPSEntry{Code: "891509", Name: "NEUROCONDUCCION", Quantity: 4}
	emg := services.CUPSEntry{Code: "930860", Name: "ELECTROMIOGRAFIA EN CADA EXTREMIDAD", Quantity: 1}
	for name, tc := range map[string]struct {
		first, photo services.CUPSEntry
		units        int // las de los dos renglones
	}{
		"superiores e inferiores": {
			services.CUPSEntry{Code: "891514", Name: "ONDA F MIEMBROS SUPERIORES", Quantity: 2},
			services.CUPSEntry{Code: "891514", Name: "ONDA F MIEMBROS INFERIORES", Quantity: 2},
			4,
		},
		"izquierda y derecha": {
			services.CUPSEntry{Code: "873420", Name: "RX RODILLA IZQUIERDA", Quantity: 1},
			services.CUPSEntry{Code: "873420", Name: "RX RODILLA DERECHA", Quantity: 1},
			2,
		},
		"con y sin sufijo": {
			services.CUPSEntry{Code: "891514-3", Name: "ONDA F", Quantity: 1},
			services.CUPSEntry{Code: "891514", Name: "ONDA F", Quantity: 2},
			3,
		},
		"con y sin sufijo, la misma cantidad": {
			services.CUPSEntry{Code: "891514-3", Name: "ONDA F", Quantity: 1},
			services.CUPSEntry{Code: "891514", Name: "ONDA F", Quantity: 1},
			2,
		},
	} {
		for _, doubted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, con duda %v", name, doubted), func(t *testing.T) {
				readings := []string{ordersReading(t, nc, tc.first)}
				if doubted {
					readings = append(readings, emgDoubtReading)
				}
				j := newEmgJourney(t, append(readings, ordersReading(t, emg, tc.photo))...)
				j.untilEmgOrder()
				if doubted {
					j.photo(sm.StateEscalated)
					j.giveBack("pedir_orden_emg")
				}
				j.photo(sm.StateConfirmOCRResult)
				var cups []services.CUPSEntry
				if err := json.Unmarshal([]byte(j.sess.GetContext("ocr_cups_json")), &cups); err != nil {
					t.Fatal(err)
				}
				lines, units := 0, 0
				for _, c := range cups {
					if strings.HasPrefix(c.Code, tc.photo.Code) {
						lines, units = lines+1, units+c.Quantity
					}
				}
				if len(cups) != 4 || lines != 2 || units != tc.units {
					t.Errorf("%d renglones de %s con %d unidades, quiero 2 con %d: %+v", lines, tc.photo.Code, units, tc.units, cups)
				}
				j.booked()
				if raw := j.sess.GetContext("procedures_json"); strings.Contains(raw, "read_as") {
					t.Errorf("lo leído no pasa a la cita: %s", raw)
				}
			})
		}
	}
}

// Una orden mixta con la EMG escrita de otra forma no se separa.
func TestEmgJourney_MixedOrderIsNotSplit(t *testing.T) {
	j := newEmgJourney(t, emgFirstReading, emgDoubtReading, ordersReading(t,
		services.CUPSEntry{Code: "883230", Name: "RM COLUMNA LUMBOSACRA SIMPLE", Quantity: 1},
		services.CUPSEntry{Name: "ELECTROMIGRAFIA", Quantity: 1}))
	j.untilEmgOrder()
	j.photo(sm.StateEscalated)
	j.giveBack("pedir_orden_emg")
	processed := processMsg(t, j.m, j.sess, imageMsg(j.url))
	persist(j.sess, processed)
	if raw := j.sess.GetContext("ocr_cups_json"); !strings.Contains(raw, "891514") {
		t.Errorf("se perdió lo de la primera orden: %s", raw)
	}
	if v := j.sess.GetContext(ctxEmgFirstOrderLeft); v != "" {
		t.Errorf("no se dejó nada: %s", v)
	}
}

// Dejar la primera orden queda en la traza, sin nada del paciente, y en el resumen del asesor aunque escale después.
// Lo repite el retorno sin dato del agente y se olvida con otro trámite.
func TestEmgJourney_FirstOrderLeftIsRecorded(t *testing.T) {
	j := newEmgJourney(t, emgFirstReading, emgDoubtReading, emgMRIReading)
	j.untilEmgOrder()
	j.photo(sm.StateEscalated)
	j.giveBack("pedir_orden_emg")
	j.photo(sm.StateConfirmOCRResult)
	i := slices.IndexFunc(j.last.Events, func(e sm.Event) bool { return e.Type == "emg_first_order_left" })
	if i < 0 {
		t.Fatalf("falta el evento: %+v", j.last.Events)
	}
	if data := j.last.Events[i].Data; len(data) != 1 || data["cups"] != 2 {
		t.Errorf("evento = %+v", data)
	}
	// El retorno sin dato del agente repite el aviso.
	resumed := testSess(sm.StateConfirmOCRResult)
	for k, v := range j.sess.Context {
		resumed.SetContext(k, v)
	}
	resumed.SetContext(sm.CtxAgentResumeTurn, "1")
	res := processMsg(t, j.m, resumed, textM(""))
	if bm, ok := res.Messages[0].(*sm.ButtonMessage); !ok || !strings.Contains(bm.Text, firstOrderLeftNotice) {
		t.Errorf("el retorno no repite el aviso: %+v", res.Messages[0])
	}
	j.booked()
	doc := &summaryDoc{}
	writeOrderGroup(doc, j.sess, false)
	if text := fmt.Sprintf("%+v", *doc.groups[0]); !strings.Contains(text, "NEUROCONDUCCION") || !strings.Contains(text, "ONDA F") {
		t.Errorf("el resumen no dice qué quedó sin agendar: %s", text)
	}
	for name, res := range map[string]*sm.StateResult{
		"agendar": startAgendarFlow(sm.NewResult(sm.StateAskClientType)),
		"el menú": processMsg(t, returnMenuMachine(), testSess(sm.StateMainMenu), emgPostback("consultar")),
	} {
		if !hasClear(res, ctxEmgFirstOrderLeft) {
			t.Errorf("%s no la olvida", name)
		}
	}
	res, err := terminatedHandler()(context.Background(), j.sess, textM(""))
	if err != nil || !hasClear(res, ctxEmgFirstOrderLeft) {
		t.Errorf("el fin de la sesión no la olvida (%v)", err)
	}
}

// Lo que quedó de la primera orden se anota y se avisa mientras no esté en la que se confirma, aunque llegue la EMG.
func TestValidateOCR_FirstOrderLeftWhileMissing(t *testing.T) {
	const left = `[{"cups_code":"891514","cups_name":"ONDA F (POR NERVIO)","quantity":2,"read_as":"891514|ONDA F"},` +
		`{"cups_code":"883230","cups_name":"RESONANCIA NUCLEAR MAGNETICA DE COLUMNA LUMBOSACRA SIMPLE","quantity":1,"read_as":"883230|RM COLUMNA LUMBOSACRA SIMPLE"}]`
	const needsEmg = "hace falta la orden de la *electromiografía"
	mri := services.CUPSEntry{Code: "883230", Name: "RESONANCIA DE COLUMNA LUMBOSACRA SIMPLE", Quantity: 1}
	emg := services.CUPSEntry{Code: "930860", Name: "ELECTROMIOGRAFIA", Quantity: 1}
	wave := services.CUPSEntry{Code: "891514", Name: "ONDA F", Quantity: 2}
	otherWave := services.CUPSEntry{Code: "891514", Name: "ONDA F", Quantity: 1}
	for name, tc := range map[string]struct {
		cups     []services.CUPSEntry
		file     string
		kept     []string
		needsEmg bool
	}{
		"la misma resonancia":      {[]services.CUPSEntry{mri}, "1", []string{"891514"}, true},
		"llega la EMG":             {[]services.CUPSEntry{mri, emg}, "1", []string{"891514"}, false},
		"llega todo":               {[]services.CUPSEntry{mri, emg, wave}, "1", nil, false},
		"la onda F, menos veces":   {[]services.CUPSEntry{mri, emg, otherWave}, "1", []string{"891514"}, false},
		"los CUPS de un asesor":    {[]services.CUPSEntry{mri}, "", nil, false},
		"no queda nada de lo otro": {[]services.CUPSEntry{emg}, "1", []string{"891514", "883230"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			n := 0
			sess := testSess(sm.StateValidateOCR)
			sess.SetContext(ctxEmgFirstOrderLeft, left)
			raw, _ := json.Marshal(tc.cups)
			sess.SetContext("ocr_cups_json", string(raw))
			sess.SetContext(ctxOrderFileRead, tc.file)
			res, err := validateOCRHandler(catalogRepo(emgCatalog, &n), nil, nil)(context.Background(), sess, textM(""))
			if err != nil {
				t.Fatal(err)
			}
			persist(sess, res)
			var kept []string
			var cups []services.CUPSEntry
			_ = json.Unmarshal([]byte(sess.GetContext(ctxEmgFirstOrderLeft)), &cups)
			for _, c := range cups {
				kept = append(kept, c.Code)
			}
			if !slices.Equal(kept, tc.kept) {
				t.Errorf("sin agendar = %v, quiero %v", kept, tc.kept)
			}
			text := res.Messages[len(res.Messages)-1].(*sm.ButtonMessage).Text
			if got := strings.Contains(text, firstOrderLeftNotice); got != (tc.kept != nil) {
				t.Errorf("aviso = %v: %q", got, text)
			}
			if got := strings.Contains(text, needsEmg); got != tc.needsEmg {
				t.Errorf("pide la EMG = %v: %q", got, text)
			}
		})
	}
}

// Si la foto separada queda en duda, nada se dio por perdido: lo de la primera sigue guardado para la de EMG.
func TestEmgJourney_DoubtfulOtherOrderLeavesNothing(t *testing.T) {
	for name, reading := range map[string]string{
		"en duda":     emgMRIDoubtReading,
		"desconocido": ocrCupsResponse("", "ESTUDIO NEUROFISIOLOGICO"),
	} {
		t.Run(name, func(t *testing.T) {
			j := newEmgJourney(t, emgFirstReading, emgDoubtReading, reading)
			j.untilEmgOrder()
			j.photo(sm.StateEscalated)
			j.giveBack("pedir_orden_emg")
			j.photo(sm.StateEscalated)
			if v := j.sess.GetContext(ctxEmgFirstOrderLeft); v != "" {
				t.Errorf("anotado sin haberse dejado: %s", v)
			}
			if v := j.sess.GetContext(ctxEmgDepCups); !strings.Contains(v, "891514") {
				t.Errorf("se perdió lo de la primera orden: %q", v)
			}
		})
	}
}

// Un renglón que no es de la EMG ni se sabe qué es no retiene la resonancia.
func TestEmgJourney_UnknownLineDoesNotHoldTheMRI(t *testing.T) {
	for _, line := range []services.CUPSEntry{{Name: "CREATININA"}, {Name: "LUMBALGIA"}, {Code: "M545", Name: "LUMBAGO"}} {
		t.Run(line.Name, func(t *testing.T) {
			line.Quantity = 1
			j := newEmgJourney(t, emgFirstReading, emgDoubtReading, ordersReading(t,
				services.CUPSEntry{Code: "883230", Name: "RM COLUMNA LUMBOSACRA SIMPLE", Quantity: 1}, line))
			j.untilEmgOrder()
			j.photo(sm.StateEscalated)
			j.giveBack("pedir_orden_emg")
			j.photo(sm.StateConfirmOCRResult)
			if got := j.booked(); !slices.Equal(got, []string{"883230"}) {
				t.Errorf("se agenda %v", got)
			}
		})
	}
}

// Con la resonancia ya en «¿Es correcto?» llega la EMG con la onda F de otro nervio: la de la primera orden sigue
// faltando y se avisa; la neuroconducción no, porque va con la EMG.
func TestEmgJourney_EmgPageWithAnotherNerve(t *testing.T) {
	wave := func(nerve string) services.CUPSEntry {
		return services.CUPSEntry{Code: "891514", Name: "ONDA F NERVIO " + nerve, Quantity: 2}
	}
	j := newEmgJourney(t,
		ordersReading(t, services.CUPSEntry{Code: "891509", Name: "NEUROCONDUCCION", Quantity: 4}, wave("MEDIANO")),
		emgDoubtReading, emgMRIReading,
		ordersReading(t, services.CUPSEntry{Code: "930860", Name: "ELECTROMIOGRAFIA EN CADA EXTREMIDAD", Quantity: 1}, wave("PERONEO")))
	j.untilEmgOrder()
	j.photo(sm.StateEscalated)
	j.giveBack("pedir_orden_emg")
	j.photo(sm.StateConfirmOCRResult)
	if got := firstOrderLeftLine(j.sess); !strings.Contains(got, "891509") || !strings.Contains(got, "891514") {
		t.Errorf("sin la EMG falta todo: %s", got)
	}
	j.photo(sm.StateConfirmOCRResult)
	if !j.toldFirstOrderLeft() {
		t.Error("falta el aviso")
	}
	if got := firstOrderLeftLine(j.sess); !strings.Contains(got, "891514") || strings.Contains(got, "891509") {
		t.Errorf("para el asesor falta %q, quiero solo la onda F", got)
	}
	if got := j.booked(); !slices.Equal(got, []string{"883230", "891509", "891514", "930860"}) {
		t.Errorf("se agenda %v", got)
	}
}

// El asesor de Bird ve lo leído sin el dato interno de la unión.
func TestBirdSummary_WithoutReadAs(t *testing.T) {
	sess := testSess(sm.StateConfirmOCRResult)
	sess.SetContext("ocr_cups_json", `[{"cups_code":"891514","cups_name":"ONDA F (POR NERVIO)","quantity":2,"read_as":"891514|ONDA F"}]`)
	got := buildAgentCommands(sess, "")
	if strings.Contains(got, "read_as") || !strings.Contains(got, `"cups_code":"891514","cups_name":"ONDA F (POR NERVIO)","quantity":2`) {
		t.Errorf("resumen = %s", got)
	}
}

// Los CUPS que escribe un asesor tras la duda reemplazan la orden: el paciente no lee que quedó algo por fuera.
func TestValidateOCR_AgentCupsAfterDoubtHaveNoNotice(t *testing.T) {
	n := 0
	sess := testSess(sm.StateValidateOCR)
	sess.SetContext(ctxEmgDepCups, emgFirstOrder)
	sess.SetContext(ctxEmgOrderDoubted, "1")
	sess.SetContext("ocr_cups_json", `[{"cups_code":"883230","quantity":1}]`)
	res, err := validateOCRHandler(catalogRepo(emgCatalog, &n), nil, nil)(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	bm, ok := res.Messages[len(res.Messages)-1].(*sm.ButtonMessage)
	if !ok || strings.Contains(bm.Text, firstOrderLeftNotice) || res.UpdateCtx[ctxEmgFirstOrderLeft] != "" {
		t.Errorf("sobra el aviso: %+v", res.Messages)
	}
}
