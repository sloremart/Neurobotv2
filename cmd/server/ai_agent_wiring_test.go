package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neuro-bot/neuro-bot/internal/aiagent"
	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/llm/llmtest"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
	"github.com/neuro-bot/neuro-bot/internal/session"
	"github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/worker"
)

// fakeAssistantNectar es la lectura de GET …/state del asistente (bird.Client.NectarAssistantEnabled).
type fakeAssistantNectar struct {
	on  bool
	err error
}

func (f fakeAssistantNectar) NectarAssistantEnabled(context.Context, string) (bool, error) {
	return f.on, f.err
}

type fakeAgentQueue struct {
	cmds []worker.AgentCommand
	full bool
}

func (q *fakeAgentQueue) EnqueueAgentCommand(cmd worker.AgentCommand) bool {
	if q.full {
		return false
	}
	q.cmds = append(q.cmds, cmd)
	return true
}

type fakeOrderImages struct {
	uris []string
	err  error
	urls []string
}

func (f *fakeOrderImages) OrderImages(_ context.Context, url string) ([]string, error) {
	f.urls = append(f.urls, url)
	return f.uris, f.err
}

func aiSession() *session.Session {
	return &session.Session{
		ID: "s-ai", PhoneNumber: nectar.SessionKey(42), Status: session.StatusActive,
		CurrentState: statemachine.StateAIAgent, Context: map[string]string{statemachine.CtxAIAgentTurns: "3"},
	}
}

// Néctar contesta 404 a /state cuando una persona tomó la conversación: es de una persona, y el
// asistente lo sabe por ErrNotMine.
func TestHumanOwns_NotMine404(t *testing.T) {
	p := &aiAgentPorts{nectar: fakeAssistantNectar{err: nectar.ErrNotMine}}
	owns, err := p.HumanOwns(context.Background(), aiSession())
	if !owns || !errors.Is(err, aiagent.ErrNotMine) {
		t.Fatalf("owns=%v err=%v", owns, err)
	}
}

// Solo el 404 es de una persona. Cualquier otro error de la lectura (plazo, 5xx, puente apagado) NO
// es una toma: el turno sigue (Enabled, cerrado a fallos, decide), y una toma real aparece como 404
// al enviar (ErrNotMine). Con 200, del bot.
func TestHumanOwns_OnlyNotFoundMeansHuman(t *testing.T) {
	for _, err := range []error{errors.New("nectar: status 502"), context.DeadlineExceeded, bird.ErrNectarBridgeOff} {
		p := &aiAgentPorts{nectar: fakeAssistantNectar{err: err}}
		owns, gotErr := p.HumanOwns(context.Background(), aiSession())
		if owns || errors.Is(gotErr, aiagent.ErrNotMine) {
			t.Fatalf("%v: owns=%v err=%v", err, owns, gotErr)
		}
	}
	p := &aiAgentPorts{nectar: fakeAssistantNectar{on: false}}
	if owns, err := p.HumanOwns(context.Background(), aiSession()); owns || err != nil {
		t.Fatalf("200: owns=%v err=%v", owns, err)
	}
}

// Enabled es `assistant_enabled`; el 404 es ErrNotMine y otro error pasa (el asistente lo toma como
// apagado).
func TestAIAgentPorts_Enabled(t *testing.T) {
	ctx := context.Background()
	p := &aiAgentPorts{nectar: fakeAssistantNectar{on: true}}
	if on, err := p.Enabled(ctx, aiSession()); !on || err != nil {
		t.Fatalf("on=%v err=%v", on, err)
	}
	p.nectar = fakeAssistantNectar{err: nectar.ErrNotMine}
	if on, err := p.Enabled(ctx, aiSession()); on || !errors.Is(err, aiagent.ErrNotMine) {
		t.Fatalf("404: on=%v err=%v", on, err)
	}
	p.nectar = fakeAssistantNectar{err: errors.New("x")}
	if on, err := p.Enabled(ctx, aiSession()); on || err == nil {
		t.Fatalf("error: on=%v err=%v", on, err)
	}
}

