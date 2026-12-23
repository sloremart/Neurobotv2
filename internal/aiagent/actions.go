package aiagent

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Nombres de las acciones del modelo: son las ÚNICAS que puede pedir.
const (
	actionReturnToBot = "devolver_al_bot"
	actionHandOff     = "pasar_a_persona"
	actionEnd         = "terminar"
	actionReturnMenu  = "ver_menu_retorno"
	actionReadOrder   = "leer_orden"
)

// Filas de la bitácora (ai_agent_actions) que no son acciones del modelo.
const (
	// actionTurn es un turno del modelo (converse): detalle = llamadas al modelo, ms = duración.
	actionTurn = "turno"
	// actionBlocked es un texto que el guard no dejó salir: detalle = GuardCategory.
	actionBlocked = "bloqueado"
)

// tools es el catálogo de acciones que se declara al modelo; leer_orden, solo con la posible mala
// lectura (con los demás motivos de la orden decideOrderCode siempre pasaría a una persona).
func tools(reason string) []llm.Tool {
	list := []llm.Tool{
		{
			Name: actionReturnToBot,
			Description: "Devuelve la conversación al bot en el paso donde se quedó el paciente, eligiendo una opción " +
				"del menú de retorno (consúltalo con ver_menu_retorno). Si la opción pide un dato, va en valores.",
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"opcion":{"type":"string","description":"El campo valor de una opción del menú de retorno"},` +
				`"valores":{"type":"object","description":"El dato de la opción, si lo pide: {\"dato\":\"…\"}"},` +
				`"mensaje":{"type":"string","description":"Opcional: una sola frase corta para el paciente, en español, solo si necesita saber qué sigue; no repitas lo que el bot va a preguntar"}},` +
				`"required":["opcion"]}`),
		},
		{
			Name:        actionHandOff,
			Description: "Pasa la conversación a una persona del equipo, con un resumen breve del caso para ella.",
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"resumen":{"type":"string","description":"Qué necesita el paciente, qué se aclaró y qué contestó, en pocas frases"},` +
				`"mensaje":{"type":"string","description":"Opcional: frase corta para el paciente, en español y dirigida a él; es lo único que le llega"}` + `},` +
				`"required":["resumen"]}`),
		},
		{
			Name:        actionEnd,
			Description: "Deja al paciente en el menú principal del bot: cuando ya no necesita nada más o quiere volver al menú.",
			Schema:      json.RawMessage(`{"type":"object","properties":{` + `"mensaje":{"type":"string","description":"Opcional: frase corta para el paciente, en español y dirigida a él; es lo único que le llega"}` + `}}`),
		},
		{
			Name:        actionReturnMenu,
			Description: "Muestra el menú de retorno del paso donde se quedó el paciente (opciones y dato que piden).",
			Schema:      json.RawMessage(`{"type":"object","properties":{}}`),
		},
	}
	if reason == sm.EscalationReasonCupsPossibleMisread {
		list = append(list, llm.Tool{
			Name: actionReadOrder,
			Description: "Pide una segunda lectura del código de la orden médica. El bot decide con esa lectura: " +
				"si el código queda seguro, devuelve al paciente al bot con él; si no, le pide otra foto o pasa el caso a una persona. " +
				"Úsala cuando la duda sea el código de la orden y el paciente ya no tenga nada más que aclarar.",
			Schema: json.RawMessage(`{"type":"object","properties":{}}`),
		})
	}
	return list
}

// errUnknownOption es una opción que no está en el menú de retorno del paso.
var errUnknownOption = errors.New("la opción no está en el menú de retorno; consúltalo con ver_menu_retorno")

// listValueHint dice qué va en un campo de lista: el paso no acepta el nombre.
const listValueHint = "el dato es el valor (el número) de una opción de la lista que vio el paciente, no su nombre"

// notUsableError explica por qué una opción del menú no sirve tal cual y qué hacer; no cuenta como acción
// inválida: el modelo la corrige en la misma vuelta.
type notUsableError string

func (e notUsableError) Error() string { return string(e) }

const (
	errPersonOnlyOption = notUsableError("esa opción solo la puede elegir una persona: usa terminar para dejar al paciente en el menú principal, o pasar_a_persona")
	errMissingValue     = notUsableError(`esa opción exige un dato: ponlo en valores como {"dato":"…"}; si no lo sabes, pregúntaselo al paciente`)
	errNotInList        = notUsableError(listValueHint + ". Consúltalo con ver_menu_retorno o pregúntaselo al paciente")
)

// returnArgs son los argumentos de devolver_al_bot.
type returnArgs struct {
	Option string          `json:"opcion"`
	Values json.RawMessage `json:"valores,omitempty"`
	// Message es la frase opcional para el paciente que sale antes de lo que envíe el bot.
	Message string `json:"mensaje,omitempty"`
}

