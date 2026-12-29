package statemachine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/session"
)

func newSess(state string) *session.Session {
	return &session.Session{
		ID:           "sess-1",
		PhoneNumber:  "+573001234567",
		CurrentState: state,
		Status:       session.StatusActive,
		Context:      make(map[string]string),
		CreatedAt:    time.Now(),
		ExpiresAt:    time.Now().Add(2 * time.Hour),
	}
}

func textMsg(text string) bird.InboundMessage {
	return bird.InboundMessage{
		ID: "msg-1", Phone: "+573001234567",
		MessageType: "text", Text: text, ReceivedAt: time.Now(),
	}
}

func postbackMsg(payload string) bird.InboundMessage {
	return bird.InboundMessage{
		ID: "msg-pb-1", Phone: "+573001234567",
		MessageType: "text", IsPostback: true, PostbackPayload: payload,
		ReceivedAt: time.Now(),
	}
}

func typedMsg(msgType string) bird.InboundMessage {
	return bird.InboundMessage{
		ID: "msg-t-1", Phone: "+573001234567",
		MessageType: msgType, ReceivedAt: time.Now(),
	}
}

// ==================== MenuResetInterceptor ====================

func TestMenuReset_Keywords(t *testing.T) {
	interceptor := MenuResetInterceptor()
	ctx := context.Background()

	keywords := []string{"menu", "menú", "inicio", "reiniciar", "0"}
	for _, kw := range keywords {
		t.Run(kw, func(t *testing.T) {
			sess := newSess(StateAskDocument)
			result, intercepted := interceptor(ctx, sess, textMsg(kw))
			if !intercepted {
				t.Fatal("expected interception")
			}
			// R1.9 de las pruebas del flujo completo (2026-11-30): «menú» pasa por el horario como el
			// primer mensaje; antes iba directo a GREETING y fuera de horario daba el menú completo.
			if result.NextState != StateCheckBusinessHours {
				t.Errorf("expected CHECK_BUSINESS_HOURS, got %s", result.NextState)
			}
			if len(result.ClearCtx) == 0 || result.ClearCtx[0] != "__all__" {
				t.Error("expected ClearCtx __all__")
			}
		})
	}
}

func TestMenuReset_UpperCase(t *testing.T) {
	interceptor := MenuResetInterceptor()
	sess := newSess(StateAskDocument)
	// Keywords are compared lowercase; "MENU" should NOT match because input is lowercased
	// Actually the interceptor does: strings.TrimSpace(strings.ToLower(msg.Text))
	result, intercepted := interceptor(context.Background(), sess, textMsg("MENU"))
	if !intercepted {
		t.Fatal("expected uppercase MENU to be intercepted (lowered to menu)")
	}
	if result.NextState != StateCheckBusinessHours {
		t.Errorf("expected CHECK_BUSINESS_HOURS, got %s", result.NextState)
	}
}

func TestMenuReset_NotInTerminated(t *testing.T) {
	interceptor := MenuResetInterceptor()
	ctx := context.Background()

	for _, state := range []string{StateTerminated, StateEscalated} {
		t.Run(state, func(t *testing.T) {
			sess := newSess(state)
			_, intercepted := interceptor(ctx, sess, textMsg("menu"))
			if intercepted {
				t.Errorf("should NOT intercept in %s", state)
			}
		})
	}
}

func TestMenuReset_PostbackIgnored(t *testing.T) {
	interceptor := MenuResetInterceptor()
	sess := newSess(StateAskDocument)
	_, intercepted := interceptor(context.Background(), sess, postbackMsg("menu"))
	if intercepted {
		t.Error("should NOT intercept postback even if payload is 'menu'")
	}
}

func TestMenuReset_PartialMatch(t *testing.T) {
	interceptor := MenuResetInterceptor()
	sess := newSess(StateAskDocument)

	nonKeywords := []string{"menuitem", "menudo", "inicial", "00", "menu principal"}
	for _, input := range nonKeywords {
		t.Run(input, func(t *testing.T) {
			_, intercepted := interceptor(context.Background(), sess, textMsg(input))
			if intercepted {
				t.Errorf("should NOT intercept partial match %q", input)
			}
		})
	}
}

