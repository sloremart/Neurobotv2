package voiceagent

import "strings"

// ErrorTypes resume un fallo de envío para el log sin su texto, que puede traer el teléfono del paciente.
func ErrorTypes(err error) string {
	types, _ := errorTypes(err)
	return strings.Join(types, " > ")
}
