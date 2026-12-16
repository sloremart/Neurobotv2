package handlers

import (
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/services"
)

// notProvidedMessage es lo que lee el paciente cuando su orden trae un servicio que Neuro no realiza.
const notProvidedMessage = "El monitoreo de presión positiva durante el sueño no lo realizamos en Neuro."

// notProvidedCups es la lista cerrada de servicios que Neuro no presta: código base → palabras del
// nombre leído (sin tildes ni mayúsculas) que lo confirman. «MONITOREO» solo no basta: también describe
// la polisomnografía (891704, a un dígito) y la videotelemetría.
var notProvidedCups = map[string][]string{
	"891804": {"PRESION POSITIVA", "CPAP", "BPAP"},
}

var notProvidedFolder = strings.NewReplacer("Á", "A", "É", "E", "Í", "I", "Ó", "O", "Ú", "U", "Ü", "U")

// notProvidedService dice si el CUPS leído es un servicio que Neuro no presta: su código base está en la
// lista cerrada Y el nombre leído lo confirma. Sin el nombre, no (camino de siempre).
func notProvidedService(cup services.CUPSEntry) (message string, ok bool) {
	words, listed := notProvidedCups[services.SpecialBase(cup.Code)]
	if !listed {
		return "", false
	}
	name := notProvidedFolder.Replace(strings.ToUpper(cup.Name))
	for _, w := range words {
		if strings.Contains(name, w) {
			return notProvidedMessage, true
		}
	}
	return "", false
}
