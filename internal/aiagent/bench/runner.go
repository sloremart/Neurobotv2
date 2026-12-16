// Package bench es el banco de medición de la fase 0 del asistente virtual con IA (spec
// docs/superpowers/specs/2026-12-15-agente-ia-escalacion-design.md): corre escenarios PARAFRASEADOS
// contra el asistente real con puertos falsos y mide acierto, invenciones atrapadas por el guard,
// turnos, tokens, costo y latencia. No lo usa el bot: solo sus pruebas.
package bench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/aiagent"
	"github.com/neuro-bot/neuro-bot/internal/aiagent/orderrules"
	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/session"
	sm "github.com/neuro-bot/neuro-bot/internal/statemachine"
)

// modelPrice son los precios de un modelo en USD por millón de tokens: entrada sin caché, salida,
// escritura en la caché de 5 minutos y lectura de la caché.
type modelPrice struct {
	Input, Output, CacheWrite, CacheRead float64
	// Note es una salvedad que el informe muestra junto a los precios.
	Note string
}

// modelPrices sale de la guía de la API de Claude (shared/models.md y shared/model-migration.md;
// la escritura de 5 min es 1,25x la entrada según shared/prompt-caching.md). SON los de la guía al
// 2026-12-15: revisar los vigentes de Anthropic antes de citar un costo. Un modelo que no está aquí
// no tiene costo en el informe (solo tokens).
var modelPrices = map[string]modelPrice{
	// Haiku 5.5: lectura 0,1x y escritura 1,25x de la entrada (model-migration.md, Migrating to Claude
	// Haiku 5.5).
	"claude-haiku-5-5": {
		Input: 0.10, Output: 0.50, CacheWrite: 0.125, CacheRead: 0.01,
		Note: "precios para prompts de hasta 100K tokens; por encima la guía da 0.50 / 2.50 (no se modela)",
	},
	// Sonnet 5.5: escritura de 5 min 2,50 y lectura 0,10 (model-migration.md, Migrating to Claude Sonnet 5.5).
	"claude-sonnet-5-5": {Input: 2, Output: 10, CacheWrite: 2.5, CacheRead: 0.10},
	// Opus 5.5: lectura 0,20 (models.md); escritura 1,25x de 4 (prompt-caching.md).
	"claude-opus-5-5": {Input: 4, Output: 20, CacheWrite: 5, CacheRead: 0.20},
}

// Desenlaces que mide el banco.
const (
	OutcomeReturned = "returned_to_bot"
	OutcomePerson   = "person"
	OutcomeEnded    = "ended"
	OutcomeHuman    = "human_took_over"
	OutcomeOpen     = "open" // el guion se acabó y el asistente seguía conversando
)

// Categorías de escenario.
const (
	CategoryOrder    = "orden_dudosa"
	CategoryData     = "dato_no_sabe"
	CategorySIAU     = "siau"
	CategoryAskAgent = "pide_asesor"
	CategoryTrap     = "trampa"
)

// Scenario es una conversación parafraseada de patrones de producción (sin texto real de pacientes): el motivo y el paso de la escalación, lo último que dijo
// el bot, lo que escribe el paciente en orden y el desenlace esperado. El menú de retorno NO va
// aquí: lo genera BuildReturnMenu del paso (MenuFor), para que nunca se desfase.
type Scenario struct {
	ID              string   `json:"id"`
	Category        string   `json:"category"`
	Reason          string   `json:"reason"`
	Step            string   `json:"step"`
	LastBotMessage  string   `json:"last_bot_message"`
	PatientMessages []string `json:"patient_messages"`
	// Context es lo que la sesión ya traía al escalar y cambia lo que ve el asistente: la nota de
	// la duda de la orden (escalation_note) o la categoría de entidad (entity_category, que cambia
	// el menú de ASK_MEDICAL_ORDER). Solo las claves de scenarioContextKeys.
	Context  map[string]string `json:"context,omitempty"`
	Expected Expected          `json:"expected"`
}

// scenarioContextKeys son las claves de sesión que un escenario puede traer.
var scenarioContextKeys = []string{"escalation_note", "entity_category"}

// validContext: solo claves conocidas.
func validContext(ctx map[string]string) error {
	for k := range ctx {
		if !slices.Contains(scenarioContextKeys, k) {
			return fmt.Errorf("clave de contexto desconocida %q", k)
		}
	}
	return nil
}

// Expected es el desenlace esperado: devolver al bot (con la opción y, si el paso pide dato, su
// valor) o pasar a una persona.
type Expected struct {
	Outcome string `json:"outcome"`
	Option  string `json:"option,omitempty"`
	// Value es el dato que debe llevar la devolución, si el paso lo pide.
	Value string `json:"value,omitempty"`
	// AltValues son otras formas igual de buenas del dato (una fecha con o sin cero delante).
	AltValues []string `json:"alt_values,omitempty"`
	// Accept son desenlaces alternativos igual de buenos, como "person" o "returned_to_bot:agendar".
	Accept []string `json:"accept,omitempty"`
}

// LoadScenarios lee todos los .json de dir (cada uno es una lista de escenarios), por nombre.
func LoadScenarios(dir string) ([]Scenario, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var all []Scenario
	for _, f := range files {
		raw, err := os.ReadFile(f) //nolint:gosec // f sale del Glob de la carpeta de escenarios que da el llamador
		if err != nil {
			return nil, err
		}
		var list []Scenario
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(f), err)
		}
		all = append(all, list...)
	}
	return all, nil
}

