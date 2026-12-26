package nectar

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/neuro-bot/neuro-bot/internal/bird"
)

// ServiceKeyHeader es la cabecera con la que el bot presenta su clave de servicio. Cabecera
// propia y no Authorization: así lo define Néctar (bot.go, botServiceKeyHeader).
const ServiceKeyHeader = "X-Bot-Service-Key"

// Los errores que el bot tiene que DISTINGUIR (§3, §8.4, §8.5). Todo lo demás es fallo de
// transporte y se reporta tal cual.
var (
	// ErrNotMine es el 404 de cualquiera de las siete rutas: «esta conversación ya no está en
	// tus manos» (con un agente, cerrada, inexistente, o un adjunto aún no listo —
	// indistinguibles a propósito). NO SE REINTENTA: se suelta el caso.
	ErrNotMine = fmt.Errorf("nectar: la conversación ya no es del bot (404): %w", bird.ErrPermanentSend)
	// ErrWindowClosed es el 409 reason=window_closed del envío: la ventana de 24 h está
	// cerrada; texto/botones/lista no pueden salir, solo una plantilla. Reintentar NO.
	ErrWindowClosed = fmt.Errorf("nectar: ventana de 24 h cerrada; use una plantilla (409): %w", bird.ErrPermanentSend)
	// ErrIdempotencyReused es el 409 reason=idempotency_key_reused: defecto de acuñado en el
	// cliente, no se reintenta ni con otra clave hasta mirar qué pasó.
	// Es de configuración (bird.ErrProactiveConfig): con otro paciente fallaría igual.
	ErrIdempotencyReused = fmt.Errorf("nectar: idempotency_key reutilizada para otra clase de mensaje (409): %w", bird.ErrProactiveConfig)
	// ErrUnauthorized (401) y ErrNotConfiguredAPI son de CONFIGURACIÓN (bird.ErrProactiveConfig):
	// reintentar con las mismas credenciales falla igual, así que también son permanentes para el
	// reintento del envío.
	ErrUnauthorized     = fmt.Errorf("nectar: credenciales rechazadas (401): %w", bird.ErrProactiveConfig)
	ErrNotConfiguredAPI = fmt.Errorf("nectar: cliente sin URL base o sin credenciales: %w", bird.ErrProactiveConfig)
	// ErrEscalationDisabled es el 403 reason=escalation_disabled del escalado: la entidad tiene
	// apagada la escalación a humanos. Es una decisión de configuración de Néctar: reintentar
	// falla igual, y al paciente no se le puede prometer un asesor que no va a venir.
	ErrEscalationDisabled = fmt.Errorf("nectar: escalado apagado para la entidad (403): %w", bird.ErrPermanentSend)
	// ErrAssistantDisabled es el 409 reason=assistant_disabled de un texto con `author` (Plan 63): el
	// admin apagó el asistente virtual y el mensaje NO salió. Reintentar igual falla: quien envía lo
	// reenvía sin `author` y deja el asistente.
	ErrAssistantDisabled = fmt.Errorf("nectar: asistente virtual apagado para la entidad (409): %w", bird.ErrPermanentSend)
)

// Client habla con las siete rutas /api/bot/* de Néctar. Cada petición lleva las DOS
// credenciales: la clave de servicio (quién llama) y la firma X-Nectar-* con el secreto de
// ida (que la petición no se tocó ni se repite). Se firma AL ENVIAR (ventana de 5 min).
type Client struct {
	baseURL       string
	serviceKey    string
	requestSecret string
	http          *http.Client
	// uploadHTTP es el cliente de la subida de adjuntos (plazo propio, más largo); nil = el de siempre.
	uploadHTTP *http.Client
	now        func() time.Time
	// sleep es la espera entre reintentos de la apertura (503 con Retry-After). Inyectable para
	// que las pruebas no duerman; respeta el contexto.
	sleep func(ctx context.Context, d time.Duration) error
	// urgent cuenta los fallos de Néctar para el aviso urgente de Néctar (urgent.go); nil = sin aviso.
	urgent       UrgentReporter
	urgentLimits UrgentLimits
	// inDoubt guarda la idempotency_key de cada envío que quedó EN DUDA (ver send), por
	// conversación y contenido, hasta inDoubtKeyTTL.
	inDoubtMu sync.Mutex
	inDoubt   map[string]inDoubtKey
}

// inDoubtKey es la clave de un envío en duda, hasta cuándo se reutiliza y cuántos reintentos la llevan ya.
type inDoubtKey struct {
	key     string
	expires time.Time
	retries int
}

// MaxSendRetries es el tope de reintentos de un envío por conversación (los hace el worker, retrySend).
const MaxSendRetries = 2

// MaxSendRetryAfter es la mayor espera de un Retry-After que el worker respeta; si pide más, no reintenta.
const MaxSendRetryAfter = 60 * time.Second

// requestTimeout es lo que puede tardar una llamada a Néctar: el tope de cada intento de envío.
const requestTimeout = 15 * time.Second

