package nectar

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/neuro-bot/neuro-bot/internal/bird"
)

// La apertura con plantilla: POST /api/bot/conversations/open (Plan 44 §1.1 de Néctar). Es la
// única ruta por la que el bot INICIA una conversación con un paciente que no ha escrito
// (recordatorios, lista de espera, avisos administrativos). Sus códigos no significan lo mismo
// que en las rutas de siempre —el 404 es «canal o BSUID ajeno», no «ya no es mía», y el 503 con
// Retry-After es «saturado, vuelve»—, por eso tiene su propia traducción (doOpen) sobre el mismo
// armado de la petición (exchange).

var (
	// ErrOpenInDoubt dice que no se sabe si la plantilla salió, o salió y Néctar no dejó el hilo
	// (409 attempt_in_doubt / attempt_sent_unrecorded, todo 502, el 504 y un fallo de transporte
	// con la conexión ya hecha; un fallo al conectar o de DNS no está en duda: nada salió).
	// NO SE REINTENTA, ni con la misma clave ni con otra: podría llegarle dos veces al paciente.
	ErrOpenInDoubt = fmt.Errorf("nectar: apertura en duda, la plantilla pudo haber salido: %w", bird.ErrPermanentSend)
	// ErrTemplateRejected dice que la plantilla no sirve tal como se pidió (400 template_parameters,
	// 409 template_not_offerable / template_other_account, 502 meta_rejected). Es configuración:
	// reintentar falla igual.
	ErrTemplateRejected = fmt.Errorf("nectar: plantilla rechazada en la apertura: %w", bird.ErrProactiveConfig)
	// ErrOpenNotFound es el 404 ciego de la apertura: el canal no es de la entidad de la clave o
	// el BSUID no tiene ficha. NO es ErrNotMine: aquí no hay ningún caso que soltar.
	ErrOpenNotFound = fmt.Errorf("nectar: canal o destinatario ajeno en la apertura (404): %w", bird.ErrProactiveConfig)
	// ErrOpenNotConfigured dice que el puente no tiene canal de apertura (NECTAR_CHANNEL_ID = 0). Nada sale.
	ErrOpenNotConfigured = fmt.Errorf("nectar: apertura sin canal configurado (NECTAR_CHANNEL_ID): %w", bird.ErrProactiveConfig)
	// ErrChannelUnusable es el 409 channel_inactive / channel_unsendable: el canal de apertura está
	// de baja o no puede enviar. Es de la cuenta, no del paciente: falla igual con cualquiera.
	ErrChannelUnusable = fmt.Errorf("nectar: canal de apertura inutilizable: %w", bird.ErrProactiveConfig)
	// ErrTemplateNotMapped dice que la plantilla no está en NECTAR_TEMPLATE_NAMES: no se llamó a Néctar, nada salió.
	// A propósito no envuelve bird.ErrProactiveConfig ni bird.ErrPermanentSend: cambiaría cómo reaccionan las tandas
	// de recordatorios. Quien lo necesite lo reconoce con errors.Is.
	ErrTemplateNotMapped = errors.New("nectar: plantilla sin nombre de Meta configurado")
	// ErrRecipientRejected es el 4xx con reason phone_invalid: Néctar rechaza ESE destinatario (no es un
	// número que pueda recibir WhatsApp). Sigue siendo permanente (envuelve bird.ErrPermanentSend), pero
	// quien necesita distinguir «el número no sirve» de cualquier otro 4xx lo reconoce con errors.Is.
	ErrRecipientRejected = fmt.Errorf("nectar: destinatario rechazado en la apertura: %w", bird.ErrPermanentSend)
)

// Los errores de CONFIGURACIÓN de la apertura (ErrUnauthorized, ErrIdempotencyReused,
// ErrNotConfiguredAPI, ErrTemplateRejected, ErrOpenNotFound, ErrOpenNotConfigured y
// ErrChannelUnusable) envuelven bird.ErrProactiveConfig —que a su vez envuelve ErrPermanentSend—:
// quien recorre una lista de pacientes los reconoce con bird.IsProactiveConfigError y se detiene.

// AlreadyOpenError es el 409 already_open (ConversationID, Mine). El tipo vive en el paquete bird
// —bird.Client.SendProactiveTemplate tiene que reconocerlo y ese paquete no importa a este—; aquí
// queda el alias para que la apertura lo nombre como siempre.
type AlreadyOpenError = bird.AlreadyOpenError

