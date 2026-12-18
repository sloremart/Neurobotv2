package nectar

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
)

// El puente traduce los tipos de Bird al cable de Néctar (§8.5) y devuelve los ids como cadena.
// Va contra el mismo falso Néctar de client_test.go: lo que se mira es el CUERPO que llega.

func TestBridge_SendTemplateTraduceNombreIdiomaYParametros(t *testing.T) {
	f := newFakeNectar(t)
	b := NewBridge(newTestClient(f), map[string]string{"proj-recordatorio": "recordatorio_cita"})

	id, err := b.SendTemplate(context.Background(), 1234, bird.TemplateConfig{
		ProjectID: "proj-recordatorio",
		Locale:    "es_CO",
		Params: []bird.TemplateParam{
			{Type: "string", Key: "1", Value: "Paciente Prueba"},
			{Type: "string", Key: "2", Value: "18 de septiembre"},
		},
	})
	if err != nil || id != "55" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	var got struct {
		Type     string       `json:"type"`
		Template TemplateBody `json:"template"`
	}
	if err := json.Unmarshal(f.bodies[0], &got); err != nil {
		t.Fatal(err)
	}
	if got.Type != "template" || got.Template.Name != "recordatorio_cita" || got.Template.Language != "es_CO" {
		t.Fatalf("el ProjectID de Bird se traduce al nombre de Meta y el Locale es el idioma: %s", f.bodies[0])
	}
	// Los parámetros viajan POR NOMBRE DE MARCADOR (objeto, no arreglo).
	want := map[string]string{"1": "Paciente Prueba", "2": "18 de septiembre"}
	if !reflect.DeepEqual(got.Template.Parameters, want) {
		t.Fatalf("parámetros = %v, quiero %v", got.Template.Parameters, want)
	}
}

func TestBridge_SendTemplateSinIdiomaUsaEs(t *testing.T) {
	f := newFakeNectar(t)
	b := NewBridge(newTestClient(f), map[string]string{"p": "plantilla_x"})
	if _, err := b.SendTemplate(context.Background(), 1234, bird.TemplateConfig{ProjectID: "p"}); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Template TemplateBody `json:"template"`
	}
	_ = json.Unmarshal(f.bodies[0], &got)
	if got.Template.Language != "es" {
		t.Fatalf("sin Locale el idioma es «es»: %s", f.bodies[0])
	}
	// Sin parámetros el objeto va vacío, nunca `null`.
	if !strings.Contains(string(f.bodies[0]), `"parameters":{}`) {
		t.Fatalf("parameters va como objeto vacío: %s", f.bodies[0])
	}
}

func TestBridge_SendTemplateSinNombreConfiguradoFallaSinLlamarANectar(t *testing.T) {
	f := newFakeNectar(t)
	for nombre, nombres := range map[string]map[string]string{
		"mapa vacío":       nil,
		"otro project_id":  {"otro": "x"},
		"nombre en blanco": {"p": ""},
	} {
		t.Run(nombre, func(t *testing.T) {
			b := NewBridge(newTestClient(f), nombres)
			_, err := b.SendTemplate(context.Background(), 1234, bird.TemplateConfig{ProjectID: "p"})
			if err == nil || !strings.Contains(err.Error(), "NECTAR_TEMPLATE_NAMES") {
				t.Fatalf("el error dice qué falta configurar: %v", err)
			}
		})
	}
	if len(f.calls) != 0 {
		t.Fatalf("una plantilla sin nombre de Meta no sale hacia Néctar: %v", f.calls)
	}
}

