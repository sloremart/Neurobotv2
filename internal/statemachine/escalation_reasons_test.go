package statemachine

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/bird"
)

// Néctar valida el detalle con ^[a-z_]{1,64}$ y, si no casa, lo descarta con ERROR en producción.
func TestEscalationReasons_MatchTheWireShape(t *testing.T) {
	shape := regexp.MustCompile(`^[a-z_]{1,64}$`)
	seen := map[string]bool{}
	for _, reason := range EscalationReasons() {
		if !shape.MatchString(reason) {
			t.Errorf("el motivo %q no casa con ^[a-z_]{1,64}$", reason)
		}
		if seen[reason] {
			t.Errorf("el motivo %q está repetido", reason)
		}
		seen[reason] = true
	}
	for _, want := range []string{
		EscalationReasonBotDisabled, EscalationReasonAgentInputRejected, EscalationReasonNotifFreeText,
	} {
		if !seen[want] {
			t.Errorf("EscalationReasons() no incluye %q", want)
		}
	}
}

func TestValidateWithRetry_ExhaustedWritesMaxRetriesReason(t *testing.T) {
	sess := helperSess(StateAskDocument)
	sess.RetryCount = maxRetries - 1
	res := ValidateWithRetry(sess, "x", func(string) bool { return false }, "error")
	assertMaxRetries(t, res)
}

func TestValidateButtonResponse_ExhaustedWritesMaxRetriesReason(t *testing.T) {
	sess := helperSess(StateMainMenu)
	sess.RetryCount = maxRetries - 1
	res, _ := ValidateButtonResponse(sess, bird.InboundMessage{Text: "zzz"}, "a", "b")
	assertMaxRetries(t, res)
}

func TestRetryOrEscalate_ExhaustedWritesMaxRetriesReason(t *testing.T) {
	sess := helperSess(StateAskDocument)
	sess.RetryCount = maxRetries - 1
	assertMaxRetries(t, RetryOrEscalate(sess, "error"))
}

func assertMaxRetries(t *testing.T, res *StateResult) {
	t.Helper()
	if res == nil || res.NextState != StateEscalateToAgent {
		t.Fatalf("esperaba escalación, got %+v", res)
	}
	if got := res.UpdateCtx[CtxEscalationReason]; got != "max_reintentos" {
		t.Fatalf("motivo = %q, quería max_reintentos", got)
	}
}

func TestEscalationKeywordsInterceptor_WritesPatientAskedReason(t *testing.T) {
	sess := helperSess(StateAskDocument)
	res, handled := EscalationKeywordsInterceptor()(context.Background(), sess, bird.InboundMessage{Text: "asesor"})
	if !handled || res == nil {
		t.Fatal("esperaba escalación por keyword")
	}
	if got := res.UpdateCtx[CtxEscalationReason]; got != "paciente_pidio_asesor" {
		t.Fatalf("motivo = %q", got)
	}
	if got := res.UpdateCtx[CtxPatientAskedForAgent]; got != "1" {
		t.Fatalf("falta la marca del paciente: %q", got)
	}
}

// EscalationReasons() no puede olvidar una constante: se recorre el fuente y se compara.
func TestEscalationReasons_ListsEveryConstant(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "escalation_reasons.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	listed := EscalationReasons()
	found := 0
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, name := range vs.Names {
				if !strings.HasPrefix(name.Name, "EscalationReason") {
					continue
				}
				found++
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok {
					t.Fatalf("%s no es un literal", name.Name)
				}
				if !slices.Contains(listed, strings.Trim(lit.Value, `"`)) {
					t.Errorf("%s (%s) no está en EscalationReasons()", name.Name, lit.Value)
				}
			}
		}
	}
	if found != len(listed) {
		t.Errorf("el fuente declara %d constantes y EscalationReasons() lista %d", found, len(listed))
	}
}