// parseReturn lee y valida devolver_al_bot contra el menú de retorno del paso.
func parseReturn(raw json.RawMessage, sess *session.Session, step string) (returnArgs, error) {
	var a returnArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return a, errors.New("argumentos que no son JSON válido")
	}
	opt, ok := sm.ResolveReturnValue(sess, step, a.Option)
	switch {
	case !ok:
		return a, errUnknownOption
	case !assistantCanUse(opt):
		return a, errPersonOnlyOption
	case needsValue(opt, step) && !hasValue(a.Values):
		return a, errMissingValue
	case needsValue(opt, step):
		var err error
		a.Values, err = listValue(sess, step, a.Values)
		return a, err
	}
	return a, nil
}

// listValue traduce, en un paso de lista, el nombre exacto de una opción a su valor, que es lo único que el
// paso acepta; un nombre repetido o que no está es errNotInList. Lo demás pasa tal cual y lo juzga el bot.
func listValue(sess *session.Session, step string, raw json.RawMessage) (json.RawMessage, error) {
	field, _ := sm.ReturnInputField(sess, step)
	var fields map[string]any
	if len(field.Options) == 0 || json.Unmarshal(raw, &fields) != nil || len(fields) != 1 {
		return raw, nil //nolint:nilerr // otra forma: la juzga el bot
	}
	var written string
	for _, v := range fields {
		text, ok := v.(string)
		if !ok {
			return raw, nil
		}
		written = strings.TrimSpace(text)
	}
	value, matches := "", 0
	for _, o := range field.Options {
		if o.Value == written {
			return raw, nil
		}
		if sm.NormalizeButtonTitle(o.Label) == sm.NormalizeButtonTitle(written) {
			value, matches = o.Value, matches+1
		}
	}
	if matches != 1 {
		return nil, errNotInList
	}
	return json.Marshal(map[string]string{sm.InputFieldKey: value})
}

// assistantCanUse: reiniciar la conversación y cerrar el caso son decisiones de una persona.
func assistantCanUse(o sm.ReturnOption) bool { return !o.Reset && !o.Close }

// needsValue dice si la opción lleva el dato que el paso exige.
func needsValue(o sm.ReturnOption, step string) bool {
	return !o.NoInput && sm.ReturnInputRequired(step)
}

// hasValue dice si valores trae algo que no sea un texto en blanco.
func hasValue(raw json.RawMessage) bool {
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil {
		return len(raw) > 0 && string(raw) != "null" // otra forma: la juzga el bot
	}
	for _, v := range fields {
		if s, isText := v.(string); v != nil && (!isText || strings.TrimSpace(s) != "") {
			return true
		}
	}
	return false
}

// parseHandOff lee el resumen de pasar_a_persona y la frase opcional para el paciente.
func parseHandOff(raw json.RawMessage) (summary, message string, err error) {
	var a struct {
		Summary string `json:"resumen"`
		Message string `json:"mensaje"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", "", errors.New("argumentos que no son JSON válido")
	}
	return a.Summary, a.Message, nil
}

// parseEnd lee la frase opcional de despedida de terminar.
func parseEnd(raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	var a struct {
		Message string `json:"mensaje"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", errors.New("argumentos que no son JSON válido")
	}
	return a.Message, nil
}

// parseEmpty valida una acción sin argumentos (ver_menu_retorno).
func parseEmpty(raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	var a map[string]any
	if err := json.Unmarshal(raw, &a); err != nil {
		return errors.New("argumentos que no son JSON válido")
	}
	return nil
}

// menuOption es una opción de devolver_al_bot como la ve el modelo.
type menuOption struct {
	Label      string `json:"etiqueta"`
	Value      string `json:"valor"`
	NeedsValue bool   `json:"dato_obligatorio,omitempty"`
}

// returnMenuJSON es el menú de retorno del paso con SOLO las opciones que el asistente puede usar y, si el
// paso recibe un dato, su campo (clave, rótulo y ayuda).
func returnMenuJSON(sess *session.Session, step string) string {
	menu := struct {
		Step    string         `json:"paso_actual"`
		Options []menuOption   `json:"menu"`
		Field   *sm.InputField `json:"dato,omitempty"`
	}{Step: step, Options: []menuOption{}}
	for _, o := range sm.ReturnOptionsFor(sess, step) {
		if assistantCanUse(o) && o.Label != "" && o.Value != "" {
			menu.Options = append(menu.Options, menuOption{Label: o.Label, Value: o.Value, NeedsValue: needsValue(o, step)})
		}
	}
	if field, ok := sm.ReturnInputField(sess, step); ok {
		if field.Kind == sm.InputKindList && field.Help == "" {
			field.Help = listValueHint
		}
		menu.Field = &field
	}
	data, err := json.Marshal(menu)
	if err != nil {
		return "{}"
	}
	return string(data)
}