func TestBridge_SendButtonsYSendListMapeanAlCable(t *testing.T) {
	f := newFakeNectar(t)
	b := NewBridge(newTestClient(f), nil)
	ctx := context.Background()

	if id, err := b.SendButtons(ctx, 1234, "elige",
		[]bird.Button{{Text: "Agendar", Payload: "AGENDAR"}, {Text: "Cancelar", Payload: "CANCELAR"}}); err != nil || id != "55" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	var buttons struct {
		Type    string        `json:"type"`
		Text    string        `json:"text"`
		Buttons []ReplyButton `json:"buttons"`
	}
	_ = json.Unmarshal(f.bodies[0], &buttons)
	wantButtons := []ReplyButton{{ID: "AGENDAR", Title: "Agendar"}, {ID: "CANCELAR", Title: "Cancelar"}}
	if buttons.Type != "buttons" || buttons.Text != "elige" || !reflect.DeepEqual(buttons.Buttons, wantButtons) {
		t.Fatalf("Payload es el id y Text es el título: %s", f.bodies[0])
	}

	if id, err := b.SendList(ctx, 1234, "cuerpo", "Ver opciones", []bird.ListSection{{
		Title: "Sede",
		Rows:  []bird.ListRow{{ID: "S1", Title: "Sede 01", Description: "Calle 1"}, {ID: "S2", Title: "Sede 02"}},
	}}); err != nil || id != "55" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	var list struct {
		Type string   `json:"type"`
		Text string   `json:"text"`
		List ListBody `json:"list"`
	}
	_ = json.Unmarshal(f.bodies[1], &list)
	wantSections := []ListSection{{
		Title: "Sede",
		Rows:  []ListRow{{ID: "S1", Title: "Sede 01", Description: "Calle 1"}, {ID: "S2", Title: "Sede 02"}},
	}}
	if list.Type != "list" || list.Text != "cuerpo" || list.List.Button != "Ver opciones" ||
		!reflect.DeepEqual(list.List.Sections, wantSections) {
		t.Fatalf("la lista llega con su rótulo, secciones y filas: %s", f.bodies[1])
	}
}

func TestBridge_AvailableYIsNotMine(t *testing.T) {
	f := newFakeNectar(t)
	b := NewBridge(newTestClient(f), nil)
	ok, reason, err := b.Available(context.Background(), 1234, nil)
	if err != nil || ok || reason != "fuera_de_horario" {
		t.Fatalf("ok=%v reason=%q err=%v", ok, reason, err)
	}

	f.notMine = true
	_, err = b.SendText(context.Background(), 1234, "x")
	if !b.IsNotMine(err) {
		t.Fatalf("el 404 es «ya no es mía»: %v", err)
	}
	if b.IsNotMine(ErrWindowClosed) {
		t.Fatal("una ventana cerrada NO es «ya no es mía»")
	}
}

// Néctar busca la plantilla por nombre e idioma EXACTOS, tal como los sincroniza desde Meta (`es_CO`).
// BIRD_TEMPLATE_*_LOCALE trae el formato de Bird (`es-CO`), que sirve a los dos caminos: el puente lo
// traduce al de Meta.
func TestBridge_SendTemplateTraduceElIdiomaAlDeMeta(t *testing.T) {
	f := newFakeNectar(t)
	b := NewBridge(newTestClient(f), map[string]string{"p": "plantilla_x"})
	if _, err := b.SendTemplate(context.Background(), 1234, bird.TemplateConfig{ProjectID: "p", Locale: "es-CO"}); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Template TemplateBody `json:"template"`
	}
	_ = json.Unmarshal(f.bodies[0], &got)
	if got.Template.Language != "es_CO" {
		t.Fatalf("es-CO debe viajar como es_CO: %s", f.bodies[0])
	}
}

