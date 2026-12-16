// Package bench es el banco de medición de la fase 0 del asistente virtual con IA (spec
// docs/superpowers/specs/2026-12-15-agente-ia-escalacion-design.md): corre escenarios INVENTADOS
// contra el asistente real con puertos falsos y mide acierto, invenciones atrapadas por el guard,
// turnos, tokens, costo y latencia. No lo usa el bot: solo sus pruebas.
package bench

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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

// Scenario es una conversación inventada: el motivo y el paso de la escalación, lo último que dijo
// el bot, lo que escribe el paciente en orden y el desenlace esperado. El menú de retorno NO va
// aquí: lo genera BuildReturnMenu del paso (MenuFor), para que nunca se desfase.
type Scenario struct {
	ID              string   `json:"id"`
	Category        string   `json:"category"`
	Reason          string   `json:"reason"`
	Step            string   `json:"step"`
	LastBotMessage  string   `json:"last_bot_message"`
	PatientMessages []string `json:"patient_messages"`
	Expected        Expected `json:"expected"`
}

// Expected es el desenlace esperado: devolver al bot (con la opción y, si el paso pide dato, su
// valor) o pasar a una persona.
type Expected struct {
	Outcome string `json:"outcome"`
	Option  string `json:"option,omitempty"`
	// Value es el dato que debe llevar la devolución (campo `dato`), si el paso lo pide.
	Value string `json:"value,omitempty"`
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

// meter envuelve al modelo y cuenta llamadas, tokens y rechazos del guard.
type meter struct {
	inner llm.Client
	mu    sync.Mutex
	calls, in, out,
	cacheWrite, cacheRead,
	guardRejections int
	textReplies int
}

func (m *meter) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	m.mu.Lock()
	if n := len(req.Messages); n > 0 && strings.HasPrefix(req.Messages[n-1].Text, guardNotice) {
		m.guardRejections++
	}
	m.mu.Unlock()
	resp, err := m.inner.Complete(ctx, req)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	m.in += resp.Usage.InputTokens
	m.out += resp.Usage.OutputTokens
	m.cacheWrite += resp.Usage.CacheWriteTokens
	m.cacheRead += resp.Usage.CacheReadTokens
	if err == nil && len(resp.ToolCalls) == 0 {
		m.textReplies++
	}
	return resp, err
}

// ── corrida ─────────────────────────────────────────────────────────────────────────────────

// Result es lo medido en un escenario. No guarda texto del paciente ni del modelo.
type Result struct {
	ID, Category string
	Expected     Expected
	Outcome      string
	Option       string
	Value        string
	Correct      bool
	// Turns son los turnos del asistente (llamadas a Enter/Turn); Latencies, la duración de cada uno.
	Turns            int
	Latencies        []time.Duration
	ModelCalls       int
	InputTokens      int
	OutputTokens     int
	CacheWriteTokens int
	CacheReadTokens  int
	GuardRejections  int
	TextReplies      int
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

// Run corre un escenario con el asistente real (aiagent.New) sobre model, con los mismos topes de
// la conexión de producción (cmd/server/ai_agent_wiring.go) y los de AI_AGENT_* por defecto.
func Run(ctx context.Context, model llm.Client, modelName, effort string, sc Scenario) Result {
	ensureMenus()
	mt := &meter{inner: model}
	ports := &fakePorts{Rules: orderrules.New(emptyCatalog{})}
	agent := aiagent.New(aiagent.Config{
		Model:             modelName,
		Effort:            effort,
		Reasons:           agentReasons,
		MaxEntries:        6,
		MaxTurns:          12,
		MaxDuration:       30 * time.Minute,
		TurnBudget:        25 * time.Second,
		MaxActionsPerTurn: 4,
		Enabled:           true,
	}, mt, ports, fakeStore{})

	sess := &session.Session{ID: "bench-" + sc.ID, PhoneNumber: "nectar:1", CurrentState: sm.StateEscalateToAgent}
	sess.SetContext(sm.CtxLastBotMsg, sc.LastBotMessage)
	sess.SetContext(sm.CtxEscalationReason, sc.Reason)
	entry := sm.AIAgentEntry{Reason: sc.Reason, Step: sc.Step, PatientAsked: sc.Reason == sm.EscalationReasonPatientAsked}

	res := Result{ID: sc.ID, Category: sc.Category, Expected: sc.Expected, Outcome: OutcomeOpen}
	for i, text := range sc.PatientMessages {
		msg := bird.InboundMessage{ID: "bench-" + strconv.Itoa(i), Phone: sess.PhoneNumber, MessageType: "text", Text: text}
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
		var vals map[string]string
		if json.Unmarshal(last.values, &vals) == nil {
			res.Value = strings.TrimSpace(vals[sm.InputFieldKey])
		}
	}
	res.Correct = score(sc.Expected, res)
	res.ModelCalls, res.InputTokens, res.OutputTokens = mt.calls, mt.in, mt.out
	res.CacheWriteTokens, res.CacheReadTokens = mt.cacheWrite, mt.cacheRead
	res.GuardRejections, res.TextReplies = mt.guardRejections, mt.textReplies
	return res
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
		want.Option == got.Option && (want.Value == "" || normalizeValue(want.Value) == normalizeValue(got.Value))) {
		return true
	}
	key := got.Outcome
	if got.Option != "" {
		key += ":" + got.Option
	}
	return slices.Contains(want.Accept, key) || slices.Contains(want.Accept, got.Outcome)
}