// ReturnToBot entra por el camino del asesor: comando resume de la conversación, con la opción y los
// valores v1 tal cual, marcado como del asistente y con los turnos de ese momento.
func TestAIAgentPorts_ReturnToBotEnqueuesAgentCommand(t *testing.T) {
	q := &fakeAgentQueue{}
	p := &aiAgentPorts{queue: q}
	values := json.RawMessage(`{"texto":"890274"}`)
	if err := p.ReturnToBot(context.Background(), aiSession(), 77, "reanudar", values); err != nil {
		t.Fatal(err)
	}
	if len(q.cmds) != 1 {
		t.Fatalf("comandos = %d", len(q.cmds))
	}
	cmd := q.cmds[0]
	if cmd.Action != "resume" || cmd.Phone != nectar.SessionKey(42) || cmd.Source != worker.SourceAIAgent ||
		cmd.AIAgentTurns != "3" || cmd.AIAgentConvID != "77" || cmd.ReturnV1 == nil || cmd.ReturnV1.Option != "reanudar" ||
		string(cmd.ReturnV1.Values) != string(values) {
		t.Fatalf("comando = %+v", cmd)
	}
	q.full = true
	if err := p.ReturnToBot(context.Background(), aiSession(), 77, "reanudar", nil); err == nil {
		t.Fatal("cola llena = error (el asistente pasa a una persona)")
	}
	bad := aiSession()
	bad.PhoneNumber = "+573000000000"
	q.full = false
	if err := p.ReturnToBot(context.Background(), bad, 77, "reanudar", nil); err == nil || len(q.cmds) != 1 {
		t.Fatalf("una sesión que no es de Néctar no se devuelve: err=%v", err)
	}
}

func pngURI() string {
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("\x89PNG-orden"))
}

// La segunda lectura: las imágenes de la orden van al modelo de AI_AGENT_ORDER_MODEL con el nombre del
// procedimiento, y solo una lectura de confianza alta con forma de CUPS es segura.
func TestAIAgentPorts_ReadOrderCode(t *testing.T) {
	for _, tc := range []struct {
		name, reply, code string
		confident         bool
	}{
		{"segura", `{"cups":"890274","confianza":"alta"}`, "890274", true},
		{"con puntos", `{"cups":"89.02.74","confianza":"alta"}`, "890274", true},
		{"con sufijo", "```json\n{\"cups\":\"891901-72\",\"confianza\":\"alta\"}\n```", "891901-72", true},
		{"confianza media", `{"cups":"890274","confianza":"media"}`, "890274", false},
		{"ilegible", `{"cups":"","confianza":"alta"}`, "", false},
		{"no es un CUPS", `{"cups":"8902","confianza":"alta"}`, "", false},
		{"texto suelto", `el código es 890274`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := &llmtest.Fake{Responses: []llm.Response{{Text: tc.reply}}}
			imgs := &fakeOrderImages{uris: []string{pngURI()}}
			p := &aiAgentPorts{images: imgs, model: model, orderModel: "modelo-orden"}
			r, err := p.ReadOrderCode(context.Background(), "https://nectar.test/orden", "RM CEREBRO")
			if err != nil {
				t.Fatal(err)
			}
			if r.Code != tc.code || r.Confident != tc.confident {
				t.Fatalf("lectura = %+v", r)
			}
			req := model.Requests[0]
			if req.Model != "modelo-orden" || len(req.Messages) != 1 || len(req.Messages[0].Images) != 1 ||
				req.Messages[0].Images[0].MediaType != "image/png" || string(req.Messages[0].Images[0].Data) != "\x89PNG-orden" ||
				!strings.Contains(req.Messages[0].Text, "RM CEREBRO") || !strings.Contains(req.System, "vacío") {
				t.Fatalf("petición = %+v", req)
			}
			if len(imgs.urls) != 1 || imgs.urls[0] != "https://nectar.test/orden" {
				t.Fatalf("orden = %v", imgs.urls)
			}
		})
	}
}

// Sin imágenes no se llama al modelo; un fallo de la descarga o del modelo es error (persona).
func TestAIAgentPorts_ReadOrderCodeFailures(t *testing.T) {
	ctx := context.Background()
	model := &llmtest.Fake{}
	p := &aiAgentPorts{images: &fakeOrderImages{}, model: model, orderModel: "m"}
	if r, err := p.ReadOrderCode(ctx, "u", "x"); err != nil || r.Code != "" || r.Confident || len(model.Requests) != 0 {
		t.Fatalf("sin imágenes: r=%+v err=%v llamadas=%d", r, err, len(model.Requests))
	}
	p.images = &fakeOrderImages{err: errors.New("descarga")}
	if _, err := p.ReadOrderCode(ctx, "u", "x"); err == nil {
		t.Fatal("la descarga falló: error")
	}
	p.images = &fakeOrderImages{uris: []string{pngURI()}}
	p.model = &llmtest.Fake{Err: llm.ErrUnavailable}
	if _, err := p.ReadOrderCode(ctx, "u", "x"); err == nil {
		t.Fatal("el modelo falló: error")
	}
	p.images = nil
	if _, err := p.ReadOrderCode(ctx, "u", "x"); err == nil {
		t.Fatal("sin lector de la orden: error")
	}
}