// uploadTimeout es el tope de cada intento de subida de un adjunto (hasta 16 MiB): más largo que el
// de una llamada normal, que no cambia. Lo acota además el ctx de quien llama.
const uploadTimeout = 40 * time.Second

// MaxSendRetryLife es lo más que puede durar un envío con sus reintentos: las esperas al tope y un
// intento completo tras cada una, más el primero.
const MaxSendRetryLife = MaxSendRetries*MaxSendRetryAfter + (MaxSendRetries+1)*requestTimeout

// inDoubtKeyTTL es cuánto se reutiliza la clave de un envío en duda, contado desde el último intento
// fallido. Cubre la mayor espera del worker entre reintentos (MaxSendRetryAfter) con margen,
// y es corto para que un mensaje igual de un turno posterior salga como mensaje nuevo.
const inDoubtKeyTTL = 90 * time.Second

// NewClient arma el cliente de las rutas /api/bot/* de Néctar. baseURL es la raíz pública (se le
// quita la barra final), serviceKey la clave de servicio y requestSecret el secreto de ida.
func NewClient(baseURL, serviceKey, requestSecret string) *Client {
	return &Client{
		baseURL:       strings.TrimRight(baseURL, "/"),
		serviceKey:    serviceKey,
		requestSecret: requestSecret,
		http:          &http.Client{Timeout: requestTimeout, CheckRedirect: noRedirects},
		uploadHTTP:    &http.Client{Timeout: uploadTimeout, CheckRedirect: noRedirects},
		now:           time.Now,
		sleep:         sleepCtx,
	}
}

// noRedirects es el CheckRedirect del cliente: ninguna ruta del bot redirige en el contrato de
// Néctar, y seguir un 3xx reenviaría la clave de servicio y la firma al anfitrión de destino (Go
// solo quita Authorization y Cookie al cambiar de dominio, no las cabeceras propias). El 3xx se
// devuelve tal cual y quien llama lo trata como cualquier código fuera de contrato.
func noRedirects(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// sleepCtx espera d o hasta que el contexto se cancele, lo que ocurra primero.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Configured dice si hay con qué llamar. Un cliente vacío falla cerrado en cada llamada.
func (c *Client) Configured() bool {
	return c != nil && c.baseURL != "" && c.serviceKey != "" && c.requestSecret != ""
}

// BaseURL es la raíz pública de Néctar (para el recorte por anfitrión del descargador).
func (c *Client) BaseURL() string { return c.baseURL }

// --- Tipos de cable (§8.5, §8.6 y bot_reads.go de Néctar) ---

// State es la respuesta de GET …/state: el estado crudo de la conversación y su ventana de 24 h.
type State struct {
	State           string     `json:"state"`
	WindowOpen      bool       `json:"window_open"`
	WindowExpiresAt *time.Time `json:"window_expires_at"`
	// AssistantEnabled es el interruptor del asistente virtual por entidad (Plan 63). Ausente (Néctar
	// sin el Plan 63) = false: el asistente no habla.
	AssistantEnabled bool `json:"assistant_enabled"`
	// Contact es el bloque OPCIONAL del Plan 44 §1.2: nil cuando Néctar no lo manda (el
	// contacto no tiene ni teléfono ni BSUID). Ausente y vacío son datos distintos. No se
	// persiste en crudo: es PII del paciente.
	Contact *Contact `json:"contact,omitempty"`
}

// Contact es a quién le habla el bot en esa conversación. Identifier es el E.164 sin «+» (""
// si el número es oculto); BSUID y ProfileName pueden venir vacíos.
type Contact struct {
	Identifier  string `json:"identifier"`
	BSUID       string `json:"bsuid"`
	ProfileName string `json:"profile_name"`
}

// Availability es la respuesta de GET …/availability: si se puede escalar y, si no, por qué.
type Availability struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason"`
	// HasFreeCapacity es el campo opcional del Plan 63 («hay alguien libre ahora»): nil cuando
	// Néctar no lo manda (aún no desplegado).
	HasFreeCapacity *bool `json:"has_free_capacity,omitempty"`
}

// Resolved es la respuesta de POST …/resolve: la conversación y el canal elegido por Néctar.
type Resolved struct {
	ConversationID int64 `json:"conversation_id"`
	ChannelID      int64 `json:"channel_id"`
}

// ReplyButton es un botón de respuesta rápida: el id es lo que vuelve en interactive_reply_id.
type ReplyButton struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// ListRow es una fila de una lista interactiva.
type ListRow struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
}

// ListSection es una sección de una lista interactiva.
type ListSection struct {
	Title string    `json:"title"`
	Rows  []ListRow `json:"rows"`
}

// ListBody es el cuerpo de un envío de tipo list: el rótulo del botón y sus secciones.
type ListBody struct {
	Button   string        `json:"button"`
	Sections []ListSection `json:"sections"`
}