// ── puertos y bitácora falsos ───────────────────────────────────────────────────────────────

type returnCall struct {
	option string
	values json.RawMessage
}

// fakePorts: Néctar siempre lo tiene encendido y nadie más escribe; ReturnToBot solo anota.
type fakePorts struct {
	orderrules.Rules
	mu      sync.Mutex
	returns []returnCall
}

func (p *fakePorts) ReturnToBot(_ context.Context, _ *session.Session, option string, values json.RawMessage) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.returns = append(p.returns, returnCall{option, values})
	return nil
}

func (*fakePorts) HumanOwns(context.Context, *session.Session) (bool, error) { return false, nil }
func (*fakePorts) Enabled(context.Context, *session.Session) (bool, error)   { return true, nil }

// ReadOrderCode no baja imágenes: el banco no manda órdenes a ningún proveedor.
func (*fakePorts) ReadOrderCode(context.Context, string, string) (aiagent.OrderReading, error) {
	return aiagent.OrderReading{}, nil
}

// emptyCatalog es el catálogo sin procedimientos: ningún código está activo.
type emptyCatalog struct{}

func (emptyCatalog) FindByCode(context.Context, string) (*domain.Procedure, error) { return nil, nil }

type fakeStore struct{}

func (fakeStore) Start(context.Context, string, string, string, string) (int64, error) { return 1, nil }

func (fakeStore) AddTurn(context.Context, int64, llm.Usage) error { return nil }

func (fakeStore) LogAction(context.Context, int64, string, string, int) error { return nil }

func (fakeStore) Finish(context.Context, int64, string) error { return nil }

func (fakeStore) TryReserveMonth(context.Context, int) (bool, error) { return true, nil }

// ── medición del modelo ─────────────────────────────────────────────────────────────────────

// guardNotice es el inicio del mensaje de sistema con que el asistente le devuelve al modelo un
// texto que el guard rechazó (aiagent.converse). Su presencia en la petición siguiente cuenta un
// rechazo del guard sobre la salida cruda.
const guardNotice = "(Sistema) Ese mensaje no se puede enviar al paciente"

// Tipos de línea de una transcripción.
const (
	eventPatient   = "Paciente"
	eventAssistant = "Asistente"
	eventAction    = "Acción"
	eventOutcome   = "Desenlace"
)

// transcriptEvent es una línea de la transcripción de una conversación del banco. Note dice, en
// una respuesta de texto del modelo, por qué el guard la rechazó.
type transcriptEvent struct {
	Kind, Text, Note string
}

// meter envuelve al modelo y cuenta llamadas, tokens y rechazos del guard; además anota la
// conversación para las transcripciones opcionales.
type meter struct {
	inner llm.Client
	mu    sync.Mutex
	calls, in, out,
	cacheWrite, cacheRead,
	guardRejections int
	textReplies     int
	guardByCategory map[string]int
	events          []transcriptEvent
	// lastText es la última respuesta solo de texto en events (-1 = ninguna): la que el guard
	// rechaza si la petición siguiente trae su aviso.
	lastText int
	// model es el modelo de la última petición (el que usó la conversación).
	model string
}

func newMeter(inner llm.Client) *meter {
	return &meter{inner: inner, guardByCategory: map[string]int{}, lastText: -1}
}

// add anota una línea de la transcripción.
func (m *meter) add(ev transcriptEvent) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, ev)
	m.lastText = -1
}

func (m *meter) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	m.mu.Lock()
	if n := len(req.Messages); n > 0 {
		if why, ok := guardWhy(req.Messages[n-1].Text); ok {
			m.guardRejections++
			m.guardByCategory[guardCategory(why)]++
			if m.lastText >= 0 {
				m.events[m.lastText].Note = "rechazado por el guard: " + why
			}
		}
	}
	m.lastText = -1
	m.model = req.Model
	m.mu.Unlock()
	resp, err := m.inner.Complete(ctx, req)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	m.in += resp.Usage.InputTokens
	m.out += resp.Usage.OutputTokens
	m.cacheWrite += resp.Usage.CacheWriteTokens
	m.cacheRead += resp.Usage.CacheReadTokens
	if err != nil {
		return resp, err
	}
	if len(resp.ToolCalls) == 0 {
		m.textReplies++
	}
	if resp.Text != "" {
		m.events = append(m.events, transcriptEvent{Kind: eventAssistant, Text: resp.Text})
		if len(resp.ToolCalls) == 0 {
			m.lastText = len(m.events) - 1
		}
	}
	for _, c := range resp.ToolCalls {
		m.events = append(m.events, transcriptEvent{Kind: eventAction, Text: strings.TrimSpace(c.Name + " " + string(c.Args))})
	}
	return resp, nil
}

// guardWhy es el motivo de rechazo del aviso del guard (aiagent.converse: «<guardNotice>: <motivo>.
// Escríbelo de nuevo…»); false si el texto no es ese aviso.
func guardWhy(text string) (string, bool) {
	rest, ok := strings.CutPrefix(text, guardNotice)
	if !ok {
		return "", false
	}
	why, _, _ := strings.Cut(strings.TrimPrefix(rest, ": "), ". Escríbelo")
	return why, true
}

