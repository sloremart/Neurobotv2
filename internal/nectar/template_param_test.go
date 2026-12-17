package nectar

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
)

// 2026-12-15: la corrida de recordatorios se detuvo en el 7.º paciente por un 400 template_parameters
// (un dato de ESE paciente) y 197 se quedaron sin WhatsApp. Dos defensas: el puente limpia cada valor
// antes de enviarlo, y un rechazo de un solo dato del paciente no es de configuración.

func TestSanitizeTemplateParam(t *testing.T) {
	cases := map[string]struct{ in, want string }{
		"salto de línea":         {"RM CEREBRO\nTAC TORAX", "RM CEREBRO, TAC TORAX"},
		"CRLF y líneas vacías":   {"A\r\n\r\nB\n", "A, B"},
		"tabulación":             {"ANA\tMARIA", "ANA MARIA"},
		"más de 4 espacios":      {"ANA      MARIA", "ANA MARIA"},
		"espacios en los bordes": {"  ANA  ", "ANA"},
		"invisible":              {"AN\u200bA\xef\xbb\xbf", "ANA"},
		"control":                {"AN\x07A", "AN A"},
		"utf8 inválido":          {"AN\xffA", "ANA"},
		"normal intacto":         {"Martes 16 de diciembre", "Martes 16 de diciembre"},
	}
	for name, c := range cases {
		if got := sanitizeTemplateParam(c.in); got != c.want {
			t.Errorf("%s: %q → %q, quiero %q", name, c.in, got, c.want)
		}
	}
	long := strings.Repeat("á", 1500)
	if got := []rune(sanitizeTemplateParam(long)); len(got) > templateParamMaxRunes {
		t.Errorf("largo: %d runas, máx %d", len(got), templateParamMaxRunes)
	}
}

