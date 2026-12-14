package voiceagent

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

var allActions = []string{
	ActionHandoff, ActionIdentify, ActionStartBooking, ActionOrder, ActionAppointments, ActionAnswer,
}

func actionNames(specs []ActionSpec) []string {
	names := []string{}
	for _, s := range specs {
		names = append(names, s.Name)
	}
	return names
}

func TestCatalog_ActionsByStageAndHours(t *testing.T) {
	cases := []struct {
		name          string
		booking, open bool
		want          []string
	}{
		{"etapa 1 abierto", false, true, []string{ActionHandoff}},
		{"etapa 1 cerrado", false, false, []string{}},
		{"etapa 2 abierto", true, true, allActions},
		{"etapa 2 cerrado", true, false, []string{ActionIdentify, ActionAppointments, ActionAnswer}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := actionNames(Catalog(c.booking, c.open))
			slices.Sort(got)
			want := slices.Clone(c.want)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("acciones = %v, esperaba %v", got, want)
			}
		})
	}
}

// checkClosed exige que cada objeto del esquema, también los anidados, sea cerrado y pida todos sus campos.
func checkClosed(t *testing.T, path string, node any) {
	t.Helper()
	switch n := node.(type) {
	case map[string]any:
		if n["type"] == "object" {
			if extra, ok := n["additionalProperties"].(bool); !ok || extra {
				t.Errorf("%s: falta additionalProperties:false", path)
			}
			props, _ := n["properties"].(map[string]any)
			required, _ := n["required"].([]any)
			if len(required) != len(props) {
				t.Errorf("%s: %d propiedades y %d obligatorias", path, len(props), len(required))
			}
			for _, r := range required {
				if _, ok := props[r.(string)]; !ok {
					t.Errorf("%s: obligatoria desconocida %v", path, r)
				}
			}
		}
		for k, v := range n {
			checkClosed(t, path+"."+k, v)
		}
	case []any:
		for _, v := range n {
			checkClosed(t, path+"[]", v)
		}
	}
}

func TestCatalog_SchemasAreClosed(t *testing.T) {
	for _, spec := range Catalog(true, true) {
		var schema map[string]any
		if err := json.Unmarshal(spec.Schema, &schema); err != nil {
			t.Fatalf("%s: esquema ilegible: %v", spec.Name, err)
		}
		if schema["type"] != "object" {
			t.Errorf("%s: type = %v, esperaba object", spec.Name, schema["type"])
		}
		checkClosed(t, spec.Name, schema)
		if spec.Description == "" {
			t.Errorf("%s: sin descripción", spec.Name)
		}
		if spec.Timeout <= replyDeadline {
			t.Errorf("%s: plazo %s, debe superar los %s en que responde Do", spec.Name, spec.Timeout, replyDeadline)
		}
	}
}

func TestCatalog_HandoffReasonsAreAClosedList(t *testing.T) {
	var schema struct {
		Properties struct {
			Motivo struct {
				Enum []string `json:"enum"`
			} `json:"motivo"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(Catalog(false, true)[0].Schema, &schema); err != nil {
		t.Fatal(err)
	}
	if want := []string{"agendar", "resultados", "siau", "otro"}; !slices.Equal(schema.Properties.Motivo.Enum, want) {
		t.Errorf("motivo = %v, esperaba %v", schema.Properties.Motivo.Enum, want)
	}
}

func TestInstructions_MentionOnlyOfferedActions(t *testing.T) {
	for _, booking := range []bool{false, true} {
		for _, open := range []bool{false, true} {
			text := Instructions(booking, open, "Lunes a Viernes", "600 000 0000", "300 000 0000", testPhone)
			offered := actionNames(Catalog(booking, open))
			for _, name := range allActions {
				if got, want := strings.Contains(text, name), slices.Contains(offered, name); got != want {
					t.Errorf("booking=%v open=%v: menciona %s = %v, esperaba %v", booking, open, name, got, want)
				}
			}
		}
	}
}

func TestInstructions_CoreRules(t *testing.T) {
	const greeting = "Hola, soy el asistente virtual con inteligencia artificial de Neurodx. Esta llamada se graba. ¿En qué te ayudo?"
	for _, open := range []bool{false, true} {
		text := Instructions(true, open, "Lunes a Viernes de 7:00 a.m. a 6:00 p.m.", "600 000 0000", "300 000 0000", testPhone)
		for _, want := range []string{
			greeting, "una sola pregunta", "repítelo", "123", "consejo médico", "Say", "600 000 0000",
			"Lunes a Viernes de 7:00 a.m. a 6:00 p.m.",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("open=%v: falta %q", open, want)
			}
		}
		if strings.Contains(text, "..") {
			t.Errorf("open=%v: dos puntos seguidos tras el horario", open)
		}
	}
}

func TestInstructions_ClosedDoesNotOfferWhatsApp(t *testing.T) {
	text := Instructions(false, false, "Lunes a Viernes", "600 000 0000", "300 000 0000", testPhone)
	if strings.Contains(text, "300 000 0000") {
		t.Error("fuera de horario no se debe ofrecer el WhatsApp")
	}
	if !strings.Contains(text, "fuera del horario") {
		t.Error("fuera de horario debe decirlo")
	}
}

// Sin horario que nombrar (cerrado toda la semana) ni teléfonos, el texto no deja huecos.
func TestInstructions_WithoutOptionalData(t *testing.T) {
	for _, booking := range []bool{false, true} {
		for _, open := range []bool{false, true} {
			text := Instructions(booking, open, "", "", "", "")
			for _, bad := range []string{"  ", " .", " ,", ": \n", "\n\n", "«»"} {
				if strings.Contains(text, bad) {
					t.Errorf("booking=%v open=%v: quedó un hueco %q en:\n%s", booking, open, bad, text)
				}
			}
		}
	}
}

func TestInstructions_CallerMobile(t *testing.T) {
	const mobile = "+573000004567"
	for _, booking := range []bool{false, true} {
		with := Instructions(booking, true, "", "", "", mobile)
		if !strings.Contains(with, "¿te escribo al WhatsApp que termina en 45 67?") || !strings.Contains(with, "`telefono` vacío") {
			t.Errorf("con celular debe decir cómo termina y confirmarlo:\n%s", with)
		}
		for _, leak := range []string{mobile, "3000004567", "04567", "0 45 67"} {
			if strings.Contains(with, leak) {
				t.Errorf("solo van las cuatro últimas cifras, salió %q", leak)
			}
		}
		if strings.Contains(with, "No llegó") {
			t.Error("con celular no debe decir que no llegó")
		}

		without := Instructions(booking, true, "", "", "", "")
		if !strings.Contains(without, "No llegó") || strings.Contains(without, "termina en") ||
			strings.Contains(without, "el número desde el que llama u otro") {
			t.Errorf("sin celular debe pedirlo y no ofrecer el que no llegó:\n%s", without)
		}

		// Fuera de horario no hay paso a WhatsApp: tampoco se habla del celular.
		for _, caller := range []string{mobile, ""} {
			if closed := Instructions(booking, false, "", "", "", caller); strings.Contains(closed, "45 67") || strings.Contains(closed, "No llegó") {
				t.Errorf("cerrado no debe hablar del celular:\n%s", closed)
			}
		}
	}
}