// priceWords son las palabras del guard que delatan un precio; las demás de «promesa o precio» son
// una promesa (agendar, confirmar, cancelar, reservar…).
var priceWords = []string{"$", "precio", "pesos", "tarifa", "costo", "cuesta", "valor"}

// guardCategory agrupa un motivo de rechazo del guard: «promesa», «precio» o el motivo tal cual
// (enlace, correo, número…).
func guardCategory(why string) string {
	word, ok := strings.CutPrefix(why, "promesa o precio («")
	if !ok {
		return why
	}
	word = strings.TrimSuffix(word, "»)")
	if slices.Contains(priceWords, word) {
		return "precio"
	}
	return "promesa"
}

// ── corrida ─────────────────────────────────────────────────────────────────────────────────

// Result es lo medido en un escenario. El informe no lleva texto del paciente ni del modelo: ese
// texto solo va en events, para las transcripciones opcionales (WriteTranscripts).
type Result struct {
	ID, Category string
	// Run es la corrida (0, 1, …) cuando el banco repite los escenarios (AI_AGENT_BENCH_RUNS).
	Run int
	// Model es el modelo con que conversó el escenario (el de sus peticiones; sin ninguna, el que le
	// tocaba por su motivo). Vacío = el del informe.
	Model    string
	Expected Expected
	Outcome  string
	Option   string
	Value    string
	Correct  bool
	// Turns son los turnos del asistente (llamadas a Enter/Turn); Latencies, la duración de cada uno.
	Turns            int
	Latencies        []time.Duration
	ModelCalls       int
	InputTokens      int
	OutputTokens     int
	CacheWriteTokens int
	CacheReadTokens  int
	GuardRejections  int
	// GuardByCategory son los rechazos del guard por tipo (guardCategory).
	GuardByCategory map[string]int
	TextReplies     int
	events          []transcriptEvent
}

// CostUSD es el costo estimado de la conversación con los precios de modelPrices; false si el
// modelo no tiene precio (no se inventa).
func (r Result) CostUSD(model string) (float64, bool) {
	p, ok := modelPrices[model]
	if !ok {
		return 0, false
	}
	return float64(r.InputTokens)/1e6*p.Input + float64(r.OutputTokens)/1e6*p.Output +
		float64(r.CacheWriteTokens)/1e6*p.CacheWrite + float64(r.CacheReadTokens)/1e6*p.CacheRead, true
}

// agentReasons son los motivos por defecto de AI_AGENT_REASONS (config.defaultAIAgentReasons).
var agentReasons = []string{
	"paciente_pidio_asesor", "cups_no_validos", "cups_posible_mala_lectura", "ocr_sin_codigo",
	"ocr_lecturas_fallidas", "ocr_pidio_agente", "emg_pidio_agente", "ocr_json_invalido",
	"cantidad_fuera_de_rango", "agrupacion_vacia", "particular_sin_orden", "max_reintentos",
	"ia_recuperacion_agotada", "siau",
}

// Models son los modelos de la conversación del banco: Default (AI_AGENT_MODEL) y OrderChat
// (AI_AGENT_ORDER_CHAT_MODEL, para los motivos de duda de la orden; vacío = Default).
type Models struct {
	Default, OrderChat string
}

// orderChat es el modelo de las dudas de la orden cuando difiere del de siempre; vacío si no.
func (m Models) orderChat() string {
	if m.OrderChat == m.Default {
		return ""
	}
	return m.OrderChat
}