func TestMenuReset_EventData(t *testing.T) {
	interceptor := MenuResetInterceptor()
	sess := newSess(StateAskDocument)
	result, intercepted := interceptor(context.Background(), sess, textMsg("inicio"))
	if !intercepted {
		t.Fatal("expected interception")
	}
	if len(result.Events) == 0 {
		t.Fatal("expected event")
	}
	ev := result.Events[0]
	if ev.Type != "menu_reset" {
		t.Errorf("expected menu_reset event, got %s", ev.Type)
	}
	if ev.Data["from_state"] != StateAskDocument {
		t.Errorf("expected from_state=ASK_DOCUMENT, got %v", ev.Data["from_state"])
	}
}

// ==================== UnsupportedMessageInterceptor ====================

func TestUnsupported_UnsupportedTypes(t *testing.T) {
	interceptor := UnsupportedMessageInterceptor()
	ctx := context.Background()

	unsupported := []string{"audio", "video", "location", "contact", "sticker"}
	for _, typ := range unsupported {
		t.Run(typ, func(t *testing.T) {
			sess := newSess(StateMainMenu)
			result, intercepted := interceptor(ctx, sess, typedMsg(typ))
			if !intercepted {
				t.Fatalf("expected interception for %s", typ)
			}
			if result.NextState != StateMainMenu {
				t.Errorf("expected state to stay %s, got %s", StateMainMenu, result.NextState)
			}
			if len(result.Messages) == 0 {
				t.Error("expected error message")
			}
		})
	}
}

func TestUnsupported_TextPasses(t *testing.T) {
	interceptor := UnsupportedMessageInterceptor()
	_, intercepted := interceptor(context.Background(), newSess(StateMainMenu), textMsg("hola"))
	if intercepted {
		t.Error("text should NOT be intercepted")
	}
}

func TestUnsupported_ImagePasses(t *testing.T) {
	interceptor := UnsupportedMessageInterceptor()
	_, intercepted := interceptor(context.Background(), newSess(StateMainMenu), typedMsg("image"))
	if intercepted {
		t.Error("image should NOT be intercepted by UnsupportedMessage (handled by ImageOutOfContext)")
	}
}

// ==================== ImageOutOfContextInterceptor ====================

func TestImageOutOfContext_InUpload(t *testing.T) {
	interceptor := ImageOutOfContextInterceptor()
	sess := newSess(StateUploadMedicalOrder)
	_, intercepted := interceptor(context.Background(), sess, typedMsg("image"))
	if intercepted {
		t.Error("image in UPLOAD_MEDICAL_ORDER should NOT be intercepted")
	}
}

// TestImageOutOfContext_InEmgUpload: la 2ª orden EMG (consolidación Fisiatría) se sube como foto en
// UPLOAD_EMG_ORDER. El interceptor NO debe rechazarla (antes lo hacía → paciente atascado, evento
// image_out_of_context{state:UPLOAD_EMG_ORDER}).
func TestImageOutOfContext_InEmgUpload(t *testing.T) {
	interceptor := ImageOutOfContextInterceptor()
	for _, typ := range []string{"image", "document"} {
		t.Run(typ, func(t *testing.T) {
			sess := newSess(StateUploadEmgOrder)
			_, intercepted := interceptor(context.Background(), sess, typedMsg(typ))
			if intercepted {
				t.Errorf("%s en UPLOAD_EMG_ORDER NO debe interceptarse (es la 2ª orden EMG)", typ)
			}
		})
	}
}

func TestImageOutOfContext_OutsideUpload(t *testing.T) {
	interceptor := ImageOutOfContextInterceptor()
	// MAIN_MENU se excluye a propósito: una foto ahí = intención de agendar, la maneja
	// PhotoIntentInterceptor (ver TestImageOutOfContext_MainMenuPassesThrough).
	states := []string{StateAskDocument, StateConfirmIdentity}
	for _, state := range states {
		t.Run(state, func(t *testing.T) {
			sess := newSess(state)
			result, intercepted := interceptor(context.Background(), sess, typedMsg("image"))
			if !intercepted {
				t.Fatalf("expected interception in %s", state)
			}
			if result.NextState != state {
				t.Errorf("expected state to stay %s, got %s", state, result.NextState)
			}
		})
	}
}

