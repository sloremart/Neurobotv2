package handlers

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// escalateTurn corre UNA escalación sobre el contexto guardado (como si la sesión se recargara de
// la BD en cada mensaje) y le aplica lo que el turno persiste: primero los borrados, luego lo escrito.
func escalateTurn(t *testing.T, m *sm.Machine, stored map[string]string) *sm.StateResult {
	t.Helper()
	sess := testSess(sm.StateEscalateToAgent)
	sess.ConversationID = "conv-test"
	sess.Context = maps.Clone(stored)
	res, err := m.Process(context.Background(), sess, textM("quiero un asesor"))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range res.ClearCtx {
		delete(stored, k)
	}
	maps.Copy(stored, res.UpdateCtx)
	return res
}

func hasEvent(res *sm.StateResult, typ string) bool {
	for _, ev := range res.Events {
		if ev.Type == typ {
			return true
		}
	}
	return false
}

// B-06: sin asesores, cada desvío suma al tope de escalaciones de la sesión. Un contestador que
// re-escala sin fin recibe a lo sumo noAgentsFreePasses + escalationSessionCap avisos de «no hay asesores» y después el
// mismo corte de siempre del tope.
func TestEscalationDiversions_AreBounded(t *testing.T) {
	cfg := testEscalationConfig()
	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(noAgentsServer(t).URL), cfg, nil)

	stored := map[string]string{}
	noAgents, capped := 0, 0
	for i := 1; i <= 50; i++ {
		res := escalateTurn(t, m, stored)
		switch {
		case hasEvent(res, "escalation_no_agents"):
			noAgents++
		case hasEvent(res, "escalation_cap_reached"):
			capped++
			if res.NextState != sm.StateFallbackMenu {
				t.Fatalf("turno %d: el tope devuelve FALLBACK_MENU como hoy, got %s", i, res.NextState)
			}
		default:
			t.Fatalf("turno %d: salida inesperada %+v", i, res.Events)
		}
	}
	want := noAgentsFreePasses + escalationSessionCap
	if noAgents != want {
		t.Errorf("avisos de «no hay asesores» = %d, quería %d", noAgents, want)
	}
	if capped != 50-want {
		t.Errorf("cortes del tope = %d, quería %d", capped, 50-want)
	}
}

// Un paciente real que de noche pide un asesor una o dos veces sigue recibiendo el aviso de
// «no hay asesores» con el menú, como hoy.
func TestEscalationDiversions_PatientAskingTwiceStillGetsNoAgentsNotice(t *testing.T) {
	cfg := testEscalationConfig()
	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(noAgentsServer(t).URL), cfg, nil)

	stored := map[string]string{}
	for i := 1; i <= 2; i++ {
		res := escalateTurn(t, m, stored)
		if res.NextState != sm.StateMainMenu || !hasEvent(res, "escalation_no_agents") {
			t.Fatalf("pedido %d: esperaba MAIN_MENU con escalation_no_agents, got %s %+v", i, res.NextState, res.Events)
		}
		if len(res.Messages) != 2 {
			t.Fatalf("pedido %d: esperaba aviso + menú, got %d mensajes", i, len(res.Messages))
		}
		if txt, ok := res.Messages[0].(*sm.TextMessage); !ok || txt.Text != noAgentsDivertText(cfg, "") {
			t.Errorf("pedido %d: el aviso es el de siempre, got %+v", i, res.Messages[0])
		}
		if _, ok := res.Messages[1].(*sm.ListMessage); !ok {
			t.Errorf("pedido %d: el menú principal acompaña el aviso, got %T", i, res.Messages[1])
		}
	}
}

