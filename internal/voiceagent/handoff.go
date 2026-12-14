package voiceagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/bird"
	"github.com/neuro-bot/neuro-bot/internal/nectar"
	"github.com/neuro-bot/neuro-bot/internal/observability"
	"github.com/neuro-bot/neuro-bot/internal/repository/local"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// Paso a WhatsApp, lado de la llamada. Diseño: «Etapa 1 — paso a WhatsApp» de la spec del agente de voz.

const (
	maxHandoffSends = 2 // envíos por llamada: cada intento que llega a la plantilla se cobra
	handoffMemKey   = "voz_handoff"
	handoffWindow   = 24 * time.Hour // CloseUnanswered cierra lo enviado hace más de esto sin aceptar
	nectarKeyPrefix = "nectar:"
)

// Desenlaces de un envío (también lo que se recuerda de cada intento).
const (
	outcomeSent     = "sent"     // salió (o ya había conversación con el bot)
	outcomeAgent    = "agent"    // la persona ya conversa con un asesor
	outcomeDoubt    = "doubt"    // no se sabe si salió: no se reenvía
	outcomeRejected = "rejected" // ese número no puede recibirlo
	outcomeFallback = "fallback" // falla que no depende del número: teléfono alterno
)

// Valores cortos de voice_agent_calls.outcome (VARCHAR 40) y reason (VARCHAR 100).
var handoffRecordOutcome = map[string]string{
	outcomeSent: "whatsapp_enviado", outcomeAgent: "whatsapp_con_asesor", outcomeDoubt: "whatsapp_en_duda",
	outcomeRejected: "whatsapp_rechazado", outcomeFallback: "whatsapp_fallo",
}

// handoffReasons es la lista cerrada del motivo del esquema; cualquier otra cosa cuenta como «otro».
var handoffReasons = map[string]bool{"agendar": true, "resultados": true, "siau": true, "otro": true}

// TemplateSender es lo que el paso a WhatsApp necesita de bird.Client.
type TemplateSender interface {
	SendProactiveTemplate(ctx context.Context, phone string, t bird.TemplateConfig) (bird.ProactiveSend, error)
}

// HandoffStore guarda cada WhatsApp enviado (lo cumple *local.VoiceAgentRepo).
type HandoffStore interface {
	AddHandoff(ctx context.Context, h local.VoiceHandoff) error
	UnansweredHandoffs(ctx context.Context, before time.Time) ([]local.VoiceHandoff, error)
	MarkHandoffClosed(ctx context.Context, id int64, now time.Time) error
}

// Handoff es la acción pasar_a_whatsapp.
type Handoff struct {
	sender TemplateSender
	store  HandoffStore
	tmpl   bird.TemplateConfig
	o      Options
}

// NewHandoff arma la acción. Se registra con Service.Handle(ActionHandoff, h.Handle).
func NewHandoff(sender TemplateSender, store HandoffStore, tmpl bird.TemplateConfig, o Options) *Handoff {
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Handoff{sender: sender, store: store, tmpl: tmpl, o: o}
}

// handoffMemory es lo que la acción recuerda de la llamada. Vive en el contexto de la sesión (la retención de
// 24 h lo borra): el servicio solo recuerda la ÚLTIMA acción, y la IA puede volver a pedir ésta.
type handoffMemory struct {
	Attempts int           `json:"attempts"` // envíos que llegaron a la plantilla, sea cual sea su resultado
	Asked    bool          `json:"asked"`    // ya se pidió otro número
	Sends    []handoffSend `json:"sends"`
}

type handoffSend struct {
	Phone   string `json:"phone"`
	Outcome string `json:"outcome"`
}

func (m *handoffMemory) find(phone string) *handoffSend {
	for i := range m.Sends {
		if utils.SamePhone(m.Sends[i].Phone, phone) {
			return &m.Sends[i]
		}
	}
	return nil
}

// sent dice si algún envío de la llamada salió.
func (m *handoffMemory) sent() bool {
	for _, s := range m.Sends {
		if s.Outcome == outcomeSent {
			return true
		}
	}
	return false
}

