// Package orderrules implementa aiagent.OrderRules con las MISMAS reglas del catálogo que
// VALIDATE_OCR (services y el catálogo de procedimientos). Vive fuera de internal/aiagent porque
// services depende de Néctar, y el núcleo del asistente no debe conocerlo (TestImports_NoProviderOrWorker).
package orderrules

import (
	"context"
	"strings"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// ProcedureFinder es la parte del catálogo que hace falta (repository.ProcedureRepository la cumple).
type ProcedureFinder interface {
	FindByCode(ctx context.Context, code string) (*domain.Procedure, error)
}

// Rules son las reglas del catálogo de hoy para leer_orden.
type Rules struct {
	catalog ProcedureFinder
}

// New crea las reglas sobre el catálogo.
func New(catalog ProcedureFinder) Rules { return Rules{catalog: catalog} }

// ActiveProcedureName busca el código y, si no está activo y trae sufijo, su código base (como
// findActiveProcedure de VALIDATE_OCR). Un fallo del catálogo es error, nunca «activo».
func (r Rules) ActiveProcedureName(ctx context.Context, code string) (string, bool, error) {
	code = strings.TrimSpace(code)
	p, err := r.catalog.FindByCode(ctx, code)
	if err != nil {
		return "", false, err
	}
	if p != nil && p.IsActive {
		return p.Name, true, nil
	}
	if base := utils.BaseCupCode(code); base != code {
		bp, err := r.catalog.FindByCode(ctx, base)
		if err != nil {
			return "", false, err
		}
		if bp != nil && bp.IsActive {
			return bp.Name, true, nil
		}
	}
	return "", false, nil
}

// NamesConflict es services.CupsNamesConflict.
func (Rules) NamesConflict(read, catalog string) bool {
	return services.CupsNamesConflict(read, catalog)
}

// SameProcedure es services.CompareCupsNames == services.CupsNamesEqual.
func (Rules) SameProcedure(read, catalog string) bool {
	return services.CompareCupsNames(read, catalog) == services.CupsNamesEqual
}

// OtherSpecialty es services.OCRSpecialtyMismatch.
func (Rules) OtherSpecialty(read, catalog string) bool {
	return services.OCRSpecialtyMismatch(read, catalog)
}

// HasDiagnosisMarker es services.HasDiagnosisMarker.
func (Rules) HasDiagnosisMarker(read string) bool { return services.HasDiagnosisMarker(read) }
