package nectar

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"

	"github.com/neuro-bot/neuro-bot/internal/bird"
)

// templateParamMaxRunes es el tope de un dato de plantilla en Néctar (y en Meta): 1024 caracteres.
const templateParamMaxRunes = 1024

// ErrTemplateParamInvalid dice que UN dato de la plantilla no sirve para ESE paciente (vacío, o Néctar
// lo rechazó por su contenido). Es permanente para ese envío pero NO de configuración: quien recorre una
// lista de pacientes lo salta y sigue (incidente 2026-12-15: la corrida se detuvo en el 7.º paciente).
var ErrTemplateParamInvalid = fmt.Errorf("nectar: dato de la plantilla no válido para este paciente: %w", bird.ErrPermanentSend)

// TemplateParamError es el rechazo de UN dato de ESE paciente, con lo que el aviso necesita en campos
// cortos y SIN el valor: la plantilla, el dato (nombre del marcador) y el motivo (la frase de Néctar o
// «vacío»). Detail lleva además las cuentas de Néctar para el log. Es ErrTemplateParamInvalid.
type TemplateParamError struct {
	Template    string
	Placeholder string
	Reason      string
	Detail      string
}

func (e *TemplateParamError) Error() string {
	return fmt.Sprintf("%s (%s)", ErrTemplateParamInvalid.Error(), e.Detail)
}

func (e *TemplateParamError) Unwrap() error { return ErrTemplateParamInvalid }

// templateParamFallback es el valor de un dato que llega vacío cuando hay uno razonable: así el
// recordatorio sale por WhatsApp en vez de ir al IVR. La fecha y la hora no tienen respaldo.
var templateParamFallback = map[string]string{
	"patient_name":   "paciente",
	"clinic_name":    "Neuro Electrodiagnóstico del Llano",
	"procedures":     "Procedimiento",
	"procedure_name": "Procedimiento",
}

// sanitizeTemplateParam deja un dato como WhatsApp lo admite: sin UTF-8 inválido, cada salto de línea
// (las líneas vacías se omiten) como «, », tabulaciones y controles como espacio, sin caracteres
// invisibles, sin espacios repetidos ni en los bordes, y como mucho templateParamMaxRunes.
func sanitizeTemplateParam(v string) string {
	v = strings.ToValidUTF8(v, "")
	v = strings.ReplaceAll(v, "\r\n", "\n")
	v = strings.ReplaceAll(v, "\r", "\n")
	var lines []string
	for _, line := range strings.Split(v, "\n") {
		if line = cleanTemplateLine(line); line != "" {
			lines = append(lines, line)
		}
	}
	out := strings.Join(lines, ", ")
	if r := []rune(out); len(r) > templateParamMaxRunes {
		out = strings.TrimSpace(string(r[:templateParamMaxRunes-1])) + "…"
	}
	return out
}

// cleanTemplateLine limpia una línea: invisibles fuera, controles y espacios raros como un solo espacio.
func cleanTemplateLine(line string) string {
	var b strings.Builder
	space := false
	for _, r := range line {
		switch {
		case unicode.Is(unicode.Cf, r):
			continue // ancho cero, BOM, marcas de dirección: invisibles
		case unicode.IsSpace(r) || unicode.IsControl(r):
			space = true
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	return b.String()
}

// templateRejection es el cuerpo del 400 template_parameters de Néctar: expected y received son
// CUENTAS de marcadores, placeholders los NOMBRES culpables (nunca el valor) y error la frase.
type templateRejection struct {
	Error        string   `json:"error"`
	Reason       string   `json:"reason"`
	Expected     *int     `json:"expected"`
	Received     *int     `json:"received"`
	Placeholders []string `json:"placeholders"`
}

// classifyTemplateParameters traduce el 400 template_parameters. Regla segura acordada con Néctar
// (2026-12-15): es de ESE paciente SOLO si expected == received, placeholders trae UN nombre, ese
// nombre es uno de los que se enviaron y la frase empieza por «el dato ». Cualquier otra combinación
// (faltan o sobran marcadores, plantilla que no se puede rellenar, cuerpo ilegible) es configuración.
// El error lleva el detalle sin valores ni teléfono, para el log.
func classifyTemplateParameters(raw []byte, tmpl TemplateBody) error {
	var rej templateRejection
	if err := json.Unmarshal(raw, &rej); err != nil {
		return fmt.Errorf("%w (400 template_parameters, cuerpo ilegible)", ErrTemplateRejected)
	}
	names, _ := json.Marshal(rej.Placeholders)
	if rej.Placeholders == nil {
		names = []byte("[]")
	}
	detail := fmt.Sprintf("plantilla=%s idioma=%s placeholders=%s expected=%s received=%s error=%q",
		tmpl.Name, tmpl.Language, names, intOrNone(rej.Expected), intOrNone(rej.Received), truncateRunes(rej.Error, 200))
	if rej.Expected != nil && rej.Received != nil && *rej.Expected == *rej.Received &&
		len(rej.Placeholders) == 1 && sentParam(tmpl, rej.Placeholders[0]) &&
		strings.HasPrefix(rej.Error, "el dato ") {
		return &TemplateParamError{
			Template: tmpl.Name, Placeholder: rej.Placeholders[0],
			Reason: truncateRunes(rej.Error, 200), Detail: "400 template_parameters: " + detail,
		}
	}
	return fmt.Errorf("%w (400 template_parameters: %s)", ErrTemplateRejected, detail)
}

func sentParam(tmpl TemplateBody, name string) bool {
	_, ok := tmpl.Parameters[name]
	return ok
}

func intOrNone(n *int) string {
	if n == nil {
		return "?"
	}
	return fmt.Sprint(*n)
}

func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