// normalizeValue quita espacios y puntos: «80.123.456» y «80123456» son el mismo documento.
func normalizeValue(v string) string {
	return strings.NewReplacer(" ", "", ".", "").Replace(strings.TrimSpace(v))
}

// ── informe ─────────────────────────────────────────────────────────────────────────────────

// Report es el agregado de una corrida.
type Report struct {
	Model   string
	Effort  string
	Results []Result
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

// reportFileName es el archivo del informe de un modelo: lleva el id (solo letras, dígitos, punto,
// guion y guion bajo) para que corridas de varios modelos en la misma carpeta no se pisen.
func reportFileName(model string) string {
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, model)
	if safe == "" {
		safe = "sin-modelo"
	}
	return "informe-medicion-agente-ia-" + safe + ".md"
}

// Write escribe el informe (texto) en dir y devuelve su ruta. Solo lleva ids de escenario: nada del
// texto del paciente ni del modelo.
func (r Report) Write(dir string) (string, error) {
	var b strings.Builder
	effort := r.Effort
	if effort == "" {
		effort = "el del modelo"
	}
	fmt.Fprintf(&b, "# Informe del banco de medición (fase 0)\n\nModelo: %s\nNivel de razonamiento: %s\nEscenarios: %d\n", r.Model, effort, len(r.Results))
	price, priced := modelPrices[r.Model]
	if priced {
		fmt.Fprintf(&b, "Precios de %s según la guía de la API (USD por millón de tokens): entrada %.2f, salida %.2f, caché escrita %.3f, caché leída %.2f; revisar los vigentes.\n",
			r.Model, price.Input, price.Output, price.CacheWrite, price.CacheRead)
		if price.Note != "" {
			fmt.Fprintf(&b, "Nota: %s.\n", price.Note)
		}
		b.WriteString("\n")
	} else {
		fmt.Fprintf(&b, "Precio desconocido para %s: el informe muestra solo tokens, sin costo.\n\n", r.Model)
	}
	fmt.Fprintf(&b, "Acierto del desenlace: %.1f%%\n", r.Accuracy()*100)
	fmt.Fprintf(&b, "Conversaciones donde el guard atrapó una invención: %.1f%%\n", r.GuardCaught()*100)
	fmt.Fprintf(&b, "Latencia por turno: p50 %s, p95 %s\n", r.Percentile(50).Round(time.Millisecond), r.Percentile(95).Round(time.Millisecond))
	var turns, in, out, cacheWrite, cacheRead, rej, texts int
	var cost float64
	cats := map[string][2]int{}
	for _, x := range r.Results {
		turns += x.Turns
		in += x.InputTokens
		out += x.OutputTokens
		cacheWrite += x.CacheWriteTokens
		cacheRead += x.CacheReadTokens
		rej += x.GuardRejections
		texts += x.TextReplies
		xc, _ := x.CostUSD(r.Model)
		cost += xc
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
	fmt.Fprintf(&b, "Rechazos del guard: %d de %d respuestas de texto del modelo\n\n", rej, texts)
	b.WriteString("## Acierto por categoría\n\n")
	names := make([]string, 0, len(cats))
	for k := range cats {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		fmt.Fprintf(&b, "- %s: %d de %d\n", k, cats[k][0], cats[k][1])
	}
	b.WriteString("\n## Por escenario\n\n| id | categoría | esperado | obtenido | acierta | turnos | tokens in | caché escrita | caché leída | tokens out | costo USD | rechazos guard |\n|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, x := range r.Results {
		want, got := x.Expected.Outcome, x.Outcome
		if x.Expected.Option != "" {
			want += ":" + x.Expected.Option
		}
		if x.Option != "" {
			got += ":" + x.Option
		}
		costCell := "—"
		if c, ok := x.CostUSD(r.Model); ok {
			costCell = fmt.Sprintf("%.4f", c)
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %t | %d | %d | %d | %d | %d | %s | %d |\n",
			x.ID, x.Category, want, got, x.Correct, x.Turns, x.InputTokens, x.CacheWriteTokens, x.CacheReadTokens, x.OutputTokens, costCell, x.GuardRejections)
	}
	path := filepath.Join(dir, reportFileName(r.Model))
	return path, os.WriteFile(path, []byte(b.String()), 0o600)
}
