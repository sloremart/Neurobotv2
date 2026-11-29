package bird

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// errNoBsuid: el contacto SÍ se resolvió pero no tiene identifier whatsapp_* — no hay ninguna vía
// de entrega para él. Es un fallo PERMANENTE de verdad (a diferencia de un 500 de Bird).
var errNoBsuid = errors.New("contact has no BSUID identifier")

// Entrega a contactos whatsappusername/BSUID (privacidad de número de WhatsApp).
//
// VALIDADO EN VIVO contra Bird real (2026-08-12, workspace prod, paciente liso***io24):
//   - Conversations API a la conversación del username: el POST devuelve 201 pero la entrega
//     asíncrona FALLA SIEMPRE ("incorrect phone number format" — el puente de Bird usa el
//     username como si fuera teléfono). El bot creía haber respondido y el paciente no veía nada.
//   - Channels API con alias documentado `whatsappbsuid`: 422 contact not found (no opera aquí).
//   - Channels API con la key CRUDA del identifier del contacto (`whatsapp_<portfolioId>`) y el
//     BSUID (CO.xxx) como valor, POR EL CANAL DONDE EL PACIENTE ESCRIBIÓ: 202 → **delivered**.
//     (Por el canal de pruebas: sending_failed 15003 — el BSUID es scoped al número.)
//   - Resolución username→BSUID: PATCH /contacts/identifiers/whatsappusername/{username} con
//     body {} devuelve el contacto EXISTENTE (200) con todos sus identifiers, incluido el BSUID.
//
// Flujo: resolver contacto por el identificador recibido → extraer su identifier whatsapp_* →
// enviar por Channels con esa key/value. Sin BSUID en el contacto, el caller cae a la vía por
// conversación (visible en Inbox, aunque hoy no entregue — mejor rastro que nada).

// bsuidIdentifier busca en el contacto resuelto el identifier BSUID (key con prefijo
// "whatsapp_<portfolioId>"). Devuelve key y value, o "" si el contacto no lo tiene.
type contactIdentifiersResp struct {
	ID                  string `json:"id"`
	FeaturedIdentifiers []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	} `json:"featuredIdentifiers"`
}

