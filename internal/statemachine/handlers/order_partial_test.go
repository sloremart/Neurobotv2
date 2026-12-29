package handlers

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/services"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// ORDEN PARCIAL: un renglón que no se entiende no detiene lo que sí se leyó; el paciente ve cuál quedó fuera.

var partialCatalog = append([]domain.Procedure{
	{Code: "930860", Name: "ELECTROMIOGRAFÍA EN CADA EXTREMIDAD (UNO O MAS MUSCULOS)", IsActive: true},
	{Code: "891509", Name: "NEUROCONDUCCION (CADA NERVIO)", IsActive: true},
	{Code: "998702", Name: "SOPORTE DE SEDACION PARA CONSULTA", IsActive: true},
	{Code: "861411", Name: "INYECCION DE TOXINA BOTULINICA", IsActive: true},
	{Code: "883401", Name: "RESONANCIA MAGNETICA DE ABDOMEN", IsActive: true},
	{Code: "883440", Name: "RESONANCIA MAGNETICA DE PELVIS", IsActive: true},
	{Code: "873420", Name: "RADIOGRAFIA DE RODILLA (AP, LATERAL)", IsActive: true},
	{Code: "053105", Name: "BLOQUEO DE UNION MIONEURAL", IsActive: true},
}, nameAssignCatalog...)

const (
	neuroConsult  = "CONSULTA DE PRIMERA VEZ POR ESPECIALISTA EN NEUROLOGÍA"
	doubtfulSacro = "RM ARTICULACION SACROILIACA CONTRASTE (-)" // no se entiende el contraste
)

func partialSession(cups []services.CUPSEntry) *session.Session {
	raw, _ := json.Marshal(cups)
	sess := testSess(sm.StateValidateOCR)
	sess.SetContext("ocr_cups_json", string(raw))
	sess.SetContext(ctxOrderFileRead, "1")
	return sess
}