// En horario y sin nadie conectado, los primeros pases frenados no gastan el tope: no es un lazo del paciente, es
// que no hay quien lo atienda (22-dic-2026: dos pacientes quedaron sin respuesta tras pedir asesor tres veces).
// Pasado el margen vuelven a sumar, así que un contestador automático se corta igual; de noche, desde el primero.
func TestEscalationDiversions_NoAgentsInHoursHasAMargin(t *testing.T) {
	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(noAgentsServer(t).URL), &config.Config{}, nil)
	for name, c := range map[string]struct{ hour, notices int }{
		"en horario": {10, noAgentsFreePasses + escalationSessionCap},
		"de noche":   {4, escalationSessionCap},
	} {
		t.Run(name, func(t *testing.T) {
			old := nowFunc
			nowFunc = func() time.Time { return time.Date(2026, 12, 22, c.hour, 0, 0, 0, time.Local) }
			t.Cleanup(func() { nowFunc = old })
			stored := map[string]string{}
			for i := 1; i <= c.notices; i++ {
				if res := escalateTurn(t, m, stored); !hasEvent(res, "escalation_no_agents") {
					t.Fatalf("pedido %d: esperaba el aviso de «no hay asesores», got %+v", i, res.Events)
				}
			}
			if res := escalateTurn(t, m, stored); !hasEvent(res, "escalation_cap_reached") {
				t.Fatalf("tras %d avisos se corta, got %+v", c.notices, res.Events)
			}
		})
	}
}

// El contador de una escalación entregada también tiene que sobrevivir al turno: escrito solo en
// memoria, la sesión recargada de la BD lo perdía y el tope nunca saltaba entre mensajes.
func TestEscalateHandler_CountPersistsAcrossTurns(t *testing.T) {
	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(escalationTestServer(t).URL), testEscalationConfig(), nil)

	stored := map[string]string{}
	res := escalateTurn(t, m, stored)
	if res.NextState != sm.StateEscalated {
		t.Fatalf("esperaba ESCALATED, got %s", res.NextState)
	}
	if got := stored[sm.CtxEscalationCount]; got != "1" {
		t.Errorf("escalation_count persistido = %q, quería \"1\"", got)
	}
}

// El kill switch (BOT_ENABLED=false) manda todo a los asesores: queda EXENTO del tope, ni suma ni
// corta. Sin asesores, cada mensaje recibe el aviso de siempre; cuando vuelven, se escala.
func TestEscalationCap_BotDisabledIsExempt(t *testing.T) {
	cfg := testEscalationConfig()
	noAgents := sm.NewMachine()
	RegisterEscalationHandlers(noAgents, bird.NewClientForTest(noAgentsServer(t).URL), cfg, nil)

	stored := map[string]string{}
	killSwitch := func() {
		// Lo que el worker escribe en memoria antes de cada mensaje con el bot apagado.
		stored[sm.CtxPreAutoState] = sm.BotDisabledStep
		stored[sm.CtxEscalationReason] = sm.EscalationReasonBotDisabled
	}
	for i := 1; i <= escalationSessionCap+2; i++ {
		killSwitch()
		res := escalateTurn(t, noAgents, stored)
		if !hasEvent(res, "escalation_no_agents") {
			t.Fatalf("mensaje %d con el bot apagado: esperaba el aviso de «no hay asesores», got %+v", i, res.Events)
		}
	}
	if got := stored[sm.CtxEscalationCount]; got != "" {
		t.Errorf("el kill switch no suma al tope: escalation_count = %q", got)
	}

	withAgents := sm.NewMachine()
	RegisterEscalationHandlers(withAgents, bird.NewClientForTest(escalationTestServer(t).URL), cfg, nil)
	stored[sm.CtxEscalationCount] = strconv.Itoa(escalationSessionCap) // ni con el contador lleno corta
	killSwitch()
	if res := escalateTurn(t, withAgents, stored); res.NextState != sm.StateEscalated {
		t.Fatalf("con asesores el kill switch escala, got %s %+v", res.NextState, res.Events)
	}
}

