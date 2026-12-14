package voiceagent

import (
	"encoding/json"
	"time"
)

// Acciones que la IA puede pedir.
const (
	ActionHandoff      = "pasar_a_whatsapp"
	ActionIdentify     = "identificar_paciente"
	ActionStartBooking = "iniciar_agendamiento"
	ActionOrder        = "registrar_orden"
	ActionAppointments = "ver_citas"
	ActionAnswer       = "responder_paso"
)

// actionTimeout es el plazo que el proveedor le da a cada acción; Do responde antes (replyDeadline).
const actionTimeout = 20 * time.Second

// ActionSpec describe una acción para el modelo.
type ActionSpec struct {
	Name, Description string
	Schema            json.RawMessage
	Timeout           time.Duration
	Slow              bool // lee o escribe SIESA: mientras corre se dice «un momento, por favor»
}

// Esquemas de los argumentos: cerrados y con listas cerradas donde las hay. Ningún texto libre llega a SIESA: el
// código y el nombre de la orden solo se comparan con el catálogo.
const (
	noArgsSchema = `{"type":"object","properties":{},"required":[],"additionalProperties":false}`

	handoffSchema = `{
	"type":"object",
	"properties":{
		"telefono":{"type":"string","description":"Celular colombiano de 10 dígitos que la persona dictó y confirmó. Vacío para escribirle al número desde el que llama."},
		"motivo":{"type":"string","enum":["agendar","resultados","siau","otro"],"description":"Para qué sigue por WhatsApp. siau: quejas, reclamos y atención al usuario."}
	},
	"required":["telefono","motivo"],
	"additionalProperties":false}`

	identifySchema = `{
	"type":"object",
	"properties":{
		"tipo":{"type":"string","enum":["CC","TI","RC","CE","PA","PT","PE","CN","NUI","NIT","SV","DE"],"description":"Tipo de documento: CC cédula de ciudadanía, TI tarjeta de identidad, RC registro civil, CE cédula de extranjería, PA pasaporte, PT permiso por protección temporal, PE permiso especial, CN certificado de nacido vivo, NUI número único de identificación, NIT número de identificación tributaria, SV salvoconducto, DE documento extranjero."},
		"numero":{"type":"string","pattern":"^[0-9A-Za-z]+$","description":"Número de documento, sin puntos ni espacios."},
		"fecha_nacimiento":{"type":"string","pattern":"^[0-9]{4}-[0-9]{2}-[0-9]{2}$","description":"Fecha de nacimiento, AAAA-MM-DD."}
	},
	"required":["tipo","numero","fecha_nacimiento"],
	"additionalProperties":false}`

	orderSchema = `{
	"type":"object",
	"properties":{
		"procedimientos":{
			"type":"array",
			"minItems":1,
			"items":{
				"type":"object",
				"properties":{
					"codigo":{"type":"string","description":"Código del procedimiento, como lo dictó."},
					"nombre":{"type":"string","description":"Nombre del procedimiento, como lo dictó."},
					"cantidad":{"type":"integer","minimum":1}
				},
				"required":["codigo","nombre","cantidad"],
				"additionalProperties":false}}
	},
	"required":["procedimientos"],
	"additionalProperties":false}`

	answerSchema = `{
	"type":"object",
	"properties":{
		"paso":{"type":"string","description":"El StepID de la última respuesta, sin cambios."},
		"opcion":{"type":"string","description":"El ID de una de sus Options, sin cambios."}
	},
	"required":["paso","opcion"],
	"additionalProperties":false}`
)

// Catalog devuelve las acciones vigentes: booking = etapa 2 encendida; open = dentro del horario de atención.
// Fuera de horario no se agenda ni se pasa a WhatsApp; confirmar y cancelar, a cualquier hora.
func Catalog(booking, open bool) []ActionSpec {
	var specs []ActionSpec
	add := func(name, schema string, slow bool, description string) {
		specs = append(specs, ActionSpec{
			Name: name, Description: description, Schema: json.RawMessage(schema), Timeout: actionTimeout, Slow: slow,
		})
	}
	if open {
		add(ActionHandoff, handoffSchema, false,
			"Envía un mensaje de WhatsApp para que la persona siga por allí. Úsala solo cuando haya aceptado y confirmado a qué celular.")
	}
	if !booking {
		return specs
	}
	add(ActionIdentify, identifySchema, true,
		"Verifica al paciente de la cita. Pide los tres datos y repite el número de documento antes de usarla.")
	if open {
		add(ActionStartBooking, noArgsSchema, true, "Empieza a agendar una cita para el paciente ya identificado.")
		add(ActionOrder, orderSchema, true,
			"Registra los procedimientos de la orden médica tal como la persona los dictó. Nunca corrijas, completes ni propongas un código.")
	}
	add(ActionAppointments, noArgsSchema, true,
		"Lee las próximas citas del paciente ya identificado, para confirmarlas o cancelarlas.")
	add(ActionAnswer, answerSchema, true,
		"Responde la última pregunta con opciones. Úsala solo cuando la persona haya elegido.")
	return specs
}
