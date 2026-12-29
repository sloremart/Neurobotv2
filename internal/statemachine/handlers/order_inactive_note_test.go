package handlers

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/testutil"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// POR QUÉ SE OMITIÓ CADA CÓDIGO. «Existe pero aquí no se agenda» solo si no hay duda de que la orden pide ese
// estudio inactivo: un código viejo o mal leído puede ser de uno que Neuro sí hace.

const firmNote = "existe en el catálogo pero aquí no se agenda"

// seedCatalog es el catálogo de las migraciones, con esos códigos además inactivos.
func seedCatalog(t *testing.T, inactive ...string) []domain.Procedure {
	t.Helper()
	seed, err := testutil.CupsSeed("../../../migrations")
	if err != nil || len(seed) != 268 {
		t.Fatalf("semilla: %d filas, %v", len(seed), err)
	}
	for i := range seed {
		for _, code := range inactive {
			if seed[i].Code == code {
				seed[i].IsActive = false
			}
		}
	}
	return seed
}

func omittedNote(t *testing.T, catalog []domain.Procedure, cups ...services.CUPSEntry) string {
	t.Helper()
	res, _, _ := runValidateWith(t, catalog, cups, "", nil)
	return res.UpdateCtx["escalation_note"]
}

func TestOmittedNote_DoubtfulInactiveCodeIsNeutral(t *testing.T) {
	catalog := seedCatalog(t)
	for _, c := range []services.CUPSEntry{
		// Códigos viejos de estudios que Neuro hace con otro código.
		{Code: "29102", Name: "Neuroconduccion (cada nervio)"},
		{Code: "29101", Name: "Electromiografia (cada extremidad)"},
		{Code: "891508", Name: "NEUROCONDUCCIÓN POR CADA EXTREMIDAD (UNO O MÁS NERVIOS)"},
		{Code: "954622", Name: "POTENCIALES EVOCADOS AUDITIVOS DE TALLO CEREBRAL (24)"},
		// Un dígito mal leído: es 883101, activo.
		{Code: "883104", Name: "RESONANCIA MAGNETICA DE CEREBRO"},
	} {
		got := omittedNote(t, catalog, c)
		want := c.Code + " (código inactivo en el catálogo; la orden dice «" + truncate(c.Name, maxOrderNameRunes) + "»: verificar)"
		if strings.Contains(got, firmNote) || strings.Contains(got, "FUNCIONAL") || !strings.Contains(got, want) {
			t.Errorf("nota: %q, quería %q", got, want)
		}
	}
	// Con un activo del mismo nombre, aunque el inactivo también se llame así.
	const prostate = "ULTRASONOGRAFÍA DE PROSTATA TRANSRECTAL"
	twins := []domain.Procedure{{Code: "881502", Name: prostate}, {Code: "881503", Name: prostate, IsActive: true}}
	if got := omittedNote(t, twins, services.CUPSEntry{Code: "881502", Name: prostate}); strings.Contains(got, firmNote) {
		t.Errorf("con un activo igual: %q", got)
	}
	if got := omittedNote(t, catalog, services.CUPSEntry{Code: "883104"}); !strings.Contains(got, "883104 (código inactivo en el catálogo: verificar)") {
		t.Errorf("sin nombre leído: %q", got)
	}
}

func TestOmittedNote_SameInactiveStudyIsFirm(t *testing.T) {
	catalog := seedCatalog(t, "881434", "881435")
	for code, name := range map[string]string{
		"881434":   "ULTRASONOGRAFÍA OBSTETRICA CON PERFIL BIOFISICO",
		"881434-2": "ULTRASONOGRAFÍA OBSTETRICA CON PERFIL BIOFISICO",
		"881435":   "ECOGRAFÍA OBSTÉTRICA CON EVALUACION DE CIRCULACION PLACENTARIA Y FETAL",
	} {
		if got := omittedNote(t, catalog, services.CUPSEntry{Code: code, Name: name}); !strings.Contains(got, code+" ("+firmNote+": "+name+")") {
			t.Errorf("nota: %q", got)
		}
	}
}

// Ningún nombre de un estudio activo sale firme con un código inactivo a un dígito del suyo.
func TestOmittedNote_OneDigitPairsAreNeutral(t *testing.T) {
	catalog := seedCatalog(t)
	calls, pairs := 0, 0
	r := &cupsResolver{repo: catalogRepo(catalog, &calls)}
	for i := range catalog {
		for _, active := range catalog {
			inactive := &catalog[i]
			if inactive.IsActive || !active.IsActive || !services.CupsOneDigitApart(inactive.Code, utils.BaseCupCode(active.Code)) {
				continue
			}
			pairs++
			why := r.inactiveWhy(context.Background(), services.CUPSEntry{Code: inactive.Code, Name: active.Name}, inactive, nil)
			if strings.Contains(why, firmNote) {
				t.Errorf("%s con el nombre de %s sale firme: %q", inactive.Code, active.Code, why)
			}
		}
	}
	if pairs < 100 {
		t.Fatalf("solo %d pares", pairs)
	}
}

