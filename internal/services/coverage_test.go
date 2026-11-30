package services

import (
	"context"
	"errors"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/domain"
)

type fakePrices map[string]float64

func (f fakePrices) FindPrice(_ context.Context, cup, _ string) (*float64, error) {
	if cup == "ERR" {
		return nil, errors.New("caída")
	}
	if p, ok := f[cup]; ok {
		return &p, nil
	}
	return nil, nil
}

type fakeEntities struct{}

func (fakeEntities) FindActive(context.Context) ([]domain.Entity, error) { return nil, nil }
func (fakeEntities) FindActiveByCategory(context.Context, string) ([]domain.Entity, error) {
	return nil, nil
}

func (fakeEntities) FindByCode(_ context.Context, code string) (*domain.Entity, error) {
	return &domain.Entity{Code: code, PriceType: "15"}, nil
}

func (fakeEntities) GetCodeByIndexAndCategory(context.Context, int, string) (string, error) {
	return "", nil
}

// Doble validación de la lista de espera: cubre si ALGUNO tiene precio > 0; (false, nil) solo si
// todos se revisaron sin convenio; un fallo sin ninguno cubierto es error (no «sin convenio»).
func TestAnyCupCoveredByContract(t *testing.T) {
	prices := fakePrices{"A": 0, "B": 120000}
	for _, tc := range []struct {
		name    string
		cups    []string
		covered bool
		wantErr bool
	}{
		{"alguno cubierto", []string{"A", "B"}, true, false},
		{"precio 0", []string{"A"}, false, false},
		{"sin precio", []string{"X"}, false, false},
		{"fallo sin cubierto", []string{"A", "ERR"}, false, true},
		{"fallo pero otro cubierto", []string{"ERR", "B"}, true, false},
	} {
		got, err := AnyCupCoveredByContract(context.Background(), prices, fakeEntities{}, "13", tc.cups)
		if got != tc.covered || (err != nil) != tc.wantErr {
			t.Errorf("%s: covered=%v err=%v", tc.name, got, err)
		}
	}
}
