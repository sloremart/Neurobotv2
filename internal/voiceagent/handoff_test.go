package voiceagent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/repository/local"
	"github.com/neuro-bot/neuro-bot/internal/session"
)

var (
	_ TemplateSender = (*bird.Client)(nil)
	_ HandoffStore   = (*local.VoiceAgentRepo)(nil)
)

const (
	callerPhone = "+573001112233"
	otherPhone  = "+573004445566"
	thirdPhone  = "+573007778899"
	fallbackTel = "600 000 0000"
	waNumber    = "+57 300 000 0001"
)

type sendResult struct {
	sent bird.ProactiveSend
	err  error
}

type fakeSender struct {
	mu     sync.Mutex
	queue  []sendResult
	phones []string
	during func(phone string) // se llama antes de responder, dentro del envío
}

func (f *fakeSender) SendProactiveTemplate(_ context.Context, phone string, _ bird.TemplateConfig) (bird.ProactiveSend, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.phones = append(f.phones, phone)
	if f.during != nil {
		f.during(phone)
	}
	if len(f.queue) == 0 {
		return bird.ProactiveSend{}, errors.New("sin respuesta preparada")
	}
	r := f.queue[0]
	f.queue = f.queue[1:]
	return r.sent, r.err
}

type fakeHandoffs struct {
	rows       []local.VoiceHandoff
	closed     map[int64]time.Time
	addErr     error
	listErr    error
	markErr    map[int64]error
	listBefore time.Time
}

func (f *fakeHandoffs) AddHandoff(_ context.Context, h local.VoiceHandoff) error {
	if f.addErr != nil {
		return f.addErr
	}
	h.ID = int64(len(f.rows) + 1)
	f.rows = append(f.rows, h)
	return nil
}

func (f *fakeHandoffs) UnansweredHandoffs(_ context.Context, before time.Time) ([]local.VoiceHandoff, error) {
	f.listBefore = before
	return f.rows, f.listErr
}

func (f *fakeHandoffs) MarkHandoffClosed(_ context.Context, id int64, now time.Time) error {
	if err := f.markErr[id]; err != nil {
		return err
	}
	if f.closed == nil {
		f.closed = map[int64]time.Time{}
	}
	f.closed[id] = now
	return nil
}

func okSend(id string) sendResult {
	return sendResult{sent: bird.ProactiveSend{MessageID: "m", Key: "nectar:" + id}}
}

func failSend(err error) sendResult { return sendResult{err: err} }

type handoffFixture struct {
	h      *Handoff
	sender *fakeSender
	store  *fakeHandoffs
	call   *Call
}

func newHandoffFixture(caller string, results ...sendResult) *handoffFixture {
	sender := &fakeSender{queue: results}
	store := &fakeHandoffs{}
	o := Options{
		FallbackPhone: fallbackTel, WhatsAppNumber: waNumber, Forwarded: []string{"+576015550100"},
		Now: func() time.Time { return time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC) },
	}
	return &handoffFixture{
		h: NewHandoff(sender, store, bird.TemplateConfig{ProjectID: "p"}, o), sender: sender, store: store,
		call: &Call{
			Start:   CallStart{CallID: "llamada-1", CallerPhone: caller},
			Session: &session.Session{ID: "voz-abc", Context: map[string]string{}},
		},
	}
}

func (f *handoffFixture) do(t *testing.T, phone, reason string) Reply {
	t.Helper()
	r, err := f.h.Handle(context.Background(), f.call, []byte(fmt.Sprintf(`{"telefono":%q,"motivo":%q}`, phone, reason)))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	return r
}

func assertReply(t *testing.T, got Reply, status, say string) {
	t.Helper()
	if got.Status != status || got.Say != say {
		t.Errorf("respuesta = {%s, %q}, quería {%s, %q}", got.Status, got.Say, status, say)
	}
}

const (
	sayOK    = "Ya te escribí. Toca el botón para seguir."
	sayAgent = "Ya tienes una conversación con un asesor en WhatsApp; escríbele por ahí."
	sayAsk   = "No pude enviar el mensaje a ese número. ¿Me das otro celular que tenga WhatsApp?"
)

