package services

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/repository"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// MaxCupsQuantity es la cantidad máxima de un CUPS que el bot agenda solo. La cantidad la extrae
// el LLM de la orden (el «(#N)» tal cual) y cada unidad suma espacios en la agenda: sin tope, una
// orden manipulada o mal leída bloquearía media jornada de un técnico. Ninguna orden real se acerca
// a 100; por encima la revisa un agente. EMG/NC conservan además su propio tope (applyFisiatriaRules).
const MaxCupsQuantity = 100

// AgentCupsNoCodesProblem es el motivo cuando lo que el asesor escribió no trae ningún código.
// Lo comparten el comando `/bot cups` y el campo de CUPS del menú de retornos de Néctar: es el
// mismo veredicto sobre la misma gramática.
const AgentCupsNoCodesProblem = "No se encontraron códigos CUPS válidos en lo escrito (formato: 883141 o 883141:2, separados por espacios)."

// AgentCupsQuantityProblem es el motivo cuando un CUPS que escribió el asesor pasa de
// MaxCupsQuantity ("" si ninguno). Lo comparten el comando `/bot cups` y el campo de CUPS del menú
// de retornos de Néctar: rechazado ahí, el asesor lo corrige en vez de que VALIDATE_OCR se lo
// vuelva a escalar.
func AgentCupsQuantityProblem(cups []CUPSEntry) string {
	for _, c := range cups {
		if c.Quantity > MaxCupsQuantity {
			return fmt.Sprintf("La cantidad máxima por CUPS es %d (%s tiene %d).", MaxCupsQuantity, c.Code, c.Quantity)
		}
	}
	return ""
}

// AgentVideoHoursProblem es el motivo cuando el asesor escribe un video que el bot no podría agendar: sin una
// duración que exista, o de 48 o 72 horas. Solo con la casilla del video encendida ("" si no, o sin catálogo):
// apagada, todo video vuelve al asesor como siempre. La comparten el comando `/bot cups` y el campo de Néctar.
func AgentVideoHoursProblem(ctx context.Context, repo repository.ProcedureRepository, cups []CUPSEntry) string {
	if repo == nil {
		return ""
	}
	for _, c := range cups {
		if !IsVideo(c.Code) {
			continue
		}
		if !SpecialStudyBookable(ctx, repo, VideoCode(BookableVideoHours()[0])) {
			return ""
		}
		switch hours, _ := VideoHours(c); {
		case hours == 0:
			return fmt.Sprintf("Escribe %s con sus horas: por ejemplo %s para 12 horas.", SpecialBase(c.Code), VideoCode(12))
		case !slices.Contains(BookableVideoHours(), hours):
			return fmt.Sprintf("Videotelemetría de %d horas, coordínala tú: el bot solo agenda 4, 6, 12 y 24 h.", hours)
		}
	}
	return ""
}

// ParseAgentCups lee la gramática de los CUPS que escribe un asesor: tokens separados por
// espacios, cada uno `codigo` o `codigo:cantidad`. Una cantidad ausente, no numérica o menor que
// uno vale 1. El nombre queda vacío a propósito: VALIDATE_OCR lo completa desde el catálogo de
// procedimientos. Es función pura y vive aquí para que el worker (comando del asesor) y los
// pasos de la máquina (validación del campo) lean EXACTAMENTE lo mismo.
func ParseAgentCups(text string) []CUPSEntry {
	var cups []CUPSEntry
	for _, tok := range strings.FieldsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || r == ',' || r == ';' }) {
		parts := strings.SplitN(tok, ":", 2)
		code := utils.CleanReadCupCode(parts[0])
		if code == "" {
			continue
		}
		qty := 1
		if len(parts) == 2 {
			if n, err := strconv.Atoi(strings.TrimSpace(parts[1])); err == nil && n > 0 {
				qty = n
			}
		}
		cups = append(cups, CUPSEntry{Code: code, Quantity: qty})
	}
	return cups
}

// AgentUnknownCupsProblem es el motivo cuando un código que escribió el asesor no está activo en el catálogo: casi
// siempre es una errata, y sin este freno el bot la trataría como la orden del paciente. Uno que existe pero está
// inactivo solo se rechaza si no viene con otro que sirva: con él, se omite como siempre. "" si todos valen, sin
// catálogo o si no se pudo leer. Un estudio especial no se mira: inactivo, vuelve al asesor por su propio camino.
func AgentUnknownCupsProblem(ctx context.Context, repo ProcedureFinder, cups []CUPSEntry) string {
	if repo == nil {
		return ""
	}
	var unknown, inactive []string
	for _, c := range cups {
		if IsSpecialStudy(c.Code) {
			continue
		}
		codes := []string{c.Code, utils.BaseCupCode(c.Code)}
		if base, ok := utils.StripConcatenatedModifier(c.Code); ok {
			codes = append(codes, base)
		}
		known, exists := false, false
		for _, code := range codes {
			p, err := repo.FindByCode(ctx, code)
			if err != nil || p != nil && p.IsActive {
				known = true // si el catálogo no responde no se culpa al asesor
				break
			}
			exists = exists || p != nil
		}
		switch {
		case known:
		case exists:
			inactive = append(inactive, c.Code)
		default:
			unknown = append(unknown, c.Code)
		}
	}
	if len(inactive) == len(cups) {
		unknown = inactive
	}
	if len(unknown) == 0 {
		return ""
	}
	return fmt.Sprintf("Estos códigos no están activos en el catálogo del bot: %s. Revísalos y escribe de nuevo todos los CUPS de la orden.",
		strings.Join(unknown, ", "))
}

// ProcedureFinder es la parte del catálogo que busca un código.
type ProcedureFinder interface {
	FindByCode(ctx context.Context, code string) (*domain.Procedure, error)
}