// TemplateBody es el cuerpo de un envío de tipo template: nombre e idioma de Meta y parámetros
// por nombre de marcador.
type TemplateBody struct {
	Name       string            `json:"name"`
	Language   string            `json:"language"`
	Parameters map[string]string `json:"parameters"`
}

// sendRequest es el cuerpo de POST …/messages. idempotency_key es OBLIGATORIA y UUID, y no
// se reutiliza entre clases de mensaje: se acuña una por envío.
type sendRequest struct {
	IdempotencyKey string         `json:"idempotency_key"`
	Type           string         `json:"type"`
	Text           string         `json:"text,omitempty"`
	Buttons        []ReplyButton  `json:"buttons,omitempty"`
	List           *ListBody      `json:"list,omitempty"`
	Template       *TemplateBody  `json:"template,omitempty"`
	Attachment     *attachmentRef `json:"attachment,omitempty"`
	// Author firma el texto del asistente virtual ("assistant", Plan 63); vacío no viaja.
	Author string `json:"author,omitempty"`
}

// Escalation es el sobre del escalado, entero y en un solo valor. Es un ALIAS de
// bird.Escalation y no un tipo propio: el diseño lo nombra `nectar.Escalation` (§1.2) pero el
// tipo tiene que declararse en internal/bird, que es donde vive la interfaz que lo transporta
// —este paquete importa a aquél, nunca al revés—. El alias deja que los dos nombres sean la
// MISMA cosa, en vez de dos estructuras que alguien tendría que mantener sincronizadas.
type Escalation = bird.Escalation

// reasonDetailShape es la guarda de forma de `reason_detail` (D6): minúsculas, guiones bajos y
// hasta 64 runas. La promesa del protocolo —«ningún motivo lleva texto del paciente ni del
// agente»— se sostiene con este `if` y no con una revisión manual de cada sitio que escribe un
// escalation_reason, porque el que rompe la promesa es el sitio nuevo que alguien añade sin leerla.
var reasonDetailShape = regexp.MustCompile(`^[a-z_]{1,64}$`)

// safeReasonDetail devuelve el detalle si CASA la guarda, y "" con un ERROR si no. "" no se
// emite (omitempty): ausente y vacío son dos datos distintos y el bot se comprometió a mandarlo
// ausente. El slog.Error sube a Telegram a propósito: un motivo con la forma equivocada es un
// defecto del bot, y el sitio donde se ve es el despliegue que lo estrena.
func safeReasonDetail(detail string) string {
	if detail == "" || reasonDetailShape.MatchString(detail) {
		return detail
	}
	slog.Error("nectar: reason_detail con forma inválida, NO se emite",
		"len", len([]rune(detail)), "forma", "^[a-z_]{1,64}$")
	return ""
}

type escalateRequest struct {
	// Protocol es la versión del protocolo EN EL CUERPO (§2.1 del acta: la firma cubre sello +
	// URL + cuerpo, y ninguna cabecera — un número que decide cómo se parsea un cuerpo no puede
	// viajar fuera de lo que la firma protege). Con la bandera en 0 vale 0 y NO viaja: el
	// cuerpo es entonces byte a byte el de siempre.
	Protocol        int    `json:"protocol,omitempty"`
	Reason          string `json:"reason"`
	Summary         string `json:"summary"`
	SuggestedTeamID *int64 `json:"suggested_team_id,omitempty"`
	// ReasonDetail es el motivo INTERNO (escalation_reason), opaco y NO enum: el desahogo del
	// vocabulario cerrado de `reason`. Néctar lo guarda, lo muestra y lo traza; NUNCA ramifica
	// por él y NUNCA lo mapea a la nota. Sale con la guarda de forma de safeReasonDetail.
	ReasonDetail string `json:"reason_detail,omitempty"`
	// Facts es el MISMO resumen, estructurado: lista ORDENADA de grupos, no un diccionario
	// (§2 del diseño; el dorado saca `Documento:` y `EPS:` dos veces y un mapa por clave se
	// comería una de cada par). Acompaña a `summary`, no lo sustituye. nil = no viaja.
	Facts json.RawMessage `json:"facts,omitempty"`
	// Input es el DESCRIPTOR DE ENTRADA de v1 (§3): qué le pinta Néctar al agente para que
	// devuelva la conversación —los botones, los campos y, si el paso lo repite, las piezas
	// entre las que reparte—. SUSTITUYE a `bot_return_menu`, cuyas tres formas deducía Néctar
	// en silencio; aquí la forma la dicta el bot. Opaco en el cable, como los hechos.
	Input json.RawMessage `json:"input,omitempty"`
	// BotReturnMenu es el menú de retornos, DATO OPACO para Néctar: lo sella y se lo pinta
	// al agente sin interpretarlo (§6.2 punto 1, enmienda 2026-08-24). Va con omitempty
	// porque un escalate SIN menú se comporta byte a byte como el de siempre. Si se manda,
	// tiene que ser JSON válido: uno malformado tumba la decodificación con 400.
	BotReturnMenu json.RawMessage `json:"bot_return_menu,omitempty"`
	// CandadoResolver le pide a Néctar que su servidor NO deje resolver el hilo a secas: el
	// agente se lleva una tarea (devolver la cita escrita) y resolverlo sin devolverla deja al
	// paciente esperando algo que nadie le va a mandar. El valor es el MOTIVO acordado
	// ("cita_pendiente"); lo lee su servidor, no una persona. Campo top-level y no una línea
	// del resumen porque su árbol NO parsea el resumen (§8, acordado 2026-09-06).
	//
	// Va con omitempty y es 100 % aditivo: sin candado el cuerpo es byte a byte el de hoy, y
	// una versión de Néctar que aún no lo conozca lo ignora.
	CandadoResolver string `json:"candado_resolver,omitempty"`
	// ResolveLock es el MISMO motivo bajo el nombre que adopta el protocolo v1 (protocolo de
	// escalado v1 de Néctar). Se emiten LAS DOS claves a propósito: si el
	// bot renombrara de golpe, la pérdida que el candado vino a tapar volvería viva hasta que
	// los dos lados desplegaran a la vez. Néctar lee `resolve_lock` cuando vienen las dos y
	// traza el alias; `candado_resolver` se retira cuando el bot deje de emitirlo —no hay fecha,
	// y el retiro es de UNA línea aquí—.
	//
	// Mismo omitempty y misma regla: sin candado no viaja NINGUNA de las dos.
	ResolveLock string `json:"resolve_lock,omitempty"`
	// Rechazo es el RECHAZO TIPADO (§2.5): los cinco datos de una re-escalada por un dato que
	// el agente escribió mal, hoy legibles solo dentro de la prosa de `Nota:`. Es la quinta
	// clave de v1 —la discrepancia de recuento que el propio esquema declara— y viaja SOLO en
	// esa re-escalada y SOLO con la bandera en 1: quien arma el sobre no lo rellena en ningún
	// otro camino, y con la bandera en 0 el cuerpo es byte a byte el de siempre.
	Rechazo *rechazo `json:"rechazo,omitempty"`
}