// resolveBsuid resuelve el identificador entrante (username o BSUID, tal como Bird lo entregó
// en el webhook bajo identifierKey=whatsappusername) al par (key, value) del BSUID del contacto.
// Usa PATCH upsert-por-identifier: si el contacto existe (siempre, acaba de escribir) devuelve
// su ficha completa sin modificar nada.
func (c *Client) resolveBsuid(ctx context.Context, identifier string) (key, value string, err error) {
	url := fmt.Sprintf("%s/workspaces/%s/contacts/identifiers/whatsappusername/%s",
		c.conversationsBase(), c.workspaceID, identifier)
	req, err := http.NewRequestWithContext(ctx, "PATCH", url, bytes.NewReader([]byte("{}")))
	if err != nil {
		return "", "", fmt.Errorf("resolve bsuid request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "AccessKey "+c.accessKeyID)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("resolve bsuid: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		// APIError (no un error plano) para que IsPermanentSendError distinga: un 404/422 significa
		// "este contacto no existe" (permanente), pero un 500/429/408 es Bird teniendo un mal
		// momento — y NO debe condenar al paciente. Ver bsuidReceiver.
		return "", "", &APIError{Status: resp.StatusCode, Body: warnBody(body)}
	}
	var contact contactIdentifiersResp
	if err := json.Unmarshal(body, &contact); err != nil {
		return "", "", fmt.Errorf("resolve bsuid: parse: %w", err)
	}
	for _, id := range contact.FeaturedIdentifiers {
		if strings.HasPrefix(id.Key, "whatsapp_") && id.Value != "" {
			// Alias identificador → BSUID: el webhook cachea su conversación bajo el BSUID.
			c.recordBsuidAlias(identifier, id.Value)
			return id.Key, id.Value, nil
		}
	}
	return "", "", fmt.Errorf("%w (contact %s)", errNoBsuid, contact.ID)
}

// bsuidReceiver resuelve el bloque `receiver` direccionado al BSUID del contacto, junto con la
// key usada (para logs). Compartido por el envío de mensajes de sesión y el de templates.
func (c *Client) bsuidReceiver(to string) (receiver map[string]interface{}, bsuidKey string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	key, val, err := c.resolveBsuid(ctx, to)
	if err != nil {
		// Visibilidad (H148): sin este WARN el diagnóstico de "por qué no salió" es a ciegas.
		slog.Warn("bsuid_resolve_failed", "phone", utils.MaskPhone(to), "error", err)
		// H149: la clasificación IMPORTA y no todo fallo es igual.
		//   - PERMANENTE (contacto inexistente 4xx, o existe pero sin identifier whatsapp_*): no hay
		//     ninguna vía de entrega. Se envuelve en ErrNonContactable para que la lista de espera lo
		//     marque 'unreachable' y no pague un envío condenado cada día.
		//   - TRANSITORIO (500 de Bird, 429, timeout de red): el contacto probablemente SÍ es
		//     alcanzable; solo falló la consulta. Devolverlo como permanente sacaba al paciente del
		//     pool de la lista de espera PARA SIEMPRE por un hipo de 30 segundos. Se devuelve un error
		//     sin clasificar → la entrada vuelve a 'waiting' y se reintenta mañana (el PATCH de
		//     resolución no es un envío: reintentarlo no cuesta mensajes).
		if IsPermanentSendError(err) || errors.Is(err, errNoBsuid) {
			return nil, "", fmt.Errorf("%w: %s (sin BSUID: %w)", ErrNonContactable, utils.MaskPhone(to), err)
		}
		return nil, "", fmt.Errorf("resolver BSUID de %s (transitorio): %w", utils.MaskPhone(to), err)
	}
	return map[string]interface{}{
		"contacts": []map[string]string{{
			"identifierKey":   key,
			"identifierValue": val,
		}},
	}, key, nil
}

// sendViaBsuid entrega un mensaje a un contacto username por la ÚNICA vía que llega de verdad
// (validada en vivo): Channels API direccionando al BSUID del contacto. No pasa por el gate
// E.164 de sendMessage (el BSUID no es un teléfono y este payload es correcto por diseño).
func (c *Client) sendViaBsuid(to string, body interface{}) (string, error) {
	receiver, bsuidKey, err := c.bsuidReceiver(to)
	if err != nil {
		return "", err
	}
	// H148: URL vía messagesURL() — BIRD_API_URL en prod trae la ruta COMPLETA del canal
	// (…/workspaces/{id}/channels/{id}); concatenarla a mano la DUPLICABA → 404 → ninguna
	// entrega BSUID funcionó en prod (16 'send message error' el 13-ago). messagesURL()
	// maneja ambos formatos (raíz y ruta completa).
	id, err := c.sendMessage(c.messagesURL(), map[string]interface{}{
		"receiver": receiver,
		"body":     body,
	}) // sin arg phone → sin gate E.164 (intencional)
	if err != nil {
		slog.Warn("bsuid_send_failed", "phone", utils.MaskPhone(to), "bsuid_key", bsuidKey, "error", err)
		return "", fmt.Errorf("send via bsuid: %w", err)
	}
	slog.Info("delivered_via_bsuid",
		"phone", utils.MaskPhone(to), "bsuid_key", bsuidKey, "bird_msg_id", id)
	return id, nil
}

// sendTemplateViaBsuid intenta entregar un TEMPLATE (notificación proactiva: oferta de cupo de
// lista de espera, recordatorio del día anterior…) a un contacto whatsappusername, direccionando
// al BSUID igual que los mensajes de sesión.
//
// H148: hasta ahora estos pacientes NO recibían NINGUNA notificación proactiva — el gate E.164
// cortaba el template (correctamente: el identificador crudo da 422 cobrado) y la entrada de
// lista de espera quedaba 'unreachable'. Con BSUID la entrega de mensajes de sesión ya está
// validada en vivo; esta vía aplica el mismo direccionamiento al endpoint de templates.
//
// SEGURO POR CONSTRUCCIÓN: si Meta/Bird no admite templates direccionados al BSUID, el POST
// falla ANTES de entregar (422, no aceptado = no cobrado) y el caller conserva el comportamiento
// actual: suprimir sin costo. El primer caso real lo confirma en los logs
// (`delivered_template_via_bsuid` vs `bsuid_send_failed`).
//
// OJO canal: el BSUID es scoped al número. Si BIRD_CHANNEL_ID_TEMPLATES apunta a un número
// DISTINTO al que recibió al paciente, el envío fallará y se caerá a la supresión (hoy ambos
// canales son el mismo).
func (c *Client) sendTemplateViaBsuid(to string, template map[string]interface{}) (string, error) {
	receiver, bsuidKey, err := c.bsuidReceiver(to)
	if err != nil {
		return "", err
	}
	id, err := c.sendMessage(c.templatesURL(), map[string]interface{}{
		"receiver": receiver,
		"template": template,
	}) // sin arg phone → sin gate E.164 (intencional)
	if err != nil {
		slog.Warn("bsuid_template_send_failed", "phone", utils.MaskPhone(to), "bsuid_key", bsuidKey, "error", err)
		return "", fmt.Errorf("send template via bsuid: %w", err)
	}
	slog.Info("delivered_template_via_bsuid",
		"phone", utils.MaskPhone(to), "bsuid_key", bsuidKey, "bird_msg_id", id)
	return id, nil
}