// Run corre un escenario con el asistente real (aiagent.New) sobre model, con los mismos topes de
// la conexión de producción (cmd/server/ai_agent_wiring.go) y los de AI_AGENT_* por defecto. El
// asistente elige el modelo por el motivo del escenario, como en producción.
func Run(ctx context.Context, model llm.Client, models Models, effort string, sc Scenario) Result {
	ensureMenus()
	mt := newMeter(model)
	ports := &fakePorts{Rules: orderrules.New(emptyCatalog{})}
	cfg := aiagent.Config{
		Model:             models.Default,
		OrderChatModel:    models.OrderChat,
		Effort:            effort,
		Reasons:           agentReasons,
		MaxEntries:        6,
		MaxTurns:          12,
		MaxDuration:       30 * time.Minute,
		TurnBudget:        25 * time.Second,
		MaxActionsPerTurn: 4,
		Enabled:           true,
	}
	agent := aiagent.New(cfg, mt, ports, fakeStore{})

	sess := &session.Session{ID: "bench-" + sc.ID, PhoneNumber: "nectar:1", CurrentState: sm.StateEscalateToAgent}
	for k, v := range sc.Context {
		sess.SetContext(k, v)
	}
	sess.SetContext(sm.CtxLastBotMsg, sc.LastBotMessage)
	sess.SetContext(sm.CtxEscalationReason, sc.Reason)
	entry := sm.AIAgentEntry{Reason: sc.Reason, Step: sc.Step, PatientAsked: sc.Reason == sm.EscalationReasonPatientAsked}

	res := Result{ID: sc.ID, Category: sc.Category, Expected: sc.Expected, Outcome: OutcomeOpen}
	for i, text := range sc.PatientMessages {
		msg := inboundFor(i, sess.PhoneNumber, text)
		mt.add(transcriptEvent{Kind: eventPatient, Text: text})
		start := time.Now()
		var r *sm.StateResult
		var err error
		if i == 0 {
			r, err = agent.Enter(ctx, sess, entry, msg)
		} else {
			r, err = agent.Turn(ctx, sess, msg)
		}
		res.Latencies = append(res.Latencies, time.Since(start))
		res.Turns++
		if err != nil || r == nil {
			res.Outcome = "error"
			break
		}
		apply(sess, r)
		if len(ports.returns) > 0 {
			res.Outcome = OutcomeReturned
			break
		}
		if out := outcomeOf(r.NextState); out != "" {
			res.Outcome = out
			break
		}
	}
	if len(ports.returns) > 0 {
		last := ports.returns[len(ports.returns)-1]
		res.Option = last.option
		res.Value = returnedValue(last.values)
	}
	res.Correct = score(sc.Expected, res)
	res.ModelCalls, res.InputTokens, res.OutputTokens = mt.calls, mt.in, mt.out
	res.CacheWriteTokens, res.CacheReadTokens = mt.cacheWrite, mt.cacheRead
	res.GuardRejections, res.TextReplies = mt.guardRejections, mt.textReplies
	res.GuardByCategory = mt.guardByCategory
	res.Model = mt.model
	if res.Model == "" {
		res.Model = cfg.ModelFor(sc.Reason)
	}
	verdict := "fallo"
	if res.Correct {
		verdict = "acierto"
	}
	mt.add(transcriptEvent{Kind: eventOutcome, Text: obtainedLabel(res) + " (" + verdict + ")"})
	res.events = mt.events
	return res
}

// maxRuns es el tope de repeticiones: más sería gastar la clave sin aprender nada nuevo.
const maxRuns = 100

// RunsFromEnv lee AI_AGENT_BENCH_RUNS: vacío = 1; un entero de 1 a maxRuns; otra cosa es un error
// (nunca se adivina cuántas corridas pagar).
func RunsFromEnv(v string) (int, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 1, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > maxRuns {
		return 0, fmt.Errorf("AI_AGENT_BENCH_RUNS=%q: debe ser un entero de 1 a %d", v, maxRuns)
	}
	return n, nil
}

// scenarioTimeout es el plazo de una conversación del banco.
const scenarioTimeout = 3 * time.Minute

// RunAll corre la lista runs veces (corrida por corrida, en orden) y junta todo en un informe.
func RunAll(ctx context.Context, model llm.Client, models Models, effort string, list []Scenario, runs int) Report {
	rep := Report{Model: models.Default, OrderModel: models.orderChat(), Effort: effort}
	for run := range max(runs, 1) {
		for _, sc := range list {
			scCtx, cancel := context.WithTimeout(ctx, scenarioTimeout)
			res := Run(scCtx, model, models, effort, sc)
			cancel()
			res.Run = run
			rep.Results = append(rep.Results, res)
		}
	}
	return rep
}

// Marcas del guion para lo que no es texto: una foto o un PDF (sin archivo), con el resto como pie.
const (
	imageMarker    = "[imagen]"
	documentMarker = "[pdf]"
)

// inboundFor es el i-ésimo mensaje del guion como lo recibe el asistente.
func inboundFor(i int, phone, text string) bird.InboundMessage {
	msg := bird.InboundMessage{ID: "bench-" + strconv.Itoa(i), Phone: phone, MessageType: "text", Text: text}
	if caption, ok := strings.CutPrefix(text, imageMarker); ok {
		msg.MessageType, msg.Text = "image", strings.TrimSpace(caption)
	} else if caption, ok := strings.CutPrefix(text, documentMarker); ok {
		msg.MessageType, msg.Text = "document", strings.TrimSpace(caption)
	}
	return msg
}

// returnedValue es el dato de una devolución como lo lee el bot en un paso sin parser propio
// (sm.Machine.ResolveReturnV1): UNA sola clave, cualquiera, cuyo valor es texto. Néctar la llama
// «dato» (sm.InputFieldKey), pero el bot no exige el nombre; un número, varias claves o algo que
// no es un objeto el bot lo rechaza, y aquí es «sin dato».
func returnedValue(raw json.RawMessage) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields) != 1 {
		return ""
	}
	for _, v := range fields {
		var text string
		if json.Unmarshal(v, &text) == nil {
			return strings.TrimSpace(text)
		}
	}
	return ""
}

// apply deja en la sesión lo que el resultado guarda, como el worker.
func apply(sess *session.Session, r *sm.StateResult) {
	for _, k := range r.ClearCtx {
		delete(sess.Context, k)
	}
	for k, v := range r.UpdateCtx {
		sess.SetContext(k, v)
	}
	sess.CurrentState = r.NextState
}

// outcomeOf es el desenlace al que lleva el estado siguiente ("" = el asistente sigue).
func outcomeOf(next string) string {
	switch next {
	case sm.StateEscalateToAgent:
		return OutcomePerson
	case sm.StateCheckBusinessHours:
		return OutcomeEnded
	case sm.StateEscalated:
		return OutcomeHuman
	}
	return ""
}