// Sin poder leer el catálogo activo no se afirma nada.
func TestOmittedNote_CatalogErrorsAreNeutral(t *testing.T) {
	catalog := seedCatalog(t)
	calls := 0
	cup := services.CUPSEntry{Code: "883104", Name: "RESONANCIA MAGNETICA DE CEREBRO FUNCIONAL"}
	repo := catalogRepo(catalog, &calls)
	repo.findAllActiveFn = func(context.Context) ([]domain.Procedure, error) { return nil, errors.New("caída") }
	if got := validateNote(t, repo, cup); strings.Contains(got, firmNote) || !strings.Contains(got, "verificar") {
		t.Errorf("sin catálogo activo: %q", got)
	}

	repo = catalogRepo(catalog, &calls)
	repo.findByCodeFn = func(context.Context, string) (*domain.Procedure, error) { return nil, errors.New("caída") }
	got := validateNote(t, repo, services.CUPSEntry{Code: "799999", Name: "ESTUDIO RARO"})
	if strings.Contains(got, "no está en el catálogo") || !strings.Contains(got, "799999 (no se pudo consultar en el catálogo; la orden dice «ESTUDIO RARO»: verificar)") {
		t.Errorf("consulta fallida: %q", got)
	}
}

// validateNote es la nota de VALIDATE_OCR con ese catálogo.
func validateNote(t *testing.T, repo *mockProcedureRepo, cup services.CUPSEntry) string {
	t.Helper()
	sess := partialSession([]services.CUPSEntry{cup})
	res, err := validateOCRHandler(repo, nil, nil)(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	return res.UpdateCtx["escalation_note"]
}

func TestOmittedNote_TellsEachReason(t *testing.T) {
	const functional = "RESONANCIA MAGNETICA DE CEREBRO FUNCIONAL"
	catalog := seedCatalog(t)
	got := omittedNote(t, catalog, services.CUPSEntry{Code: "883104", Name: functional},
		services.CUPSEntry{Code: "883104", Name: functional}, services.CUPSEntry{Code: "799999 ", Name: "OTRO"})
	const want = "La orden no trae ningún procedimiento que el bot pueda agendar. Códigos omitidos: " +
		"883104 (" + firmNote + ": " + functional + "), 799999 (no está en el catálogo)."
	if got != want {
		t.Errorf("nota:\n%q\nquería\n%q", got, want)
	}
	fisiatry := []domain.Procedure{{Code: "890364", Name: "CONSULTA DE CONTROL POR FISIATRIA", IsActive: true}}
	got = omittedNote(t, fisiatry, services.CUPSEntry{Code: "890364", Name: "CONSULTA DE CONTROL POR OTORRINOLARINGOLOGIA"})
	if !strings.Contains(got, "890364 (el nombre leído es de otra especialidad)") {
		t.Errorf("nota: %q", got)
	}
}

// Con nombres sin código, los omitidos van primero: el asistente solo ve el comienzo de la nota.
func TestOmittedNote_FirstInNoCodeNote(t *testing.T) {
	res, _, _ := runValidateWith(t, seedCatalog(t), []services.CUPSEntry{
		{Name: "PROCEDIMIENTO ILEGIBLE"}, {Code: "883104", Name: "RESONANCIA MAGNETICA DE CEREBRO FUNCIONAL"},
	}, "", nil)
	if got := res.UpdateCtx[sm.CtxEscalationReason]; got != sm.EscalationReasonOCRNoCode {
		t.Fatalf("motivo: %q", got)
	}
	got := res.UpdateCtx["escalation_note"]
	if !strings.HasPrefix(got, "Códigos omitidos: 883104 ("+firmNote) || !strings.Contains(got, "PROCEDIMIENTO ILEGIBLE") {
		t.Errorf("nota: %q", got)
	}
}

// Los inactivos que se hacen con otro código, o junto a otro estudio, salen neutros aun con su propio nombre.
func TestOmittedNote_ReplacedCodesAreNeutral(t *testing.T) {
	catalog := seedCatalog(t)
	pending := map[string]bool{
		"891508": true, "954621": true, "954622": true, "998702": true, "879911": true, "879205": true,
		"954627": true, "954628": true, "954629": true, "883590": true,
	}
	for _, p := range catalog {
		base := utils.BaseCupCode(p.Code)
		if _, listed := pending[base]; !listed || p.IsActive {
			continue
		}
		pending[base] = false
		got := omittedNote(t, catalog, services.CUPSEntry{Code: p.Code, Name: p.Name})
		if strings.Contains(got, firmNote) || !strings.Contains(got, p.Code+" (código inactivo en el catálogo; la orden dice «") {
			t.Errorf("%s: %q", p.Code, got)
		}
	}
	for code, missing := range pending {
		if missing {
			t.Errorf("%s no está inactivo en la semilla", code)
		}
	}
}