func validatePartial(t *testing.T, sess *session.Session) *sm.StateResult {
	t.Helper()
	calls := 0
	res, err := validateOCRHandler(catalogRepo(partialCatalog, &calls), nil, nil)(context.Background(), sess, textM(""))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func messagesText(res *sm.StateResult) string {
	var b strings.Builder
	for _, m := range res.Messages {
		switch v := m.(type) {
		case *sm.TextMessage:
			b.WriteString(v.Text + "\n")
		case *sm.ButtonMessage:
			b.WriteString(v.Text + "\n")
		}
	}
	return b.String()
}

func TestValidateOCR_DoubtfulLineDoesNotStopTheRest(t *testing.T) {
	res := validatePartial(t, partialSession([]services.CUPSEntry{
		{Code: "890274", Name: neuroConsult, Quantity: 1}, noCode(doubtfulSacro),
	}))
	if res.NextState != sm.StateConfirmOCRResult {
		t.Fatalf("se confirma lo leído: %s %v", res.NextState, res.UpdateCtx)
	}
	if got := validatedCodes(t, res); len(got) != 1 || got[0] != "890274" {
		t.Fatalf("solo sigue lo entendido: %v", got)
	}
	text := messagesText(res)
	for _, want := range []string{doubtfulSacro, "otra foto", "*asesor*"} {
		if !strings.Contains(text, want) {
			t.Errorf("el paciente ve %q: %q", want, text)
		}
	}
	if !strings.Contains(res.UpdateCtx[sm.CtxOCRUnreadNames], doubtfulSacro) {
		t.Errorf("el asesor ve el renglón: %v", res.UpdateCtx)
	}
}

// Una duda con código (el nombre contradice el del catálogo) tampoco detiene lo demás.
func TestValidateOCR_DoubtfulCodeDoesNotStopTheRest(t *testing.T) {
	res := validatePartial(t, partialSession([]services.CUPSEntry{
		{Code: "883511", Name: "RESONANCIA DE RODILLA", Quantity: 1},
		{Code: "890374", Name: neuroConsult, Quantity: 1},
	}))
	if res.NextState != sm.StateConfirmOCRResult || !strings.Contains(messagesText(res), neuroConsult) ||
		!strings.Contains(res.UpdateCtx[sm.CtxOCRUnreadNames], "890374") {
		t.Fatalf("%s %v %q", res.NextState, res.UpdateCtx, messagesText(res))
	}
}

// Lo que cambia cómo se agenda lo demás sigue deteniendo la orden: sedación, EMG/NC, medicamentos, bloqueos, un
// estudio especial, o una duda sobre un procedimiento que ya está en la orden.
func TestValidateOCR_LinkedDoubtStillGoesToAgent(t *testing.T) {
	valid := services.CUPSEntry{Code: "883511", Name: "RESONANCIA DE RODILLA", Quantity: 1}
	cases := map[string][]services.CUPSEntry{
		"sedación":                  {valid, noCode("SEDACION PARA RESONANCIA")},
		"neuroconducción":           {{Code: "930860", Name: "ELECTROMIOGRAFIA", Quantity: 4}, noCode("NEUROCONDUCCION DE CARA")},
		"medicamento":               {valid, noCode("INYECCION TOXINA MUSLO")},
		"bloqueo":                   {valid, noCode("BLOQUEO MIONEURAL FACETARIO")},
		"ya en la orden":            {valid, noCode("RESONANCIA DE RODILLA CONTRASTE (-)")},
		"otra hoja":                 {valid, {Name: "RM CEREBRO", Quantity: 1, ReadDoubtWith: "RM CEREBROS"}},
		"sedación marcada":          {valid, {Name: doubtfulSacro, Quantity: 1, IsSedated: true}},
		"sedación en observaciones": {valid, {Name: doubtfulSacro, Quantity: 1, Observations: "Bajo sedación"}},
		"emg partida":               {{Code: "891509", Name: "NEUROCONDUCCION", Quantity: 4}, noCode("ELECTRO MIOGRAFIA")},
		"rm abdomen y pelvis":       {{Code: "883401", Name: "RM ABDOMEN", Quantity: 1}, noCode("RM PELVIS CONTRASTE (-)")},
		"bloqueo leído":             {{Code: "053105", Name: "BLOQUEO", Quantity: 1}, noCode(doubtfulSacro)},
		"lo leído es medicamento": {
			{Code: "861411", Name: "INYECCION DE TOXINA BOTULINICA", Quantity: 1}, noCode(doubtfulSacro),
		},
	}
	for name, cups := range cases {
		if res := validatePartial(t, partialSession(cups)); res.NextState != sm.StateEscalateToAgent {
			t.Errorf("%s: va al asesor, got %s %q", name, res.NextState, messagesText(res))
		}
	}
	// Sin nada entendido, como siempre.
	if res := validatePartial(t, partialSession([]services.CUPSEntry{noCode(doubtfulSacro)})); res.NextState != sm.StateEscalateToAgent {
		t.Errorf("solo la duda: %s", res.NextState)
	}
}

// Otra hoja: el renglón pendiente sigue a la vista, y se quita cuando la foto nueva lo trae bien.
func TestValidateOCR_PendingLineSurvivesUntilRead(t *testing.T) {
	first := validatePartial(t, partialSession([]services.CUPSEntry{
		{Code: "890274", Name: neuroConsult, Quantity: 1}, noCode(doubtfulSacro),
	}))
	again := func(extra services.CUPSEntry) *sm.StateResult {
		var cups []services.CUPSEntry
		_ = json.Unmarshal([]byte(first.UpdateCtx["ocr_cups_json"]), &cups)
		sess := partialSession(append(cups, extra))
		sess.SetContext(ctxOCRPendingLines, first.UpdateCtx[ctxOCRPendingLines])
		sess.SetContext(sm.CtxOCRUnreadNames, first.UpdateCtx[sm.CtxOCRUnreadNames])
		return validatePartial(t, sess)
	}
	other := again(services.CUPSEntry{Code: "883511", Name: "RESONANCIA DE RODILLA", Quantity: 1})
	if !strings.Contains(messagesText(other), doubtfulSacro) || !strings.Contains(other.UpdateCtx[sm.CtxOCRUnreadNames], doubtfulSacro) {
		t.Errorf("sigue pendiente: %q %v", messagesText(other), other.UpdateCtx)
	}
	solved := again(services.CUPSEntry{Code: "883233", Name: "RM ARTICULACION SACROILIACA CON CONTRASTE", Quantity: 1})
	if solved.NextState != sm.StateConfirmOCRResult || strings.Contains(messagesText(solved), "(-)") {
		t.Errorf("ya se leyó: %s %q", solved.NextState, messagesText(solved))
	}
	if v, ok := solved.UpdateCtx[sm.CtxOCRUnreadNames]; ok && v != "" {
		t.Errorf("el asesor no ve un renglón ya resuelto: %q", v)
	}
}

// Los CUPS que escribe un asesor reemplazan la orden: el pendiente de la lectura anterior ya no vale.
func TestValidateOCR_AgentCupsDropPendingLines(t *testing.T) {
	sess := partialSession([]services.CUPSEntry{{Code: "890274", Quantity: 1}})
	delete(sess.Context, ctxOrderFileRead)
	sess.SetContext(ctxOCRPendingLines, `[{"nombre":"RM RARA"}]`)
	if res := validatePartial(t, sess); strings.Contains(messagesText(res), "RM RARA") {
		t.Errorf("%q", messagesText(res))
	}
}

// Un código a una cifra de uno que sí se presta, con un nombre que habla de lo mismo, pudo leerse mal (84); el de
// otro servicio, no.
func TestValidateOCR_OneDigitAlikeIsMisreadNotUnhandled(t *testing.T) {
	cases := []struct {
		code, name string
		want       sm.OrderReadingResult
	}{
		{"690374", "CONTROL NEUROLOGIA CLINICA", sm.OrderCodeMisread},
		{"890373", "CONSULTA DE CONTROL POR NEUROCIRUGIA", sm.OrderNotHandled},
		{"690374", "", sm.OrderNotHandled},
	}
	for _, c := range cases {
		res := validatePartial(t, partialSession([]services.CUPSEntry{{Code: c.code, Name: c.name, Quantity: 1}}))
		if got := res.UpdateCtx[sm.CtxOrderReading]; !strings.Contains(got, string(c.want)) {
			t.Errorf("%s «%s»: %q, quiero %s", c.code, c.name, got, c.want)
		}
	}
}

// Caso real (28-dic): el control de neurología con una cifra mal leída se corrige por el nombre.
func TestValidateOCR_OneDigitWithOrderWordingIsCorrected(t *testing.T) {
	res := validatePartial(t, partialSession([]services.CUPSEntry{
		{Code: "690374", Name: "CONSULTA DE CONTROL POR NEUROLOGIA", Quantity: 1},
	}))
	if got := validatedCodes(t, res); len(got) != 1 || got[0] != "890374" {
		t.Fatalf("%s %v", res.NextState, got)
	}
}

const leftKnee = "RX RODILLA IZQUIERDA CONTRASTE (-)"

// secondPage valida la hoja 2 sobre lo que dejó la hoja 1.
func secondPage(t *testing.T, first *sm.StateResult, extra ...services.CUPSEntry) *sm.StateResult {
	t.Helper()
	var cups []services.CUPSEntry
	_ = json.Unmarshal([]byte(first.UpdateCtx["ocr_cups_json"]), &cups)
	sess := partialSession(append(cups, extra...))
	for _, k := range []string{ctxOCRPendingLines, sm.CtxOCRUnreadNames} {
		sess.SetContext(k, first.UpdateCtx[k])
	}
	return validatePartial(t, sess)
}

// Lo que dejó pendiente o descartado la hoja 1 no se pierde por lo que traiga la hoja 2, salga por donde salga.
func TestValidateOCR_FirstPagePendingIsNeverLost(t *testing.T) {
	first := validatePartial(t, partialSession([]services.CUPSEntry{
		{Code: "890274", Name: neuroConsult, Quantity: 1}, noCode(leftKnee), noCode("MAMOGRAFIA BILATERAL"),
	}))
	if first.NextState != sm.StateConfirmOCRResult {
		t.Fatalf("hoja 1: %s", first.NextState)
	}
	pages := map[string]services.CUPSEntry{
		"la otra rodilla": {Code: "873420", Name: "RX RODILLA DERECHA", Quantity: 1},
		"una duda ligada": noCode("SEDACION PARA CONSULTA EXTERNA RARA"),
		"un medicamento":  {Code: "861411", Name: "INYECCION DE TOXINA BOTULINICA", Quantity: 1},
		"cantidad de más": {Code: "883511", Name: "RM RODILLA", Quantity: 150},
		"otro cualquiera": {Code: "883101", Name: "RM CEREBRO", Quantity: 1},
	}
	for name, extra := range pages {
		res := secondPage(t, first, extra)
		for _, want := range []string{leftKnee, "MAMOGRAFIA"} {
			if !strings.Contains(res.UpdateCtx[sm.CtxOCRUnreadNames], want) {
				t.Errorf("%s: el asesor pierde %q (%s): %q", name, want, res.NextState, res.UpdateCtx[sm.CtxOCRUnreadNames])
			}
		}
		if res.NextState == sm.StateMedicationCheckExcel {
			t.Errorf("%s: con un renglón pendiente no pasa al flujo de medicamentos", name)
		}
	}
	solved := secondPage(t, first, services.CUPSEntry{Code: "873420", Name: "RX RODILLA IZQUIERDA", Quantity: 1})
	if got := solved.UpdateCtx[sm.CtxOCRUnreadNames]; strings.Contains(got, "RODILLA") || !strings.Contains(got, "MAMOGRAFIA") {
		t.Errorf("la rodilla ya se leyó y la mamografía sigue: %q", got)
	}
}

// Ya confirmada la orden, el asesor sigue viendo lo que quedó por fuera.
func TestOrderGroup_ShowsUnreadAfterConfirm(t *testing.T) {
	sess := testSess(sm.StateSearchSlots)
	sess.SetContext("cups_code", "890274")
	sess.SetContext(sm.CtxOCRUnreadNames, leftKnee)
	if text := buildAgentSummary(sess, "890274", ""); !strings.Contains(text, leftKnee) {
		t.Errorf("%s", text)
	}
}

// La foto más clara que pide el bot suele nombrar el estudio de otra forma: el pendiente se cierra igual. El otro lado
// u otra región no lo cierran.
func TestSplitSolvedLines_ClearerPhoto(t *testing.T) {
	for _, c := range []struct {
		pending, code, read string
		solved              bool
	}{
		{"RM ARTICULACION SACROILIACA CONTRASTE (-)", "883233", "RM SACROILIACA CON CONTRASTE", true},
		{"RX RODILLA CONTRASTE (-)", "873420", "RX RODILLA IZQUIERDA AP Y LATERAL", true},
		{"RX MANO CONTRASTE (-)", "873210", "RX MANO IZQUIERDA", true},
		{"RM CEREBRO CONTRASTE (-) DX CEFALEA", "883101", "RM CEREBRO SIMPLE", true},
		{leftKnee, "873420", "RX RODILLA DERECHA", false},
		{"RM CONTRASTE (-)", "883101", "RM CEREBRO", false},
		{"RX CERVICAL Y LUMBAR CONTRASTE (-)", "871010", "RX COLUMNA CERVICAL", false},
	} {
		line := pendingLine{Name: c.pending, Candidates: []string{"999999", c.code}}
		_, solved := splitSolvedLines([]pendingLine{line}, []services.CUPSEntry{{Code: c.code, Name: c.read}})
		if (len(solved) == 1) != c.solved {
			t.Errorf("%q con %q: resuelto=%v", c.pending, c.read, len(solved) == 1)
		}
		line.Candidates = nil
		if _, solved = splitSolvedLines([]pendingLine{line}, []services.CUPSEntry{{Code: c.code, Name: "RM DE OTRA COSA"}}); len(solved) != 0 {
			t.Errorf("%q: otro estudio no lo resuelve", c.pending)
		}
	}
}

// Una sola lectura clara no resuelve dos renglones.
func TestSplitSolvedLines_OneReadingOneLine(t *testing.T) {
	lines := []pendingLine{
		{Name: "RX RODILLA CONTRASTE (-)", Candidates: []string{"873420"}},
		{Name: "RX RODILLA DOLOROSA CONTRASTE (-)", Candidates: []string{"873420"}},
		{Name: "RX RODILLA CONTRASTE ( ) DX DOLOR", Candidates: []string{"873420"}},
	}
	_, solved := splitSolvedLines(lines, []services.CUPSEntry{{Code: "873420", Name: "RX RODILLA IZQUIERDA AP Y LATERAL"}})
	if len(solved) != 1 {
		t.Errorf("resueltos = %+v", solved)
	}
}

// El separador de la lista dentro de un nombre no lo parte en dos.
func TestUnreadNames_SeparatorInsideName(t *testing.T) {
	line := pendingLine{Name: "RX RODILLA; CONTRASTE (-)"}
	sess := testSess(sm.StateValidateOCR)
	sess.SetContext(sm.CtxOCRUnreadNames, strings.Join(uniqueNames([]string{line.Name, "MAMOGRAFIA"}), "; "))
	if kept := keptUnreadNames(sess, []pendingLine{line}); len(kept) != 1 || kept[0] != "MAMOGRAFIA" {
		t.Errorf("%q", kept)
	}
}

func TestAgentCupsPattern_AcceptsCommas(t *testing.T) {
	re := regexp.MustCompile(agentCupsPattern)
	for text, want := range map[string]bool{
		"883101:2,890274:3": true, "883101:2, 890274": true, "883101;890274:1;": true, "883101 890274:2": true,
		"883101:101": false, "883101:": false, "883101:2:3": false, "": false, ",": false,
	} {
		if re.MatchString(text) != want {
			t.Errorf("%q: quiero %v", text, want)
		}
	}
}
