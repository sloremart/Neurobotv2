package main

// Conexión del asistente virtual con IA (spec docs/superpowers/specs/2026-12-15-agente-ia-escalacion-design.md).
// Es el ÚNICO sitio que conoce a la vez a Anthropic, a Néctar y al worker para el asistente: el núcleo
// (internal/aiagent) habla por Ports y Store y no importa a ninguno.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/aiagent"
	"github.com/neuro-bot/neuro-bot/internal/aiagent/orderrules"
	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/domain"
	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/llm/anthropic"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
	"github.com/neuro-bot/neuro-bot/internal/session"
	"github.com/neuro-bot/neuro-bot/internal/statemachine"
	"github.com/neuro-bot/neuro-bot/internal/worker"
)

const (
	// aiAgentTurnBudget y aiAgentActionsPerTurn son los topes de cada turno del modelo (spec: 25 s y
	// 4 acciones; se miden en la fase 0).
	aiAgentTurnBudget     = 25 * time.Second
	aiAgentActionsPerTurn = 4
	// aiAgentOrderMaxTokens acota la respuesta de la segunda lectura (un JSON corto). El pensamiento
	// (siempre encendido en claude-opus-5-5) cuenta dentro del tope: con 200 la lectura podía cortarse
	// antes del JSON. Es un techo, no un cobro.
	aiAgentOrderMaxTokens = 1024
	// aiAgentOutcomeAbandoned es el desenlace de la bitácora cuando la sesión se cierra por
	// inactividad estando con el asistente.
	aiAgentOutcomeAbandoned = "abandoned"
)

// aiAgentNectar es la lectura de GET …/state del asistente (bird.Client.NectarAssistantEnabled, sobre
// el puente de Néctar).
type aiAgentNectar interface {
	NectarAssistantEnabled(ctx context.Context, phone string) (bool, error)
}

// aiAgentQueue es la cola de comandos del asesor del worker (MessageWorkerPool.EnqueueAgentCommand).
type aiAgentQueue interface {
	EnqueueAgentCommand(cmd worker.AgentCommand) bool
}

// aiAgentOrderImages baja la orden y la deja en imágenes (services.OCRService.OrderImages): data URIs.
type aiAgentOrderImages interface {
	OrderImages(ctx context.Context, documentURL string) ([]string, error)
}

// aiAgentWiring es lo que main le pasa a wireAIAgent.
type aiAgentWiring struct {
	cfg *config.Config
	// bridgeOn: el puente de Néctar está armado. Sin él no hay asistente (solo atiende nectar:*).
	bridgeOn bool
	nectar   aiAgentNectar
	images   aiAgentOrderImages // nil = leer_orden falla y pasa a una persona
	catalog  orderrules.ProcedureFinder
	store    aiagent.Store
	// model sustituye al cliente de Anthropic (pruebas); nil = anthropic.New(cfg.AnthropicAPIKey).
	model llm.Client
}

// wireAIAgent arma el asistente y lo conecta a la máquina y al worker, o lo deja apagado: con
// AI_AGENT_ENABLED=false (el valor por defecto) no hace nada; encendido a medias (sin clave o sin
// modelo) queda apagado con UN error que nombra la variable que falta, nunca un valor; sin el puente
// de Néctar, apagado. Devuelve el asistente, o nil si quedó apagado.
func wireAIAgent(m *statemachine.Machine, pool *worker.MessageWorkerPool, w aiAgentWiring) *aiagent.Agent {
	cfg := w.cfg
	armed, why := cfg.AIAgentArmed()
	switch {
	case !cfg.AIAgentEnabled:
		return nil
	case !armed:
		slog.Error("asistente virtual con IA APAGADO: configuración incompleta", "reason", why)
		return nil
	case !w.bridgeOn:
		slog.Warn("asistente virtual con IA APAGADO: solo atiende conversaciones de Néctar y el puente está apagado")
		return nil
	}
	model := w.model
	if model == nil {
		model = anthropic.New(cfg.AnthropicAPIKey)
	}
	catalog := w.catalog
	if catalog == nil {
		catalog = unavailableCatalog{}
	}
	ports := &aiAgentPorts{
		Rules:      orderrules.New(catalog),
		nectar:     w.nectar,
		queue:      pool,
		images:     w.images,
		model:      model,
		orderModel: aiAgentOrderModel(cfg),
		// La segunda lectura es una extracción: el mismo nivel que la conversación (la guía de la API
		// pone `low` para extracción y clasificación). Vacío = el del modelo.
		effort: cfg.AIAgentEffort,
	}
	agent := aiagent.New(aiAgentConfig(cfg), model, ports, w.store)
	m.SetAIAgent(agent)
	pool.SetAIAgentReturnHook(agent)
	slog.Info("asistente virtual con IA encendido (habla solo si Néctar lo tiene encendido para la entidad)",
		"reasons", len(cfg.AIAgentReasons), "max_turns", cfg.AIAgentMaxTurns, "monthly_limit", cfg.AIAgentMonthlyLimit)
	return agent
}

