package handlers

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/services"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// Orden de la conversación 683 (2026-12-14): 879990 TAC guía y 883230 RM de columna lumbosacra simple,
// con la impresión diagnóstica M518/M511 debajo. La lectura devolvió «879900» y «M518» y el bot
// descartó todo («no se pueden agendar por este medio»).

var dxCatalog = []domain.Procedure{
	{Code: "883230", Name: "RESONANCIA NUCLEAR MAGNETICA DE COLUMNA LUMBOSACRA SIMPLE", IsActive: true},
	{Code: "883231", Name: "RESONANCIA MAGNETICA DE COLUMNA LUMBAR CON CONTRASTE", IsActive: true},
	{Code: "879901", Name: "TOMOGRAFÍA COMPUTADA DE VASOS", IsActive: true},
	{Code: "879910", Name: "TOMOGRAFIA AXIAL COMPUTADA EN RECONSTRUCCION TRIDIMENSIONAL", IsActive: true},
}

func runDx(t *testing.T, catalog []domain.Procedure, cups []services.CUPSEntry) (*sm.StateResult, *observability.CaptureSink) {
	t.Helper()
	raw, _ := json.Marshal(cups)
	sess := testSess(sm.StateValidateOCR)
	sess.SetContext("ocr_cups_json", string(raw))
	calls := 0
	repo := catalogRepo(catalog, &calls)
	repo.subjectTypeFn = func(context.Context, string) (int, error) { return 4, nil }
	sink := &observability.CaptureSink{}
	stop := observability.StartCapture(sink)
	res, err := validateOCRHandler(repo, nil, nil)(context.Background(), sess, textM(""))
	stop()
	if err != nil {
		t.Fatal(err)
	}
	return res, sink
}

// La resonancia leída con el código del diagnóstico se asigna por su nombre.
func TestValidateOCR_DiagnosisCodeOnProcedureIsAssignedByName(t *testing.T) {
	res, sink := runDx(t, dxCatalog, []services.CUPSEntry{
		{Code: "M518", Name: "RESONANCIA MAGNETICA DE COLUMNA LUMBOSACRA SIMPLE", Quantity: 1},
	})
	if got := validatedCodes(t, res); !slices.Equal(got, []string{"883230"}) {
		t.Fatalf("CUPS = %v (estado %s, motivo %q)", got, res.NextState, res.UpdateCtx[sm.CtxEscalationReason])
	}
	if ev := sink.FindStep("agendar", "cups_codigo_diagnostico"); ev == nil {
		t.Error("falta el flow_event del código de diagnóstico quitado")
	}
}

// La fila del diagnóstico leída como procedimiento se descarta, y la orden sin nada agendable pasa al
// asesor con un aviso que no dice que el procedimiento no se agenda por WhatsApp.
func TestValidateOCR_DiagnosisRowIsDiscardedWithClearMessage(t *testing.T) {
	res, _ := runDx(t, dxCatalog, []services.CUPSEntry{
		{Code: "879900", Name: "TOMOGRAFIA COMPUTADA COMO GUIA PARA PROCEDIMIENTOS", Quantity: 1},
		{Code: "M518", Name: "OTROS TRASTORNOS ESPECIFICADOS DE LOS DISCOS INTERVERTEBRALES", Quantity: 1},
	})
	if res.NextState != sm.StateEscalateToAgent {
		t.Fatalf("estado = %s", res.NextState)
	}
	if txt := firstText(t, res); strings.Contains(txt, "por este medio") {
		t.Errorf("el aviso no debe decir que no se agenda por este medio: %q", txt)
	}
	if note := res.UpdateCtx["escalation_note"]; !strings.Contains(note, "879900") || !strings.Contains(note, "M518: es un código de diagnóstico") {
		t.Errorf("el asesor ve el código omitido: %q", note)
	}
}

// Sin el código de diagnóstico, una orden cuyos códigos no son del catálogo da el aviso nuevo.
func TestValidateOCR_NoValidCupsMessageSaysNotRecognized(t *testing.T) {
	res, _ := runDx(t, dxCatalog, []services.CUPSEntry{{Code: "879900", Name: "TOMOGRAFIA COMPUTADA COMO GUIA PARA PROCEDIMIENTOS", Quantity: 1}})
	if txt := firstText(t, res); strings.Contains(txt, "por este medio") || !strings.Contains(txt, "reconocer") {
		t.Errorf("aviso: %q", txt)
	}
}

// Un código con letra que SÍ es del catálogo se respeta (por si SIESA tiene alguno).
func TestValidateOCR_LetterCodeInCatalogIsKept(t *testing.T) {
	catalog := append(slices.Clone(dxCatalog), domain.Procedure{Code: "Z000", Name: "PROCEDIMIENTO DE PRUEBA CON LETRA", IsActive: true})
	res, sink := runDx(t, catalog, []services.CUPSEntry{{Code: "Z000", Name: "PROCEDIMIENTO DE PRUEBA CON LETRA", Quantity: 1}})
	if got := validatedCodes(t, res); !slices.Equal(got, []string{"Z000"}) {
		t.Fatalf("CUPS = %v (estado %s)", got, res.NextState)
	}
	if sink.FindStep("agendar", "cups_codigo_diagnostico") != nil {
		t.Error("un código del catálogo no es un diagnóstico")
	}
}