// Un agente que atendió y devolvió la sesión al bot reinicia el contador (worker,
// clearEscalationCap): escalaciones entregadas con su devolución en medio no llegan al tope.
func TestEscalationCap_AgentReturnBetweenEscalationsNeverCaps(t *testing.T) {
	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(escalationTestServer(t).URL), testEscalationConfig(), nil)

	stored := map[string]string{}
	for i := 1; i <= escalationSessionCap+2; i++ {
		res := escalateTurn(t, m, stored)
		if res.NextState != sm.StateEscalated {
			t.Fatalf("escalación %d: esperaba ESCALATED, got %s %+v", i, res.NextState, res.Events)
		}
		for _, k := range sm.EscalationCapKeys() { // el agente la devuelve
			delete(stored, k)
		}
	}
}

// Tras el corte por tope el bot deja de responder: en FALLBACK_MENU solo atiende los botones del
// corte y la palabra de reinicio; el resto se ignora en silencio (con un evento).
func TestEscalationCap_SilentAfterCap(t *testing.T) {
	m := sm.NewMachine()
	sm.RegisterInterceptors(m)
	RegisterEscalationHandlers(m, bird.NewClientForTest(noAgentsServer(t).URL), testEscalationConfig(), nil)
	RegisterPostActionHandlers(m, nil, nil)

	stored := map[string]string{sm.CtxEscalationCount: strconv.Itoa(escalationSessionCap)}
	res := escalateTurn(t, m, stored)
	if !hasEvent(res, "escalation_cap_reached") || res.NextState != sm.StateFallbackMenu {
		t.Fatalf("esperaba el corte del tope, got %s %+v", res.NextState, res.Events)
	}
	if stored[sm.CtxEscalationCapped] == "" {
		t.Fatal("la marca de sesión cortada debe persistirse en el contexto")
	}

	turn := func(msg bird.InboundMessage) *sm.StateResult {
		t.Helper()
		sess := testSess(sm.StateFallbackMenu)
		sess.Context = maps.Clone(stored)
		r, err := m.Process(context.Background(), sess, msg)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range r.ClearCtx {
			delete(stored, k)
		}
		maps.Copy(stored, r.UpdateCtx)
		return r
	}
	sent := 0
	for i := 0; i < 50; i++ {
		r := turn(textM("Gracias por escribir, pronto te respondemos"))
		sent += len(r.Messages)
		if r.NextState != sm.StateFallbackMenu || !hasEvent(r, "escalation_cap_input_ignored") {
			t.Fatalf("entrada %d: esperaba quedarse en FALLBACK_MENU con el evento, got %s %+v", i, r.NextState, r.Events)
		}
	}
	for _, msg := range []bird.InboundMessage{textM("asesor"), textM("1"), postbackM("otra_cosa")} {
		sent += len(turn(msg).Messages)
	}
	if sent != 0 {
		t.Errorf("tras el corte no se envía nada, got %d mensajes", sent)
	}

	if r := turn(postbackM("action:end")); r.NextState != sm.StateTerminated || len(r.Messages) == 0 {
		t.Errorf("el botón «Terminar chat» sigue funcionando, got %s con %d mensajes", r.NextState, len(r.Messages))
	}
}

// El corte del tope no crea ninguna escalación, así que su texto no promete que alguien revisará el
// caso: dice que ahora no hay asesor y deja los mismos dos botones.
func TestEscalationCap_TextPromisesNoReview(t *testing.T) {
	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(noAgentsServer(t).URL), testEscalationConfig(), nil)

	res := escalateTurn(t, m, map[string]string{sm.CtxEscalationCount: strconv.Itoa(escalationSessionCap)})
	if !hasEvent(res, "escalation_cap_reached") || len(res.Messages) != 1 {
		t.Fatalf("esperaba el corte del tope con un mensaje, got %+v %+v", res.Events, res.Messages)
	}
	bm, ok := res.Messages[0].(*sm.ButtonMessage)
	if !ok {
		t.Fatalf("el corte es un mensaje con botones, got %T", res.Messages[0])
	}
	const want = "En este momento no podemos comunicarte con un asesor. Puedes volver al inicio o escribirnos más tarde."
	if bm.Text != want {
		t.Errorf("texto del corte = %q, quería %q", bm.Text, want)
	}
	wantButtons := []sm.Button{
		{Text: "Volver al inicio", Payload: "action:restart"},
		{Text: "Terminar chat", Payload: "action:end"},
	}
	if !slices.Equal(bm.Buttons, wantButtons) {
		t.Errorf("botones del corte = %+v, quería %+v", bm.Buttons, wantButtons)
	}
}