// aiAgentConfig son los topes y el modelo del asistente desde AI_AGENT_*.
func aiAgentConfig(cfg *config.Config) aiagent.Config {
	return aiagent.Config{
		Model:             cfg.AIAgentModel,
		OrderChatModel:    cfg.AIAgentOrderChatModel,
		Effort:            cfg.AIAgentEffort,
		Reasons:           cfg.AIAgentReasons,
		MaxEntries:        cfg.AIAgentMaxEntries,
		MaxTurns:          cfg.AIAgentMaxTurns,
		MaxDuration:       time.Duration(cfg.AIAgentMaxMinutes) * time.Minute,
		TurnBudget:        aiAgentTurnBudget,
		MaxActionsPerTurn: aiAgentActionsPerTurn,
		MonthlyLimit:      cfg.AIAgentMonthlyLimit,
		Enabled:           true,
	}
}

// aiAgentHealthState es "ai_agent" de /health: "on" si wireAIAgent dejó el asistente armado y
// conectado, "off" si no.
func aiAgentHealthState(agent *aiagent.Agent) string {
	if agent == nil {
		return "off"
	}
	return "on"
}

// aiAgentOrderModel es el modelo de la segunda lectura: AI_AGENT_ORDER_MODEL, o el de la conversación.
func aiAgentOrderModel(cfg *config.Config) string {
	if cfg.AIAgentOrderModel != "" {
		return cfg.AIAgentOrderModel
	}
	return cfg.AIAgentModel
}

// aiAgentFinisher es la parte de la bitácora que cierra una conversación (local.AIAgentRepo).
type aiAgentFinisher interface {
	Finish(ctx context.Context, id int64, outcome, cause, summary string) error
}

// aiAgentAbandoned es session.InactivityDeps.AIAgentAbandoned: la sesión se cerró por inactividad
// estando con el asistente y su bitácora se cierra como abandonada (si no, quedaría «open»).
func aiAgentAbandoned(store aiAgentFinisher) func(context.Context, int64) {
	return func(ctx context.Context, id int64) {
		if err := store.Finish(ctx, id, aiAgentOutcomeAbandoned, "inactivity", ""); err != nil {
			slog.Warn("ai agent: no se pudo cerrar la bitácora abandonada", "ai_agent_conversation", id, "error", err)
		}
	}
}

// unavailableCatalog es el catálogo cuando SIESA no está: cualquier consulta falla (leer_orden pasa a
// una persona), nunca «activo».
type unavailableCatalog struct{}

func (unavailableCatalog) FindByCode(context.Context, string) (*domain.Procedure, error) {
	return nil, errors.New("catálogo de procedimientos no disponible")
}

// aiAgentPorts implementa aiagent.Ports.
type aiAgentPorts struct {
	orderrules.Rules
	nectar     aiAgentNectar
	queue      aiAgentQueue
	images     aiAgentOrderImages
	model      llm.Client
	orderModel string
	effort     string
}

var _ aiagent.Ports = (*aiAgentPorts)(nil)

// ReturnToBot encola la devolución por el MISMO camino que el retorno de un asesor (comando resume con
// la opción y los valores v1), marcada como del asistente, con su estancia y los turnos de ese momento: el
// worker la descarta si es de otra estancia o si el asistente respondió otra cosa entretanto. Cola llena o pool apagándose = error.
func (p *aiAgentPorts) ReturnToBot(_ context.Context, sess *session.Session, stayID int64, option string, values json.RawMessage) error {
	id, ok := nectar.ConversationIDFromSessionKey(sess.PhoneNumber)
	if !ok {
		return errors.New("ai agent: la sesión no es de Néctar")
	}
	if !p.queue.EnqueueAgentCommand(worker.AgentCommand{
		Action:        "resume",
		Phone:         nectar.SessionKey(id),
		ReturnV1:      &nectar.V1Return{Option: option, Values: values},
		Source:        worker.SourceAIAgent,
		AIAgentTurns:  sess.GetContext(statemachine.CtxAIAgentTurns),
		AIAgentConvID: strconv.FormatInt(stayID, 10),
	}) {
		return errors.New("ai agent: la cola de comandos no aceptó la devolución")
	}
	return nil
}

// HumanOwns lee GET …/state: Néctar solo contesta 200 si la conversación es del bot. Solo un 404 es
// de una persona (ErrNotMine). Otro error (plazo, 5xx, puente apagado) no es una toma: se devuelve tal
// cual y el turno sigue (Enabled, cerrado a fallos, decide si el asistente habla); si de verdad la
// tomó una persona, el envío dará 404 y el asistente calla por ErrNotMine.
func (p *aiAgentPorts) HumanOwns(ctx context.Context, sess *session.Session) (bool, error) {
	_, err := p.nectar.NectarAssistantEnabled(ctx, sess.PhoneNumber)
	if errors.Is(err, nectar.ErrNotMine) {
		return true, aiagent.ErrNotMine
	}
	return false, err
}