// Cada motivo dice si es un ciclo del paciente (suma al tope de escalaciones) o una escalación que
// dispara el bot (no suma): uno nuevo sin clasificar rompe aquí.
func TestEscalationReasons_EveryReasonIsClassifiedForTheCap(t *testing.T) {
	for _, reason := range EscalationReasons() {
		if _, ok := escalationReasonFromPatient[reason]; !ok {
			t.Errorf("el motivo %q no dice si suma al tope de escalaciones", reason)
		}
	}
	if len(escalationReasonFromPatient) != len(EscalationReasons()) {
		t.Errorf("la clasificación tiene %d motivos y EscalationReasons() %d", len(escalationReasonFromPatient), len(EscalationReasons()))
	}
	for reason, want := range map[string]bool{
		EscalationReasonPatientAsked: true, EscalationReasonMaxRetries: true,
		EscalationReasonCupsPossibleMisread: false, EscalationReasonOCRNoCode: false,
		EscalationReasonOCRFailedReads: false, EscalationReasonQuantityOutOfRange: false,
		EscalationReasonSanitasBlock: false, EscalationReasonBotDisabled: false,
		"": true, "motivo_desconocido": true,
	} {
		if got := EscalationCountsTowardCap(reason); got != want {
			t.Errorf("EscalationCountsTowardCap(%q) = %v, quería %v", reason, got, want)
		}
	}
}

func TestEscalationCountsTowardCap_SIAU(t *testing.T) {
	if !EscalationCountsTowardCap(EscalationReasonSIAU) {
		t.Error("SIAU lo pide el paciente: debe contar para el tope")
	}
}

func TestEscalationExpectsAgentClose(t *testing.T) {
	for _, r := range []string{"siau", "poliza", "entidad_soat", "medicamento_endovenoso", "particular_liga"} {
		if !EscalationExpectsAgentClose(r) {
			t.Errorf("%q debería esperar cierre del agente", r)
		}
	}
	for _, r := range []string{"paciente_pidio_asesor", "ocr_sin_codigo", ""} {
		if EscalationExpectsAgentClose(r) {
			t.Errorf("%q no debería esperar cierre del agente", r)
		}
	}
}

func TestEscalationPatientRequested(t *testing.T) {
	for _, r := range []string{"paciente_pidio_asesor", "siau", "ocr_pidio_agente", "emg_pidio_agente", "sin_convenio"} {
		if !EscalationPatientRequested(r) {
			t.Errorf("%q debería contar como pedida por el paciente", r)
		}
	}
	for _, r := range []string{"poliza", ""} {
		if EscalationPatientRequested(r) {
			t.Errorf("%q no debería contar como pedida por el paciente", r)
		}
	}
}

// Las listas viven copiadas en el dashboard (internal/kpi); este test las compara con la copia fija
// de allá, en el mismo formato, para que no se desalineen en silencio. Sin el repo hermano, se omite.
func TestReasonListsMatchDashboardCopy(t *testing.T) {
	raw, err := os.ReadFile("../../../neuro-dashboard/internal/kpi/testdata/bot_escalation_reasons.txt")
	if err != nil {
		t.Skip("no está el repo del dashboard junto a este")
	}
	var want []string
	for _, r := range ExpectsAgentCloseReasons {
		want = append(want, "close:"+r)
	}
	for _, r := range PatientRequestedReasons {
		want = append(want, "patient:"+r)
	}
	got := strings.TrimSpace(strings.ReplaceAll(string(raw), "\r\n", "\n"))
	if exp := strings.Join(want, "\n"); got != exp {
		t.Fatalf("las listas del bot y la copia del dashboard difieren\ndashboard:\n%s\nbot:\n%s", got, exp)
	}
}

// Los motivos de los estudios especiales los dispara el bot por la orden: están listados, no suman
// al tope de escalaciones y el asesor los lee con nombre.
func TestEscalationReasons_SpecialStudies(t *testing.T) {
	for reason, wire := range map[string]string{
		EscalationReasonSpecialStudiesMultiple: "estudios_especiales_varios",
		EscalationReasonEEGQuantity:            "eeg_cantidad",
	} {
		if reason != wire {
			t.Errorf("motivo de cable %q, quería %q", reason, wire)
		}
		if !slices.Contains(EscalationReasons(), reason) {
			t.Errorf("%q no está en EscalationReasons()", reason)
		}
		if EscalationCountsTowardCap(reason) {
			t.Errorf("%q no debe sumar al tope", reason)
		}
		if _, ok := escalationReasonLabels[reason]; !ok {
			t.Errorf("%q sin etiqueta para el asesor", reason)
		}
	}
}