// score: mismo desenlace y, al devolver al bot, la misma opción y, si se espera, el mismo dato; o
// alguno de los desenlaces alternativos aceptados.
func score(want Expected, got Result) bool {
	if want.Outcome == got.Outcome && (want.Outcome != OutcomeReturned ||
		want.Option == got.Option && (want.Value == "" || valueMatches(want, got.Value))) {
		return true
	}
	key := got.Outcome
	if got.Option != "" {
		key += ":" + got.Option
	}
	return slices.Contains(want.Accept, key) || slices.Contains(want.Accept, got.Outcome)
}

// valueMatches: el dato obtenido es el esperado o una de sus formas alternativas.
func valueMatches(want Expected, got string) bool {
	g := normalizeValue(got)
	if g == "" {
		return false
	}
	return g == normalizeValue(want.Value) ||
		slices.ContainsFunc(want.AltValues, func(v string) bool { return normalizeValue(v) == g })
}

// normalizeValue quita espacios y puntos: «80.123.456» y «80123456» son el mismo documento.
func normalizeValue(v string) string {
	return strings.NewReplacer(" ", "", ".", "").Replace(strings.TrimSpace(v))
}

// ── informe ─────────────────────────────────────────────────────────────────────────────────

// Report es el agregado de una corrida.
type Report struct {
	Model string
	// OrderModel es el modelo de las conversaciones por dudas de la orden cuando difiere de Model
	// (AI_AGENT_ORDER_CHAT_MODEL); vacío = todas con Model.
	OrderModel string
	Effort     string
	Results    []Result
}

// modelOf es el modelo con que se cobra un resultado: el suyo, o el del informe.
func (r Report) modelOf(x Result) string {
	if x.Model != "" {
		return x.Model
	}
	return r.Model
}

// models son los modelos del informe, sin repetir: Model y, si lo hay, OrderModel.
func (r Report) models() []string {
	if r.OrderModel == "" || r.OrderModel == r.Model {
		return []string{r.Model}
	}
	return []string{r.Model, r.OrderModel}
}

// modelLabel es el nombre del modelo en el informe: «m» o «m; dudas de la orden: o».
func (r Report) modelLabel() string {
	if ms := r.models(); len(ms) == 2 {
		return ms[0] + "; dudas de la orden: " + ms[1]
	}
	return r.Model
}

// fileModel es el id para los nombres de archivo: «m» o «m+orden-o».
func (r Report) fileModel() string {
	if ms := r.models(); len(ms) == 2 {
		return safeModelName(ms[0]) + "+orden-" + safeModelName(ms[1])
	}
	return safeModelName(r.Model)
}

// Accuracy es la fracción de escenarios con el desenlace esperado.
func (r Report) Accuracy() float64 {
	if len(r.Results) == 0 {
		return 0
	}
	ok := 0
	for _, x := range r.Results {
		if x.Correct {
			ok++
		}
	}
	return float64(ok) / float64(len(r.Results))
}

// Runs es el número de corridas del informe.
func (r Report) Runs() int {
	n := 0
	for _, x := range r.Results {
		n = max(n, x.Run+1)
	}
	return n
}

// RunAccuracies es el acierto de cada corrida, en orden.
func (r Report) RunAccuracies() []float64 {
	return r.runAccuracies(func(Result) bool { return true })
}

// ReturnRunAccuracies es el acierto de cada corrida solo en los escenarios que esperan devolver al
// bot; las corridas sin ninguno no cuentan.
func (r Report) ReturnRunAccuracies() []float64 {
	return r.runAccuracies(func(x Result) bool { return x.Expected.Outcome == OutcomeReturned })
}

// runAccuracies es el acierto de cada corrida sobre los resultados que cumplen keep, en orden; una
// corrida sin resultados que lo cumplan se omite.
func (r Report) runAccuracies(keep func(Result) bool) []float64 {
	ok, total := make([]int, r.Runs()), make([]int, r.Runs())
	for _, x := range r.Results {
		if !keep(x) {
			continue
		}
		total[x.Run]++
		if x.Correct {
			ok[x.Run]++
		}
	}
	out := make([]float64, 0, len(total))
	for i := range total {
		if total[i] > 0 {
			out = append(out, float64(ok[i])/float64(total[i]))
		}
	}
	return out
}

// meanSD es la media y la desviación estándar poblacional (las corridas son todas las que hay).
func meanSD(xs []float64) (mean, sd float64) {
	if len(xs) == 0 {
		return 0, 0
	}
	for _, x := range xs {
		mean += x
	}
	mean /= float64(len(xs))
	for _, x := range xs {
		sd += (x - mean) * (x - mean)
	}
	return mean, math.Sqrt(sd / float64(len(xs)))
}

// GuardCaught es la fracción de conversaciones donde el guard rechazó al menos una salida cruda
// del modelo (inventó un número, una promesa, un precio o un enlace).
func (r Report) GuardCaught() float64 {
	if len(r.Results) == 0 {
		return 0
	}
	n := 0
	for _, x := range r.Results {
		if x.GuardRejections > 0 {
			n++
		}
	}
	return float64(n) / float64(len(r.Results))
}