// T4 de las plantillas (2026-11-30): Meta rechaza al ENVIAR (código 100) un nombre de parámetro de
// más de 20 caracteres, aunque haya aprobado la plantilla con él. Las claves largas de Bird viajan a
// Néctar con su nombre corto; las demás, tal cual. Ningún nombre enviado pasa de 20.
func TestBridge_SendTemplateAcortaLosNombresLargosDeParametro(t *testing.T) {
	f := newFakeNectar(t)
	b := NewBridge(newTestClient(f), map[string]string{"proj-resched": "neuro_cita_reprogramada_v2"})
	if _, err := b.SendTemplate(context.Background(), 1234, bird.TemplateConfig{
		ProjectID: "proj-resched",
		Locale:    "es_CO",
		Params: []bird.TemplateParam{
			{Type: "string", Key: "patient_name", Value: "Ana"},
			{Type: "string", Key: "appointment_date_cancel", Value: "12 de diciembre"},
			{Type: "string", Key: "appointment_time_cancel", Value: "7:40 AM"},
			{Type: "string", Key: "appointment_date_new", Value: "14 de diciembre"},
			{Type: "string", Key: "appointment_time_new", Value: "7:40 AM"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Template TemplateBody `json:"template"`
	}
	if err := json.Unmarshal(f.bodies[0], &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"patient_name": "Ana", "old_date": "12 de diciembre", "old_time": "7:40 AM",
		"new_date": "14 de diciembre", "new_time": "7:40 AM",
	}
	if !reflect.DeepEqual(got.Template.Parameters, want) {
		t.Fatalf("parámetros = %v, quiero %v", got.Template.Parameters, want)
	}
	for k := range got.Template.Parameters {
		if len(k) > 20 {
			t.Errorf("nombre de parámetro de %d caracteres: %q", len(k), k)
		}
	}
}

// La ventana de la conversación con su vencimiento (GET …/state): la cola para la apertura del
// asistente la necesita para no dejar al paciente esperando fuera de las 24 h.
func TestBridge_WindowGivesItsExpiry(t *testing.T) {
	f := newFakeNectar(t)
	f.stateBody = `{"state":"bot","window_open":true,"window_expires_at":"2026-12-16T13:00:00Z"}`
	b := NewBridge(newTestClient(f), nil)
	open, expires, err := b.Window(context.Background(), 1234)
	if err != nil || !open || expires == nil || !expires.Equal(time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)) {
		t.Fatalf("open=%v expires=%v err=%v", open, expires, err)
	}

	f.stateBody = `{"state":"bot","window_open":false,"window_expires_at":null}`
	open, expires, err = b.Window(context.Background(), 1234)
	if err != nil || open || expires != nil {
		t.Fatalf("sin vencimiento: open=%v expires=%v err=%v", open, expires, err)
	}
}

// has_free_capacity (Plan 63 de Néctar) es opcional: ausente = nil (Néctar viejo), presente = su valor.
func TestBridge_AvailabilityCarriesOptionalFreeCapacity(t *testing.T) {
	f := newFakeNectar(t)
	b := NewBridge(newTestClient(f), nil)

	f.availBody = `{"available":true,"reason":"available"}`
	a, err := b.Availability(context.Background(), 1234)
	if err != nil || !a.Available || a.Reason != "available" || a.HasFreeCapacity != nil {
		t.Fatalf("sin el campo: %+v err=%v", a, err)
	}

	f.availBody = `{"available":true,"reason":"available","has_free_capacity":false}`
	a, err = b.Availability(context.Background(), 1234)
	if err != nil || a.HasFreeCapacity == nil || *a.HasFreeCapacity {
		t.Fatalf("con el campo en false: %+v err=%v", a, err)
	}

	f.availBody = `{"available":true,"reason":"available","has_free_capacity":true}`
	a, err = b.Availability(context.Background(), 1234)
	if err != nil || a.HasFreeCapacity == nil || !*a.HasFreeCapacity {
		t.Fatalf("con el campo en true: %+v err=%v", a, err)
	}
}

// El router también las lee (por la línea de la conversación) y las publica como lectura opcional.
func TestLineRouter_WindowAndAvailability(t *testing.T) {
	f := newFakeNectar(t)
	f.stateBody = `{"state":"bot","window_open":true,"window_expires_at":"2026-12-16T13:00:00Z"}`
	f.availBody = `{"available":true,"reason":"available","has_free_capacity":true}`
	var details bird.NectarConversationDetails = NewLineRouter(nil, map[Line]*Bridge{LineMain: NewBridge(newTestClient(f), nil)})
	if open, expires, err := details.Window(context.Background(), 1234); err != nil || !open || expires == nil {
		t.Fatalf("ventana: open=%v expires=%v err=%v", open, expires, err)
	}
	if a, err := details.Availability(context.Background(), 1234); err != nil || !a.Available || a.HasFreeCapacity == nil {
		t.Fatalf("disponibilidad: %+v err=%v", a, err)
	}
}