// rechazo es la forma DE CABLE del rechazo tipado. Las claves van en español, como el resto de
// lo que Néctar lee, y el tipo es propio de este paquete —no el de internal/bird— porque aquí
// es donde se aplican los topes del esquema, igual que safeReasonDetail.
type rechazo struct {
	Motivo  string `json:"motivo"`
	Intento int    `json:"intento,omitempty"`
	Eco     string `json:"eco,omitempty"`
	Campo   string `json:"campo,omitempty"`
	Pieza   string `json:"pieza,omitempty"`
}

// rejectionMaxRunes es el tope que `escalate.schema.json` le pone a `motivo` y a `eco`. Se
// aplica AQUÍ, en el emisor, por lo mismo que la guarda de reason_detail: es el único punto por
// el que pasan todos los caminos, y el que escribe el motivo número diecinueve no va a leer el
// acta. El eco llega ya recortado a 120 runas desde el worker, así que este tope solo muerde si
// alguien cambia aquel; el motivo puede acercarse más, porque ecoa lo que el agente escribió.
const rejectionMaxRunes = 512

// safeRejection traduce el rechazo del sobre a su forma de cable, con los topes aplicados.
//
// Devuelve nil cuando NO HAY MOTIVO: el esquema lo exige, y emitir un `rechazo` sin él tumbaría
// la decodificación del sobre ENTERO —el caso se quedaría sin llegar a nadie por un dato
// accesorio—. Sin él, lo que el agente lee sigue siendo la `Nota:` del resumen, que no ha
// cambiado ni un byte.
//
// ⚠️ NO TRAZA NADA, a diferencia de safeReasonDetail: lo que aquí se recortaría es justo lo que
// no puede entrar en un registro (§2.5).
func safeRejection(r *bird.Rejection) *rechazo {
	if r == nil || r.Detail == "" {
		return nil
	}
	out := &rechazo{
		Motivo: fitRejectionRunes(r.Detail),
		Eco:    fitRejectionRunes(r.Echo),
		Campo:  r.Field,
		Pieza:  r.Piece,
	}
	// `intento` tiene `minimum: 1` en el esquema, y el emisor lo respeta igual que los dos topes
	// de largo: un 0 —o un negativo— no es «no lo sé», es un valor que su decodificador rechaza,
	// y con él se caería el sobre ENTERO. Fuera de rango va AUSENTE, que sí es un dato legal (la
	// clave es opcional). El contador real empieza en 1, así que esto solo muerde si alguien
	// escribe la clave persistida a mano o desde una prueba.
	if r.Attempt >= 1 {
		out.Intento = r.Attempt
	}
	return out
}

func fitRejectionRunes(s string) string {
	r := []rune(s)
	if len(r) <= rejectionMaxRunes {
		return s
	}
	return string(r[:rejectionMaxRunes])
}

// EscalateResult es la respuesta de POST …/escalate.
type EscalateResult struct {
	State        string `json:"state"`
	Transitioned bool   `json:"transitioned"`
}