// Una lectura rechazada se cobra igual: devuelve el modelo y el uso para la bitácora (sin código).
func TestReadOrderCode_ReturnsUsageOnRefusal(t *testing.T) {
	model := &llmtest.Fake{Responses: []llm.Response{{StopReason: llm.StopRefusal, Usage: llm.Usage{InputTokens: 5}}}}
	p := &aiAgentPorts{images: &fakeOrderImages{uris: []string{pngURI()}}, model: model, orderModel: "modelo-orden"}
	r, err := p.ReadOrderCode(context.Background(), "u", "RM CEREBRO")
	if err != nil {
		t.Fatal(err)
	}
	if r.Model != "modelo-orden" || r.Usage.InputTokens != 5 || r.Code != "" || r.Confident {
		t.Fatalf("lectura = %+v", r)
	}
}

func aiAgentTestConfig() *config.Config {
	return &config.Config{
		AIAgentEnabled: true, AnthropicAPIKey: "clave-anthropic-secreta", AIAgentModel: "modelo-conversacion",
		AIAgentReasons: []string{"max_reintentos"}, AIAgentMaxEntries: 6, AIAgentMaxTurns: 12, AIAgentMaxMinutes: 30,
	}
}

func aiAgentTestWiring(cfg *config.Config, bridgeOn bool) aiAgentWiring {
	return aiAgentWiring{
		cfg: cfg, bridgeOn: bridgeOn, nectar: fakeAssistantNectar{},
		images: &fakeOrderImages{}, store: nopAIAgentStore{},
	}
}

type nopAIAgentStore struct{}

func (nopAIAgentStore) Start(context.Context, string, string, string, string, string) (int64, error) {
	return 1, nil
}
func (nopAIAgentStore) AddTurn(context.Context, int64, llm.Usage) error               { return nil }
func (nopAIAgentStore) AddOrderUsage(context.Context, int64, string, llm.Usage) error { return nil }
func (nopAIAgentStore) AddMessage(context.Context, int64, string, string) error       { return nil }
func (nopAIAgentStore) LogAction(context.Context, int64, string, string, string, int) error {
	return nil
}
func (nopAIAgentStore) Finish(context.Context, int64, string, string, string) error { return nil }
func (nopAIAgentStore) TryReserveMonth(context.Context, int) (int, bool, error)     { return 0, true, nil }
func (nopAIAgentStore) ClaimMonthFullNotice(context.Context, int) (bool, error)     { return false, nil }
func (nopAIAgentStore) MonthUsed(context.Context) (int, error)                      { return 0, nil }

// Encendido sin clave (o sin modelo): apagado y UN error que nombra la variable, nunca un valor.
func TestWireAIAgent_HalfConfigIsOffWithError(t *testing.T) {
	for _, tc := range []struct {
		name, missing string
		mutate        func(*config.Config)
	}{
		{"sin clave", "ANTHROPIC_API_KEY", func(c *config.Config) { c.AnthropicAPIKey = "" }},
		{"sin modelo", "AI_AGENT_MODEL", func(c *config.Config) { c.AIAgentModel = "" }},
		{"modelo de las dudas de la orden inválido", "AI_AGENT_ORDER_CHAT_MODEL", func(c *config.Config) { c.AIAgentOrderChatModel = "modelo orden" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := aiAgentTestConfig()
			tc.mutate(cfg)
			m := statemachine.NewMachine()
			var a *aiagent.Agent
			out := captureLogs(t, func() { a = wireAIAgent(m, worker.NewMessageWorkerPool(1, 1), aiAgentTestWiring(cfg, true)) })
			if a != nil {
				t.Fatal("a medias = apagado")
			}
			if m.AIAgent() != nil {
				t.Fatal("la máquina no tiene asistente")
			}
			if strings.Count(out, "level=ERROR") != 1 || !strings.Contains(out, tc.missing) {
				t.Fatalf("un error que nombre %s: %s", tc.missing, out)
			}
			for _, secret := range []string{"clave-anthropic-secreta", "modelo-conversacion"} {
				if strings.Contains(out, secret) {
					t.Fatalf("el log no lleva valores: %s", out)
				}
			}
		})
	}
}

