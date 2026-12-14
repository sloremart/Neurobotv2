package bird

import (
	"errors"
	"log/slog"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// ErrOutboundNotWhitelisted indica que la lista de salida de pruebas está activa (TESTING_OUTBOUND_WHITELIST_ONLY)
// y el teléfono no está en TESTING_WHITELIST_PHONES. No se llamó a ningún proveedor.
var ErrOutboundNotWhitelisted = errors.New("teléfono fuera de la lista de salida de pruebas")

// SetOutboundAllowed fija el filtro de salida proactiva (plantillas, aperturas con plantilla y
// llamadas IVR). nil = sin filtro (producción). Existe para probar plantillas en local contra una
// réplica de producción sin que el programador le escriba a un paciente real.
func (c *Client) SetOutboundAllowed(allowed func(phone string) bool) { c.outboundAllowed = allowed }

// outboundBlocked dice si un envío proactivo a phone se corta por la lista de salida. Una clave de
// sesión de Néctar no se filtra: esa conversación ya existe y su contacto pasó el filtro de entrada.
func (c *Client) outboundBlocked(phone string) bool {
	if c == nil || c.outboundAllowed == nil || strings.HasPrefix(phone, nectarPhonePrefix) {
		return false
	}
	if c.outboundAllowed(phone) {
		return false
	}
	slog.Info("lista de salida de pruebas: envío proactivo descartado", "to", utils.MaskPhone(phone))
	return true
}