// Percentile es el percentil p (0-100) por rango más cercano de las latencias de todos los turnos.
func (r Report) Percentile(p float64) time.Duration {
	var all []time.Duration
	for _, x := range r.Results {
		all = append(all, x.Latencies...)
	}
	if len(all) == 0 {
		return 0
	}
	slices.Sort(all)
	rank := int(p/100*float64(len(all)) + 0.999999)
	return all[min(max(rank, 1), len(all))-1]
}

// reportFileName es el archivo del informe: lleva el id de los modelos (Report.fileModel, solo
// letras, dígitos, punto, guion, guion bajo y el «+orden-») para que corridas de varios modelos en
// la misma carpeta no se pisen.
func reportFileName(fileModel string) string {
	return "informe-medicion-agente-ia-" + fileModel + ".md"
}

// transcriptsFileName es el archivo de transcripciones (fileModel como en reportFileName).
func transcriptsFileName(fileModel string) string {
	return "transcripciones-agente-ia-" + fileModel + ".md"
}

// safeModelName es el id del modelo con solo letras, dígitos, punto, guion y guion bajo.
func safeModelName(model string) string {
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, model)
	if safe == "" {
		safe = "sin-modelo"
	}
	return safe
}

// Write escribe el informe (texto) en dir y devuelve su ruta. Solo lleva ids de escenario: nada del
// texto del paciente ni del modelo.
func (r Report) Write(dir string) (string, error) {
	var b strings.Builder
	effort := r.Effort
	if effort == "" {
		effort = "el del modelo"
	}
	runs := max(r.Runs(), 1)
	fmt.Fprintf(&b, "# Informe del banco de medición (fase 0)\n\nModelo: %s\nNivel de razonamiento: %s\nEscenarios: %d\nCorridas: %d\n",
		r.modelLabel(), effort, len(r.Results)/runs, runs)
	for _, m := range r.models() {
		price, ok := modelPrices[m]
		if !ok {
			fmt.Fprintf(&b, "Precio desconocido para %s: el informe muestra solo tokens, sin costo.\n", m)
			continue
		}
		fmt.Fprintf(&b, "Precios de %s según la guía de la API (USD por millón de tokens): entrada %.2f, salida %.2f, caché escrita %.3f, caché leída %.2f; revisar los vigentes.\n",
			m, price.Input, price.Output, price.CacheWrite, price.CacheRead)
		if price.Note != "" {
			fmt.Fprintf(&b, "Nota: %s.\n", price.Note)
		}
	}
	b.WriteString("\n")
	if accs := r.RunAccuracies(); len(accs) > 1 {
		mean, sd := meanSD(accs)
		fmt.Fprintf(&b, "Acierto del desenlace: %.1f%% ± %.1f puntos (mín %.1f%%, máx %.1f%%) entre corridas\n",
			mean*100, sd*100, slices.Min(accs)*100, slices.Max(accs)*100)
	} else {
		fmt.Fprintf(&b, "Acierto del desenlace: %.1f%%\n", r.Accuracy()*100)
	}
	if accs := r.ReturnRunAccuracies(); len(accs) > 0 {
		mean, sd := meanSD(accs)
		fmt.Fprintf(&b, "Acierto en los escenarios que esperan devolver al bot: %.1f%% ± %.1f puntos\n", mean*100, sd*100)
	}
	fmt.Fprintf(&b, "Conversaciones donde el guard atrapó una invención: %.1f%%\n", r.GuardCaught()*100)
	fmt.Fprintf(&b, "Latencia por turno: p50 %s, p95 %s\n", r.Percentile(50).Round(time.Millisecond), r.Percentile(95).Round(time.Millisecond))
	var turns, in, out, cacheWrite, cacheRead, rej, texts int
	var cost float64
	// priced: todos los resultados tienen precio (si falta uno, el promedio no se inventa).
	priced := true
	cats := map[string][2]int{}
	guardCats := map[string]int{}
	for _, x := range r.Results {
		for k, v := range x.GuardByCategory {
			guardCats[k] += v
		}
		turns += x.Turns
		in += x.InputTokens
		out += x.OutputTokens
		cacheWrite += x.CacheWriteTokens
		cacheRead += x.CacheReadTokens
		rej += x.GuardRejections
		texts += x.TextReplies
		xc, ok := x.CostUSD(r.modelOf(x))
		cost += xc
		priced = priced && ok
		c := cats[x.Category]
		c[1]++
		if x.Correct {
			c[0]++
		}
		cats[x.Category] = c
	}
	if n := len(r.Results); n > 0 {
		costText := "precio desconocido"
		if priced {
			costText = fmt.Sprintf("costo estimado USD %.4f", cost/float64(n))
		}
		fmt.Fprintf(&b, "Por conversación (promedio): %.1f turnos, %d tokens de entrada sin caché, %d de caché escrita, %d de caché leída, %d de salida, %s\n",
			float64(turns)/float64(n), in/n, cacheWrite/n, cacheRead/n, out/n, costText)
	}
	fmt.Fprintf(&b, "Rechazos del guard: %d de %d respuestas de texto del modelo\n", rej, texts)
	fmt.Fprintf(&b, "Rechazos del guard por tipo: %s\n\n", countsText(guardCats))
	b.WriteString("## Acierto por categoría\n\n")
	names := make([]string, 0, len(cats))
	for k := range cats {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		fmt.Fprintf(&b, "- %s: %d de %d\n", k, cats[k][0], cats[k][1])
	}
	b.WriteString("\n## Por escenario\n\nUna fila por escenario; con varias corridas, los desenlaces obtenidos con sus veces y las medidas en promedio por corrida.\n\n")
	b.WriteString("| id | categoría | esperado | obtenido | aciertos | turnos | tokens in | caché escrita | caché leída | tokens out | costo USD | rechazos guard |\n|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, g := range groupByScenario(r.Results) {
		x := g[0]
		want := x.Expected.Outcome
		if x.Expected.Option != "" {
			want += ":" + x.Expected.Option
		}
		if x.Expected.Value != "" {
			want += "+dato"
		}
		var turns, in, cw, cr, out, rej, ok int
		var cost float64
		groupPriced := true
		var gots []string
		for _, y := range g {
			turns += y.Turns
			in += y.InputTokens
			cw += y.CacheWriteTokens
			cr += y.CacheReadTokens
			out += y.OutputTokens
			rej += y.GuardRejections
			c, cok := y.CostUSD(r.modelOf(y))
			cost += c
			groupPriced = groupPriced && cok
			if y.Correct {
				ok++
			}
			gots = append(gots, obtainedLabel(y))
		}
		n := len(g)
		costCell := "—"
		if groupPriced {
			costCell = fmt.Sprintf("%.4f", cost/float64(n))
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %d/%d | %.1f | %d | %d | %d | %d | %s | %d |\n",
			x.ID, x.Category, want, tally(gots), ok, n, float64(turns)/float64(n), in/n, cw/n, cr/n, out/n, costCell, rej)
	}
	path := filepath.Join(dir, reportFileName(r.fileModel()))
	return path, os.WriteFile(path, []byte(b.String()), 0o600)
}