// La palabra de reinicio sale del silencio como hoy: vuelve al saludo y borra todo el contexto.
func TestEscalationCap_MenuKeywordStillRestarts(t *testing.T) {
	m := sm.NewMachine()
	sm.RegisterInterceptors(m)
	RegisterPostActionHandlers(m, nil, nil)

	sess := testSess(sm.StateFallbackMenu)
	sess.SetContext(sm.CtxEscalationCapped, "1")
	res, err := m.Process(context.Background(), sess, textM("menú"))
	if err != nil {
		t.Fatal(err)
	}
	if res.NextState != sm.StateCheckBusinessHours || !slices.Contains(res.ClearCtx, "__all__") {
		t.Errorf("«menú» reinicia (por el horario), got %s %v", res.NextState, res.ClearCtx)
	}
}

// FALLBACK_MENU por otros caminos (sin la marca del tope) sigue contestando como hoy.
func TestFallbackMenu_WithoutCapMarkStillReplies(t *testing.T) {
	m := sm.NewMachine()
	sm.RegisterInterceptors(m)
	RegisterPostActionHandlers(m, nil, nil)

	res, err := m.Process(context.Background(), testSess(sm.StateFallbackMenu), textM("hola?"))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || hasEvent(res, "escalation_cap_input_ignored") {
		t.Fatalf("sin la marca se re-muestran los botones, got %+v %+v", res.Messages, res.Events)
	}
	if bm, ok := res.Messages[0].(*sm.ButtonMessage); !ok || bm.Text != "Por favor selecciona una opción:" {
		t.Errorf("el texto de hoy, got %+v", res.Messages[0])
	}
}

// escalateTurnWith es escalateTurn con lo que deja el sitio que escala antes de encadenar: su
// motivo y, si el paciente pidió la persona, la marca.
func escalateTurnWith(t *testing.T, m *sm.Machine, stored map[string]string, reason string, asked bool) *sm.StateResult {
	t.Helper()
	stored[sm.CtxEscalationReason] = reason
	if asked {
		stored[sm.CtxPatientAskedForAgent] = "1"
	}
	return escalateTurn(t, m, stored)
}

// Las escalaciones que dispara el bot por una orden dudosa no son un ciclo del paciente: de noche,
// desviadas una y otra vez, no suman al tope ni lo cortan. Después, el paciente conserva sus tres
// pedidos.
func TestEscalationCap_BotTriggeredDiversionsDoNotCut(t *testing.T) {
	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(noAgentsServer(t).URL), testEscalationConfig(), nil)

	stored := map[string]string{}
	orderDoubts := []string{
		sm.EscalationReasonCupsPossibleMisread, sm.EscalationReasonOCRNoCode, sm.EscalationReasonOCRFailedReads,
		sm.EscalationReasonQuantityOutOfRange, sm.EscalationReasonSanitasBlock, sm.EscalationReasonCupsPossibleMisread,
	}
	for i, reason := range orderDoubts {
		if res := escalateTurnWith(t, m, stored, reason, false); !hasEvent(res, "escalation_no_agents") {
			t.Fatalf("duda %d (%s): esperaba el aviso de «no hay asesores», got %s %+v", i+1, reason, res.NextState, res.Events)
		}
	}
	if got := stored[sm.CtxEscalationCount]; got != "" {
		t.Fatalf("las dudas de la orden no suman al tope: escalation_count = %q", got)
	}
	for i := 1; i <= escalationSessionCap; i++ {
		if res := escalateTurnWith(t, m, stored, sm.EscalationReasonPatientAsked, true); !hasEvent(res, "escalation_no_agents") {
			t.Fatalf("pedido %d del paciente tras las dudas: esperaba el aviso, got %s %+v", i, res.NextState, res.Events)
		}
	}
}