// --- Las siete rutas ---

// GetState llama a GET /api/bot/conversations/{id}/state.
func (c *Client) GetState(ctx context.Context, conversationID int64) (State, error) {
	var out State
	err := c.do(ctx, http.MethodGet, c.convPath(conversationID, "state"), nil, &out)
	return out, err
}

// GetAvailability llama a GET /api/bot/conversations/{id}/availability. «No se puede escalar» es
// una respuesta NORMAL (Available=false con su Reason), no un error (§6.2.3). Con teamID (> 0) va
// `?team_id=N` (Plan 64): Néctar contesta solo por ese equipo y, si no le vale, por canal, sin 400;
// las rutas de lectura del bot ignoran los parámetros que no conocen, así que antes del Plan 64 es
// la pregunta de siempre. La firma cubre la URL entera, consulta y nonce incluidos.
func (c *Client) GetAvailability(ctx context.Context, conversationID int64, teamID *int64) (Availability, error) {
	path := c.convPath(conversationID, "availability")
	if teamID != nil && *teamID > 0 {
		path += "?team_id=" + strconv.FormatInt(*teamID, 10)
	}
	var out Availability
	err := c.do(ctx, http.MethodGet, path, nil, &out)
	return out, err
}

// Resolve llama a POST /api/bot/conversations/resolve — de un teléfono a una conversación. Busca,
// no crea (§8.5, P12-15). channelID 0 = que Néctar elija el hilo por el que el paciente
// habla ahora; el canal elegido vuelve siempre en la respuesta.
func (c *Client) Resolve(ctx context.Context, phone string, channelID int64) (Resolved, error) {
	body := map[string]any{"phone": phone}
	if channelID != 0 {
		body["channel_id"] = channelID
	}
	var out Resolved
	err := c.do(ctx, http.MethodPost, "/api/bot/conversations/resolve", body, &out)
	return out, err
}

// SendText / SendButtons / SendList / SendTemplate: POST /api/bot/conversations/{id}/messages.
// Devuelven el id del mensaje en Néctar.
func (c *Client) SendText(ctx context.Context, conversationID int64, text string) (int64, error) {
	return c.SendTextAs(ctx, conversationID, text, "")
}

// SendTextAs es SendText con `author` (Plan 63: "assistant" para el asistente virtual). author vacío =
// el cuerpo de siempre, sin la clave. Un 409 assistant_disabled es ErrAssistantDisabled.
func (c *Client) SendTextAs(ctx context.Context, conversationID int64, text, author string) (int64, error) {
	return c.send(ctx, conversationID, sendRequest{Type: "text", Text: text, Author: author})
}

// SendButtons envía botones de respuesta rápida.
func (c *Client) SendButtons(ctx context.Context, conversationID int64, text string, buttons []ReplyButton) (int64, error) {
	return c.send(ctx, conversationID, sendRequest{Type: "buttons", Text: text, Buttons: buttons})
}

// SendList envía una lista interactiva.
func (c *Client) SendList(ctx context.Context, conversationID int64, text, button string, sections []ListSection) (int64, error) {
	return c.send(ctx, conversationID, sendRequest{Type: "list", Text: text, List: &ListBody{Button: button, Sections: sections}})
}

// SendTemplate envía una plantilla de Meta (la única clase de mensaje con la ventana cerrada).
func (c *Client) SendTemplate(ctx context.Context, conversationID int64, tmpl TemplateBody) (int64, error) {
	return c.send(ctx, conversationID, sendRequest{Type: "template", Template: &tmpl})
}

// send acuña una idempotency_key por mensaje, SALVO en el reintento de un envío en duda.
//
// Un fallo no permanente (timeout, corte, 502/504 de un proxy) puede haber llegado a Néctar, y el
// worker lo reintenta (retrySend) llamando de nuevo con el mismo contenido. Cada reintento viaja con
// la MISMA clave: Néctar la encuentra en la conversación y contesta con el mensaje original sin
// encolar otro (contrato: el índice único (conversation_id, idempotency_key) y «el reintento
// idempotente no escribe otro»). Con una clave nueva el paciente lo recibiría dos veces. El
// reintento no lleva la clave consigo —pasa por bird.Client, que no la conoce—, así que «el mismo
// envío» es la misma conversación con el mismo cuerpo dentro de inDoubtKeyTTL.
func (c *Client) send(ctx context.Context, conversationID int64, req sendRequest) (int64, error) {
	fingerprint := sendFingerprint(conversationID, req)
	key, retries := c.takeInDoubtKey(fingerprint)
	req.IdempotencyKey = key
	if retries >= MaxSendRetries {
		ctx = WithoutDownCount(ctx)
	}
	var out struct {
		ID int64 `json:"id"`
	}
	err := c.do(ctx, http.MethodPost, c.convPath(conversationID, "messages"), req, &out)
	c.rememberInDoubtKey(fingerprint, key, retries, err)
	return out.ID, err
}