func TestBridge_TemplateLimpiaLosValores(t *testing.T) {
	f := newFakeNectar(t)
	b := NewBridge(newTestClient(f), map[string]string{"p": "recordatorio_cita"})
	_, err := b.SendTemplate(context.Background(), 1234, bird.TemplateConfig{
		ProjectID: "p",
		Params:    []bird.TemplateParam{{Key: "procedures", Value: "RM\nTAC"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Template TemplateBody `json:"template"`
	}
	_ = json.Unmarshal(f.bodies[0], &got)
	if got.Template.Parameters["procedures"] != "RM, TAC" {
		t.Fatalf("procedures = %q", got.Template.Parameters["procedures"])
	}
}

// Un dato que queda vacío no se manda: Néctar lo rechazaría igual. Es del paciente, no de configuración.
func TestBridge_TemplateConDatoVacioNoLlamaANectar(t *testing.T) {
	f := newFakeNectar(t)
	b := NewBridge(newTestClient(f), map[string]string{"p": "recordatorio_cita"})
	_, err := b.SendTemplate(context.Background(), 1234, bird.TemplateConfig{
		ProjectID: "p",
		Params:    []bird.TemplateParam{{Key: "appointment_date", Value: " \n\t "}},
	})
	if !errors.Is(err, ErrTemplateParamInvalid) || bird.IsProactiveConfigError(err) || !bird.IsPermanentSendError(err) {
		t.Fatalf("quiero ErrTemplateParamInvalid permanente y no de configuración, tengo %v", err)
	}
	if !strings.Contains(err.Error(), "appointment_date") {
		t.Fatalf("el error nombra el dato: %v", err)
	}
	if len(f.bodies) != 0 {
		t.Fatalf("no se llama a Néctar: %d llamadas", len(f.bodies))
	}
}

func TestOpenConversation_DatoDelPacienteNoEsConfiguracion(t *testing.T) {
	body := `{"error":"el dato 1 lleva un salto de línea, una tabulación o algún carácter invisible, y WhatsApp no lo admite","reason":"template_parameters","expected":1,"received":1,"placeholders":["1"]}`
	f := newFakeOpen(t, scriptedReply{status: http.StatusBadRequest, body: body})
	c, _ := newOpenClient(f)
	_, err := c.OpenConversation(context.Background(), 7, OpenRecipient{Phone: "573001112233"}, openTmpl, "")
	if !errors.Is(err, ErrTemplateParamInvalid) || bird.IsProactiveConfigError(err) || !bird.IsPermanentSendError(err) {
		t.Fatalf("quiero ErrTemplateParamInvalid (del paciente), tengo %v", err)
	}
	if f.calls() != 1 {
		t.Fatalf("no se reintenta: %d llamadas", f.calls())
	}
}

// Regla segura acordada con Néctar: solo es del paciente con expected == received, UN marcador, que
// el bot envió, y la frase «el dato …». Todo lo demás es configuración y detiene la corrida.
func TestOpenConversation_TemplateParametersDudosoEsConfiguracion(t *testing.T) {
	bodies := []string{
		`{"error":"falta por rellenar 2","reason":"template_parameters","expected":2,"received":1,"placeholders":["2"]}`,
		`{"error":"esta plantilla no tiene x: compruebe","reason":"template_parameters","expected":1,"received":2,"placeholders":["x"]}`,
		`{"error":"el dato x está sin rellenar","reason":"template_parameters","expected":1,"received":1,"placeholders":["x"]}`,
		`{"error":"el dato 1 está sin rellenar","reason":"template_parameters","expected":1,"received":1,"placeholders":["1","2"]}`,
		`{"error":"esta plantilla no se puede rellenar desde aquí","reason":"template_parameters","expected":1,"received":1,"placeholders":[]}`,
		`{"error":"x","reason":"template_parameters"}`,
		`no es json`,
	}
	for _, body := range bodies {
		f := newFakeOpen(t, scriptedReply{status: http.StatusBadRequest, body: body})
		c, _ := newOpenClient(f)
		_, err := c.OpenConversation(context.Background(), 7, OpenRecipient{Phone: "573001112233"}, openTmpl, "")
		if body == `no es json` {
			if !bird.IsPermanentSendError(err) {
				t.Fatalf("%s: permanente, tengo %v", body, err)
			}
			continue
		}
		if !errors.Is(err, ErrTemplateRejected) || errors.Is(err, ErrTemplateParamInvalid) {
			t.Fatalf("%s: quiero ErrTemplateRejected (configuración), tengo %v", body, err)
		}
	}
}

// El error lleva el detalle del rechazo sin valores: marcador, cuentas y la frase de Néctar.
func TestOpenConversation_RechazoLlevaElDetalle(t *testing.T) {
	body := `{"error":"falta por rellenar 2","reason":"template_parameters","expected":2,"received":1,"placeholders":["2"]}`
	f := newFakeOpen(t, scriptedReply{status: http.StatusBadRequest, body: body})
	c, _ := newOpenClient(f)
	_, err := c.OpenConversation(context.Background(), 7, OpenRecipient{Phone: "573001112233"}, openTmpl, "")
	for _, want := range []string{"recordatorio_cita", `placeholders=["2"]`, "expected=2", "received=1", "falta por rellenar 2"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("falta %q en %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "Ana") || strings.Contains(err.Error(), "573001112233") {
		t.Fatalf("el error no lleva valores ni teléfono: %v", err)
	}
}

// Datos que pueden venir vacíos de SIESA o de la configuración tienen un respaldo: el recordatorio
// sale igual por WhatsApp en vez de ir al IVR. La fecha y la hora no tienen respaldo (sin ellas el
// aviso no sirve).
func TestBridge_TemplateUsaRespaldoParaDatosVacios(t *testing.T) {
	f := newFakeNectar(t)
	b := NewBridge(newTestClient(f), map[string]string{"p": "recordatorio_cita"})
	_, err := b.SendTemplate(context.Background(), 1234, bird.TemplateConfig{
		ProjectID: "p",
		Params: []bird.TemplateParam{
			{Key: "patient_name", Value: "\n"},
			{Key: "clinic_name", Value: ""},
			{Key: "procedures", Value: " "},
			{Key: "procedure_name", Value: "\t"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Template TemplateBody `json:"template"`
	}
	_ = json.Unmarshal(f.bodies[0], &got)
	want := map[string]string{
		"patient_name": "paciente", "clinic_name": "Neuro Electrodiagnóstico del Llano",
		"procedures": "Procedimiento", "procedure_name": "Procedimiento",
	}
	for k, v := range want {
		if got.Template.Parameters[k] != v {
			t.Errorf("%s = %q, quiero %q", k, got.Template.Parameters[k], v)
		}
	}
	for _, key := range []string{"appointment_date", "appointment_time"} {
		_, err := b.SendTemplate(context.Background(), 1234, bird.TemplateConfig{
			ProjectID: "p", Params: []bird.TemplateParam{{Key: key, Value: " "}},
		})
		if !errors.Is(err, ErrTemplateParamInvalid) {
			t.Errorf("%s vacío: quiero ErrTemplateParamInvalid, tengo %v", key, err)
		}
	}
}

// El rechazo de un dato trae, por separado y sin valores, la plantilla, el dato y el motivo: el aviso
// a Telegram los muestra en campos cortos.
func TestTemplateParamError_Campos(t *testing.T) {
	body := `{"error":"el dato 1 pasa de 1024 caracteres","reason":"template_parameters","expected":1,"received":1,"placeholders":["1"]}`
	f := newFakeOpen(t, scriptedReply{status: http.StatusBadRequest, body: body})
	c, _ := newOpenClient(f)
	_, err := c.OpenConversation(context.Background(), 7, OpenRecipient{Phone: "573001112233"}, openTmpl, "")
	var pe *TemplateParamError
	if !errors.As(err, &pe) || pe.Template != "recordatorio_cita" || pe.Placeholder != "1" || pe.Reason != "el dato 1 pasa de 1024 caracteres" {
		t.Fatalf("campos: %+v (%v)", pe, err)
	}
	b := NewBridge(newTestClient(newFakeNectar(t)), map[string]string{"p": "recordatorio_cita"})
	_, err = b.SendTemplate(context.Background(), 1, bird.TemplateConfig{ProjectID: "p", Params: []bird.TemplateParam{{Key: "appointment_time", Value: ""}}})
	if !errors.As(err, &pe) || pe.Placeholder != "appointment_time" || pe.Reason == "" {
		t.Fatalf("vacío: %+v (%v)", pe, err)
	}
}