func TestHandoff_SentToTheCaller(t *testing.T) {
	f := newHandoffFixture(callerPhone, okSend("77"))
	r := f.do(t, "", "agendar")
	assertReply(t, r, StatusGoWhatsApp, sayOK)
	if len(f.sender.phones) != 1 || f.sender.phones[0] != callerPhone {
		t.Errorf("envíos = %v", f.sender.phones)
	}
	if len(f.store.rows) != 1 || f.store.rows[0].Key != "nectar:77" || f.store.rows[0].CallID != "llamada-1" ||
		f.store.rows[0].SentAt.IsZero() {
		t.Errorf("filas = %+v", f.store.rows)
	}
	if f.call.Record.Outcome != "whatsapp_enviado" || f.call.Record.Reason != "agendar" {
		t.Errorf("registro = %q / %q", f.call.Record.Outcome, f.call.Record.Reason)
	}
}

func TestHandoff_DictatedPhoneWinsAndUnknownReasonIsOther(t *testing.T) {
	f := newHandoffFixture(callerPhone, okSend("77"))
	f.do(t, "300 444 55 66", "inventado")
	if f.sender.phones[0] != otherPhone || f.call.Record.Reason != "otro" {
		t.Errorf("envío a %v, motivo %q", f.sender.phones, f.call.Record.Reason)
	}
}

func TestHandoff_NoPhoneAsksWithoutSending(t *testing.T) {
	for name, caller := range map[string]string{"sin número": "", "desviado": "+576015550100", "fijo": "+576011234567"} {
		f := newHandoffFixture(caller, okSend("1"))
		r := f.do(t, "", "agendar")
		if r.Status != StatusRetry || r.Say == "" || len(f.sender.phones) != 0 {
			t.Errorf("%s: %+v, envíos %v", name, r, f.sender.phones)
		}
		if mem := loadHandoffMemory(f.call); mem.Attempts != 0 {
			t.Errorf("%s: gastó un intento", name)
		}
	}
}

func TestHandoff_InvalidDictatedPhoneAsksWithoutSpendingAnAttempt(t *testing.T) {
	f := newHandoffFixture(callerPhone, okSend("1"))
	for _, bad := range []string{"6011234567", "30012345", "anonymous", "+576015550100"} {
		r := f.do(t, bad, "agendar")
		if r.Status != StatusRetry || !strings.Contains(r.Say, "repites") {
			t.Errorf("%q: %+v", bad, r)
		}
	}
	if len(f.sender.phones) != 0 || loadHandoffMemory(f.call).Attempts != 0 {
		t.Error("un número inválido envió o gastó intento")
	}
}

func TestHandoff_SamePhoneSendsOnce(t *testing.T) {
	f := newHandoffFixture(callerPhone, okSend("77"), okSend("78"))
	first := f.do(t, "", "agendar")
	second := f.do(t, "300 111 22 33", "agendar") // el mismo, dictado
	assertReply(t, second, first.Status, first.Say)
	if len(f.sender.phones) != 1 || len(f.store.rows) != 1 {
		t.Errorf("envíos %v, filas %d", f.sender.phones, len(f.store.rows))
	}
}

func TestHandoff_SecondPhoneSendsThirdDoesNot(t *testing.T) {
	f := newHandoffFixture(callerPhone, okSend("77"), okSend("78"), okSend("79"))
	f.do(t, "", "agendar")
	assertReply(t, f.do(t, otherPhone, "agendar"), StatusGoWhatsApp, sayOK)
	r := f.do(t, thirdPhone, "agendar")
	assertReply(t, r, StatusOK, "No pude enviarte el mensaje por WhatsApp. Puedes llamar al "+fallbackTel+".")
	if len(f.sender.phones) != 2 || f.sender.phones[1] != otherPhone {
		t.Errorf("envíos = %v", f.sender.phones)
	}
	// los dos ya enviados siguen repitiéndose sin enviar
	assertReply(t, f.do(t, "", "agendar"), StatusGoWhatsApp, sayOK)
	if len(f.sender.phones) != 2 {
		t.Errorf("envíos = %v", f.sender.phones)
	}
}

func TestHandoff_AgentConversation(t *testing.T) {
	f := newHandoffFixture(callerPhone, failSend(fmt.Errorf("%w (conversation_id=9)", bird.ErrConversationWithAgent)))
	assertReply(t, f.do(t, "", "siau"), StatusOK, sayAgent)
	if len(f.store.rows) != 0 || f.call.Record.Outcome != "whatsapp_con_asesor" {
		t.Errorf("filas %d, desenlace %q", len(f.store.rows), f.call.Record.Outcome)
	}
}

