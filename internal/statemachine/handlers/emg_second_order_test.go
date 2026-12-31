package handlers

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Mejora 118: la orden de EMG (la 2.ª) queda en duda y el paciente manda otra foto de ella.

var emgCatalog = []domain.Procedure{
	{Code: "930860", Name: "ELECTROMIOGRAFIA EN CADA EXTREMIDAD (UNO O MAS MUSCULOS)", ServiceName: "Fisiatria", RequiredSpaces: 1, IsActive: true},
	{Code: "891509", Name: "NEUROCONDUCCION (CADA NERVIO)", ServiceName: "Fisiatria", RequiredSpaces: 1, IsActive: true},
	{Code: "891514", Name: "ONDA F (POR NERVIO)", ServiceName: "Fisiatria", RequiredSpaces: 1, IsActive: true},
	{Code: "883230", Name: "RESONANCIA NUCLEAR MAGNETICA DE COLUMNA LUMBOSACRA SIMPLE", ServiceName: "Resonancia", RequiredSpaces: 1, IsActive: true},
	{Code: "873420", Name: "RADIOGRAFIA DE RODILLA (AP, LATERAL)", ServiceName: "Radiografia", RequiredSpaces: 1, IsActive: true},
}

const emgFirstOrder = `[{"cups_code":"891509","cups_name":"NEUROCONDUCCION (CADA NERVIO)","quantity":4},` +
	`{"cups_code":"891514","cups_name":"ONDA F (POR NERVIO)","quantity":2}]`

// emgFlow son los pasos de la orden de EMG con las lecturas que dará el OCR, una por foto.
type emgFlow struct {
	t    *testing.T
	sess *session.Session
	repo *mockProcedureRepo
	ocr  *services.OCRService
	url  string
}

func newEmgFlow(t *testing.T, readings ...string) *emgFlow {
	t.Helper()
	returnMenuMachine() // registra los menús de retorno
	var calls int32
	srv := scriptedOCRServer(t, &calls, readings...)
	files := newMockFileServer()
	t.Cleanup(files.Close)
	n := 0
	f := &emgFlow{t: t, sess: testSess(sm.StateAskEmgOrder), repo: catalogRepo(emgCatalog, &n), ocr: services.NewOCRServiceForTest(srv.URL), url: files.URL + "/orden.jpg"}
	f.sess.SetContext("ocr_cups_json", emgFirstOrder)
	return f
}

func (f *emgFlow) run(h sm.StateHandler, msg bird.InboundMessage) *sm.StateResult {
	f.t.Helper()
	res, err := h(context.Background(), f.sess, msg)
	if err != nil {
		f.t.Fatal(err)
	}
	persist(f.sess, res)
	return res
}

func (f *emgFlow) validate() *sm.StateResult {
	f.t.Helper()
	return f.run(validateOCRHandler(f.repo, nil, nil), textM(""))
}

// photo envía una foto en el paso de subida en el que esté la sesión y la valida.
func (f *emgFlow) photo() *sm.StateResult {
	f.t.Helper()
	switch f.sess.CurrentState {
	case sm.StateUploadEmgOrder:
		f.run(uploadEmgOrderHandler(f.ocr, nil, nil), imageMsg(f.url))
	case sm.StateUploadMedicalOrder:
		f.run(uploadMedicalOrderHandler(f.ocr, nil, nil), imageMsg(f.url))
	default:
		f.t.Fatalf("%s no recibe la foto", f.sess.CurrentState)
	}
	return f.validate()
}

// doubtfulEmg deja la orden de EMG en duda: lo leído lleva un diagnóstico y nunca se asigna solo.
func (f *emgFlow) doubtfulEmg() {
	f.t.Helper()
	f.run(askEmgOrderHandler(), emgPostback("emg_order_yes"))
	if res := f.photo(); res.NextState != sm.StateEscalateToAgent {
		f.t.Fatalf("la orden de EMG debía quedar en duda: %s", res.NextState)
	}
}

