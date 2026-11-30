package statemachine

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
)

// constValues lee las constantes de cadena de un archivo del paquete cuyo nombre empieza por prefix.
func constValues(t *testing.T, file, prefix string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range vs.Names {
			if !strings.HasPrefix(name.Name, prefix) || i >= len(vs.Values) {
				continue
			}
			if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				v, _ := strconv.Unquote(lit.Value)
				out = append(out, v)
			}
		}
		return true
	})
	return out
}

// Todo paso y todo motivo de escalación tienen nombre para el asesor: uno nuevo sin nombre se
// mostraría con su código interno.
func TestAgentLabels_CoverEveryStateAndReason(t *testing.T) {
	states := constValues(t, "states.go", "State")
	if len(states) < 100 {
		t.Fatalf("leí %d estados", len(states))
	}
	for _, s := range states {
		if _, ok := stateLabels[s]; !ok {
			t.Errorf("paso sin nombre para el asesor: %s", s)
		}
	}
	reasons := constValues(t, "escalation_reasons.go", "EscalationReason")
	if len(reasons) < 30 {
		t.Fatalf("leí %d motivos", len(reasons))
	}
	for _, r := range reasons {
		if _, ok := escalationReasonLabels[r]; !ok {
			t.Errorf("motivo sin nombre para el asesor: %s", r)
		}
	}
}

func TestStepForAgent(t *testing.T) {
	if got := StepForAgent(StateMainMenu); got != "Menú principal (MAIN_MENU)" {
		t.Errorf("got %q", got)
	}
	if got := StepForAgent("PASO_NUEVO"); got != "PASO_NUEVO" {
		t.Errorf("desconocido: %q", got)
	}
	if got := StepForAgent(""); got != "" {
		t.Errorf("vacío: %q", got)
	}
}

func TestEscalationReasonForAgent(t *testing.T) {
	if got := EscalationReasonForAgent(EscalationReasonMaxRetries); got != "Agotó los reintentos de una respuesta" {
		t.Errorf("got %q", got)
	}
	if got := EscalationReasonForAgent("motivo_nuevo"); got != "motivo_nuevo" {
		t.Errorf("desconocido: %q", got)
	}
}