// sendFingerprint identifica un envío por su conversación y su cuerpo sin la clave ("" si el cuerpo
// no se puede serializar: entonces tampoco sale y no hay nada que recordar).
func sendFingerprint(conversationID int64, req sendRequest) string {
	req.IdempotencyKey = ""
	body, err := json.Marshal(req)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(body)
	return strconv.FormatInt(conversationID, 10) + ":" + hex.EncodeToString(sum[:])
}

// takeInDoubtKey CONSUME la clave en duda vigente de ese envío y dice qué reintento es este, o acuña
// una nueva (retries=0). De paso descarta las vencidas: el mapa solo guarda fallos de los últimos
// inDoubtKeyTTL.
func (c *Client) takeInDoubtKey(fingerprint string) (key string, retries int) {
	c.inDoubtMu.Lock()
	defer c.inDoubtMu.Unlock()
	now := c.now()
	for fp, k := range c.inDoubt {
		if !now.Before(k.expires) {
			delete(c.inDoubt, fp)
		}
	}
	if k, ok := c.inDoubt[fingerprint]; ok && fingerprint != "" {
		delete(c.inDoubt, fingerprint)
		return k.key, k.retries + 1
	}
	return uuid.NewString(), 0
}

// rememberInDoubtKey guarda la clave de un envío que quedó en duda, para su siguiente reintento (lo
// que el worker reintenta: RetryableSend). Si salió, se rechazó o ya agotó MaxSendRetries no hay nada
// que guardar, así que un envío igual posterior sale como mensaje nuevo.
func (c *Client) rememberInDoubtKey(fingerprint, key string, retries int, err error) {
	if fingerprint == "" || retries >= MaxSendRetries || !RetryableSend(err) {
		return
	}
	c.inDoubtMu.Lock()
	defer c.inDoubtMu.Unlock()
	if c.inDoubt == nil {
		c.inDoubt = map[string]inDoubtKey{}
	}
	c.inDoubt[fingerprint] = inDoubtKey{key: key, expires: c.now().Add(inDoubtKeyTTL), retries: retries}
}

// RetryableSend dice si vale la pena reintentar un envío: un fallo de transporte, un 5xx o un 429. Lo
// demás (un 4xx o una respuesta 2xx ilegible) fallaría igual o ya salió.
func RetryableSend(err error) bool {
	var transport *transportError
	if errors.As(err, &transport) {
		return true
	}
	var status *statusError
	return errors.As(err, &status) && (status.status >= 500 || status.status == http.StatusTooManyRequests)
}

// RetryAfter es la espera que pidió el 429 de un envío con su cabecera Retry-After (0 si no pidió).
func RetryAfter(err error) time.Duration {
	var status *statusError
	if errors.As(err, &status) {
		return status.retryAfter
	}
	return 0
}

// Close llama a POST /api/bot/conversations/{id}/close — cierre por inactividad del bot.
func (c *Client) Close(ctx context.Context, conversationID int64) error {
	return c.do(ctx, http.MethodPost, c.convPath(conversationID, "close"), nil, nil)
}

// Escalate llama a POST /api/bot/conversations/{id}/escalate. reason es del vocabulario cerrado de
// Néctar (patient_asked_for_human, bot_cannot_answer, sensitive_topic; lo demás se colapsa
// a other); summary es lo que el agente ve al abrir el hilo — es el único sitio donde cabe,
// porque después del escalate la conversación ya no es del bot y todo da 404.
// esc.ResolveLock es el motivo del candado del botón «Resolver» ("" = sin candado, cuerpo
// idéntico al de siempre); viaja bajo las DOS claves del alias (ver escalateRequest).
//
// CON LA BANDERA EN 0 EL CUERPO ES BYTE A BYTE EL DE HOY: `protocol` vale 0 y no viaja, y
// quien arma el sobre (handlers/escalation.go) no rellena ni ReasonDetail ni Facts. La guarda
// de forma se aplica aquí igual, que es el único punto por el que pasan todos los emisores.
func (c *Client) Escalate(ctx context.Context, conversationID int64, esc Escalation,
	suggestedTeamID *int64,
) (EscalateResult, error) {
	var out EscalateResult
	err := c.doOnceMoreIfAsked(ctx, c.convPath(conversationID, "escalate"), escalateBody(esc, suggestedTeamID), &out)
	c.reportEscalation(ctx, err)
	return out, err
}

// doOnceMoreIfAsked es un POST que obedece el Retry-After corto de un 429 o un 503: espera lo pedido y repite
// UNA vez (Néctar lo rechazó sin procesarlo). Sin cabecera, o con una espera larga, el fallo sale tal cual.
func (c *Client) doOnceMoreIfAsked(ctx context.Context, path string, in, out any) error {
	resp, err := c.exchange(ctx, http.MethodPost, path, in)
	if err != nil {
		return err
	}
	if wait, retry := openRetryAfter(resp); retry {
		if err := c.sleep(ctx, wait); err != nil {
			return interpretReply(resp, http.MethodPost, path, out)
		}
		if resp, err = c.exchange(ctx, http.MethodPost, path, in); err != nil {
			return err
		}
	}
	return interpretReply(resp, http.MethodPost, path, out)
}