func (f *emgFlow) codes() []string {
	f.t.Helper()
	var cups []services.CUPSEntry
	_ = json.Unmarshal([]byte(f.sess.GetContext("ocr_cups_json")), &cups)
	codes := make([]string, 0, len(cups))
	for _, c := range cups {
		codes = append(codes, c.Code)
	}
	slices.Sort(codes)
	return codes
}

func (f *emgFlow) wantForgotten(when string) {
	f.t.Helper()
	for _, k := range emgDepKeys {
		if v := f.sess.GetContext(k); v != "" {
			f.t.Errorf("%s: %s sigue guardada: %s", when, k, v)
		}
	}
}

// photoAgainTarget es el paso de la primera salida que pide de nuevo la foto (la que usa el asistente por su cuenta).
func photoAgainTarget(t *testing.T, sess *session.Session) string {
	t.Helper()
	var targets []string
	for _, o := range sm.ReturnOptionsFor(sess, sm.StateValidateOCR) {
		if strings.HasPrefix(o.Value, "pedir_orden") && o.NoInput {
			targets = append(targets, o.Target)
		}
	}
	if len(targets) == 0 {
		t.Fatal("ninguna salida pide la foto")
	}
	return targets[0]
}

var (
	emgDoubtReading = ocrCupsResponse("", "ELECTROMIOGRAFIA DX: RADICULOPATIA")
	emgGoodReading  = ocrCupsResponse("930860", "ELECTROMIOGRAFIA EN CADA EXTREMIDAD")
)

// La foto nueva reemplaza solo la orden de EMG: lo de la primera llega a la cita, la pida quien la pida.
func TestEmgSecondOrder_DoubtKeepsFirstOrder(t *testing.T) {
	for name, target := range map[string]func(*emgFlow) string{
		"menú de retorno (asistente o asesor)": func(f *emgFlow) string { return photoAgainTarget(t, f.sess) },
		"intentar de nuevo": func(f *emgFlow) string {
			return retakeTarget(nil, f.sess, sm.StateValidateOCR, sm.EscalationReasonOCRNoCode, false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newEmgFlow(t, emgDoubtReading, emgGoodReading)
			f.doubtfulEmg()
			f.sess.CurrentState = target(f)
			if res := f.photo(); res.NextState != sm.StateConfirmOCRResult {
				t.Fatalf("la foto buena se confirma: %s", res.NextState)
			}
			if got := f.codes(); !slices.Equal(got, []string{"891509", "891514", "930860"}) {
				t.Errorf("orden = %v, quiero la EMG con lo de la primera", got)
			}
			f.wantForgotten("validada")
			f.run(confirmOCRResultHandler(f.repo, nil, nil), emgPostback("ocr_correct"))
			booked := f.sess.GetContext("procedures_json")
			for _, code := range []string{"930860", "891509", "891514"} {
				if !strings.Contains(booked, code) {
					t.Errorf("la cita no lleva %s: %s", code, booked)
				}
			}
		})
	}
}

// Varias fotos dudosas seguidas no duplican lo de la primera ni acumulan lo de las fotos de EMG anteriores.
func TestEmgSecondOrder_RepeatedDoubt(t *testing.T) {
	f := newEmgFlow(t, emgDoubtReading, emgDoubtReading, emgGoodReading)
	f.sess.SetContext(sm.CtxOCRUnreadNames, "EXAMEN DE LA PRIMERA")
	f.doubtfulEmg()
	f.sess.CurrentState = photoAgainTarget(t, f.sess)
	f.photo()
	f.sess.CurrentState = photoAgainTarget(t, f.sess)
	f.photo()
	if got := f.codes(); !slices.Equal(got, []string{"891509", "891514", "930860"}) {
		t.Errorf("orden = %v", got)
	}
	if got := f.sess.GetContext(sm.CtxOCRUnreadNames); got != "EXAMEN DE LA PRIMERA" {
		t.Errorf("sin leer = %q, quiero solo lo de la primera orden", got)
	}
}

