package handlers

import (
	"slices"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

const pediatricControl = "CONSULTA DE CONTROL O DE SEGUIMIENTO POR ESPECIALISTA EN NEUROLOGÍA PEDIÁTRICA"

// Un código activo que contradice el nombre leído: el asesor ve el único procedimiento a un dígito con ese nombre, como
// posibilidad. Ni se corrige, ni lo ve el paciente, ni es candidato del asistente, ni cambia el paso o el motivo.
func TestValidateOCR_ContradictionSuggestsTheOneDigitTwinToTheAdvisor(t *testing.T) {
	catalog := seedCatalog(t)
	for _, name := range []string{pediatricControl, "CONTROL NEUROLOGIA PEDIATRICA"} {
		cup := services.CUPSEntry{Code: "890275", Name: name, Quantity: 1}
		res, _, _ := runValidateWith(t, catalog, []services.CUPSEntry{cup}, testOrderURL, &fakeCupsReader{code: "890375"})
		if res.NextState != sm.StateEscalateToAgent || res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonCupsPossibleMisread {
			t.Fatalf("%s: %s / %q", name, res.NextState, res.UpdateCtx[sm.CtxEscalationReason])
		}
		note := res.UpdateCtx["escalation_note"]
		if !strings.Contains(note, "890375 «CONSULTA DE CONTROL") || !strings.Contains(note, "sin confirmar") {
			t.Errorf("%s: el asesor debe ver la sugerencia: %q", name, note)
		}
		if plain := sm.WithoutAdvisorHints(note); strings.Contains(plain, "890375") ||
			plain != cupsConflictNote(cup, "CONSULTA DE PRIMERA VEZ POR ESPECIALISTA EN NEUROLOGÍA PEDIÁTRICA") {
			t.Errorf("%s: sin la sugerencia, la nota es la de siempre: %q", name, plain)
		}
		if strings.Contains(messagesText(res), "890375") || len(corrections(t, res)) != 0 || res.UpdateCtx["ocr_cups_json"] != "" {
			t.Errorf("%s: ni al paciente ni a la orden: %q %v", name, messagesText(res), res.UpdateCtx)
		}
	}
}

// Sin un único candidato a un dígito con el mismo nombre, la nota queda como siempre.
func TestValidateOCR_ContradictionWithoutOneTwinHasNoSuggestion(t *testing.T) {
	seed := seedCatalog(t)
	twice := append(slices.Clone(seed), domain.Procedure{Code: "890175", Name: pediatricControl, IsActive: true})
	without := slices.DeleteFunc(slices.Clone(seed), func(p domain.Procedure) bool { return p.Code == "890375" })
	for label, c := range map[string]struct {
		catalog []domain.Procedure
		name    string
	}{
		"dos a un dígito":  {twice, pediatricControl},
		"ninguno":          {without, pediatricControl},
		"nombre parecido":  {seed, "CONTROL NEUROPEDIATRIA Y OTRA COSA"},
		"no dice de quién": {seed, "CONSULTA DE CONTROL"},
	} {
		res, _, _ := runValidateWith(t, c.catalog, []services.CUPSEntry{{Code: "890275", Name: c.name, Quantity: 1}}, "", nil)
		if note := res.UpdateCtx["escalation_note"]; note == "" || note != sm.WithoutAdvisorHints(note) {
			t.Errorf("%s: %s %q", label, res.NextState, note)
		}
	}
}

// Un código fuera del catálogo que la segunda lectura confirma se omite como siempre; el asesor ve además el gemelo.
func TestValidateOCR_DiscardedCodeSuggestsTheTwinToTheAdvisor(t *testing.T) {
	cups := []services.CUPSEntry{{Code: "890385", Name: pediatricControl, Quantity: 1}}
	res, _, _ := runValidateWith(t, seedCatalog(t), cups, testOrderURL, &fakeCupsReader{code: "890385"})
	note := res.UpdateCtx["escalation_note"]
	if res.UpdateCtx[sm.CtxEscalationReason] != sm.EscalationReasonNoValidCups || !strings.Contains(note, "890375 «") {
		t.Errorf("%q: %q", res.UpdateCtx[sm.CtxEscalationReason], note)
	}
	if want := noValidCupsNote([]omittedCode{{"890385", func() string { return omittedUnknown }}}, nil); sm.WithoutAdvisorHints(note) != want {
		t.Errorf("sin la sugerencia, la de siempre: %q", note)
	}
}

// Un código que ya está en la orden no se sugiere, venga leído, sin código o corregido en un renglón posterior.
func TestValidateOCR_TwinAlreadyInTheOrderIsNotSuggested(t *testing.T) {
	doubtful := services.CUPSEntry{Code: "890275", Name: pediatricControl, Quantity: 1}
	for label, other := range map[string]services.CUPSEntry{
		"leído":      {Code: "890375", Name: pediatricControl, Quantity: 1},
		"sin código": {Name: pediatricControl, Quantity: 1},
		"corregido":  {Code: "890385", Name: pediatricControl, Quantity: 1},
	} {
		res, _, _ := runValidateWith(t, seedCatalog(t), []services.CUPSEntry{doubtful, other}, "", nil)
		note := res.UpdateCtx["escalation_note"]
		if !strings.Contains(note, "890275") || note != sm.WithoutAdvisorHints(note) {
			t.Errorf("%s: %s %q", label, res.NextState, note)
		}
	}
}

// Con el contraste dudoso no hay sugerencia, aunque otro código a un dígito tenga ese mismo nombre.
func TestValidateOCR_UnclearContrastHasNoSuggestion(t *testing.T) {
	const unclear = "RESONANCIA MAGNETICA DE CEREBRO SIMPLE O CONTRASTADO"
	catalog := append(slices.Clone(resolveCatalog), domain.Procedure{Code: "883102", Name: unclear, IsActive: true})
	cup := services.CUPSEntry{Code: "883101", Name: unclear, Quantity: 1}
	calls := 0
	if (&cupsResolver{repo: catalogRepo(catalog, &calls)}).twinHint(t.Context(), cup) == "" {
		t.Fatal("el caso no sirve: aquí tiene que haber un gemelo")
	}
	res, _, _ := runValidateWith(t, catalog, []services.CUPSEntry{cup}, "", nil)
	if note := res.UpdateCtx["escalation_note"]; note != cupsContrastUnclearNote(cup, "RESONANCIA MAGNETICA DE CEREBRO") {
		t.Errorf("la nota queda como siempre: %q", note)
	}
}
