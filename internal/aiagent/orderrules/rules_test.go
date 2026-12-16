package orderrules

import (
	"context"
	"errors"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/aiagent"
	"github.com/neuro-bot/neuro-bot/internal/domain"
)

type fakeFinder map[string]*domain.Procedure

func (f fakeFinder) FindByCode(_ context.Context, code string) (*domain.Procedure, error) {
	if code == "boom" {
		return nil, errors.New("caído")
	}
	return f[code], nil
}

var _ aiagent.OrderRules = Rules{}

func TestActiveProcedureName(t *testing.T) {
	r := New(fakeFinder{
		"883101": {Code: "883101", Name: "RESONANCIA MAGNETICA DE CEREBRO", IsActive: true},
		"883102": {Code: "883102", Name: "RESONANCIA MAGNETICA DE SILLA TURCA", IsActive: false},
		"891509": {Code: "891509", Name: "ELECTROMIOGRAFIA", IsActive: true},
	})
	cases := []struct {
		code, name string
		ok         bool
	}{
		{"883101", "RESONANCIA MAGNETICA DE CEREBRO", true},
		{"883102", "", false},                   // inactivo
		{"883109", "", false},                   // fuera del catálogo
		{"891509-16", "ELECTROMIOGRAFIA", true}, // con sufijo: su base, como VALIDATE_OCR
	}
	for _, c := range cases {
		name, ok, err := r.ActiveProcedureName(context.Background(), c.code)
		if err != nil || ok != c.ok || name != c.name {
			t.Errorf("%s: (%q, %v, %v), quiero (%q, %v)", c.code, name, ok, err, c.name, c.ok)
		}
	}
	if _, ok, err := r.ActiveProcedureName(context.Background(), "boom"); ok || err == nil {
		t.Errorf("un fallo del catálogo es error, nunca activo: ok=%v err=%v", ok, err)
	}
}

// Las reglas son las de services (las mismas de VALIDATE_OCR).
func TestRulesDelegateToServices(t *testing.T) {
	r := New(fakeFinder{})
	if !r.NamesConflict("CONSULTA DE CONTROL NEUROLOGIA", "CONSULTA DE PRIMERA VEZ POR ESPECIALISTA EN NEUROLOGIA") {
		t.Error("primera vez frente a control es contradicción")
	}
	if !r.OtherSpecialty("CONSULTA OTORRINOLARINGOLOGIA", "CONSULTA DE PRIMERA VEZ POR ESPECIALISTA EN FISIATRIA") {
		t.Error("otra especialidad")
	}
	if !r.HasDiagnosisMarker("RM CEREBRO DX: CEFALEA") || r.HasDiagnosisMarker("RM CEREBRO") {
		t.Error("marca de diagnóstico")
	}
	if !r.SameProcedure("RESONANCIA MAGNETICA DE CEREBRO", "RESONANCIA MAGNÉTICA DE CEREBRO") ||
		r.SameProcedure("RADIOGRAFIA DE MIEMBRO INFERIOR", "RADIOGRAFIA DE MIEMBROS INFERIORES") {
		t.Error("mismo procedimiento solo con nombres iguales (por prefijo es duda)")
	}
}