// Lo guardado no pasa a otra orden: ni con una orden nueva, ni con los CUPS de un asesor, ni al empezar otro trámite.
func TestEmgSecondOrder_NotCarriedToAnotherOrder(t *testing.T) {
	t.Run("orden médica nueva", func(t *testing.T) {
		f := newEmgFlow(t, emgDoubtReading, ocrCupsResponse("883230", "RM COLUMNA LUMBOSACRA SIMPLE"))
		f.doubtfulEmg()
		f.sess.CurrentState = sm.StateUploadMedicalOrder
		f.photo()
		if got := f.codes(); !slices.Equal(got, []string{"883230"}) {
			t.Errorf("orden = %v", got)
		}
		f.wantForgotten("orden nueva")
	})
	t.Run("orden médica nueva en duda", func(t *testing.T) {
		f := newEmgFlow(t, emgDoubtReading, emgDoubtReading)
		f.doubtfulEmg()
		f.sess.CurrentState = sm.StateUploadMedicalOrder
		f.photo()
		f.wantForgotten("orden nueva en duda")
		if got := photoAgainTarget(t, f.sess); got != sm.StateUploadMedicalOrder {
			t.Errorf("la foto se pide en %s", got)
		}
	})
	t.Run("orden médica nueva sin código ni nombre", func(t *testing.T) {
		f := newEmgFlow(t, emgDoubtReading, ocrCupsResponse("", ""))
		f.doubtfulEmg()
		f.sess.CurrentState = sm.StateUploadMedicalOrder
		if res := f.run(uploadMedicalOrderHandler(f.ocr, nil, nil), imageMsg(f.url)); res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonOCRNoCode {
			t.Fatalf("la orden sin nada legible va al agente: %+v", res)
		}
		f.wantForgotten("orden nueva sin nada legible")
	})
	t.Run("CUPS escritos por un asesor", func(t *testing.T) {
		f := newEmgFlow(t, emgDoubtReading)
		f.doubtfulEmg()
		f.sess.SetContext("ocr_cups_json", `[{"cups_code":"","cups_name":"ELECTROMIOGRAFIA DX: RADICULOPATIA","quantity":1}]`)
		f.sess.CurrentState = sm.StateValidateOCR
		f.validate()
		f.wantForgotten("CUPS del asesor")
	})
	t.Run("menú y fin de la sesión", func(t *testing.T) {
		sess := testSess(sm.StateMainMenu)
		for name, res := range map[string]*sm.StateResult{
			"empezar a agendar": startAgendarFlow(sm.NewResult(sm.StateAskClientType)),
			"otra opción del menú": func() *sm.StateResult {
				res, err := returnMenuMachine().Process(context.Background(), sess, emgPostback("consultar"))
				if err != nil {
					t.Fatal(err)
				}
				return res
			}(),
			"fin de la sesión": func() *sm.StateResult {
				res, err := terminatedHandler()(context.Background(), sess, textM(""))
				if err != nil {
					t.Fatal(err)
				}
				return res
			}(),
		} {
			for _, k := range emgDepKeys {
				if !hasClear(res, k) {
					t.Errorf("%s no borra %s", name, k)
				}
			}
		}
	})
}

// «Intentar de nuevo» nombra la orden que falta.
func TestRetakeRetry_NamesTheEmgOrder(t *testing.T) {
	for target, want := range map[string]string{
		sm.StateUploadEmgOrder:     emgOrderRetakePrompt,
		sm.StateUploadMedicalOrder: orderRetakePrompt,
	} {
		res, err := retakeRetryResult(context.Background(), nil, testSess(sm.StateEscalationRetake), target)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := res.Messages[0].(*sm.TextMessage); !ok || got.Text != want {
			t.Errorf("%s: mensaje = %+v", target, res.Messages[0])
		}
	}
}
