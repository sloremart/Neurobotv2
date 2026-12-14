package voiceagent

import (
	"os/exec"
	"strings"
	"testing"
)

// TestNeutralPackages_DoNotImportProviders: el núcleo no conoce a ningún proveedor de telefonía, ni de forma
// indirecta. Revisa todos los paquetes bajo voiceagent menos los adaptadores (providers/).
func TestNeutralPackages_DoNotImportProviders(t *testing.T) {
	goList := func(args ...string) []string {
		t.Helper()
		out, err := exec.Command("go", append([]string{"list"}, args...)...).Output()
		if err != nil {
			t.Fatalf("go list %v: %v", args, err)
		}
		return strings.Fields(string(out))
	}
	var neutral []string
	for _, pkg := range goList("./...") {
		if !strings.Contains(pkg, "/providers/") {
			neutral = append(neutral, pkg)
		}
	}
	if len(neutral) == 0 {
		t.Fatal("go list no devolvió ningún paquete neutro")
	}
	for _, dep := range goList(append([]string{"-deps"}, neutral...)...) {
		if strings.HasSuffix(dep, "/internal/telnyx") || strings.Contains(dep, "/providers/") {
			t.Errorf("un paquete neutro depende de %s", dep)
		}
	}
}
