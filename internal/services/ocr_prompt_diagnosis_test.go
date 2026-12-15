package services

import (
	"strings"
	"testing"
)

// La lectura principal debe ignorar la sección de diagnósticos (orden 683: tomó M518 como
// procedimiento y perdió la resonancia 883230).
func TestOCRSystemPrompt_IgnoresDiagnosisSection(t *testing.T) {
	for _, want := range []string{"IMPRESIÓN DIAGNÓSTICA", "CIE-10", "M518", "NUNCA"} {
		if !strings.Contains(ocrSystemPrompt, want) {
			t.Errorf("las instrucciones deben mencionar %q", want)
		}
	}
}

// Una lectura que solo trae códigos de diagnóstico no cuenta como «con código»: el PDF sigue con las
// imágenes y la multipágina con la primera hoja, como si no trajera ninguno.
func TestHasValidCUP_IgnoresDiagnosisCodes(t *testing.T) {
	if hasValidCUP(&OCRResult{Cups: []CUPSEntry{{Code: "M518", Name: "OTROS TRASTORNOS"}}}) {
		t.Error("solo un diagnóstico no es un CUPS con código")
	}
	if !hasValidCUP(&OCRResult{Cups: []CUPSEntry{{Code: "M518"}, {Code: "883230"}}}) {
		t.Error("con un CUPS numérico sí hay código")
	}
}