// OpenRecipient es el destinatario: EXACTAMENTE UNO de los dos (Néctar rechaza ninguno y ambos).
type OpenRecipient struct {
	Phone string `json:"phone,omitempty"`
	BSUID string `json:"bsuid,omitempty"`
}

// Opened es el 201 de la apertura.
type Opened struct {
	ConversationID int64 `json:"conversation_id"`
	ChannelID      int64 `json:"channel_id"`
	MessageID      int64 `json:"message_id"`
}

type openRequest struct {
	IdempotencyKey string        `json:"idempotency_key"`
	ChannelID      int64         `json:"channel_id"`
	Recipient      OpenRecipient `json:"recipient"`
	Template       TemplateBody  `json:"template"`
	// Name es opcional; Néctar solo lo escribe en un contacto sin nombre.
	Name string `json:"name,omitempty"`
}

const (
	openPath = "/api/bot/conversations/open"
	// openMaxRetries: como mucho 2 reintentos, y solo ante 503 o 429 con Retry-After.
	openMaxRetries = 2
	// openDefaultRetryAfter es la espera si la cabecera viene pero no se entiende.
	openDefaultRetryAfter = 2 * time.Second
	// openMaxRetryAfter es el tope de la espera: un Retry-After mayor (un proxy que pide 3600 s)
	// dormiría horas a los programadores, que envían en serie. Pasado el tope no se reintenta.
	openMaxRetryAfter = 10 * time.Second
)

// OpenConversation abre una conversación con una plantilla. La idempotency_key se acuña UNA vez
// por llamada y se reusa en sus reintentos: así un reintento tras un corte no manda dos plantillas
// (Néctar contesta already_open con mine=true).
func (c *Client) OpenConversation(ctx context.Context, channelID int64, to OpenRecipient, tmpl TemplateBody,
	name string,
) (Opened, error) {
	req := openRequest{
		IdempotencyKey: uuid.NewString(),
		ChannelID:      channelID,
		Recipient:      to,
		Template:       tmpl,
		Name:           name,
	}
	for attempt := 0; ; attempt++ {
		resp, err := c.exchange(ctx, http.MethodPost, openPath, req)
		var transport *transportError
		if errors.As(err, &transport) && !NotSent(err) {
			// La petición salió y no hubo respuesta: Néctar pudo abrir y mandar la plantilla. En
			// duda — no se reintenta aquí ni, con otra clave, en quien llama (costo primero).
			return Opened{}, fmt.Errorf("%w (%w)", ErrOpenInDoubt, err)
		}
		if err != nil {
			// Nada salió: antes de enviar (sin configurar, cuerpo inválido) o sin llegar a conectar
			// (dial, DNS). Transitorio: quien llama decide como ante cualquier caída pasajera.
			return Opened{}, err
		}
		wait, retry := openRetryAfter(resp)
		if retry && attempt < openMaxRetries {
			if err := c.sleep(ctx, wait); err != nil {
				return Opened{}, err
			}
			continue
		}
		return decodeOpen(resp, tmpl)
	}
}

// NotSent dice si un fallo de transporte ocurrió ANTES de que la petición llegara a Néctar: no se
// pudo conectar (dial: conexión rechazada, sin ruta) o no se resolvió el nombre (DNS). Un fallo con
// la conexión ya hecha (reset, EOF, timeout tras escribir) NO entra: ahí la plantilla pudo salir.
func NotSent(err error) bool {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return true
	}
	var dns *net.DNSError
	return errors.As(err, &dns)
}

// openRetryAfter dice si la respuesta es el 503 o el 429 reintentable y cuánto esperar. El 503 SIN
// Retry-After es «Néctar arrancó sin cliente de Meta»: reintentar falla igual. El 429 (un límite de
// peticiones de Néctar o de un proxy delante) rechaza antes de procesar: nada salió, y el reintento
// lleva la misma clave igualmente. Sin Retry-After o con uno mayor que openMaxRetryAfter no se
// reintenta aquí: se devuelve el código.
func openRetryAfter(resp reply) (time.Duration, bool) {
	if resp.status != http.StatusServiceUnavailable && resp.status != http.StatusTooManyRequests {
		return 0, false
	}
	h := strings.TrimSpace(resp.header.Get("Retry-After"))
	if h == "" {
		return 0, false
	}
	secs, err := strconv.Atoi(h)
	if err != nil || secs < 0 {
		return openDefaultRetryAfter, true
	}
	if secs > int(openMaxRetryAfter/time.Second) {
		return 0, false
	}
	return time.Duration(secs) * time.Second, true
}