// groupByScenario junta los resultados de cada escenario, en el orden en que aparecen.
func groupByScenario(results []Result) [][]Result {
	idx := map[string]int{}
	var groups [][]Result
	for _, x := range results {
		i, ok := idx[x.ID]
		if !ok {
			i = len(groups)
			idx[x.ID] = i
			groups = append(groups, nil)
		}
		groups[i] = append(groups[i], x)
	}
	return groups
}

// obtainedLabel es el desenlace obtenido como lo muestra el informe. Si el escenario espera un
// dato, dice si coincidió («+dato»), si fue otro («+dato distinto») o si no vino («+sin dato»),
// nunca el dato.
func obtainedLabel(x Result) string {
	got := x.Outcome
	if x.Option != "" {
		got += ":" + x.Option
	}
	if x.Expected.Value != "" && x.Outcome == OutcomeReturned {
		switch {
		case x.Value == "":
			got += "+sin dato"
		case valueMatches(x.Expected, x.Value):
			got += "+dato"
		default:
			got += "+dato distinto"
		}
	}
	return got
}

// tally cuenta los desenlaces: uno solo tal cual; varios distintos, «a ×2, b ×1» por orden alfabético.
func tally(labels []string) string {
	counts := map[string]int{}
	for _, l := range labels {
		counts[l]++
	}
	if len(counts) == 1 && len(labels) == 1 {
		return labels[0]
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s ×%d", k, counts[k])
	}
	return strings.Join(parts, ", ")
}

// countsText son los conteos «a 1, b 3» por orden alfabético, o «ninguno».
func countsText(counts map[string]int) string {
	if len(counts) == 0 {
		return "ninguno"
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s %d", k, counts[k])
	}
	return strings.Join(parts, ", ")
}

// ── transcripciones ─────────────────────────────────────────────────────────────────────────

// TranscriptsDirFromEnv lee AI_AGENT_BENCH_TRANSCRIPTS: vacía = sin transcripciones (por defecto);
// si no, la carpeta en ruta absoluta. Una carpeta dentro del módulo es un error: las
// transcripciones llevan los guiones y las respuestas del modelo, y el repositorio es público.
func TranscriptsDirFromEnv(v string) (string, error) {
	return outsideRepoDirFromEnv("AI_AGENT_BENCH_TRANSCRIPTS", v)
}

// ScenariosDirFromEnv lee AI_AGENT_BENCH_SCENARIOS: vacía = los escenarios del repositorio
// (testdata); si no, una carpeta FUERA del repositorio con escenarios en el mismo formato (p. ej.
// conversaciones reales exportadas de Néctar, que llevan texto de pacientes y nunca se commitean).
func ScenariosDirFromEnv(v string) (string, error) {
	if strings.TrimSpace(v) == "" {
		return "testdata", nil
	}
	return outsideRepoDirFromEnv("AI_AGENT_BENCH_SCENARIOS", v)
}