// MAIN_MENU debe DEJARSE PASAR por ImageOutOfContext (para que PhotoIntentInterceptor arranque el flujo
// de agendar en vez del dead-end "No esperaba una imagen"). Ver §3.6.
func TestImageOutOfContext_MainMenuPassesThrough(t *testing.T) {
	interceptor := ImageOutOfContextInterceptor()
	for _, typ := range []string{"image", "document"} {
		t.Run(typ, func(t *testing.T) {
			sess := newSess(StateMainMenu)
			if _, intercepted := interceptor(context.Background(), sess, typedMsg(typ)); intercepted {
				t.Errorf("%s en MAIN_MENU NO debe interceptarse por ImageOutOfContext (lo maneja PhotoIntent)", typ)
			}
		})
	}
}

// FALLBACK_MENU debe DEJARSE PASAR (una foto ahí = intención de agendar → PhotoIntent la arranca).
func TestImageOutOfContext_FallbackMenuPassesThrough(t *testing.T) {
	interceptor := ImageOutOfContextInterceptor()
	sess := newSess(StateFallbackMenu)
	if _, intercepted := interceptor(context.Background(), sess, typedMsg("image")); intercepted {
		t.Error("imagen en FALLBACK_MENU NO debe interceptarse por ImageOutOfContext (la maneja PhotoIntent)")
	}
}

// OUT_OF_HOURS_MENU: una foto NO cae al dead-end genérico; se responde con aviso de horarios (no agenda).
func TestImageOutOfContext_OutOfHoursMenuMessage(t *testing.T) {
	interceptor := ImageOutOfContextInterceptor()
	sess := newSess(StateOutOfHoursMenu)
	result, intercepted := interceptor(context.Background(), sess, typedMsg("image"))
	if !intercepted {
		t.Fatal("esperaba interceptar la foto en OUT_OF_HOURS_MENU")
	}
	if len(result.Events) == 0 || result.Events[0].Type != "image_out_of_hours" {
		t.Errorf("esperaba evento image_out_of_hours, got %+v", result.Events)
	}
	if len(result.Messages) == 0 {
		t.Error("esperaba el mensaje de horarios")
	}
}

func TestImageOutOfContext_TextIgnored(t *testing.T) {
	interceptor := ImageOutOfContextInterceptor()
	_, intercepted := interceptor(context.Background(), newSess(StateAskDocument), textMsg("hello"))
	if intercepted {
		t.Error("text should NOT be intercepted by ImageOutOfContext")
	}
}

// ==================== RegisterInterceptors ====================

func TestRegisterInterceptors_Count(t *testing.T) {
	m := NewMachine()
	RegisterInterceptors(m)
	if len(m.interceptors) != 8 { // + AIAgentInterceptor
		t.Errorf("expected 8 interceptors, got %d", len(m.interceptors))
	}
}

// === «ayuda» ya no escala ===

func TestEscalationKeywords_AyudaNoLongerEscalates(t *testing.T) {
	if IsEscalationKeyword("ayuda") {
		t.Fatal(`IsEscalationKeyword("ayuda") debe ser false`)
	}
	sess := newSess(StateAskClientType)
	for _, text := range []string{"necesito ayuda para agendar", "ayuda", "Ayuda!"} {
		if _, handled := EscalationKeywordsInterceptor()(context.Background(), sess, bird.InboundMessage{Text: text}); handled {
			t.Errorf("%q no debe escalar", text)
		}
	}
	for _, text := range []string{"asesor", "quiero un agente", "humano", "asesora", "asesores", "agentes"} {
		if _, handled := EscalationKeywordsInterceptor()(context.Background(), sess, bird.InboundMessage{Text: text}); !handled {
			t.Errorf("%q debe seguir escalando", text)
		}
	}
	if !IsEscalationKeyword("asesor") {
		t.Error(`IsEscalationKeyword("asesor") debe ser true`)
	}
}

