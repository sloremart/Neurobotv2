package handlers

import (
	"context"
	"regexp"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// POR QUÉ SE OMITIÓ UN CÓDIGO DE LA ORDEN, para el asesor y el asistente. Solo es texto de la nota: qué se omite
// lo decide VALIDATE_OCR.

// aiagent/instructions.go cita omittedInactive y «verificar» (omittedToCheck).
const (
	omittedInactive       = "existe en el catálogo pero aquí no se agenda"
	omittedUnknown        = "no está en el catálogo"
	omittedOtherSpecialty = "el nombre leído es de otra especialidad"
	omittedShort          = "tiene menos de seis cifras y no está en el catálogo: pudo leerse mal"
)

// plainCupsCode es un CUPS de seis dígitos, con su cantidad o sin ella.
var plainCupsCode = regexp.MustCompile(`^\d{6}(-\d+)?$`)

// shortCupsCode es un número de menos de seis cifras: un CUPS tiene seis, salvo unos pocos viejos del catálogo.
var shortCupsCode = regexp.MustCompile(`^(?:\d[. ]*){1,5}(-\d+)?$`)

// replacedCupsCodes son los códigos base inactivos de estudios que Neuro sí hace: se hacen con otro código o van
// junto a otro estudio (la sedación).
var replacedCupsCodes = map[string]bool{
	"891508": true, "954621": true, "954622": true, "954627": true, "954628": true, "954629": true,
	"879205": true, "879911": true, "883590": true, "998702": true,
}

// omittedCode es un código omitido. El porqué se calcula solo si la orden acaba en una nota.
type omittedCode struct {
	code string
	why  func() string
}

// omittedToCheck es el porqué cuando no se sabe si el estudio de la orden se hace aquí.
func omittedToCheck(what, readName string) string {
	if name := oneLine(readName); name != "" {
		what += "; la orden dice «" + truncate(name, maxOrderNameRunes) + "»"
	}
	return what + ": verificar"
}

// inactiveWhy es el porqué de un código que solo está inactivo. Afirma que el estudio no se agenda solo si la orden
// lo nombra igual que esa fila y ningún estudio activo puede ser el mismo: un código viejo o mal leído puede ser de
// uno que Neuro sí hace.
func (r *cupsResolver) inactiveWhy(ctx context.Context, cup services.CUPSEntry, inactive *domain.Procedure, lookupErr error) string {
	code := strings.TrimSpace(cup.Code)
	if lookupErr == nil && plainCupsCode.MatchString(code) && !replacedCupsCodes[utils.BaseCupCode(code)] &&
		services.CompareCupsNames(cup.Name, inactive.Name) == services.CupsNamesEqual &&
		len(r.activeCatalog(ctx)) > 0 && len(r.sameByName(ctx, cup, "")) == 0 {
		return omittedInactive + ": " + oneLine(inactive.Name)
	}
	return omittedToCheck("código inactivo en el catálogo", cup.Name)
}

// unusableWhy es el porqué de un código que la resolución descartó. proc es su fila activa, si la tiene.
func unusableWhy(cup services.CUPSEntry, proc *domain.Procedure, lookupErr error) string {
	switch {
	case proc != nil:
		return omittedOtherSpecialty
	case lookupErr != nil:
		return omittedToCheck("no se pudo consultar en el catálogo", cup.Name)
	}
	return omittedUnknown
}
