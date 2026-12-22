package aiagent

import (
	"encoding/json"
	"errors"
	"slices"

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
				`"valores":{"type":"object","description":"Datos que pide la opción, si los pide"},` +
				`"mensaje":{"type":"string","description":"Opcional: una sola frase corta para el paciente, en español, solo si necesita saber qué sigue; no repitas lo que el bot va a preguntar"}},` +
				`"required":["opcion"]}`),
		},
		{
			Name:        actionHandOff,
			Description: "Pasa la conversación a una persona del equipo, con un resumen breve del caso para ella.",
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"resumen":{"type":"string","description":"Qué necesita el paciente y qué se aclaró, en pocas frases"},` +
				`"mensaje":{"type":"string","description":"Opcional: frase corta para el paciente, en español y dirigida a él; es lo único que le llega"}` + `},` +
				`"required":["resumen"]}`),
		},
		{
			Name:        actionEnd,
			Description: "Termina la conversación y deja al paciente en el menú principal del bot.",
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
	menu := sm.BuildReturnMenu(sess, step)
	if a.Option == "" || !slices.ContainsFunc(menu.Menu, func(o sm.ReturnMenuOption) bool { return o.Valor == a.Option }) {
		return a, errUnknownOption
	}
	return a, nil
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

// returnMenuJSON es el menú de retorno del paso, como lo ve el asesor.
func returnMenuJSON(sess *session.Session, step string) string {
	data, err := json.Marshal(sm.BuildReturnMenu(sess, step))
	if err != nil {
		return "{}"
	}
	return string(data)
}