func TestHelpWordInterceptor_MenusShowHelp(t *testing.T) {
	for _, state := range []string{StateMainMenu, StateOutOfHoursMenu} {
		for _, text := range []string{"ayuda", "Ayuda!", " ayuda. ", "¡AYUDA?"} {
			res, handled := HelpWordInterceptor()(context.Background(), newSess(state), bird.InboundMessage{Text: text})
			if !handled || res.NextState != StateShowHelp {
				t.Fatalf("%s %q: handled=%v res=%+v", state, text, handled, res)
			}
			wantEvent := "menu_selected"
			if state == StateOutOfHoursMenu {
				wantEvent = "ooh_help_selected"
			}
			if len(res.Events) == 0 || res.Events[0].Type != wantEvent {
				t.Fatalf("%s %q: evento inesperado %+v", state, text, res.Events)
			}
			if state == StateMainMenu && res.Events[0].Data["option"] != "ayuda" {
				t.Fatalf("%s %q: falta option=ayuda %+v", state, text, res.Events)
			}
		}
	}
	res, _ := HelpWordInterceptor()(context.Background(), newSess(StateOutOfHoursMenu), bird.InboundMessage{Text: "ayuda"})
	if res.UpdateCtx["help_source"] != "ooh" {
		t.Errorf("OUT_OF_HOURS_MENU debe marcar help_source=ooh: %v", res.UpdateCtx)
	}
}

func TestHelpWordInterceptor_RepeatsLastBotMessage(t *testing.T) {
	sess := newSess(StateAskDocument)
	sess.RetryCount = 2
	sess.Context[CtxLastBotMsg] = "¿Cuál es tu número de documento?"
	res, handled := HelpWordInterceptor()(context.Background(), sess, bird.InboundMessage{Text: "Ayuda"})
	if !handled || res.NextState != StateAskDocument {
		t.Fatalf("handled=%v res=%+v", handled, res)
	}
	tm, ok := res.Messages[0].(*TextMessage)
	if !ok || tm.Text != "¿Cuál es tu número de documento?\n\nSi prefieres hablar con un asesor, escribe *asesor*." {
		t.Fatalf("texto inesperado: %+v", res.Messages)
	}
	if sess.RetryCount != 2 {
		t.Errorf("no debe tocar RetryCount: %d", sess.RetryCount)
	}
}

func TestHelpWordInterceptor_NotIntercepted(t *testing.T) {
	// Sin último mensaje del bot.
	if _, handled := HelpWordInterceptor()(context.Background(), newSess(StateAskDocument), bird.InboundMessage{Text: "ayuda"}); handled {
		t.Error("sin CtxLastBotMsg no debe interceptar")
	}
	for _, state := range []string{StateEscalated, StateEscalateToAgent, StateTerminated, StateMainMenu} {
		sess := newSess(state)
		sess.Context[CtxLastBotMsg] = "hola"
		msg := bird.InboundMessage{Text: "ayuda"}
		if state == StateMainMenu {
			msg = bird.InboundMessage{Text: "ayuda", IsPostback: true, PostbackPayload: "ayuda"}
		}
		if _, handled := HelpWordInterceptor()(context.Background(), sess, msg); handled {
			t.Errorf("%s no debe interceptar", state)
		}
	}
	// Frase con más palabras: no es la palabra sola.
	sess := newSess(StateAskDocument)
	sess.Context[CtxLastBotMsg] = "x"
	if _, handled := HelpWordInterceptor()(context.Background(), sess, bird.InboundMessage{Text: "necesito ayuda"}); handled {
		t.Error("una frase no debe interceptar")
	}
}