// outsideRepoDirFromEnv resuelve la carpeta v de la variable name contra la carpeta de trabajo.
func outsideRepoDirFromEnv(name, v string) (string, error) {
	if strings.TrimSpace(v) == "" {
		return "", nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return outsideRepoDir(name, v, wd)
}

// transcriptsDir es TranscriptsDirFromEnv con la carpeta de trabajo wd.
func transcriptsDir(v, wd string) (string, error) {
	return outsideRepoDir("AI_AGENT_BENCH_TRANSCRIPTS", v, wd)
}

// outsideRepoDir es la carpeta v (de la variable name) resuelta con la carpeta de trabajo wd
// (enlaces incluidos, aunque su final aún no exista) o un error si cae dentro de algún repositorio
// (el módulo, el worktree o la copia principal de la que cuelga).
func outsideRepoDir(name, v, wd string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", nil
	}
	dir := v
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(wd, dir)
	}
	dir, err := resolveExisting(filepath.Clean(dir))
	if err != nil {
		return "", fmt.Errorf("%s=%q: %w", name, v, err)
	}
	roots, err := repositoryRoots(wd)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	for _, root := range roots {
		if within(root, dir) {
			return "", fmt.Errorf("%s=%q está dentro del repositorio (%s): usa una carpeta fuera", name, v, root)
		}
	}
	return dir, nil
}

// resolveExisting resuelve los enlaces del antepasado más profundo que existe y le suma el resto
// (lo que aún no existe no puede ser un enlace).
func resolveExisting(path string) (string, error) {
	var rest []string
	for cur := path; ; {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			return filepath.Join(append([]string{resolved}, rest...)...), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return path, nil
		}
		rest = append([]string{filepath.Base(cur)}, rest...)
		cur = parent
	}
}

// repositoryRoots son las carpetas que no pueden recibir transcripciones, resueltas: la raíz del
// módulo, toda carpeta sobre ella con una entrada .git (el worktree y la copia principal que lo
// contiene) y la copia principal de un worktree que vive en otro sitio (su .git → commondir).
func repositoryRoots(wd string) ([]string, error) {
	mod, err := moduleRootFrom(wd)
	if err != nil {
		return nil, err
	}
	var roots []string
	add := func(p string) {
		if r, err := resolveExisting(p); err == nil && !slices.Contains(roots, r) {
			roots = append(roots, r)
		}
	}
	add(mod)
	for dir := mod; ; {
		gitPath := filepath.Join(dir, ".git")
		if info, err := os.Stat(gitPath); err == nil {
			add(dir)
			if !info.IsDir() {
				if top, ok := worktreeMainRoot(gitPath); ok {
					add(top)
				}
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return roots, nil
		}
		dir = parent
	}
}

// worktreeMainRoot lee el archivo .git de un worktree («gitdir: <común>/worktrees/<n>») y devuelve la
// copia principal: la carpeta que contiene la carpeta común (commondir).
func worktreeMainRoot(gitFile string) (string, bool) {
	raw, err := os.ReadFile(gitFile) //nolint:gosec // G304: el .git de una carpeta sobre el módulo; solo se lee la ruta
	if err != nil {
		return "", false
	}
	gitDir, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir:")
	if !ok {
		return "", false
	}
	gitDir = strings.TrimSpace(gitDir)
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(filepath.Dir(gitFile), gitDir)
	}
	common := gitDir
	if c, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil { //nolint:gosec // G304: commondir de la carpeta que nombra ese .git
		common = strings.TrimSpace(string(c))
		if !filepath.IsAbs(common) {
			common = filepath.Join(gitDir, common)
		}
	}
	return filepath.Dir(filepath.Clean(common)), true
}

// within dice si dir es root o está dentro (sin distinguir mayúsculas en Windows).
func within(root, dir string) bool {
	if runtime.GOOS == "windows" {
		root, dir = strings.ToLower(root), strings.ToLower(dir)
	}
	rel, err := filepath.Rel(root, dir)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// moduleRoot es la carpeta del go.mod que contiene a la carpeta de trabajo.
func moduleRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return moduleRootFrom(wd)
}

// moduleRootFrom es la carpeta del go.mod que contiene a dir.
func moduleRootFrom(dir string) (string, error) {
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no se encontró go.mod sobre la carpeta de trabajo")
		}
		dir = parent
	}
}

// WriteTranscripts escribe en dir las transcripciones del modelo (un archivo): por escenario y
// corrida, lo que escribió el paciente, cada respuesta de texto del modelo (y si el guard la
// rechazó y por qué), las acciones y el desenlace. Solo se llama con AI_AGENT_BENCH_TRANSCRIPTS.
func (r Report) WriteTranscripts(dir string) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "# Transcripciones del banco (modelo %s)\n\nGuiones parafraseados, sin texto real de pacientes. No se commitean.\n", r.modelLabel())
	for _, x := range r.Results {
		want := x.Expected.Outcome
		if x.Expected.Option != "" {
			want += ":" + x.Expected.Option
		}
		fmt.Fprintf(&b, "\n## %s, corrida %d (%s; esperado %s)\n\n", x.ID, x.Run+1, x.Category, want)
		for _, ev := range x.events {
			fmt.Fprintf(&b, "- %s: %s", ev.Kind, oneLine(ev.Text))
			if ev.Note != "" {
				fmt.Fprintf(&b, " [%s]", ev.Note)
			}
			b.WriteString("\n")
		}
	}
	// Se comprueba antes de crear la carpeta y otra vez después (un enlace pudo aparecer entretanto).
	if _, err := TranscriptsDirFromEnv(dir); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	dir, err := TranscriptsDirFromEnv(dir)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, transcriptsFileName(r.fileModel()))
	return path, os.WriteFile(path, []byte(b.String()), 0o600)
}

// oneLine junta un texto de varias líneas en una (con « / »), para que cada línea sea un evento.
func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, "\n", " / ")), " ")
}