// decodeOpen traduce la respuesta final de la apertura. El cuerpo de un rechazo no se copia al
// error: solo el código y el reason (nunca el teléfono).
func decodeOpen(resp reply, tmpl TemplateBody) (Opened, error) {
	reason := replyReason(resp.body)
	switch resp.status {
	case http.StatusCreated, http.StatusOK:
		var out Opened
		if err := json.Unmarshal(resp.body, &out); err != nil {
			return Opened{}, fmt.Errorf("nectar: leer respuesta de %s: %w", openPath, err)
		}
		return out, nil
	case http.StatusNotFound:
		return Opened{}, ErrOpenNotFound
	case http.StatusUnauthorized:
		return Opened{}, ErrUnauthorized
	case http.StatusConflict:
		switch reason {
		case "already_open":
			var e struct {
				ConversationID int64 `json:"conversation_id"`
				Mine           bool  `json:"mine"`
			}
			_ = json.Unmarshal(resp.body, &e)
			return Opened{}, &AlreadyOpenError{ConversationID: e.ConversationID, Mine: e.Mine}
		case "attempt_in_doubt", "attempt_sent_unrecorded":
			return Opened{}, fmt.Errorf("%w (409 %s)", ErrOpenInDoubt, reason)
		case "idempotency_key_reused":
			return Opened{}, ErrIdempotencyReused
		case "template_not_offerable", "template_other_account":
			return Opened{}, fmt.Errorf("%w (409 %s)", ErrTemplateRejected, reason)
		case "channel_inactive", "channel_unsendable":
			return Opened{}, fmt.Errorf("%w (409 %s)", ErrChannelUnusable, reason)
		}
	case http.StatusBadRequest:
		if reason == "template_parameters" {
			return Opened{}, classifyTemplateParameters(resp.body, tmpl)
		}
	case http.StatusBadGateway:
		if reason == "meta_rejected" {
			return Opened{}, fmt.Errorf("%w (502 %s)", ErrTemplateRejected, reason)
		}
		// Todo 502 es «en duda», con cualquier motivo o sin cuerpo (un 502 de un proxy delante de
		// Néctar incluido): la plantilla pudo llegar a Meta, y un reintento de quien llama acuñaría
		// otra clave y Néctar mandaría una SEGUNDA plantilla.
		return Opened{}, fmt.Errorf("%w (502 %q)", ErrOpenInDoubt, reason)
	case http.StatusGatewayTimeout:
		// El 504 de un proxy delante de Néctar: la petición pudo llegar y la plantilla salir.
		return Opened{}, fmt.Errorf("%w (504)", ErrOpenInDoubt)
	}
	// phone_invalid: Néctar rechaza ESE destinatario (permanente, y distinguible de cualquier otro 4xx).
	if resp.status >= 400 && resp.status < 500 && reason == "phone_invalid" {
		return Opened{}, fmt.Errorf("nectar: POST %s: status %d reason %q: %w", openPath, resp.status, reason, ErrRecipientRejected)
	}
	// 4xx con otro motivo es un defecto del cuerpo o del destinatario: permanente. 5xx sin motivo conocido (503 agotado incluido) se deja transitorio.
	// El 429 tampoco es permanente: es «ahora no» (la lista de espera la reintenta en su próximo chequeo).
	if resp.status >= 400 && resp.status < 500 && resp.status != http.StatusTooManyRequests {
		return Opened{}, fmt.Errorf("nectar: POST %s: status %d reason %q: %w", openPath, resp.status, reason, bird.ErrPermanentSend)
	}
	if resp.status == http.StatusTooManyRequests {
		return Opened{}, fmt.Errorf("nectar: POST %s: status %d reason %q: %w", openPath, resp.status, reason, bird.ErrLineRateLimited)
	}
	return Opened{}, fmt.Errorf("nectar: POST %s: status %d reason %q", openPath, resp.status, reason)
}