// El worker recorta CtxLastBotMsg a LastBotMsgMaxRunes: un texto en el tope es una pregunta a
// medias y no se repite; el paso lo atiende como siempre. Uno más corto sí.
func TestHelpWordInterceptor_TruncatedLastMessageNotRepeated(t *testing.T) {
	sess := newSess(StateAskDocument)
	sess.Context[CtxLastBotMsg] = strings.Repeat("á", LastBotMsgMaxRunes)
	if _, handled := HelpWordInterceptor()(context.Background(), sess, bird.InboundMessage{Text: "ayuda"}); handled {
		t.Error("texto recortado al tope: no debe interceptar")
	}
	sess.Context[CtxLastBotMsg] = strings.Repeat("á", LastBotMsgMaxRunes-1)
	if _, handled := HelpWordInterceptor()(context.Background(), sess, bird.InboundMessage{Text: "ayuda"}); !handled {
		t.Error("texto bajo el tope: debe repetirlo")
	}
}

func TestHelpWordInterceptor_NoteDoesNotStack(t *testing.T) {
	sess := newSess(StateAskDocument)
	sess.Context[CtxLastBotMsg] = "¿Cuál es tu número de documento?"
	var text string
	for i := 0; i < 3; i++ {
		res, handled := HelpWordInterceptor()(context.Background(), sess, bird.InboundMessage{Text: "ayuda"})
		if !handled {
			t.Fatal("esperaba interceptar")
		}
		text = res.Messages[0].(*TextMessage).Text
		sess.Context[CtxLastBotMsg] = text // el worker guarda lo último que salió
	}
	if n := strings.Count(text, repeatAsesorNote); n != 1 {
		t.Fatalf("la nota debe aparecer una vez, salió %d: %q", n, text)
	}
}

// TestUnsupported_FileStepsAskForTheFile (N14): en los pasos que esperan una foto o PDF el aviso
// pide ese archivo, no «tu respuesta como texto».
func TestUnsupported_FileStepsAskForTheFile(t *testing.T) {
	cases := map[string]string{
		StateUploadMedicalOrder:        "orden médica",
		StateUploadEmgOrder:            "orden médica",
		StateMedicationReceiveHistoria: "historia clínica",
		StateMedicationReceiveOrden:    "orden médica",
	}
	for state, doc := range cases {
		result, ok := UnsupportedMessageInterceptor()(context.Background(), newSess(state), typedMsg("sticker"))
		if !ok {
			t.Fatalf("%s: no interceptó el sticker", state)
		}
		text := OutboundText(result.Messages[0])
		if strings.Contains(text, "como texto") || !strings.Contains(text, doc) || !strings.Contains(text, "foto") {
			t.Errorf("%s: aviso = %q", state, text)
		}
	}
	result, _ := UnsupportedMessageInterceptor()(context.Background(), newSess(StateAskDocument), typedMsg("sticker"))
	if !strings.Contains(OutboundText(result.Messages[0]), "como texto") {
		t.Error("en un paso de texto el aviso sigue pidiendo la respuesta como texto")
	}
}

// Revisión final C1 (2026-11-30): una sesión NUEVA nace en CHECK_BUSINESS_HOURS; si su primer
// mensaje es «menú», el interceptor devolvía ese mismo estado, la cadena no arrancaba y el paciente
// no recibía nada. Con la sesión en CHECK_BUSINESS_HOURS el interceptor no actúa: el paso normal
// hace exactamente lo mismo.
func TestMenuReset_NewSessionLetsTheHoursStepRun(t *testing.T) {
	m := NewMachine()
	m.AddInterceptor(MenuResetInterceptor())
	ran := false
	m.Register(StateCheckBusinessHours, func(context.Context, *session.Session, bird.InboundMessage) (*StateResult, error) {
		ran = true
		return NewResult(StateMainMenu).WithText("saludo"), nil
	})
	sess := newSess(StateCheckBusinessHours)
	res, err := m.Process(context.Background(), sess, textMsg("Menú"))
	if err != nil {
		t.Fatal(err)
	}
	if !ran || res.NextState != StateMainMenu || len(res.Messages) == 0 {
		t.Fatalf("la sesión nueva debe recibir el saludo: corrió=%v estado=%s mensajes=%d", ran, res.NextState, len(res.Messages))
	}
}