// Enabled es `assistant_enabled` de la misma lectura (ausente = false). Un 404 es ErrNotMine.
func (p *aiAgentPorts) Enabled(ctx context.Context, sess *session.Session) (bool, error) {
	on, err := p.nectar.NectarAssistantEnabled(ctx, sess.PhoneNumber)
	if errors.Is(err, nectar.ErrNotMine) {
		return false, aiagent.ErrNotMine
	}
	return on, err
}

// orderCodePattern es la forma de un CUPS: 6 dígitos y, opcional, un sufijo con guion.
var orderCodePattern = regexp.MustCompile(`^\d{6}(-\d{1,3})?$`)

// aiAgentOrderPrompt: la segunda lectura solo transcribe; nunca deduce.
const aiAgentOrderPrompt = `Eres un lector de órdenes médicas colombianas.
Tu ÚNICA tarea: transcribir el CÓDIGO CUPS IMPRESO o escrito junto al procedimiento que se te indica.
- El CUPS tiene 6 dígitos (p. ej. 890274); a veces va con puntos (89.02.74) o con un sufijo con guion (891901-72).
- Copia SOLO lo que está en la orden. No lo deduzcas del nombre del procedimiento, no lo completes ni lo corrijas.
- Si el código no se lee con claridad, si no sabes cuál de los procedimientos es el indicado o si no tiene código, responde el código vacío.
Responde SOLO con JSON válido: {"cups": "<código tal como está en la orden>" o "" (vacío), "confianza": "alta|media|baja"}.`

// ReadOrderCode es la segunda lectura de UN código: las imágenes de la orden (OrderImages, como la
// lectura de VALIDATE_OCR) van al modelo de AI_AGENT_ORDER_MODEL con el nombre del procedimiento. Solo
// una respuesta de confianza alta con forma de CUPS es segura. Las imágenes van solo a ese proveedor y
// nunca al log.
func (p *aiAgentPorts) ReadOrderCode(ctx context.Context, orderURL, procedureName string) (aiagent.OrderReading, error) {
	if p.images == nil {
		return aiagent.OrderReading{}, errors.New("ai agent: sin lector de la orden")
	}
	uris, err := p.images.OrderImages(ctx, orderURL)
	if err != nil {
		return aiagent.OrderReading{}, fmt.Errorf("ai agent: orden: %w", err)
	}
	images := imagesFromDataURIs(uris)
	if len(images) == 0 {
		return aiagent.OrderReading{}, nil
	}
	// Desde aquí se llamó al modelo: todo camino devuelve el modelo y el uso para la bitácora.
	resp, err := p.model.Complete(ctx, llm.Request{
		Model:     p.orderModel,
		System:    aiAgentOrderPrompt,
		MaxTokens: aiAgentOrderMaxTokens,
		Effort:    p.effort,
		Messages: []llm.Message{{
			Role:   "user",
			Text:   "Transcribe el código CUPS del procedimiento: " + strings.TrimSpace(procedureName),
			Images: images,
		}},
	})
	used := aiagent.OrderReading{Model: p.orderModel, Usage: resp.Usage}
	if err != nil {
		return used, err
	}
	if resp.StopReason == llm.StopRefusal || resp.StopReason == llm.StopMaxTokens {
		// Rechazada o cortada: el texto no es una lectura completa (sin código, decide una persona).
		return used, nil
	}
	reading := parseOrderReading(resp.Text)
	reading.Model, reading.Usage = used.Model, used.Usage
	return reading, nil
}

// parseOrderReading lee {"cups","confianza"}: un código sin forma de CUPS es «sin código»; solo
// confianza alta es segura.
func parseOrderReading(raw string) aiagent.OrderReading {
	var out struct {
		Cups      string `json:"cups"`
		Confianza string `json:"confianza"`
	}
	start, end := strings.Index(raw, "{"), strings.LastIndex(raw, "}")
	if start < 0 || end < start || json.Unmarshal([]byte(raw[start:end+1]), &out) != nil {
		return aiagent.OrderReading{}
	}
	code := strings.NewReplacer(".", "", " ", "").Replace(strings.TrimSpace(out.Cups))
	if !orderCodePattern.MatchString(code) {
		return aiagent.OrderReading{}
	}
	return aiagent.OrderReading{Code: code, Confident: strings.EqualFold(strings.TrimSpace(out.Confianza), "alta")}
}

// imagesFromDataURIs pasa los data URIs de OrderImages a imágenes del modelo; los que no se leen se
// omiten.
func imagesFromDataURIs(uris []string) []llm.Image {
	var out []llm.Image
	for _, u := range uris {
		meta, data, ok := strings.Cut(strings.TrimPrefix(u, "data:"), ",")
		mediaType, isBase64 := strings.CutSuffix(meta, ";base64")
		if !ok || !isBase64 || !strings.HasPrefix(mediaType, "image/") {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(data)
		if err != nil {
			continue
		}
		out = append(out, llm.Image{MediaType: mediaType, Data: raw})
	}
	return out
}