func TestHandoff_InDoubtNeverResends(t *testing.T) {
	cases := map[string]error{
		"apertura en duda": fmt.Errorf("x: %w", nectar.ErrOpenInDoubt),
		"plazo":            context.DeadlineExceeded,
		"transporte":       errors.New("read tcp: connection reset"),
	}
	for name, cause := range cases {
		f := newHandoffFixture(callerPhone, failSend(cause), okSend("1"))
		want := "Debería llegarte en un momento; si no, escríbenos al WhatsApp " + waNumber + "."
		assertReply(t, f.do(t, "", "agendar"), StatusOK, want)
		assertReply(t, f.do(t, "", "agendar"), StatusOK, want)
		if len(f.sender.phones) != 1 || len(f.store.rows) != 0 {
			t.Errorf("%s: envíos %v, filas %d", name, f.sender.phones, len(f.store.rows))
		}
		if f.call.Record.Outcome != "whatsapp_en_duda" {
			t.Errorf("%s: desenlace %q", name, f.call.Record.Outcome)
		}
	}
}

func TestHandoff_PhrasesReadWellWithoutConfiguredNumbers(t *testing.T) {
	f := newHandoffFixture(callerPhone, failSend(nectar.ErrOpenInDoubt), failSend(bird.ErrWhatsAppNotificationsDisabled))
	f.h.o.WhatsAppNumber, f.h.o.FallbackPhone = "", ""
	r := f.do(t, "", "agendar")
	if strings.Contains(r.Say, "  ") || strings.Contains(r.Say, " .") || strings.HasSuffix(r.Say, "WhatsApp") {
		t.Errorf("frase de duda sin número: %q", r.Say)
	}
	r = f.do(t, otherPhone, "agendar")
	if r.Status != StatusOK || strings.Contains(r.Say, "  ") || strings.Contains(r.Say, "al .") || strings.Contains(r.Say, "llamar al") {
		t.Errorf("frase alterna sin teléfono: %+v", r)
	}
}

func TestHandoff_RejectedAsksAnotherNumberOnceThenFallback(t *testing.T) {
	rejected := fmt.Errorf("nectar: POST: status 422 reason %q: %w", "phone_invalid", nectar.ErrRecipientRejected)
	f := newHandoffFixture(callerPhone, failSend(rejected), failSend(rejected), okSend("1"))
	assertReply(t, f.do(t, "", "agendar"), StatusRetry, sayAsk)
	// el mismo número repite la petición sin enviar
	assertReply(t, f.do(t, "", "agendar"), StatusRetry, sayAsk)
	r := f.do(t, otherPhone, "agendar")
	assertReply(t, r, StatusOK, "No pude enviarte el mensaje por WhatsApp. Puedes llamar al "+fallbackTel+".")
	if len(f.sender.phones) != 2 || len(f.store.rows) != 0 {
		t.Errorf("envíos %v, filas %d", f.sender.phones, len(f.store.rows))
	}
}

func TestHandoff_NonContactableIsTheNumbersFault(t *testing.T) {
	f := newHandoffFixture(callerPhone, failSend(bird.ErrNonContactable))
	assertReply(t, f.do(t, "", "agendar"), StatusRetry, sayAsk)
}

func TestHandoff_RejectedAfterASendHasNoAttemptLeftForAnotherNumber(t *testing.T) {
	f := newHandoffFixture(callerPhone, okSend("77"), failSend(nectar.ErrRecipientRejected))
	f.do(t, "", "agendar")
	r := f.do(t, otherPhone, "agendar")
	if r.Status != StatusOK || !strings.Contains(r.Say, fallbackTel) {
		t.Errorf("sin intentos para otro número = %+v", r)
	}
}

