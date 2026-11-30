package services

import (
	"context"
	"fmt"

	"github.com/neuro-bot/neuro-bot/internal/repository"
)

// CupCoveredByContract dice si el contrato (o entidad) cubre el CUPS: precio > 0 en el manual de
// tarifas del contrato. Un fallo técnico (sin manual, sin precio legible) es error, no «sin convenio».
func CupCoveredByContract(ctx context.Context, prices repository.PriceRepository, entities repository.EntityRepository, contractCode, cup string) (bool, error) {
	if prices == nil || entities == nil {
		return false, fmt.Errorf("repos no disponibles")
	}
	if contractCode == "" {
		return false, fmt.Errorf("sin contrato/entidad")
	}
	entity, err := entities.FindByCode(ctx, contractCode)
	if err != nil {
		return false, fmt.Errorf("entidad: %w", err)
	}
	if entity == nil || entity.PriceType == "" {
		return false, fmt.Errorf("entidad sin manual")
	}
	price, err := prices.FindPrice(ctx, cup, entity.PriceType)
	if err != nil {
		return false, fmt.Errorf("findprice: %w", err)
	}
	return price != nil && *price > 0, nil
}

// AnyCupCoveredByContract dice si el contrato cubre ALGUNO de los CUPS (un grupo EMG/NC puede tener
// el primario en 0 y el alternativo cubierto). El contrato efectivo sigue la regla MRC
// (EffectiveContractForCups). (false, nil) solo si todos se revisaron sin convenio; si alguno falló
// y ninguno quedó cubierto, devuelve el error.
func AnyCupCoveredByContract(ctx context.Context, prices repository.PriceRepository, entities repository.EntityRepository, contractCode string, cups []string) (bool, error) {
	contract := EffectiveContractForCups(contractCode, cups)
	var lastErr error
	for _, cup := range cups {
		covered, err := CupCoveredByContract(ctx, prices, entities, contract, cup)
		if err != nil {
			lastErr = err
			continue
		}
		if covered {
			return true, nil
		}
	}
	return false, lastErr
}