// R14.3b (2026-11-30, canal sin interactivos): con el tope de escalaciones alcanzado, el título
// «Volver al inicio» ESCRITO se ignoraba porque el corte miraba el texto crudo antes de traducirlo
// al botón (M4 de la revisión final). Escrito, vale como el botón.
func TestEscalationCap_TypedButtonTitleIsNotIgnored(t *testing.T) {
	sess := newSess(StateFallbackMenu)
	sess.Context[CtxEscalationCapped] = "1"
	sess.Context[CtxShownButtons] = `{"state":"FALLBACK_MENU","buttons":{"volver al inicio":"action:restart","terminar chat":"action:end"}}`
	for _, text := range []string{"Volver al inicio", "terminar chat"} {
		if IgnoredByEscalationCap(sess, bird.InboundMessage{MessageType: "text", Text: text}) {
			t.Errorf("%q escrito debe valer como el botón del corte", text)
		}
	}
	if !IgnoredByEscalationCap(sess, bird.InboundMessage{MessageType: "text", Text: "asesor"}) {
		t.Error("otro texto sigue ignorado")
	}
}

// El evento guarda solo la palabra con la que pidió un asesor, nunca la frase: puede traer datos personales.
func TestEscalationKeywordsInterceptor_EventHasOnlyTheWord(t *testing.T) {
	sess := &session.Session{ID: "s1", CurrentState: StateMainMenu, Context: map[string]string{}}
	res, ok := EscalationKeywordsInterceptor()(context.Background(), sess,
		bird.InboundMessage{Text: "Soy Fulana de Tal y quiero un Asesor, para la cita de mi papá"})
	if !ok {
		t.Fatal("la frase pide un asesor")
	}
	if got := res.Events[0].Data["keyword"]; got != "asesor" {
		t.Fatalf("keyword = %q, quería solo la palabra", got)
	}
}

// En la pregunta de ocupación «asesora de ventas» es la respuesta: solo un pedido claro escala.
func TestEscalationKeywords_OccupationIsNotARequest(t *testing.T) {
	escalates := func(state, id, text string) bool {
		_, handled := EscalationKeywordsInterceptor()(context.Background(), newSess(state), bird.InboundMessage{ID: id, Text: text})
		if id == "m" && handled != AsksForAgent(state, text) {
			t.Errorf("%s %q: el interceptor y AsksForAgent no coinciden", state, text)
		}
		return handled
	}
	for _, text := range []string{
		"asesora de ventas", "Asesor comercial", "Soy asesora", "asesora comercial.", "agente de tránsito", "Agente de call center",
		"trabajo como asesor en un banco", "Talento humano", "necesito decir que soy asesora",
	} {
		if escalates(StateRegOccupation, "m", text) {
			t.Errorf("%q es una ocupación", text)
		}
		if !escalates(StateRegAddress, "m", text) {
			t.Errorf("%q: en los demás pasos, igual que siempre", text)
		}
	}
	for _, text := range []string{
		"asesor", "Asesora", "ASESOR.", "un asesor", "asesor por favor", "Agente humano", "con una asesora", "humano",
		"quiero un asesor", "quiero hablar con un asesor", "hablar con una asesora", "¿Me comunicas con un asesor?", "necesito un agente",
		"Necesito ayuda de un asesor", "pásame con un asesor por favor", "que me atienda una asesora", "Prefiero hablar con un humano",
		"comunicadora y asesora", "soy docente. Quiero un asesor", "hay algún asesor?", "un asesor que me ayude",
	} {
		if !escalates(StateRegOccupation, "m", text) {
			t.Errorf("%q pide una persona", text)
		}
	}
	// El dato que escribe un asesor al devolver el caso (bot_reanudar) nunca es un pedido.
	for _, text := range []string{"asesora", "Asesora de ventas"} {
		if escalates(StateRegOccupation, AgentDataIDPrefix+"nectar:1-2", text) {
			t.Errorf("%q escrito por el asesor vuelve a escalar", text)
		}
	}
	if !escalates(StateRegAddress, AgentDataIDPrefix+"nectar:1-2", "asesor") {
		t.Error("en los demás pasos, igual que siempre")
	}
}