func TestHandoff_NotTheNumbersFaultGoesToTheFallbackPhone(t *testing.T) {
	cases := map[string]error{
		"configuración":                  fmt.Errorf("x: %w", nectar.ErrUnauthorized),
		"plantilla":                      nectar.ErrTemplateRejected,
		"kill switch":                    bird.ErrWhatsAppNotificationsDisabled,
		"lista de salida":                bird.ErrOutboundNotWhitelisted,
		"tope de envíos":                 bird.ErrSendRateLimited,
		"429 de línea":                   bird.ErrLineRateLimited,
		"puente apagado":                 bird.ErrNectarBridgeOff,
		"4xx sin relación con el número": fmt.Errorf("nectar: POST: status 400 reason %q: %w", "otra_cosa", bird.ErrPermanentSend),
		"Néctar no responde (dial)":      &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")},
		"Néctar no responde (DNS)":       &net.DNSError{Err: "no such host", Name: "nectar.invalid"},
	}
	for name, cause := range cases {
		f := newHandoffFixture(callerPhone, failSend(cause), okSend("1"))
		r := f.do(t, "", "agendar")
		assertReply(t, r, StatusOK, "No pude enviarte el mensaje por WhatsApp. Puedes llamar al "+fallbackTel+".")
		if r.Status == StatusRetry || len(f.store.rows) != 0 {
			t.Errorf("%s: pidió otro número o dejó fila", name)
		}
		if f.call.Record.Outcome != "whatsapp_fallo" {
			t.Errorf("%s: desenlace %q", name, f.call.Record.Outcome)
		}
	}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func TestHandoff_ConfigErrorLogsAnError(t *testing.T) {
	buf := captureLog(t)
	f := newHandoffFixture(callerPhone, failSend(nectar.ErrUnauthorized))
	f.do(t, "", "agendar")
	if out := buf.String(); !strings.Contains(out, "level=ERROR") || strings.Contains(out, "3001112233") {
		t.Errorf("log = %q", out)
	}
}

// Una plantilla que falta en NECTAR_TEMPLATE_NAMES: nada salió, así que no se promete que llegará. Con el puente
// de verdad, para que el error sea el que él devuelve.
func TestHandoff_TemplateNotMappedGoesToTheFallbackPhoneAndLogs(t *testing.T) {
	buf := captureLog(t)
	b := nectar.NewBridge(nil, nil)
	b.ChannelID = 7
	_, _, cause := b.OpenWithTemplate(context.Background(), callerPhone, bird.TemplateConfig{ProjectID: "p"})
	f := newHandoffFixture(callerPhone, failSend(cause))
	assertReply(t, f.do(t, "", "agendar"), StatusOK, "No pude enviarte el mensaje por WhatsApp. Puedes llamar al "+fallbackTel+".")
	if f.call.Record.Outcome != "whatsapp_fallo" {
		t.Errorf("desenlace %q", f.call.Record.Outcome)
	}
	if out := buf.String(); !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "NECTAR_TEMPLATE_NAMES") {
		t.Errorf("log = %q", out)
	}
}

// Los fallos sin causa conocida dejan rastro: el texto si lo armó el bot (con los números tapados), y solo el tipo
// si puede traer una URL o el cuerpo de una respuesta.
func TestHandoff_UnrecognizedErrorsLogTheirCauseWithoutThePhone(t *testing.T) {
	transport := &url.Error{Op: "Post", URL: "https://nectar.invalid/x?to=3001112233", Err: errors.New("EOF")}
	cases := map[string]struct {
		cause     error
		want, not string
	}{
		"permanente": {fmt.Errorf("nectar: status 400 reason %q: %w", "otra_cosa", bird.ErrPermanentSend), "otra_cosa", ""},
		"5xx":        {errors.New("nectar: status 503"), "status 503", ""},
		"con número": {errors.New("rechazado +57 300 111 2233"), "rechazado", "111 2233"},
		"transporte": {fmt.Errorf("nectar: POST: %w", transport), "*url.Error", "nectar.invalid"},
		"dos causas": {fmt.Errorf("%w (%w)", errors.New("a"), transport), "*url.Error", "nectar.invalid"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			buf := captureLog(t)
			newHandoffFixture(callerPhone, failSend(tc.cause)).do(t, "", "agendar")
			out := buf.String()
			if !strings.Contains(out, "level=ERROR") || !strings.Contains(out, tc.want) || !strings.Contains(out, "voz-abc") {
				t.Errorf("log sin la causa: %q", out)
			}
			if strings.Contains(out, "3001112233") || (tc.not != "" && strings.Contains(out, tc.not)) {
				t.Errorf("log con datos de más: %q", out)
			}
		})
	}
}

func TestHandoff_EveryAttemptCountsWhateverItsResult(t *testing.T) {
	f := newHandoffFixture(callerPhone, failSend(bird.ErrOutboundNotWhitelisted), failSend(nectar.ErrOpenInDoubt), okSend("1"))
	f.do(t, "", "agendar")
	f.do(t, otherPhone, "agendar")
	f.do(t, thirdPhone, "agendar")
	if len(f.sender.phones) != 2 {
		t.Errorf("envíos = %v", f.sender.phones)
	}
}