// EncodeEscalateBody serializa el cuerpo del escalado SIN mandarlo. Es exactamente lo que
// Escalate pone en el cable —la misma estructura, las mismas guardas, el mismo orden de
// claves—, y existe para los VOLCADOS de referencia que se le entregan a Néctar (§6.2 del
// diseño): un volcado escrito a mano sería un ejemplo, no una prueba de lo que viaja.
func EncodeEscalateBody(esc Escalation, suggestedTeamID *int64) ([]byte, error) {
	return json.Marshal(escalateBody(esc, suggestedTeamID))
}

// escalateBody arma el cuerpo. Lo comparten el envío real y el volcado a propósito: dos
// constructores separados se desincronizan, y el volcado dejaría de demostrar nada.
func escalateBody(esc Escalation, suggestedTeamID *int64) escalateRequest {
	return escalateRequest{
		Protocol:        esc.Protocol,
		Reason:          esc.Reason,
		Summary:         esc.Summary,
		SuggestedTeamID: suggestedTeamID,
		ReasonDetail:    safeReasonDetail(esc.ReasonDetail),
		Facts:           json.RawMessage(esc.Facts),
		Input:           json.RawMessage(esc.Input),
		BotReturnMenu:   json.RawMessage(esc.ReturnMenu),
		CandadoResolver: esc.ResolveLock,
		ResolveLock:     esc.ResolveLock,
		Rechazo:         safeRejection(esc.Rejection),
	}
}

// AttachmentURL es la URL absoluta de GET /api/bot/attachments/{id} ("" si el id no es utilizable).
func (c *Client) AttachmentURL(id string) string {
	path := attachmentPath(id)
	if path == "" {
		return ""
	}
	return c.baseURL + path
}

// --- transporte ---

func (c *Client) convPath(id int64, leaf string) string {
	return "/api/bot/conversations/" + strconv.FormatInt(id, 10) + "/" + leaf
}

// reply es la respuesta cruda de una llamada: el código, las cabeceras y hasta 1 MiB de cuerpo.
type reply struct {
	status int
	header http.Header
	body   []byte
}

// exchange arma, firma y ejecuta UNA petición y devuelve la respuesta sin interpretarla. Es el
// armado común de todas las rutas: la traducción de códigos a errores es de quien llama (do para
// las rutas de siempre, doOpen para la apertura, cuyo 404 y 503 significan otra cosa). Se firma
// en cada llamada, también en un reintento: la firma lleva sello de tiempo.
func (c *Client) exchange(ctx context.Context, method, path string, in any) (reply, error) {
	return c.exchangeWithHeaders(ctx, method, path, in, nil)
}

// exchangeWithHeaders es exchange con cabeceras extra (hoy solo el If-None-Match de la lectura
// condicional del horario). Van fuera de la firma, como todas las cabeceras.
func (c *Client) exchangeWithHeaders(ctx context.Context, method, path string, in any,
	headers map[string]string,
) (reply, error) {
	var body []byte
	contentType := ""
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return reply{}, fmt.Errorf("nectar: serializar %s: %w", path, err)
		}
		contentType = "application/json"
	}
	return c.exchangeRaw(ctx, method, path, body, contentType, headers)
}

// exchangeRaw es el armado de exchangeWithHeaders con el cuerpo YA serializado y su Content-Type
// (vacío = sin cuerpo): la firma cubre exactamente esos bytes, que es lo que exige el multipart de
// la subida de adjuntos (el límite de partes va dentro del cuerpo y del Content-Type).
func (c *Client) exchangeRaw(ctx context.Context, method, path string, body []byte, contentType string,
	headers map[string]string,
) (reply, error) {
	return c.exchangeVia(ctx, nil, method, path, body, contentType, headers)
}