// Sin puente de Néctar no hay asistente (solo atiende sesiones de Néctar), y no es un error.
func TestWireAIAgent_NoBridgeIsOff(t *testing.T) {
	m := statemachine.NewMachine()
	var a *aiagent.Agent
	out := captureLogs(t, func() {
		a = wireAIAgent(m, worker.NewMessageWorkerPool(1, 1), aiAgentTestWiring(aiAgentTestConfig(), false))
	})
	if a != nil || m.AIAgent() != nil {
		t.Fatal("sin puente = apagado")
	}
	if strings.Contains(out, "level=ERROR") || strings.Contains(out, "clave-anthropic-secreta") {
		t.Fatalf("log: %s", out)
	}
}

// Apagado (el valor por defecto): nada, ni siquiera un log de error.
func TestWireAIAgent_DisabledIsSilent(t *testing.T) {
	cfg := aiAgentTestConfig()
	cfg.AIAgentEnabled = false
	m := statemachine.NewMachine()
	var a *aiagent.Agent
	out := captureLogs(t, func() { a = wireAIAgent(m, worker.NewMessageWorkerPool(1, 1), aiAgentTestWiring(cfg, true)) })
	if a != nil || m.AIAgent() != nil {
		t.Fatal("apagado")
	}
	if strings.Contains(out, "level=ERROR") {
		t.Fatalf("log: %s", out)
	}
}

// Armado y con puente: la máquina tiene el asistente.
func TestWireAIAgent_ArmedSetsTheMachine(t *testing.T) {
	m := statemachine.NewMachine()
	var a *aiagent.Agent
	captureLogs(t, func() {
		a = wireAIAgent(m, worker.NewMessageWorkerPool(1, 1), aiAgentTestWiring(aiAgentTestConfig(), true))
	})
	if a == nil || m.AIAgent() == nil {
		t.Fatal("armado = encendido")
	}
}

// AI_AGENT_ORDER_MODEL vacío = el modelo de la conversación.
func TestAIAgentOrderModel_FallsBackToModel(t *testing.T) {
	cfg := aiAgentTestConfig()
	if got := aiAgentOrderModel(cfg); got != "modelo-conversacion" {
		t.Fatalf("vacío: %q", got)
	}
	cfg.AIAgentOrderModel = "modelo-orden"
	if got := aiAgentOrderModel(cfg); got != "modelo-orden" {
		t.Fatalf("puesto: %q", got)
	}
}

// AI_AGENT_ORDER_CHAT_MODEL llega a la configuración del asistente; la lectura de la orden
// (AI_AGENT_ORDER_MODEL) no cambia por él.
func TestAIAgentConfig_OrderChatModel(t *testing.T) {
	cfg := aiAgentTestConfig()
	if got := aiAgentConfig(cfg); got.OrderChatModel != "" || got.ModelFor("cups_no_validos") != "modelo-conversacion" {
		t.Fatalf("vacío: %+v", got)
	}
	cfg.AIAgentOrderChatModel = "modelo-dudas-orden"
	got := aiAgentConfig(cfg)
	if got.ModelFor("cups_no_validos") != "modelo-dudas-orden" || got.ModelFor("max_reintentos") != "modelo-conversacion" {
		t.Fatalf("puesto: %+v", got)
	}
	if aiAgentOrderModel(cfg) != "modelo-conversacion" {
		t.Fatalf("la lectura de la orden sigue con AI_AGENT_ORDER_MODEL o el de la conversación: %q", aiAgentOrderModel(cfg))
	}
}

type finishCall struct {
	id      int64
	outcome string
}

type recordingFinisher struct{ calls []finishCall }

func (r *recordingFinisher) Finish(_ context.Context, id int64, outcome, _, _ string) error {
	r.calls = append(r.calls, finishCall{id, outcome})
	return nil
}

// El cierre por inactividad marca la bitácora del asistente como abandonada.
func TestAIAgentAbandoned_FinishesAbandoned(t *testing.T) {
	f := &recordingFinisher{}
	aiAgentAbandoned(f)(context.Background(), 91)
	if len(f.calls) != 1 || f.calls[0] != (finishCall{91, "abandoned"}) {
		t.Fatalf("cierres = %v", f.calls)
	}
}