func TestHandoff_MemoryIsWrittenBeforeSendingAsInDoubt(t *testing.T) {
	f := newHandoffFixture(callerPhone)
	f.sender.during = func(string) {
		mem := loadHandoffMemory(f.call)
		if mem.Attempts != 1 || mem.find(callerPhone) == nil || mem.find(callerPhone).Outcome != outcomeDoubt {
			t.Errorf("memoria durante el envío = %+v", mem)
		}
		panic("corte")
	}
	func() {
		defer func() { _ = recover() }()
		f.do(t, "", "agendar")
	}()
	f.sender.during = nil
	f.sender.queue = []sendResult{okSend("1")}
	r := f.do(t, "", "agendar") // tras el pánico no se reenvía
	if r.Status != StatusOK || !strings.Contains(r.Say, "Debería llegarte") || len(f.sender.phones) != 1 {
		t.Errorf("tras el corte: %+v, envíos %v", r, f.sender.phones)
	}
}

func TestHandoff_NoRowWithoutANectarKeyAndAddFailureStillTellsTheTruth(t *testing.T) {
	f := newHandoffFixture(callerPhone, sendResult{sent: bird.ProactiveSend{MessageID: "m", Key: callerPhone}})
	assertReply(t, f.do(t, "", "agendar"), StatusGoWhatsApp, sayOK)
	if len(f.store.rows) != 0 {
		t.Errorf("una clave de Bird dejó fila: %+v", f.store.rows)
	}

	g := newHandoffFixture(callerPhone, okSend("5"))
	g.store.addErr = errors.New("db caída")
	assertReply(t, g.do(t, "", "agendar"), StatusGoWhatsApp, sayOK)
}

func TestHandoff_EventsCarryNoPhone(t *testing.T) {
	sink := &eventSink{}
	tracer := observability.New(sink, observability.LvMilestone)
	observability.Init(tracer)
	t.Cleanup(func() { observability.Init(nil) })

	f := newHandoffFixture(callerPhone, okSend("1"), failSend(bird.ErrOutboundNotWhitelisted))
	f.do(t, "", "agendar")
	f.do(t, otherPhone, "resultados")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tracer.Start(ctx)

	var steps []string
	for _, e := range sink.events {
		steps = append(steps, e.Flow+"/"+e.Step)
		if e.TraceID != "sess:voz-abc" {
			t.Errorf("traza = %q", e.TraceID)
		}
		if dump := fmt.Sprintf("%+v", e); strings.Contains(dump, "3001112233") || strings.Contains(dump, "3004445566") ||
			strings.Contains(dump, "1112233") {
			t.Errorf("el evento lleva el teléfono: %s", dump)
		}
	}
	if fmt.Sprint(steps) != "[voz/handoff_sent voz/handoff_failed]" {
		t.Errorf("eventos = %v", steps)
	}
}

func TestHandoff_MalformedArgsAreAnError(t *testing.T) {
	f := newHandoffFixture(callerPhone)
	if _, err := f.h.Handle(context.Background(), f.call, []byte(`[`)); err == nil {
		t.Error("argumentos ilegibles deberían fallar")
	}
}

// --- CloseUnanswered ---

var closeNow = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

func idle(context.Context, string) (bool, error) { return false, nil }

func TestCloseUnanswered_ClosesAndMarks(t *testing.T) {
	store := &fakeHandoffs{rows: []local.VoiceHandoff{{ID: 1, Key: "nectar:1"}, {ID: 2, Key: "nectar:2"}}}
	var closedKeys []string
	err := CloseUnanswered(context.Background(), store, func(k string) error { closedKeys = append(closedKeys, k); return nil }, idle, closeNow)
	if err != nil || fmt.Sprint(closedKeys) != "[nectar:1 nectar:2]" || len(store.closed) != 2 || !store.closed[1].Equal(closeNow) {
		t.Errorf("err %v, cerradas %v, marcadas %v", err, closedKeys, store.closed)
	}
	if want := closeNow.Add(-24 * time.Hour); !store.listBefore.Equal(want) {
		t.Errorf("corte = %v, quería %v", store.listBefore, want)
	}
}

