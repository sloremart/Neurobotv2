package aiagent

import (
	"os/exec"
	"strings"
	"testing"
)

// TestImports_NoProviderOrWorker: el núcleo del asistente no conoce a Néctar, al worker, a la
// telefonía ni al adaptador del proveedor del modelo, ni de forma indirecta.
func TestImports_NoProviderOrWorker(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	forbidden := []string{"/internal/nectar", "/internal/worker", "/internal/telnyx", "/internal/llm/anthropic", "/internal/repository/local"}
	for _, dep := range strings.Fields(string(out)) {
		for _, f := range forbidden {
			if strings.HasSuffix(dep, f) {
				t.Errorf("internal/aiagent depende de %s", dep)
			}
		}
	}
}