// Con el contador lleno por el paciente, una escalación del bot tampoco corta: escala.
func TestEscalationCap_BotTriggeredEscalationNotCutByFullCounter(t *testing.T) {
	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(escalationTestServer(t).URL), testEscalationConfig(), nil)

	stored := map[string]string{sm.CtxEscalationCount: strconv.Itoa(escalationSessionCap)}
	res := escalateTurnWith(t, m, stored, sm.EscalationReasonOCRNoCode, false)
	if res.NextState != sm.StateEscalated {
		t.Fatalf("esperaba ESCALATED, got %s %+v", res.NextState, res.Events)
	}
	if got := stored[sm.CtxEscalationCount]; got != strconv.Itoa(escalationSessionCap) {
		t.Errorf("la escalación del bot no suma: escalation_count = %q", got)
	}
}

// Los ciclos del paciente sí suman: tres desvíos por entradas inválidas repetidas, o tres pedidos de
// asesor, y el cuarto recibe el corte del tope (sin asesores en horario, tras gastar el margen).
func TestEscalationCap_PatientCyclesCut(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason string
		asked  bool
	}{
		{"entradas inválidas", sm.EscalationReasonMaxRetries, false},
		{"pidió asesor", sm.EscalationReasonPatientAsked, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := sm.NewMachine()
			RegisterEscalationHandlers(m, bird.NewClientForTest(noAgentsServer(t).URL), testEscalationConfig(), nil)

			stored := map[string]string{sm.CtxNoAgentsPasses: strconv.Itoa(noAgentsFreePasses)} // margen ya gastado
			for i := 1; i <= escalationSessionCap; i++ {
				if res := escalateTurnWith(t, m, stored, tc.reason, tc.asked); !hasEvent(res, "escalation_no_agents") {
					t.Fatalf("vuelta %d: esperaba el aviso de «no hay asesores», got %s %+v", i, res.NextState, res.Events)
				}
			}
			res := escalateTurnWith(t, m, stored, tc.reason, tc.asked)
			if !hasEvent(res, "escalation_cap_reached") || res.NextState != sm.StateFallbackMenu {
				t.Fatalf("la 4.ª vuelta recibe el corte del tope, got %s %+v", res.NextState, res.Events)
			}
		})
	}
}

// f7 (B-batch R2-1): la marca del corte describe el corte. Una salida exenta del tope (aquí, una
// escalación que dispara el bot sobre una sesión ya cortada) la borra: si después la sesión llega a
// FALLBACK_MENU por otro camino, el bot muestra los botones en vez de callar por una marca vieja. El
// contador no se toca: el siguiente pedido del paciente vuelve a cortar.
func TestEscalationCap_ExemptExitClearsCappedMark(t *testing.T) {
	m := sm.NewMachine()
	RegisterEscalationHandlers(m, bird.NewClientForTest(escalationTestServer(t).URL), testEscalationConfig(), nil)

	stored := map[string]string{
		sm.CtxEscalationCount:  strconv.Itoa(escalationSessionCap),
		sm.CtxEscalationCapped: "1",
	}
	if res := escalateTurnWith(t, m, stored, sm.EscalationReasonOCRNoCode, false); res.NextState != sm.StateEscalated {
		t.Fatalf("la escalación del bot no corta, got %s %+v", res.NextState, res.Events)
	}
	if stored[sm.CtxEscalationCapped] != "" {
		t.Fatal("la salida exenta debía borrar la marca del corte")
	}
	if res := escalateTurnWith(t, m, stored, sm.EscalationReasonPatientAsked, true); !hasEvent(res, "escalation_cap_reached") ||
		stored[sm.CtxEscalationCapped] == "" {
		t.Fatalf("el pedido del paciente vuelve a cortar y a marcar, got %s %+v", res.NextState, res.Events)
	}
}