func TestCloseUnanswered_SkipsBusyAndBusyErrors(t *testing.T) {
	store := &fakeHandoffs{rows: []local.VoiceHandoff{{ID: 1, Key: "nectar:1"}, {ID: 2, Key: "nectar:2"}, {ID: 3, Key: "nectar:3"}}}
	var closedKeys []string
	busy := func(_ context.Context, k string) (bool, error) {
		switch k {
		case "nectar:1":
			return true, nil
		case "nectar:2":
			return false, errors.New("db")
		}
		return false, nil
	}
	err := CloseUnanswered(context.Background(), store, func(k string) error { closedKeys = append(closedKeys, k); return nil }, busy, closeNow)
	if err == nil || fmt.Sprint(closedKeys) != "[nectar:3]" || len(store.closed) != 1 || store.closed[3].IsZero() {
		t.Errorf("err %v, cerradas %v, marcadas %v", err, closedKeys, store.closed)
	}
}

func TestCloseUnanswered_OneFailureDoesNotStopTheRest(t *testing.T) {
	store := &fakeHandoffs{
		rows:    []local.VoiceHandoff{{ID: 1, Key: "nectar:1"}, {ID: 2, Key: "nectar:2"}, {ID: 3, Key: "nectar:3"}},
		markErr: map[int64]error{3: errors.New("no marcó")},
	}
	closeConv := func(k string) error {
		if k == "nectar:1" {
			return errors.New("Néctar 500")
		}
		return nil
	}
	err := CloseUnanswered(context.Background(), store, closeConv, idle, closeNow)
	if err == nil || !strings.Contains(err.Error(), "nectar:1") || !strings.Contains(err.Error(), "no marcó") {
		t.Errorf("err = %v", err)
	}
	if _, marked := store.closed[1]; marked || len(store.closed) != 1 || store.closed[2].IsZero() {
		t.Errorf("marcadas = %v", store.closed)
	}
}

func TestCloseUnanswered_SharedKeyClosesTheConversationOnce(t *testing.T) {
	store := &fakeHandoffs{rows: []local.VoiceHandoff{{ID: 1, Key: "nectar:7"}, {ID: 2, Key: "nectar:7"}}}
	calls := 0
	if err := CloseUnanswered(context.Background(), store, func(string) error { calls++; return nil }, idle, closeNow); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || len(store.closed) != 2 {
		t.Errorf("cierres %d, marcadas %v", calls, store.closed)
	}

	failing := &fakeHandoffs{rows: []local.VoiceHandoff{{ID: 1, Key: "nectar:7"}, {ID: 2, Key: "nectar:7"}}}
	calls = 0
	err := CloseUnanswered(context.Background(), failing, func(string) error { calls++; return errors.New("x") }, idle, closeNow)
	if err == nil || calls != 1 || len(failing.closed) != 0 {
		t.Errorf("err %v, cierres %d, marcadas %v", err, calls, failing.closed)
	}
}

func TestCloseUnanswered_ListErrorIsReturned(t *testing.T) {
	store := &fakeHandoffs{listErr: errors.New("db")}
	if err := CloseUnanswered(context.Background(), store, func(string) error { return nil }, idle, closeNow); err == nil {
		t.Error("el fallo de la lista debe devolverse")
	}
}

func TestHandoff_ExhaustedServiceUnavailableStaysInDoubt(t *testing.T) {
	f := newHandoffFixture(callerPhone, failSend(errors.New("nectar: POST /api/bot/conversations/open: status 503 reason \"\"")))
	if r := f.do(t, "", "agendar"); !strings.Contains(r.Say, "Debería llegarte") {
		t.Errorf("503 agotado = %+v", r)
	}
}

func TestHandoff_LaterFailureDoesNotDowngradeTheSentOutcome(t *testing.T) {
	f := newHandoffFixture(callerPhone, okSend("77"), failSend(bird.ErrOutboundNotWhitelisted))
	f.do(t, "", "agendar")
	f.do(t, otherPhone, "siau")
	if f.call.Record.Outcome != "whatsapp_enviado" || f.call.Record.Reason != "agendar" {
		t.Errorf("registro = %q / %q", f.call.Record.Outcome, f.call.Record.Reason)
	}
}

func TestHandoff_RepeatingARejectedNumberAfterASendAnswersSent(t *testing.T) {
	f := newHandoffFixture(callerPhone, failSend(nectar.ErrRecipientRejected), okSend("77"))
	assertReply(t, f.do(t, "", "agendar"), StatusRetry, sayAsk)
	assertReply(t, f.do(t, otherPhone, "agendar"), StatusGoWhatsApp, sayOK)
	assertReply(t, f.do(t, "", "agendar"), StatusGoWhatsApp, sayOK)
	if len(f.sender.phones) != 2 {
		t.Errorf("envíos = %v", f.sender.phones)
	}
}