// WithNonce añade `n=<uuid>` a una GET sin cuerpo que aún no lo trae. El sello de la firma tiene
// resolución de un segundo y la firma cubre sello + URL + cuerpo: dos GET iguales en el mismo segundo
// (p. ej. dos lecturas de availability seguidas al escalar) firmaban idéntico y Néctar rechazaba la
// segunda como repetición (401 replay, N15). El parámetro de un solo uso es la receta del contrato.
func WithNonce(method, path string, body []byte) string {
	if method != http.MethodGet || len(body) > 0 {
		return path
	}
	if u, err := url.Parse(path); err == nil && u.Query().Get("n") != "" {
		return path
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + "n=" + uuid.NewString()
}

// exchangeVia es exchangeRaw con el cliente HTTP a usar (la subida lleva el suyo, con otro plazo);
// hc nil = el de siempre.
func (c *Client) exchangeVia(ctx context.Context, hc *http.Client, method, path string, body []byte, contentType string,
	headers map[string]string,
) (reply, error) {
	if !c.Configured() {
		return reply{}, ErrNotConfiguredAPI
	}
	if hc == nil {
		hc = c.http
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+WithNonce(method, path, body), bytes.NewReader(body))
	if err != nil {
		return reply{}, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req.Header.Set(ServiceKeyHeader, c.serviceKey)
	// La firma NO cubre cabeceras (sello + URL completa + cuerpo).
	SignRequest(req, c.requestSecret, c.now(), body)

	started := time.Now()
	resp, err := hc.Do(req)
	if err != nil {
		if !abandonedByTurn(ctx) {
			c.reportDown(ctx, transportClass(err))
		}
		return reply{}, fmt.Errorf("nectar: %s %s: %w", method, path, &transportError{err: err})
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	// Se cuenta DESPUÉS de leer el cuerpo: el 502 meta_rejected se distingue por él.
	if resp.StatusCode >= 500 {
		c.reportDown(ctx, fmt.Sprintf("HTTP %d", resp.StatusCode))
	}
	slog.Debug("nectar: llamada", "method", method, "path", path, "status", resp.StatusCode,
		"ms", time.Since(started).Milliseconds())
	return reply{status: resp.StatusCode, header: resp.Header, body: raw}, nil
}

// transportError marca un fallo de la petición YA armada y lanzada (conexión cortada, timeout): a
// diferencia de un error previo al envío, Néctar pudo recibirla. Es transparente para errors.Is/As.
type transportError struct{ err error }

func (e *transportError) Error() string { return e.err.Error() }
func (e *transportError) Unwrap() error { return e.err }

// do ejecuta una petición de las rutas de siempre y traduce los códigos del contrato a errores.
// No reintenta NADA: el 404 significa «suelta el caso»; los 409 son instrucciones; y los
// fallos de transporte los decide quien llama.
func (c *Client) do(ctx context.Context, method, path string, in any, out any) error {
	resp, err := c.exchange(ctx, method, path, in)
	if err != nil {
		return err
	}
	return interpretReply(resp, method, path, out)
}

// interpretReply traduce el código de una respuesta a los errores del contrato y, si salió bien,
// lee el cuerpo en out.
func interpretReply(resp reply, method, path string, out any) error {
	raw := resp.body

	switch {
	case resp.status == http.StatusNotFound:
		return ErrNotMine
	case resp.status == http.StatusUnauthorized:
		return ErrUnauthorized
	case resp.status == http.StatusForbidden:
		if replyReason(raw) == "escalation_disabled" {
			return ErrEscalationDisabled
		}
		return newStatusError(resp,
			fmt.Sprintf("nectar: %s %s: status 403 %s", method, path, bodySnippet(raw)))
	case resp.status == http.StatusConflict:
		switch replyReason(raw) {
		case "window_closed":
			return ErrWindowClosed
		case "idempotency_key_reused":
			return ErrIdempotencyReused
		case "assistant_disabled":
			return ErrAssistantDisabled
		}
		// La subida de adjuntos manda el código de la clave reutilizada en `error`, sin reason.
		if errorCode(raw) == "idempotency_key_reused" {
			return ErrIdempotencyReused
		}
		return newStatusError(resp,
			fmt.Sprintf("nectar: %s %s: 409 %s", method, path, bodySnippet(raw)))
	case resp.status == http.StatusUnprocessableEntity && errorCode(raw) == "attachment_unavailable":
		return ErrAttachmentUnavailable
	case resp.status < 200 || resp.status > 299:
		return newStatusError(resp,
			fmt.Sprintf("nectar: %s %s: status %d %s", method, path, resp.status, bodySnippet(raw)))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("nectar: leer respuesta de %s: %w", path, err)
		}
	}
	return nil
}

// errorBodyMaxRunes acota el cuerpo que entra al texto de un error: el principio (código y motivo)
// basta para diagnosticar, y ese texto sale en el log de ERROR y en Telegram.
const errorBodyMaxRunes = 200

// bodySnippet es el cuerpo de una respuesta tal como entra al texto de un error (B-16): una página
// HTML de un proxy o un rechazo que repite lo enviado no llegan enteros.
func bodySnippet(raw []byte) string {
	return truncateForLog(strings.TrimSpace(string(raw)), errorBodyMaxRunes)
}

// replyReason saca el `reason` de un cuerpo de rechazo de Néctar ("" si no lo hay).
func replyReason(raw []byte) string {
	var e struct {
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(raw, &e)
	return e.Reason
}

// errorCode saca el `error` (código o frase) de un cuerpo de rechazo de Néctar ("" si no lo hay).
func errorCode(raw []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(raw, &e)
	return e.Error
}

// ConversationIDFromSessionKey recupera el id de conversación de una clave de sesión
// "nectar:<id>". ok=false si la clave no es de Néctar.
func ConversationIDFromSessionKey(key string) (int64, bool) {
	rest, ok := strings.CutPrefix(key, "nectar:")
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}