// /health publica solo "ai_agent":"on"|"off" (sin modelo ni clave); vacío = no se publica.
func TestHealth_PublishesAIAgent(t *testing.T) {
	localDB := sql.OpenDB(pingConnector{})
	externalDB := sql.OpenDB(pingConnector{})
	t.Cleanup(func() { _ = localDB.Close(); _ = externalDB.Close() })
	for _, state := range []string{"on", "off"} {
		rec := httptest.NewRecorder()
		healthHandlerWith(localDB, externalDB, "", false, "", false, state).ServeHTTP(rec, httptest.NewRequest("GET", "/health", nil))
		want := `{"ai_agent":"` + state + `","external_db":"ok","local_db":"ok","nectar_host":"none","status":"ok"}` + "\n"
		if body := rec.Body.String(); body != want {
			t.Fatalf("%s: cuerpo = %s", state, body)
		}
	}
	rec := httptest.NewRecorder()
	healthHandler(localDB, externalDB, "").ServeHTTP(rec, httptest.NewRequest("GET", "/health", nil))
	if strings.Contains(rec.Body.String(), "ai_agent") {
		t.Fatalf("sin dato no se publica: %s", rec.Body.String())
	}
}

// /health dice "on" solo con el asistente armado y conectado, y "off" en cualquier otro caso
// (apagado, a medias, sin puente): lo decide el resultado real de wireAIAgent.
func TestAIAgentHealthState_FollowsWiring(t *testing.T) {
	wire := func(cfg *config.Config, bridgeOn bool) string {
		var state string
		captureLogs(t, func() {
			state = aiAgentHealthState(wireAIAgent(statemachine.NewMachine(), worker.NewMessageWorkerPool(1, 1),
				aiAgentTestWiring(cfg, bridgeOn)))
		})
		return state
	}
	if got := wire(aiAgentTestConfig(), true); got != "on" {
		t.Fatalf("armado y conectado: %q", got)
	}
	off := aiAgentTestConfig()
	off.AIAgentEnabled = false
	half := aiAgentTestConfig()
	half.AnthropicAPIKey = ""
	for name, got := range map[string]string{
		"apagado":    wire(off, true),
		"a medias":   wire(half, true),
		"sin puente": wire(aiAgentTestConfig(), false),
	} {
		if got != "off" {
			t.Fatalf("%s: %q", name, got)
		}
	}
}

// AI_AGENT_EFFORT va a la conversación y a la segunda lectura de la orden (una extracción: el mismo
// nivel), con un tope de tokens que deja sitio al pensamiento.
func TestAIAgentEffort_ConversationAndOrderReading(t *testing.T) {
	cfg := aiAgentTestConfig()
	cfg.AIAgentEffort = "low"
	if got := aiAgentConfig(cfg); got.Effort != "low" || got.Model != "modelo-conversacion" || !got.Enabled {
		t.Fatalf("config del asistente = %+v", got)
	}
	model := &llmtest.Fake{Responses: []llm.Response{{Text: `{"cups":"890274","confianza":"alta"}`}}}
	p := &aiAgentPorts{images: &fakeOrderImages{uris: []string{pngURI()}}, model: model, orderModel: "m", effort: cfg.AIAgentEffort}
	if _, err := p.ReadOrderCode(context.Background(), "u", "RM CEREBRO"); err != nil {
		t.Fatal(err)
	}
	if req := model.Requests[0]; req.Effort != "low" || req.MaxTokens < 1024 {
		t.Fatalf("petición de la orden: effort %q, max_tokens %d", req.Effort, req.MaxTokens)
	}
}

// Una lectura rechazada o cortada por el tope no es segura aunque traiga un JSON con forma de CUPS.
func TestAIAgentPorts_ReadOrderCodeRefusalOrCutIsNotSafe(t *testing.T) {
	for _, stop := range []string{llm.StopRefusal, llm.StopMaxTokens} {
		model := &llmtest.Fake{Responses: []llm.Response{{Text: `{"cups":"890274","confianza":"alta"}`, StopReason: stop}}}
		p := &aiAgentPorts{images: &fakeOrderImages{uris: []string{pngURI()}}, model: model, orderModel: "m"}
		r, err := p.ReadOrderCode(context.Background(), "u", "RM CEREBRO")
		if err != nil || r.Code != "" || r.Confident {
			t.Fatalf("%s: lectura %+v, err %v", stop, r, err)
		}
	}
}
