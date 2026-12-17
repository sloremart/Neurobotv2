package handlers

import (
	"slices"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

func TestNotProvidedService(t *testing.T) {
	cases := []struct {
		code, name string
		want       bool
	}{
		{"891804", "MONITOREO DE PRESIÓN POSITIVA CONTINUA", true},
		{"891804", "titulación CPAP", true},
		{"891804", "Titulacion de BPAP", true},
		{"891804", "MONITOREO POLISOMNOGRAFICO", false},
		{"891804", "", false},
		{"891704", "presión positiva", false},
	}
	for _, c := range cases {
		msg, ok := notProvidedService(services.CUPSEntry{Code: c.code, Name: c.name})
		if ok != c.want {
			t.Errorf("%s %q: ok = %v, want %v", c.code, c.name, ok, c.want)
		}
		if ok && !strings.Contains(msg, "no lo realizamos en Neuro") {
			t.Errorf("mensaje = %q", msg)
		}
	}
}

var notProvidedCatalog = []domain.Procedure{
	{Code: "883101", Name: "RESONANCIA MAGNETICA DE CEREBRO SIMPLE", IsActive: true},
}

var cpapEntry = services.CUPSEntry{Code: "891804", Name: "MONITOREO DE PRESION POSITIVA CONTINUA", Quantity: 1}

func TestValidateOCR_891804Only_ClosesWithoutAgent(t *testing.T) {
	res, sink := runDx(t, notProvidedCatalog, []services.CUPSEntry{cpapEntry})
	if res.NextState != sm.StateTerminated {
		t.Fatalf("estado = %s", res.NextState)
	}
	if txt := firstText(t, res); !strings.Contains(txt, "El monitoreo de presión positiva durante el sueño no lo realizamos en Neuro.") {
		t.Errorf("texto = %q", txt)
	}
	ev := sink.FindStep("agendar", "servicio_no_prestado")
	if ev == nil {
		t.Fatal("falta el evento servicio_no_prestado")
	}
	if len(ev.Attrs) != 1 || ev.Attrs["cups"] != "891804" {
		t.Errorf("attrs = %v", ev.Attrs)
	}
}

func TestValidateOCR_891804WithOthers_Continues(t *testing.T) {
	res, _ := runDx(t, notProvidedCatalog, []services.CUPSEntry{
		cpapEntry, {Code: "883101", Name: "RESONANCIA MAGNETICA DE CEREBRO SIMPLE", Quantity: 1},
	})
	if got := validatedCodes(t, res); !slices.Equal(got, []string{"883101"}) {
		t.Fatalf("CUPS = %v (estado %s)", got, res.NextState)
	}
	if txt := firstText(t, res); !strings.Contains(txt, "no lo realizamos en Neuro") {
		t.Errorf("el aviso va primero: %q", txt)
	}
}

func TestValidateOCR_891804WithSkipped_GoesToAgent(t *testing.T) {
	res, _ := runDx(t, notProvidedCatalog, []services.CUPSEntry{
		cpapEntry, {Code: "879900", Name: "TOMOGRAFIA COMPUTADA COMO GUIA PARA PROCEDIMIENTOS", Quantity: 1},
	})
	if res.NextState != sm.StateEscalateToAgent {
		t.Fatalf("estado = %s", res.NextState)
	}
	if txt := firstText(t, res); !strings.Contains(txt, "no lo realizamos en Neuro") {
		t.Errorf("el aviso va primero: %q", txt)
	}
}

// Sin el nombre que lo confirme, 891804 sigue el camino de siempre (aquí, fuera del catálogo: se omite).
func TestValidateOCR_891804WithoutNameTakesTheOldPath(t *testing.T) {
	res, sink := runDx(t, notProvidedCatalog, []services.CUPSEntry{{Code: "891804", Name: "MONITOREO POLISOMNOGRAFICO", Quantity: 1}})
	if res.NextState != sm.StateEscalateToAgent {
		t.Fatalf("estado = %s", res.NextState)
	}
	if sink.FindStep("agendar", "servicio_no_prestado") != nil {
		t.Error("no debe avisar sin el nombre")
	}
}

// Solo 891804 más algo que el asesor debe ver (un nombre sin leer o un código de diagnóstico): no se
// cierra solo; va al asesor y el aviso de «no lo realizamos» sigue delante.
func TestValidateOCR_891804WithUnreadOrDiagnosis_GoesToAgent(t *testing.T) {
	for name, other := range map[string]services.CUPSEntry{
		"nombre sin leer":       {Code: "", Name: "ESTUDIO QUE NO EXISTE EN EL CATALOGO", Quantity: 1},
		"código de diagnóstico": {Code: "M518", Name: "OTROS TRASTORNOS ESPECIFICADOS DE LOS DISCOS INTERVERTEBRALES", Quantity: 1},
	} {
		t.Run(name, func(t *testing.T) {
			res, _ := runDx(t, notProvidedCatalog, []services.CUPSEntry{cpapEntry, other})
			if res.NextState != sm.StateEscalateToAgent {
				t.Fatalf("estado = %s", res.NextState)
			}
			if txt := firstText(t, res); !strings.HasPrefix(txt, "El monitoreo de presión positiva durante el sueño no lo realizamos en Neuro.") {
				t.Errorf("el aviso va primero: %q", txt)
			}
		})
	}
}