func loadHandoffMemory(c *Call) handoffMemory {
	var m handoffMemory
	if raw := c.Session.Context[handoffMemKey]; raw != "" {
		_ = json.Unmarshal([]byte(raw), &m) // ilegible = sin memoria; solo lo escribe esta acción
	}
	return m
}

func saveHandoffMemory(c *Call, m handoffMemory) {
	raw, _ := json.Marshal(m)
	c.Session.Context[handoffMemKey] = string(raw)
}

// Handle envía la plantilla al celular que la persona confirmó y le dice lo que de verdad pasó.
func (h *Handoff) Handle(ctx context.Context, c *Call, args json.RawMessage) (Reply, error) {
	var in struct {
		Phone  string `json:"telefono"`
		Reason string `json:"motivo"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return Reply{}, fmt.Errorf("argumentos de %s ilegibles", ActionHandoff)
	}
	reason := in.Reason
	if !handoffReasons[reason] {
		reason = "otro"
	}

	raw := in.Phone
	if strings.TrimSpace(raw) == "" {
		raw = c.Start.CallerPhone
	}
	phone := MobilePhone(raw, h.o.Forwarded)
	if phone == "" {
		// Sin envío y sin gastar intento: se pide el número tal cual.
		if strings.TrimSpace(in.Phone) == "" {
			return Reply{Status: StatusRetry, Say: "No tengo el celular desde el que llamas. ¿A qué celular con WhatsApp te escribo?"}, nil
		}
		return Reply{Status: StatusRetry, Say: "Ese número no parece un celular de diez dígitos. ¿Me lo repites, por favor?"}, nil
	}

	if c.Session.Context == nil {
		c.Session.Context = map[string]string{}
	}
	mem := loadHandoffMemory(c)
	alreadySent := mem.sent()
	if !alreadySent { // lo ya enviado no se degrada con un intento posterior
		c.Record.Reason = reason
	}
	if prev := mem.find(phone); prev != nil { // el mismo número otra vez: se repite, sin enviar
		if prev.Outcome == outcomeRejected && alreadySent {
			return h.reply(outcomeSent), nil // ya salió a otro número: no se pide otro
		}
		return h.reply(prev.Outcome), nil
	}
	if mem.Attempts >= maxHandoffSends {
		return h.reply(outcomeFallback), nil
	}

	// La memoria se escribe ANTES de enviar y en duda: un pánico o un corte nunca reenvían.
	mem.Attempts++
	mem.Sends = append(mem.Sends, handoffSend{Phone: phone, Outcome: outcomeDoubt})
	saveHandoffMemory(c, mem)

	sent, err := h.sender.SendProactiveTemplate(ctx, phone, h.tmpl)
	outcome := h.classify(c, err)
	if outcome == outcomeRejected && (mem.Asked || mem.Attempts >= maxHandoffSends) {
		outcome = outcomeFallback // ya se pidió otro número, o no quedan envíos para uno nuevo
	}
	if outcome == outcomeRejected {
		mem.Asked = true
	}
	mem.Sends[len(mem.Sends)-1].Outcome = outcome
	saveHandoffMemory(c, mem)

	if !alreadySent {
		c.Record.Outcome = handoffRecordOutcome[outcome]
	}
	trace := observability.TraceSession(c.Session.ID)
	if outcome == outcomeSent {
		h.record(ctx, c, sent)
		observability.Emit(trace, "voz", "handoff_sent", observability.EmitOpts{Reason: reason})
	} else {
		observability.Emit(trace, "voz", "handoff_failed", observability.EmitOpts{Outcome: outcome, Reason: reason})
	}
	return h.reply(outcome), nil
}

// record guarda el envío para vigilarlo (CloseUnanswered). Solo con clave de Néctar: la de Bird es el teléfono.
// Un fallo se registra y no cambia lo que se le dice a la persona: el mensaje sí salió.
func (h *Handoff) record(ctx context.Context, c *Call, sent bird.ProactiveSend) {
	if !strings.HasPrefix(sent.Key, nectarKeyPrefix) {
		return
	}
	row := local.VoiceHandoff{CallID: c.Start.CallID, Key: sent.Key, SentAt: h.o.Now()}
	if err := h.store.AddHandoff(ctx, row); err != nil {
		slog.Error("voice agent: registrar el WhatsApp enviado", "session", c.Session.ID, "error", err)
	}
}

// classify traduce el error del envío a un desenlace. Se distingue con errors.Is/As, nunca por texto:
//   - nil → enviada;
//   - ErrConversationWithAgent → ya hay un asesor;
//   - nectar.NotSent (no se pudo conectar o resolver Néctar): nada salió y fallaría igual con otro número → alterno;
//   - ErrOpenInDoubt, y todo error que no se reconoce (plazo, corte de transporte, 5xx sin motivo, 503 agotado): la
//     plantilla pudo haber salido, así que no se dice que falló ni se reenvía;
//   - nectar.ErrTemplateNotMapped (falta en NECTAR_TEMPLATE_NAMES): nada salió → alterno, con un Error;
//   - configuración de la cuenta, kill switch, lista de salida, tope de envíos, puente apagado, límite de la línea:
//     no dependen del número, y pedir otro lo gastaría en vano → teléfono alterno (la configuración además deja un Error);
//   - SOLO el número es culpable si es ErrNonContactable (no E.164) o nectar.ErrRecipientRejected (phone_invalid) →
//     pedir otro; cualquier otro permanente (un 4xx de otra causa) no depende del número → alterno.
//
// Lo que cae en los dos casos genéricos (otro permanente y lo que no se reconoce) deja su causa en el log (logCause).
func (h *Handoff) classify(c *Call, err error) string {
	switch {
	case err == nil:
		return outcomeSent
	case errors.Is(err, bird.ErrConversationWithAgent):
		return outcomeAgent
	case errors.Is(err, nectar.ErrOpenInDoubt):
		return outcomeDoubt
	case errors.Is(err, nectar.ErrTemplateNotMapped):
		slog.Error("voice agent: la plantilla del paso a WhatsApp no tiene nombre de Meta", "session", c.Session.ID, "error", err)
		return outcomeFallback
	case bird.IsProactiveConfigError(err):
		slog.Error("voice agent: configuración de Néctar para el paso a WhatsApp", "session", c.Session.ID,
			"error_type", fmt.Sprintf("%T", err), "error", err)
		return outcomeFallback
	case errors.Is(err, bird.ErrWhatsAppNotificationsDisabled), errors.Is(err, bird.ErrOutboundNotWhitelisted),
		errors.Is(err, bird.ErrSendRateLimited), errors.Is(err, bird.ErrLineRateLimited),
		errors.Is(err, bird.ErrNectarBridgeOff):
		return outcomeFallback
	case errors.Is(err, bird.ErrNonContactable), errors.Is(err, nectar.ErrRecipientRejected):
		return outcomeRejected
	case errors.Is(err, bird.ErrPermanentSend), nectar.NotSent(err):
		logCause(c, "voice agent: el paso a WhatsApp no salió", err)
		return outcomeFallback
	default:
		logCause(c, "voice agent: no se sabe si salió el paso a WhatsApp", err)
		return outcomeDoubt
	}
}

// logCause registra un fallo del envío sin datos del paciente: siempre los tipos de la cadena; el texto, solo si toda
// ella son errores de errors y fmt, y con los números tapados. Cualquier otro tipo puede traer una URL
// (*url.Error) o el cuerpo de una respuesta (nectar.statusError, bird.APIError).
func logCause(c *Call, msg string, err error) {
	types, plain := errorTypes(err)
	attrs := []any{"session", c.Session.ID, "error_types", strings.Join(types, " > ")}
	if plain {
		attrs = append(attrs, "error", utils.MaskDigitRuns(err.Error()))
	}
	slog.Error(msg, attrs...)
}

// errorTypes da los tipos de err y de todo lo que envuelve; plain = solo los de errors.New y fmt.Errorf.
func errorTypes(err error) (types []string, plain bool) {
	name := fmt.Sprintf("%T", err)
	types, plain = []string{name}, name == "*errors.errorString" || name == "*fmt.wrapError" || name == "*fmt.wrapErrors"
	var wrapped []error
	switch e := err.(type) { //nolint:errorlint // recorre la cadena eslabón por eslabón
	case interface{ Unwrap() error }:
		wrapped = []error{e.Unwrap()}
	case interface{ Unwrap() []error }:
		wrapped = e.Unwrap()
	}
	for _, w := range wrapped {
		if w == nil {
			continue
		}
		t, p := errorTypes(w)
		types, plain = append(types, t...), plain && p
	}
	return types, plain
}

// reply es lo que se le dice a la persona por cada desenlace.
func (h *Handoff) reply(outcome string) Reply {
	switch outcome {
	case outcomeSent:
		return Reply{Status: StatusGoWhatsApp, Say: "Ya te escribí. Toca el botón para seguir."}
	case outcomeAgent:
		return Reply{Status: StatusOK, Say: "Ya tienes una conversación con un asesor en WhatsApp; escríbele por ahí."}
	case outcomeDoubt:
		say := "Debería llegarte en un momento; si no, escríbenos al WhatsApp"
		if h.o.WhatsAppNumber != "" {
			return Reply{Status: StatusOK, Say: say + " " + h.o.WhatsAppNumber + "."}
		}
		return Reply{Status: StatusOK, Say: "Debería llegarte en un momento; si no, vuelve a llamarnos."}
	case outcomeRejected:
		return Reply{Status: StatusRetry, Say: "No pude enviar el mensaje a ese número. ¿Me das otro celular que tenga WhatsApp?"}
	default:
		if h.o.FallbackPhone != "" {
			return Reply{Status: StatusOK, Say: "No pude enviarte el mensaje por WhatsApp. Puedes llamar al " + h.o.FallbackPhone + "."}
		}
		return Reply{Status: StatusOK, Say: "No pude enviarte el mensaje por WhatsApp. Intenta de nuevo más tarde."}
	}
}

// CloseUnanswered cierra en Néctar las conversaciones abiertas por una llamada hace más de 24 h a las que
// nadie contestó: el paso a WhatsApp no crea pending y, sin esto, quedarían abiertas. busy dice si la clave tiene
// sesión activa o un pending (entonces no se toca). Una fila que falla no detiene las demás; los errores se
// devuelven juntos, y la fila cuyo cierre falló no se marca (se reintenta en la próxima pasada).
func CloseUnanswered(ctx context.Context, store HandoffStore, closeConv func(key string) error,
	busy func(ctx context.Context, key string) (bool, error), now time.Time,
) error {
	rows, err := store.UnansweredHandoffs(ctx, now.Add(-handoffWindow))
	if err != nil {
		return fmt.Errorf("leer los WhatsApp de llamadas sin respuesta: %w", err)
	}
	var errs []error
	tried := map[string]bool{} // clave → ya se intentó cerrar en esta pasada
	closed := map[string]bool{}
	for _, row := range rows {
		if !tried[row.Key] {
			tried[row.Key] = true
			inUse, err := busy(ctx, row.Key)
			if err != nil {
				errs = append(errs, fmt.Errorf("consultar si %s está en uso: %w", row.Key, err))
				continue
			}
			if inUse {
				continue
			}
			if err := closeConv(row.Key); err != nil {
				errs = append(errs, fmt.Errorf("cerrar %s: %w", row.Key, err))
				continue
			}
			closed[row.Key] = true
		}
		if !closed[row.Key] { // la misma clave ya se intentó y no se cerró: queda para la próxima pasada
			continue
		}
		if err := store.MarkHandoffClosed(ctx, row.ID, now); err != nil {
			errs = append(errs, fmt.Errorf("marcar cerrado el WhatsApp %d: %w", row.ID, err))
		}
	}
	return errors.Join(errs...)
}
