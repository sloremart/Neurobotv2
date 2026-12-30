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
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/utils"
)

// ErrConversationNotActive is returned when the Conversations API rejects a
// request because the conversation is closed/inactive (HTTP 422).
var ErrConversationNotActive = errors.New("conversation not active")

// ErrEmptyConversationID indica que la escalación no tiene conversación de Bird a la que asignar. El
// mensaje NO cambia (logs y chat_events lo buscan por ese texto); el centinela permite que el
// handler corte los reintentos (repetir no resuelve una conversación que no existe).
var ErrEmptyConversationID = errors.New("empty conversation ID")

// ErrNonContactable señala que el identificador del contacto no es un teléfono E.164, así que la
// Channels API lo rechazará SIEMPRE (422 invalid identifierValue). El gate corta antes de la
// llamada HTTP: cada intento contra Bird se cobra, falle o no.
var ErrNonContactable = errors.New("non-contactable identifier (not E.164)")

// ErrPermanentSend marca un envío rechazado de forma definitiva por un destino alterno (p. ej. Néctar):
// reintentarlo no sirve. IsPermanentSendError lo reconoce aunque venga envuelto.
var ErrPermanentSend = errors.New("envío rechazado de forma permanente")

// ErrLineRateLimited marca un envío que la línea rechazó con 429 (límite de peticiones, p. ej. un
// proxy delante de Néctar) tras agotar los reintentos. Es transitorio y cuenta como falla de la
// línea; el aviso urgente lo nombra aparte para que no se confunda con Néctar caído.
var ErrLineRateLimited = errors.New("límite de peticiones de la línea (HTTP 429)")

// APIError preserva el status HTTP de un error de la API de Bird, para que los callers puedan
// distinguir fallos permanentes (4xx: reintentar es pagar otro envío condenado) de transitorios.
type APIError struct {
	Status int
	Body   string // ya enmascarado (warnBody): este error acaba en los logs
}

func (e *APIError) Error() string {
	return fmt.Sprintf("bird api error: status %d, body: %s", e.Status, e.Body)
}

// ownMsgTTL: cuánto se recuerda el ID de un mensaje enviado por el propio cliente. Los eventos de
// estado de un mensaje llegan en segundos-minutos; 2h cubre reintentos de webhook con holgura.
const ownMsgTTL = 2 * time.Hour

// rememberOwnMessage registra el ID de un mensaje que ESTE cliente envió. El webhook outbound
// recibe tanto los mensajes del bot como los de agentes humanos del Inbox: un evento cuyo ID no
// está aquí lo escribió un humano (base de la pausa automática por intervención de agente).
func (c *Client) rememberOwnMessage(id string) {
	if id == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ownMsgs == nil {
		c.ownMsgs = make(map[string]time.Time)
	}
	c.ownMsgs[id] = time.Now()
	if len(c.ownMsgs) > 4096 { // barrido perezoso: solo cuando crece de más
		cutoff := time.Now().Add(-ownMsgTTL)
		for k, ts := range c.ownMsgs {
			if ts.Before(cutoff) {
				delete(c.ownMsgs, k)
			}
		}
	}
}

// IsOwnMessage reporta si el ID corresponde a un mensaje enviado por este cliente (ventana ownMsgTTL).
func (c *Client) IsOwnMessage(id string) bool {
	if id == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ts, ok := c.ownMsgs[id]
	return ok && time.Since(ts) < ownMsgTTL
}

// IsPermanentSendError reporta si un error de envío es definitivo: reintentarlo con el mismo
// payload/destinatario va a fallar igual (y Bird cobra el intento). 408/429 son transitorios.
func IsPermanentSendError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrNonContactable) || errors.Is(err, ErrPermanentSend) {
		return true
	}
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Status >= 400 && ae.Status < 500 &&
			ae.Status != http.StatusRequestTimeout && ae.Status != http.StatusTooManyRequests
	}
	return false
}

// Límites duros de WhatsApp para listas interactivas (error 131009 si se exceden). WhatsApp mide la
// longitud en UNIDADES UTF-16 (como la Graph API de Facebook), no en runas: un emoji fuera del BMP
// (💉 = 2 unidades) cuenta doble. Truncamos por eso para nunca romper el envío, aunque el título venga
// de datos dinámicos (nombres de EPS, catálogo de documentos, etc.).
const (
	waRowTitleMax    = 24
	waSectionTitle   = 24
	waRowDescMax     = 72
	waButtonLabelMax = 20
)

// truncateWhatsApp corta s a `max` UNIDADES UTF-16 sin partir un par sustituto (emoji). Igual conteo
// que WhatsApp, así que un valor válido aquí nunca dispara 131009.
func truncateWhatsApp(s string, limit int) string {
	units := utf16.Encode([]rune(s))
	if len(units) <= limit {
		return s
	}
	cut := limit
	// No cortar entre el high y low surrogate de un emoji.
	if cut > 0 && units[cut-1] >= 0xD800 && units[cut-1] <= 0xDBFF {
		cut--
	}
	return strings.TrimSpace(string(utf16.Decode(units[:cut])))
}

// Sondeo de caché de conversation_id en la escalación (ver EscalateToAgent). La caché la puebla el
// webhook outbound de Bird del mensaje que la escalación acaba de enviar; tarda unos segundos. Se
// sondea hasta convCachePollTries veces cada convCachePollInterval antes de recurrir al lookup global.
// Son var (no const) para que los tests bajen el intervalo y no esperen segundos reales.
var (
	convCachePollTries    = 6
	convCachePollInterval = 1 * time.Second
	// Intentos del GET del mensaje enviado (FetchMessageConversationID). Bird asocia la conversación
	// de forma asíncrona; la ventana original de 4 intentos (~3s) quedaba corta en los casos
	// residuales de "empty conversation ID" (auditoría 2026-07-23).
	fetchMsgConvTries = 8
)

// ErrWhatsAppNotificationsDisabled / ErrIVRNotificationsDisabled se devuelven cuando el canal
// está apagado por config (WHATSAPP_NOTIFICATIONS_ENABLED / IVR_NOTIFICATIONS_ENABLED = false).
// Los callers ya tratan el error saltando el envío, así no se registra pending ni se coloca llamada.
var (
	ErrWhatsAppNotificationsDisabled = errors.New("whatsapp notifications disabled")
	ErrIVRNotificationsDisabled      = errors.New("ivr notifications disabled")
)

type Client struct {
	// nectar, si está puesto, desvía a Néctar las conversaciones nectar:* (nectar_bridge.go).
	nectar      NectarBridge
	httpClient  *http.Client
	apiURL      string
	apiKeyWA    string
	accessKeyID string
	workspaceID string
	channelID   string
	// Templates
	channelIDTemplates string
	// Webhook
	WebhookSecret         string
	WebhookSecretOutbound string // Separate key for outbound webhook (Bird issues unique keys per subscription)
	// Conversations API base URL (different from Channels API)
	conversationsAPIURL string
	// Voice
	voiceChannelID  string
	voiceNumber     string
	voiceAPIKey     string
	voiceFlowID     string // Bird Flow ID for IVR (has webhook step for DTMF result)
	voiceWebhookURL string // notification URL for voice events (e.g. https://server/webhooks/voice)
	// All configured team IDs for agent availability checks.
	teamIDs []string
	// Kill switches de notificaciones (en negativo: zero-value = habilitado, no rompe el cliente de test).
	notifWADisabled bool // true → SendTemplate no envía (WhatsApp)
	// outboundAllowed filtra los envíos proactivos por teléfono (lista de salida de pruebas); nil = todo sale.
	outboundAllowed  func(phone string) bool
	notifIVRDisabled bool // true → PlaceCall no llama (IVR)
	// ConversationID cache: phone → conversationID (from conversation.created webhook).
	// Self-replacing: new conversation.created overwrites the old entry automatically.
	mu          sync.RWMutex
	convCache   map[string]string
	convCacheTS map[string]time.Time
	// convMiss: teléfonos para los que el lookup por lista NO encontró conversación, con el momento
	// del fallo. Evita repetir el barrido de hasta 10 páginas (500 conversaciones) en cada envío al
	// mismo número. Solo lo consultan las vías de ENVÍO; la escalación sigue consultando siempre.
	convMiss map[string]time.Time
	// bsuidAlias: identificador recibido de un contacto con nombre de usuario → valor de su BSUID
	// (`CO.1…`). Lo llena resolveBsuid. El webhook cachea la conversación bajo el BSUID (el
	// identificador del participante), así que el username la encuentra por este alias.
	bsuidAlias map[string]string

	// Tope de envíos salientes por teléfono sin inbound del paciente (send_rate_limit.go).
	sendRate      map[string]*sendRateEntry
	sendRateLimit int // 0 = desactivado
	// ownMsgs: IDs de mensajes enviados por ESTE cliente (TTL ownMsgTTL) — distingue en el
	// webhook outbound los mensajes del bot de los de agentes humanos del Inbox.
	ownMsgs map[string]time.Time
}

func NewClient(cfg *config.Config) *Client {
	transport := &http.Transport{
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 20,
		IdleConnTimeout:     90 * time.Second,
	}
	return &Client{
		httpClient:            &http.Client{Timeout: 30 * time.Second, Transport: transport},
		apiURL:                cfg.BirdAPIURL,
		apiKeyWA:              cfg.BirdAPIKeyWA,
		accessKeyID:           cfg.BirdAccessKeyID,
		workspaceID:           cfg.BirdWorkspaceID,
		channelID:             cfg.BirdChannelID,
		channelIDTemplates:    cfg.BirdChannelIDTemplates,
		WebhookSecret:         cfg.BirdWebhookSecret,
		WebhookSecretOutbound: cfg.ResolveOutboundWebhookSecret(),
		voiceChannelID:        cfg.BirdVoiceChannelID,
		voiceNumber:           cfg.BirdVoiceNumber,
		voiceAPIKey:           cfg.BirdAPIKeyVoice,
		voiceFlowID:           cfg.BirdVoiceFlowID,
		voiceWebhookURL:       voiceNotificationURL(cfg),
		teamIDs:               collectTeamIDs(cfg),
		notifWADisabled:       !cfg.WhatsAppNotificationsEnabled,
		notifIVRDisabled:      !cfg.IVRNotificationsEnabled,
		convCache:             make(map[string]string),
		convCacheTS:           make(map[string]time.Time),
		sendRate:              make(map[string]*sendRateEntry),
		sendRateLimit:         cfg.SendRateLimitPerHour,
	}
}

// NewClientForTest creates a Client pointing at a custom base URL (for httptest).
func NewClientForTest(baseURL string) *Client {
	return &Client{
		httpClient:          &http.Client{Timeout: 5 * time.Second},
		apiURL:              baseURL,
		conversationsAPIURL: baseURL,
		workspaceID:         "ws-test",
		channelID:           "ch-test",
		convCache:           make(map[string]string),
		convCacheTS:         make(map[string]time.Time),
	}
}

// NewVoiceClientForTest es NewClientForTest con canal de voz configurado, para probar PlaceCall
// contra un httptest.Server.
func NewVoiceClientForTest(baseURL string) *Client {
	c := NewClientForTest(baseURL)
	c.voiceChannelID = "vc-test"
	return c
}

// collectTeamIDs extracts non-empty team IDs from config for agent availability filtering.
func collectTeamIDs(cfg *config.Config) []string {
	var ids []string
	for _, id := range []string{cfg.BirdTeamGrupoA, cfg.BirdTeamGrupoB, cfg.BirdTeamFallback} {
		if id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// maxConvCacheEntries is a safety cap to prevent unbounded memory growth.
// Under normal load the 4h TTL eviction keeps the cache well below this.
const maxConvCacheEntries = 50000

// CacheConversationID stores the conversationID for a phone (from conversation.created webhook).
// Self-replacing: a new conversation.created webhook overwrites the previous entry.
// If the cache exceeds maxConvCacheEntries, the oldest entry is evicted.
func (c *Client) CacheConversationID(phone, conversationID string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// #23 (auditoría): init perezoso para no panicar si el Client se creó por struct literal (tests)
	// sin pasar por el constructor.
	if c.convCache == nil {
		c.convCache = make(map[string]string)
		c.convCacheTS = make(map[string]time.Time)
	}

	// Conocemos la conversación → el fallo recordado deja de valer al instante. Esto es lo que impide
	// que el recuerdo deje ciego al bot: el webhook de Bird que crea/actualiza la conversación pasa
	// por aquí, así que el siguiente envío ya la usa.
	delete(c.convMiss, phone)

	// Evict oldest entry if at capacity (skip if overwriting existing key)
	if _, exists := c.convCache[phone]; !exists && len(c.convCache) >= maxConvCacheEntries {
		var oldestPhone string
		var oldestTS time.Time
		for p, ts := range c.convCacheTS {
			if oldestTS.IsZero() || ts.Before(oldestTS) {
				oldestPhone = p
				oldestTS = ts
			}
		}
		if oldestPhone != "" {
			delete(c.convCache, oldestPhone)
			delete(c.convCacheTS, oldestPhone)
		}
	}

	c.convCache[phone] = conversationID
	c.convCacheTS[phone] = time.Now()
}

// StartCacheCleanup periodically evicts stale entries from convCache.
func (c *Client) StartCacheCleanup(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.evictStaleCache(4 * time.Hour)
			c.evictStaleSendRate()
		}
	}
}

func (c *Client) evictStaleCache(ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cutoff := time.Now().Add(-ttl)
	for phone, ts := range c.convCacheTS {
		if ts.Before(cutoff) {
			delete(c.convCache, phone)
			delete(c.convCacheTS, phone)
		}
	}
}

// GetCachedConversationID returns the cached conversationID for a phone, or "" if not found.
// Contacto con nombre de usuario (no E.164, no Néctar): si no hay entrada propia, mira la de su
// BSUID (el webhook cachea bajo el identificador del participante, que para ellos es el BSUID).
func (c *Client) GetCachedConversationID(phone string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if id := c.convCache[phone]; id != "" {
		return id
	}
	if !isUsernameIdentifier(phone) {
		return ""
	}
	if alias := c.bsuidAlias[phone]; alias != "" {
		return c.convCache[alias]
	}
	return ""
}

// isUsernameIdentifier: identificador de Bird que no es un teléfono E.164 ni una clave de Néctar
// (contacto con nombre de usuario o su BSUID).
func isUsernameIdentifier(phone string) bool {
	return phone != "" && !utils.IsE164(phone) && !strings.HasPrefix(phone, nectarPhonePrefix)
}

// recordBsuidAlias guarda el BSUID resuelto de un identificador de nombre de usuario.
func (c *Client) recordBsuidAlias(identifier, bsuid string) {
	if identifier == bsuid {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bsuidAlias == nil {
		c.bsuidAlias = make(map[string]string)
	}
	c.bsuidAlias[identifier] = bsuid
}

// cachedBsuid devuelve el BSUID ya resuelto de un identificador ("" si no se conoce).
func (c *Client) cachedBsuid(identifier string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.bsuidAlias[identifier]
}

// InvalidateCachedConversationID removes the cached conversationID for a phone.
// Called when a conversation is closed or deleted via Bird webhook.
func (c *Client) InvalidateCachedConversationID(phone string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.convCache, phone)
	delete(c.convCacheTS, phone)
	// El webhook de cierre llega con el BSUID: la entrada que la creación dejó bajo el nombre de
	// usuario apunta a la misma conversación y también deja de valer.
	if isUsernameIdentifier(phone) {
		for username, bsuid := range c.bsuidAlias {
			if bsuid == phone {
				delete(c.convCache, username)
				delete(c.convCacheTS, username)
			}
		}
	}
}

// conversationsBase returns the base URL for the Conversations/Collaborations API.
// This is different from apiURL which points to the Channels API.
func (c *Client) conversationsBase() string {
	if c.conversationsAPIURL != "" {
		return c.conversationsAPIURL
	}
	return "https://api.bird.com"
}

// MarkConversationEscalated updates the conversation name/description in Bird Inbox
// to signal escalation to agents. This is visible to agents in the inbox.
func (c *Client) MarkConversationEscalated(phone, conversationID, teamName, patientName string) error {
	if c.nectarKeyWithoutBridge(phone) {
		return ErrNectarBridgeOff
	}
	if _, ok := c.nectarConversation(phone, conversationID); ok {
		return nil // Néctar: el estado lo lleva el escalate
	}
	if conversationID == "" {
		return nil
	}

	url := fmt.Sprintf("%s/workspaces/%s/conversations/%s",
		c.conversationsBase(), c.workspaceID, conversationID)

	name := fmt.Sprintf("ESCALACION - %s - %s", teamName, patientName)
	payload := map[string]interface{}{
		"name": name,
	}

	jsonBody, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal conversation update: %w", err)
	}

	req, err := http.NewRequest("PATCH", url, bytes.NewReader(jsonBody))
	if err != nil {
		return fmt.Errorf("create conversation update request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "AccessKey "+c.accessKeyID)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("update conversation: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		slog.Warn("mark conversation escalated failed",
			"status", resp.StatusCode, "body", warnBody(respBody),
			"conversation_id", conversationID)
		return fmt.Errorf("mark escalated HTTP %d", resp.StatusCode)
	}

	return nil
}

// sendToConversation sends a message body via the Conversations API.
// Messages sent this way appear in Bird Inbox. When draft=true the message
// is visible only in Inbox and NOT delivered to WhatsApp.
// Returns ErrConversationNotActive when the conversation is closed (422).
func (c *Client) sendToConversation(conversationID string, body interface{}, draft bool) (string, error) {
	url := fmt.Sprintf("%s/workspaces/%s/conversations/%s/messages",
		c.conversationsBase(), c.workspaceID, conversationID)
	payload := map[string]interface{}{
		"participantId":   c.channelID,
		"participantType": "flow",
		"body":            body,
	}
	if draft {
		payload["draft"] = true
	}

	jsonBody, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal conversation message: %w", err)
	}

	req, err := http.NewRequest("POST", url, bytes.NewReader(jsonBody))
	if err != nil {
		return "", fmt.Errorf("create conversation message request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "AccessKey "+c.apiKeyWA)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("send conversation message: %w", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	slog.Debug("conversations_api_response", "status", resp.StatusCode, "conversation_id", conversationID, "body_len", len(respBody))

	if resp.StatusCode == 422 {
		return "", newConversationSendError(ErrConversationNotActive,
			fmt.Sprintf("%v: %s", ErrConversationNotActive, warnBody(respBody)), respBody)
	}
	if resp.StatusCode >= 400 {
		return "", newConversationSendError(nil,
			fmt.Sprintf("conversations api: status %d, body: %s", resp.StatusCode, warnBody(respBody)), respBody)
	}

	var result struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(respBody, &result); err != nil {
		slog.Debug("could not parse conversation response", "body", utils.MaskText(string(respBody)))
	}
	c.rememberOwnMessage(result.ID)
	return result.ID, nil
}

// messagesURL construye la URL base para envío de mensajes
func (c *Client) messagesURL() string {
	base := c.apiURL
	if base == "" {
		base = "https://api.bird.com"
	}
	// If apiURL already contains the full channel path (e.g. BIRD_API_URL=https://api.bird.com/workspaces/{id}/channels/{id}),
	// just append /messages instead of doubling the workspace/channel segments.
	if strings.Contains(base, "/channels/") {
		return base + "/messages"
	}
	return fmt.Sprintf("%s/workspaces/%s/channels/%s/messages", base, c.workspaceID, c.channelID)
}

// templatesURL construye la URL para envío de templates (puede usar otro channelID)
func (c *Client) templatesURL() string {
	chID := c.channelIDTemplates
	if chID == "" {
		chID = c.channelID
	}
	base := c.apiURL
	if base == "" {
		base = "https://api.bird.com"
	}
	// If apiURL already contains the full channel path, swap the channelID when needed.
	if strings.Contains(base, "/channels/") {
		if chID != c.channelID && c.channelID != "" {
			base = strings.Replace(base, c.channelID, chID, 1)
		}
		return base + "/messages"
	}
	return fmt.Sprintf("%s/workspaces/%s/channels/%s/messages", base, c.workspaceID, chID)
}

// FetchMessageText retrieves the text content of a message by ID.
// Used when outbound webhooks arrive without body (agent messages from Bird Inbox).
func (c *Client) FetchMessageText(messageID string) string {
	// Con el puente puesto, un mensaje sin id (los de Néctar no tienen id de Bird) nunca llega a Bird.
	// Hoy la guarda de abajo ya lo cubre; esta deja la intención escrita.
	if c.nectar != nil && messageID == "" {
		return ""
	}
	if messageID == "" {
		return ""
	}
	url := fmt.Sprintf("%s/%s", c.messagesURL(), messageID)
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		slog.Warn("fetch_message_text_request_failed", "error", err, "message_id", messageID)
		return ""
	}
	req.Header.Set("Authorization", "AccessKey "+c.apiKeyWA)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		slog.Warn("fetch_message_text_failed", "error", err, "message_id", messageID)
		return ""
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		slog.Warn("fetch_message_text_status", "status", resp.StatusCode, "message_id", messageID)
		return ""
	}

	var result struct {
		Body struct {
			Type string `json:"type"`
			Text struct {
				Text string `json:"text"`
			} `json:"text"`
		} `json:"body"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		slog.Warn("fetch_message_text_decode_failed", "error", err, "message_id", messageID)
		return ""
	}
	return result.Body.Text.Text
}

// FetchMessageConversationID resuelve el conversationId de un mensaje por su ID (GET del mensaje). Es la
// vía SÍNCRONA y fiable de obtener la conversación tras enviar un mensaje al paciente: la respuesta del
// envío suele venir SIN conversationId, y la caché (poblada por webhook) tarda o no llega, así que el
// lookup por lista (conversations por createdAt paginado) fallaba para pacientes recurrentes cuyo hilo
// queda fuera de las páginas → escalación "empty conversation ID". Bird puede asignar la conversación de
// forma asíncrona, así que se sondea unas pocas veces con backoff. Devuelve "" si no se resuelve.
func (c *Client) FetchMessageConversationID(ctx context.Context, messageID string) string {
	if messageID == "" {
		return ""
	}
	url := fmt.Sprintf("%s/%s", c.messagesURL(), messageID)
	lastStatus := 0
	lastBody := ""
	for attempt := 0; attempt < fetchMsgConvTries; attempt++ {
		if attempt > 0 {
			// Backoff creciente (1s,1s,2s,2s,2s,3s,3s con el intervalo por defecto): la asociación
			// mensaje→conversación en Bird puede tardar más que un sondeo plano de ~3s.
			if err := sleepWithContext(ctx, convCachePollInterval*time.Duration(1+attempt/3)); err != nil {
				return ""
			}
		}
		req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
		if err != nil {
			return ""
		}
		req.Header.Set("Authorization", "AccessKey "+c.apiKeyWA)
		resp, err := c.httpClient.Do(req)
		if err != nil {
			slog.Warn("fetch_message_conv_failed", "error", err, "message_id", messageID)
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		lastStatus = resp.StatusCode
		lastBody = warnBody(body)
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			// Fallo permanente (key sin permiso de lectura de mensajes): reintentar no ayuda.
			break
		}
		if resp.StatusCode >= 400 {
			// Un 404 puede ser consistencia eventual (mensaje aún no materializado): reintentar.
			continue
		}
		var result struct {
			ConversationID string `json:"conversationId"`
			Context        struct {
				Type string `json:"type"`
				ID   string `json:"id"`
			} `json:"context"`
		}
		if err := json.Unmarshal(body, &result); err != nil {
			continue
		}
		if result.ConversationID != "" {
			return result.ConversationID
		}
		// La Channels API de Bird NO expone conversationId top-level; lo entrega en context.id con el
		// formato "{conversationId}:{messageId}:{contactId}" (context.type = conversation_message).
		// Validado contra Bird real (canal prod 61a8f3cc): el primer segmento ES la conversación del
		// paciente. Este parseo cierra la capa fetch, que era la causa raíz del "empty conversation ID"
		// crónico (fetch_ok=false SIEMPRE porque se leía el campo equivocado).
		if result.Context.ID != "" {
			if conv, _, found := strings.Cut(result.Context.ID, ":"); found && conv != "" {
				return conv
			}
		}
	}
	// Sin esto, la capa fetch fallaba SIEMPRE en silencio (auditoría 2026-07-23: cero logs de éxito y
	// cero de error en todo el histórico) y el "empty conversation ID" quedaba sin evidencia. El último
	// status+body dicen exactamente por qué no se resolvió (4xx, body sin context.id, o timing).
	slog.Warn("fetch_message_conv_empty",
		"message_id", messageID,
		"attempts", fetchMsgConvTries,
		"last_status", lastStatus,
		"last_body", lastBody,
	)
	return ""
}

// digitRunRe captura secuencias de 6+ dígitos (teléfonos/cédulas) que podrían venir embebidas en un
// body externo de Bird (p.ej. el identifierValue del receptor) antes de loguearlo. El prefijo
// opcional reconoce los códigos de WhatsApp («code: 131009», «(#131009)», como waContentCodeRe).
var digitRunRe = regexp.MustCompile(`(code"?\s*:\s*"?|#)?(\d{6,})`)

// maskDigitRuns tapa las secuencias largas de dígitos salvo un código de WhatsApp (6 dígitos tras su
// prefijo), que es lo que más orienta en un error y no identifica a nadie.
func maskDigitRuns(s string) string {
	return digitRunRe.ReplaceAllStringFunc(s, func(run string) string {
		m := digitRunRe.FindStringSubmatch(run)
		if m[1] != "" && len(m[2]) == 6 {
			return run
		}
		return m[1] + "***"
	})
}

// warnBodyMax acota el cuerpo de error de Bird en los WARN: el inicio (código y mensaje) basta
// para diagnosticar, y el resto puede repetir datos del contacto.
const warnBodyMax = 300

// jsonStringFieldRe captura un campo de texto de un JSON: "clave": "valor".
var jsonStringFieldRe = regexp.MustCompile(`"([A-Za-z_]+)"\s*:\s*"((?:[^"\\]|\\.)*)"`)

// contactBodyKeys son las claves de contacto de los cuerpos de Bird que, además de las de la
// política común (utils.IsSensitiveLogKey), llevan datos del paciente.
var contactBodyKeys = map[string]bool{
	"displayname": true, "firstname": true, "lastname": true, "fullname": true,
	"identifier": true, "identifiervalue": true, "value": true,
}

// maskContactFields enmascara el valor de cada campo de contacto del cuerpo, conservando la clave y
// el resto (código y mensaje de Bird) para diagnosticar (R1-3).
func maskContactFields(s string) string {
	return jsonStringFieldRe.ReplaceAllStringFunc(s, func(field string) string {
		m := jsonStringFieldRe.FindStringSubmatch(field)
		if !utils.IsSensitiveLogKey(m[1]) && !contactBodyKeys[strings.ToLower(m[1])] {
			return field
		}
		return `"` + m[1] + `":"` + utils.MaskText(m[2]) + `"`
	})
}

// warnBody es el cuerpo de error de Bird tal como va a un log o al texto de un error: sin los
// valores de contacto, recortado por runas y sin dígitos largos.
func warnBody(body []byte) string {
	r := []rune(maskContactFields(string(body)))
	if len(r) > warnBodyMax {
		r = r[:warnBodyMax]
	}
	return maskDigitRuns(string(r))
}

// CreateConversationForPhone crea explícitamente una conversación para el contacto del teléfono en el
// canal de WhatsApp del bot. Último recurso del handoff de escalación (auditoría 2026-07-23): hay
// contactos recurrentes cuyo hilo no aparece en el list-lookup (10 páginas) y cuyos webhooks no llegan
// a la caché, así que TODAS las capas de resolución fallan y el handoff caía a PICKUP MANUAL aunque el
// mensaje sí llegó al paciente. Crear la conversación garantiza un canal asignable al agente.
func (c *Client) CreateConversationForPhone(ctx context.Context, phone string) (string, error) {
	if c.nectarKeyWithoutBridge(phone) {
		return "", ErrNectarBridgeOff
	}
	if id, ok := c.nectarConversation(phone, ""); ok {
		return strconv.FormatInt(id, 10), nil
	}
	if phone == "" {
		return "", fmt.Errorf("empty phone")
	}
	url := fmt.Sprintf("%s/workspaces/%s/conversations", c.conversationsBase(), c.workspaceID)
	// Schema validado contra Bird REAL (2026-07-23, canal testing dacc4070, contacto +573***3616):
	// "name" es OBLIGATORIO (422 InvalidPayload {"name is missing"} sin él); con él responde 201 con
	// el "id" top-level. El nombre es provisional: MarkConversationEscalated lo sobreescribe con
	// equipo/paciente al asignar.
	//
	// 409 ContactAlreadyInConversation: para contactos recurrentes cuyo hilo NO aparece en el
	// list-lookup (defecto conocido de Bird), la creación devuelve 409 y el body trae en
	// details.conversationId el ID de la conversación EXISTENTE. Se extrae y se usa como éxito (abajo):
	// cierra el residual de "empty conversation ID" que caía a PICKUP MANUAL.
	//
	// Contactos con nombre de usuario (número oculto): su identificador NO es un teléfono. Validado
	// en vivo (2026-11-28, canal de producción): con identifierKey=whatsappusername Bird responde 422
	// «not a valid platform-address» SIEMPRE; con el BSUID del contacto (`whatsapp_<portfolio>` =
	// `CO.1…`, resuelto por resolveBsuid) responde 409 ContactAlreadyInConversation con
	// details.conversationId. Sin BSUID no hay participante válido: error SIN POST.
	identifierKey, identifierValue := "phonenumber", phone
	if isUsernameIdentifier(phone) {
		key, value, err := c.resolveBsuid(ctx, phone)
		if err != nil {
			return "", fmt.Errorf("create conversation: resolver BSUID: %w", err)
		}
		identifierKey, identifierValue = key, value
	}
	payload, _ := json.Marshal(map[string]interface{}{
		"name":      "Neuro-Bot escalación",
		"channelId": c.channelID,
		"participants": []map[string]interface{}{
			{
				"type":            "contact",
				"identifierKey":   identifierKey,
				"identifierValue": identifierValue,
			},
		},
	})
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("create conversation request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "AccessKey "+c.accessKeyID)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("create conversation: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		// 409: el contacto ya está en una conversación; Bird entrega su ID en details.conversationId.
		// Si viene, es la conversación existente → reutilizarla (cachear) en vez de fallar.
		if resp.StatusCode == 409 {
			var conflict struct {
				Code    string `json:"code"`
				Details struct {
					ConversationID string `json:"conversationId"`
				} `json:"details"`
			}
			if json.Unmarshal(body, &conflict) == nil && conflict.Details.ConversationID != "" {
				c.CacheConversationID(phone, conflict.Details.ConversationID)
				slog.Info("conversation_reused_from_409",
					"phone", utils.MaskPhone(phone), "conversation_id", conflict.Details.ConversationID, "code", conflict.Code)
				return conflict.Details.ConversationID, nil
			}
		}
		return "", fmt.Errorf("create conversation: status %d, body: %s",
			resp.StatusCode, warnBody(body))
	}
	var result struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &result); err != nil || result.ID == "" {
		return "", fmt.Errorf("create conversation: parse response (status %d): %s",
			resp.StatusCode, warnBody(body))
	}
	c.CacheConversationID(phone, result.ID)
	slog.Info("conversation_created_for_escalation",
		"phone", utils.MaskPhone(phone), "conversation_id", result.ID)
	return result.ID, nil
}

// trySendToConversation attempts to send via Conversations API.
// On 422 (conversation not active), it looks up the current conversation by phone,
// updates the cache, and retries once with the fresh ID.
// Returns (msgID, error, sent) — sent=true means Conversations API succeeded.
func (c *Client) trySendToConversation(phone, conversationID string, body interface{}) (string, error, bool) {
	if conversationID == "" {
		return "", nil, false
	}

	id, err := c.sendToConversation(conversationID, body, false)
	if err == nil {
		return id, nil, true
	}

	// Self-heal: if the conversation is closed/stuck, look up a fresh one and retry
	if errors.Is(err, ErrConversationNotActive) {
		// Invalidate cached conversation_id so subsequent messages don't hit the same wall
		c.mu.Lock()
		if c.convCache[phone] == conversationID {
			delete(c.convCache, phone)
		}
		c.mu.Unlock()

		if freshID, lookErr := c.LookupConversationByPhone(phone); lookErr == nil && freshID != "" && freshID != conversationID {
			slog.Info(
				"conversation_id_self_healed",
				"phone", utils.MaskPhone(phone),
				"old", conversationID,
				"new", freshID,
			)
			c.CacheConversationID(phone, freshID)
			if id2, err2 := c.sendToConversation(freshID, body, false); err2 == nil {
				return id2, nil, true
			}
		}
	}

	// Un error de CONTENIDO de WhatsApp (mensaje mal formado: título/etiqueta demasiado largo,
	// parámetro inválido) NO es transitorio: es un bug del bot que rompe el envío para TODOS los
	// pacientes. Se eleva a ERROR (dispara la alerta de Telegram) y es cazable por la auditoría; el
	// resto sigue en WARN + fallback silencioso como antes (conversación cerrada, número sin WhatsApp).
	if code, isContent := whatsAppContentError(err); isContent {
		slog.Error("wa_content_error", "code", code, "phone", utils.MaskPhone(phone), "detail", err.Error())
	} else {
		slog.Warn("conversations_api_fallback", "error", err, "phone", utils.MaskPhone(phone))
	}
	return "", err, false
}

// waContentCodeRe extrae el código de error numérico de WhatsApp del cuerpo (formatos "code: 131009",
// `"code":131009` y "(#131009)").
var waContentCodeRe = regexp.MustCompile(`(?:code"?\s*:\s*"?|#)(\d{3,6})`)

// waContentErrorCodes: códigos de WhatsApp que indican MENSAJE MAL FORMADO (bug de contenido del bot),
// no un fallo transitorio del canal. 131009=parámetro inválido, 131008=parámetro requerido faltante,
// 100=parámetro inválido genérico.
var waContentErrorCodes = map[string]bool{"131009": true, "131008": true, "100": true}

// conversationSendError es el rechazo de la Conversations API. Su texto lleva el cuerpo enmascarado
// y recortado; si es de CONTENIDO se decide antes, sobre el cuerpo crudo, que no se guarda.
type conversationSendError struct {
	msg         string
	contentCode string
	cause       error // ErrConversationNotActive en el 422; si no, nil
}

func newConversationSendError(cause error, msg string, rawBody []byte) *conversationSendError {
	code, _ := whatsAppContentCode(string(rawBody))
	return &conversationSendError{msg: msg, contentCode: code, cause: cause}
}

func (e *conversationSendError) Error() string { return e.msg }
func (e *conversationSendError) Unwrap() error { return e.cause }

// whatsAppContentError decide si err es un error de CONTENIDO de WhatsApp (bug del bot que afecta a
// todos) y devuelve su código.
func whatsAppContentError(err error) (string, bool) {
	if err == nil {
		return "", false
	}
	var rejected *conversationSendError
	if errors.As(err, &rejected) {
		return rejected.contentCode, rejected.contentCode != ""
	}
	return whatsAppContentCode(err.Error())
}

// whatsAppContentCode reconoce un error de contenido por código o por frases inequívocas de la
// Graph API.
func whatsAppContentCode(msg string) (string, bool) {
	if m := waContentCodeRe.FindStringSubmatch(msg); m != nil && waContentErrorCodes[m[1]] {
		return m[1], true
	}
	low := strings.ToLower(msg)
	if strings.Contains(low, "is too long") || strings.Contains(low, "value is not valid") {
		return "content", true
	}
	return "", false
}

// NOTA DE COSTO (13-ago-2026): existió aquí un fallback sendViaUsernameConversation
// (entrega a usernames vía Conversations API). SE ELIMINÓ: cada POST a la conversación devuelve
// 201 — Bird lo COBRA — pero su entrega a WhatsApp falla SIEMPRE para usernames (validado en
// vivo: el puente usa el username como teléfono → sending_failed). Era pagar mensajes muertos.
// La ÚNICA vía que entrega es Channels+BSUID (bsuid.go); sin BSUID, se corta sin gastar.

// SendText envía un mensaje de texto simple.
// If conversationID is provided, routes via Conversations API (WhatsApp + Inbox).
// Falls back to Channels API (WhatsApp only) if conversationID is empty or Conversations API fails.
func (c *Client) SendText(to, conversationID, text string) (string, error) {
	return c.SendTextCtx(context.Background(), to, conversationID, text)
}

// longTextGap es la pausa entre las partes de un texto largo, para que WhatsApp conserve el orden.
const longTextGap = 300 * time.Millisecond

// SendLongText es SendText para los avisos que pueden pasar el tope de WhatsApp: los reparte en varios
// mensajes, en orden. Un error permanente corta (valdría para las demás partes, y cada envío se cobra); tras
// uno transitorio sigue con lo que falta. Devuelve el primer error.
func (c *Client) SendLongText(to, conversationID, text string) error {
	var firstErr error
	for i, part := range utils.SplitText(text, utils.WhatsAppTextMax) {
		if i > 0 {
			time.Sleep(longTextGap)
		}
		if _, err := c.SendText(to, conversationID, part); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			if IsPermanentSendError(err) {
				break
			}
		}
	}
	return firstErr
}

// SendTextCtx es SendText con un plazo que rige solo el desvío a Néctar: el camino de Bird no cambia.
func (c *Client) SendTextCtx(ctx context.Context, to, conversationID, text string) (string, error) {
	if c.nectarKeyWithoutBridge(to) {
		return "", ErrNectarBridgeOff
	}
	if !c.allowSend(to) {
		return "", ErrSendRateLimited
	}
	if id, ok := c.nectarConversation(to, conversationID); ok {
		return c.nectar.SendText(ctx, id, text)
	}
	body := map[string]interface{}{
		"type": "text",
		"text": map[string]string{"text": text},
	}
	// Contacto sin E.164: BSUID ANTES que cualquier POST a conversación. La vía por conversación
	// devuelve 201 (Bird la COBRA) pero su entrega falla SIEMPRE para usernames (validado en vivo
	// 12-ago: puente usa el username como teléfono → sending_failed). Ir primero a la conversación
	// era pagar un mensaje muerto Y nunca llegar al BSUID que sí entrega. Sin BSUID no hay canal
	// que entregue: cortar sin gastar (el caller marca non_contactable y suprime reintentos).
	if !utils.IsE164(to) {
		// H149: se propaga el error TAL CUAL viene de la vía BSUID. Aplastarlo a ErrNonContactable
		// convertía un 500 de Bird en "este paciente no existe" (permanente) y lo sacaba del pool
		// de lista de espera para siempre. sendViaBsuid ya clasifica: permanente sin BSUID,
		// transitorio si solo falló la llamada.
		return c.sendViaBsuid(to, body)
	}
	if conversationID == "" {
		conversationID = c.resolveConversationForSend(to)
	}
	if id, _, ok := c.trySendToConversation(to, conversationID, body); ok {
		return id, nil
	}
	// Fallback: Channels API
	payload := map[string]interface{}{
		"receiver": map[string]interface{}{
			"contacts": []map[string]string{{"identifierValue": to}},
		},
		"body": body,
	}
	return c.sendMessage(c.messagesURL(), payload, to)
}

// SendDocumentCtx envía un archivo como adjunto. Solo las conversaciones de Néctar (clave "nectar:<id>")
// los admiten: con una clave de Néctar y el puente apagado, ErrNectarBridgeOff; con un teléfono de
// Bird, ErrDocumentNotSupported (sin tocar Bird).
func (c *Client) SendDocumentCtx(ctx context.Context, phone, filename string, data []byte, caption string) (string, error) {
	if c.nectarKeyWithoutBridge(phone) {
		return "", ErrNectarBridgeOff
	}
	id, ok := c.nectarConversation(phone, "")
	if !ok {
		return "", ErrDocumentNotSupported
	}
	return c.nectar.SendDocument(ctx, id, filename, data, caption)
}

// SendButtons envía un mensaje con botones postback (máx 3).
// Routes via Conversations API when conversationID is available.
func (c *Client) SendButtons(to, conversationID, text string, buttons []Button) (string, error) {
	return c.SendButtonsCtx(context.Background(), to, conversationID, text, buttons)
}

// SendButtonsCtx es SendButtons con un plazo que rige solo el desvío a Néctar.
func (c *Client) SendButtonsCtx(ctx context.Context, to, conversationID, text string, buttons []Button) (string, error) {
	if c.nectarKeyWithoutBridge(to) {
		return "", ErrNectarBridgeOff
	}
	if !c.allowSend(to) {
		return "", ErrSendRateLimited
	}
	actions := make([]map[string]interface{}, len(buttons))
	for i, btn := range buttons {
		// Misma guarda dura que en SendList: WhatsApp rechaza (131009) un título de botón > 20.
		// Los botones estáticos actuales caben, pero cualquiera dinámico/futuro quedaría protegido.
		title := truncateWhatsApp(btn.Text, waButtonLabelMax)
		if title != btn.Text {
			// Solo el largo: el título puede llevar datos de salud del paciente.
			slog.Warn("wa_button_title_truncated", "original_len", utf8.RuneCountInString(btn.Text), "payload", btn.Payload)
		}
		actions[i] = map[string]interface{}{
			"type": "postback",
			"postback": map[string]string{
				"text":    title,
				"payload": btn.Payload,
			},
		}
	}
	if id, ok := c.nectarConversation(to, conversationID); ok {
		truncated := make([]Button, len(buttons))
		for i, btn := range buttons {
			truncated[i] = Button{Text: truncateWhatsApp(btn.Text, waButtonLabelMax), Payload: btn.Payload}
		}
		return c.nectar.SendButtons(ctx, id, text, truncated)
	}

	body := map[string]interface{}{
		"type": "text",
		"text": map[string]interface{}{
			"text":    text,
			"actions": actions,
		},
	}
	// Contacto sin E.164: SOLO BSUID (bsuid.go) — cualquier POST a conversación se COBRA y su
	// entrega falla siempre para usernames; y degradar a texto repetiría la misma escalera pagando
	// de nuevo. Sin BSUID: cortar sin gastar. (H149: error propagado con su clase — ver SendText.)
	if !utils.IsE164(to) {
		return c.sendViaBsuid(to, body)
	}
	if conversationID == "" {
		conversationID = c.resolveConversationForSend(to)
	}
	if id, _, ok := c.trySendToConversation(to, conversationID, body); ok {
		return id, nil
	}
	// Fallback: botones como texto numerado. Se conserva la conversación: si los botones fueron
	// rechazados por contenido/tipo pero la conversación vive, el texto sale por ahí (único canal
	// posible para contactos whatsappusername); Channels queda de último recurso vía SendText.
	slog.Info("send_buttons_text_fallback", "phone", utils.MaskPhone(to), "buttons", len(buttons))
	var textFallback string
	textFallback = text + "\n"
	for i, btn := range buttons {
		textFallback += fmt.Sprintf("\n%d. %s", i+1, btn.Text)
	}
	return c.SendTextCtx(ctx, to, conversationID, textFallback)
}

// SendList envía un mensaje con lista interactiva.
// Routes via Conversations API when conversationID is available.
func (c *Client) SendList(to, conversationID, body, buttonLabel string, sections []ListSection) (string, error) {
	return c.SendListCtx(context.Background(), to, conversationID, body, buttonLabel, sections)
}

// SendListCtx es SendList con un plazo que rige solo el desvío a Néctar.
func (c *Client) SendListCtx(ctx context.Context, to, conversationID, body, buttonLabel string, sections []ListSection) (string, error) {
	if c.nectarKeyWithoutBridge(to) {
		return "", ErrNectarBridgeOff
	}
	if !c.allowSend(to) {
		return "", ErrSendRateLimited
	}
	totalRows := 0
	for _, s := range sections {
		totalRows += len(s.Rows)
	}
	slog.Debug("send_list_building", "phone", utils.MaskPhone(to), "sections", len(sections), "total_rows", totalRows, "button", buttonLabel)

	// Guarda dura contra WhatsApp 131009 ("Row title is too long. Max length is 24"): truncar TODO
	// título/etiqueta al límite de WhatsApp ANTES de enviar. Aplica a listas estáticas y a las que se
	// arman con datos dinámicos (EPS, catálogo de documentos). Si algún título excedía, se avisa una vez.
	button := truncateWhatsApp(buttonLabel, waButtonLabelMax)
	items := make([]map[string]interface{}, len(sections))
	for i, section := range sections {
		actions := make([]map[string]interface{}, len(section.Rows))
		for j, row := range section.Rows {
			title := truncateWhatsApp(row.Title, waRowTitleMax)
			if title != row.Title {
				// Solo el largo: en las listas de citas el título lleva el procedimiento del paciente.
				slog.Warn("wa_list_row_title_truncated", "original_len", utf8.RuneCountInString(row.Title), "payload", row.ID)
			}
			actions[j] = map[string]interface{}{
				"type": "postback",
				"postback": map[string]string{
					"text":    title,
					"payload": row.ID,
				},
			}
		}
		items[i] = map[string]interface{}{
			"title":   truncateWhatsApp(section.Title, waSectionTitle),
			"actions": actions,
		}
	}

	if id, ok := c.nectarConversation(to, conversationID); ok {
		// Mismos topes de WhatsApp: Néctar RECHAZA (400) lo que pasa de ellos, no trunca.
		out := make([]ListSection, len(sections))
		for i, section := range sections {
			rows := make([]ListRow, len(section.Rows))
			for j, row := range section.Rows {
				rows[j] = ListRow{
					ID: row.ID, Title: truncateWhatsApp(row.Title, waRowTitleMax),
					Description: truncateWhatsApp(row.Description, waRowDescMax),
				}
			}
			out[i] = ListSection{Title: truncateWhatsApp(section.Title, waSectionTitle), Rows: rows}
		}
		return c.nectar.SendList(ctx, id, body, button, out)
	}

	msgBody := map[string]interface{}{
		"type": "list",
		"list": map[string]interface{}{
			"text":  body,
			"title": button,
			"items": items,
			"metadata": map[string]interface{}{
				"button": map[string]string{"label": button},
			},
		},
	}

	// Debug: solo los ids de las filas. Títulos y texto llevan datos de salud del paciente
	// (procedimiento, médico, fecha); las cantidades ya van en send_list_building.
	if slog.Default().Enabled(context.Background(), slog.LevelDebug) {
		var rowIDs []string
		for _, section := range sections {
			for _, row := range section.Rows {
				rowIDs = append(rowIDs, row.ID)
			}
		}
		slog.Debug("send_list_payload", "phone", utils.MaskPhone(to), "row_ids", rowIDs)
	}

	// Contacto sin E.164: SOLO BSUID — la LISTA real entrega por ahí; cualquier POST a
	// conversación se COBRA sin entregar, y degradar a texto repetiría la escalera pagando otra
	// vez. Sin BSUID: cortar sin gastar. (H149: error propagado con su clase — ver SendText.)
	if !utils.IsE164(to) {
		return c.sendViaBsuid(to, msgBody)
	}
	if conversationID == "" {
		conversationID = c.resolveConversationForSend(to)
	}
	if id, _, ok := c.trySendToConversation(to, conversationID, msgBody); ok {
		return id, nil
	}
	// Fallback: lista como texto numerado. Se conserva la conversación (contactos con teléfono
	// cuya lista fue rechazada por contenido/tipo: el texto sale por la misma conversación).
	slog.Info("send_list_text_fallback", "phone", utils.MaskPhone(to), "sections", len(sections))
	var textFallback string
	textFallback = body + "\n"
	idx := 1
	for _, section := range sections {
		for _, row := range section.Rows {
			desc := ""
			if row.Description != "" {
				desc = " — " + row.Description
			}
			textFallback += fmt.Sprintf("\n%d. %s%s", idx, row.Title, desc)
			idx++
		}
	}
	return c.SendTextCtx(ctx, to, conversationID, textFallback)
}

// SendInternalText sends a text message visible only in Bird Inbox (not delivered to WhatsApp).
// Uses Conversations API with draft:true. Returns ("", nil) if no conversationID.
func (c *Client) SendInternalText(phone, conversationID, text string) (string, error) {
	if c.nectarKeyWithoutBridge(phone) {
		return "", ErrNectarBridgeOff
	}
	if conversationID == "" {
		return "", nil
	}
	if id, ok := c.nectarConversation(phone, conversationID); ok {
		// Néctar no tiene nota interna: el resumen del caso viaja en el escalate
		// (EscalateToAgentWithSummary) y los menús de comandos no tienen dónde aterrizar.
		slog.Debug("nectar: nota interna sin destino, descartada", "conversation_id", id, "len", len(text))
		return "", nil
	}
	body := map[string]interface{}{
		"type": "text",
		"text": map[string]string{"text": text},
	}
	return c.sendToConversation(conversationID, body, true)
}

// SendTemplate envía un template de WhatsApp aprobado (HSM)
func (c *Client) SendTemplate(to string, tmpl TemplateConfig) (string, error) {
	// Kill switch de notificaciones WhatsApp: chokepoint único para TODOS los templates proactivos
	// (recordatorios, lista de espera, cancelación/reagendamiento admin, followup). Va ANTES del
	// desvío a Néctar: apagarlo significa «no sale ninguna plantilla», también por el puente
	// (en local protege los teléfonos reales).
	if c.notifWADisabled {
		slog.Info("whatsapp notifications disabled — skipping template", "to", utils.MaskPhone(to))
		return "", ErrWhatsAppNotificationsDisabled
	}
	if c.nectarKeyWithoutBridge(to) {
		return "", ErrNectarBridgeOff
	}
	if c.outboundBlocked(to) {
		return "", ErrOutboundNotWhitelisted
	}
	if !c.allowSend(to) {
		return "", ErrSendRateLimited
	}
	if id, ok := c.nectarConversation(to, ""); ok {
		ctx := context.Background()
		if handled, msgID, err := c.reopenOnMainIfLegacy(ctx, id, tmpl); handled {
			return msgID, err
		}
		return c.nectar.SendTemplate(ctx, id, tmpl)
	}

	params := make([]map[string]string, len(tmpl.Params))
	for i, p := range tmpl.Params {
		params[i] = map[string]string{
			"type":  "string",
			"key":   p.Key,
			"value": p.Value,
		}
	}

	version := tmpl.VersionID
	if version == "" {
		version = "latest"
	}

	template := map[string]interface{}{
		"projectId":  tmpl.ProjectID,
		"version":    version,
		"locale":     tmpl.Locale,
		"parameters": params,
	}

	// Contacto sin E.164 (whatsappusername): direccionar al BSUID, igual que los mensajes de
	// sesión (H148). Antes el gate cortaba aquí y estos pacientes NO recibían NINGUNA
	// notificación proactiva. Si la vía no aplica, el caller conserva la supresión sin costo.
	if !utils.IsE164(to) {
		return c.sendTemplateViaBsuid(to, template)
	}

	payload := map[string]interface{}{
		"receiver": map[string]interface{}{
			"contacts": []map[string]string{
				{"identifierValue": to},
			},
		},
		"template": template,
	}

	if slog.Default().Enabled(context.Background(), slog.LevelDebug) {
		// Los valores de los parámetros llevan el nombre del paciente (C-21): solo la estructura,
		// que es lo que sirve para depurar un rechazo de la plantilla.
		keys := make([]string, len(tmpl.Params))
		for i, p := range tmpl.Params {
			keys[i] = p.Key
		}
		slog.Debug("send_template_payload", "to", utils.MaskPhone(to), "project_id", tmpl.ProjectID,
			"version", version, "locale", tmpl.Locale, "param_keys", keys)
	}

	return c.sendMessage(c.templatesURL(), payload, to)
}

// voiceNotificationURL builds the voice event notification URL.
// Prefers SERVER_PUBLIC_URL; falls back to NGROK_HOSTNAME.
func voiceNotificationURL(cfg *config.Config) string {
	base := cfg.ServerPublicURL
	if base == "" && cfg.NgrokHostname != "" {
		base = "https://" + cfg.NgrokHostname
	}
	if base == "" {
		return ""
	}
	return strings.TrimRight(base, "/") + "/api/webhooks/voice"
}

// GuardOutboundCall aplica las guardas de toda llamada IVR saliente, sea cual sea el proveedor (Bird o
// Telnyx): kill switch del IVR, lista de salida de pruebas y límite de envíos, en ese orden.
func (c *Client) GuardOutboundCall(to string) error {
	// Kill switch de notificaciones IVR: chokepoint único para TODAS las llamadas salientes.
	if c.notifIVRDisabled {
		slog.Info("ivr notifications disabled — skipping call", "to", utils.MaskPhone(to))
		return ErrIVRNotificationsDisabled
	}
	if c.outboundBlocked(to) {
		return ErrOutboundNotWhitelisted
	}
	if !c.allowSend(to) {
		return ErrSendRateLimited
	}
	return nil
}

// PlaceCall inicia una llamada IVR via Bird Voice API.
// Params esperados: patient_name, appointment_date, appointment_time, clinic_name, clinic_address.
// Retorna el callId de Bird para correlacionar con el webhook DTMF posterior.
func (c *Client) PlaceCall(to string, params map[string]string) (string, error) {
	if err := c.GuardOutboundCall(to); err != nil {
		return "", err
	}
	if c.voiceChannelID == "" {
		return "", fmt.Errorf("voice channel not configured (BIRD_VOICE_CHANNEL_ID missing)")
	}

	var greeting string
	if addr := params["clinic_address"]; addr != "" {
		greeting = fmt.Sprintf(
			"Hola %s, te hablamos desde %s para recordarte tu cita el día %s a las %s en la dirección %s.",
			params["patient_name"], params["clinic_name"],
			params["appointment_date"], params["appointment_time"], addr,
		)
	} else {
		greeting = fmt.Sprintf(
			"Hola %s, te hablamos desde %s para recordarte tu cita el día %s a las %s.",
			params["patient_name"], params["clinic_name"],
			params["appointment_date"], params["appointment_time"],
		)
	}

	// Build call payload.
	// If a Bird Flow ID is configured, use it (the flow has a webhook step that POSTs
	// DTMF results to our server). Otherwise fall back to inline callFlow (greeting +
	// gather only — no DTMF result delivery, but still plays reminder to patient).
	payload := map[string]interface{}{
		"to":          to,
		"from":        c.voiceNumber,
		"maxDuration": 120,
		"ringTimeout": 30,
		"record":      true,
		"recordStart": "record-from-answer",
	}

	if c.voiceFlowID != "" {
		// Bird Flow mode: pass flow ID + dynamic variables for TTS substitution.
		// The flow must be configured in the Bird dashboard with a webhook step that
		// POSTs DTMF results to /api/webhooks/voice/dtmf on our server.
		payload["flowId"] = c.voiceFlowID
		payload["variables"] = map[string]string{
			"patient_name":     params["patient_name"],
			"clinic_name":      params["clinic_name"],
			"appointment_date": params["appointment_date"],
			"appointment_time": params["appointment_time"],
			"clinic_address":   params["clinic_address"],
		}
		slog.Info("voice call using Bird Flow", "flowId", c.voiceFlowID)
	} else {
		// Inline callFlow (API directa, sin flujo Bird): SOLO saludo + gather (SIN hangup). El hangup
		// terminaba la llamada antes de que el gather reportara su resultado. Al dejar el gather como
		// último paso, Bird emite el evento callCommand.gather.keys (por la suscripción voice.outbound)
		// que HandleVoiceWebhook procesa. El menú (confirmar/cancelar) va en el say del gather.
		callFlow := []map[string]interface{}{
			{
				"command": "say",
				"options": map[string]interface{}{
					"locale": "es-MX", "voice": "female", "text": greeting,
				},
			},
			{
				"command": "gather",
				"options": map[string]interface{}{
					"maxNumKeys": 1,
					"timeout":    10,
					"retries":    2,
					"input":      "dtmf",
					"say": map[string]interface{}{
						"locale": "es-MX", "voice": "female",
						"text": "Para confirmar su cita, oprima 1. Para cancelar, oprima 2.",
					},
				},
			},
		}
		payload["callFlow"] = callFlow
		slog.Info("voice call using inline callFlow (say+gather, sin hangup)")
	}

	if c.voiceWebhookURL != "" {
		payload["notification"] = map[string]interface{}{
			"url": c.voiceWebhookURL,
		}
		slog.Info("voice call notification URL set", "url", c.voiceWebhookURL)
	} else {
		slog.Warn("voice call placed WITHOUT notification URL — DTMF webhook will not be received")
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal voice call payload: %w", err)
	}

	// No volcamos el payload crudo (nombre/fecha/clínica del paciente); solo tamaño (N-10).
	slog.Debug("voice call payload", "body_len", len(body))

	url := fmt.Sprintf("%s/workspaces/%s/channels/%s/calls",
		c.conversationsBase(), c.workspaceID, c.voiceChannelID)

	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("create voice call request: %w", err)
	}
	authKey := c.voiceAPIKey
	if authKey == "" {
		authKey = c.accessKeyID
	}
	req.Header.Set("Authorization", "AccessKey "+authKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("voice call http: %w", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("voice call API error %d: %s", resp.StatusCode, warnBody(respBody))
	}

	var result struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(respBody, &result); err != nil {
		return "", fmt.Errorf("parse voice call response: %w", err)
	}

	slog.Info("voice call placed", "to", utils.MaskPhone(to), "callId", result.ID)
	return result.ID, nil
}

// SendGather sends a mid-call DTMF gather command to an already-active call.
// Called when the voice.outbound webhook reports status="ongoing".
// Returns the gather commandId, which can later be queried via GetGatherResult.
func (c *Client) SendGather(callID string) (commandID string, err error) {
	if c.voiceChannelID == "" {
		return "", fmt.Errorf("voice channel not configured")
	}

	payload := map[string]interface{}{
		"maxNumKeys": 1,
		"timeout":    10,
		"retries":    4,
		"input":      "dtmf",
		"say": map[string]interface{}{
			"locale": "es-MX",
			"voice":  "female",
			"text":   "Para confirmar su cita, oprima 1. Para cancelar, oprima 2.",
		},
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal gather payload: %w", err)
	}

	url := fmt.Sprintf("%s/workspaces/%s/channels/%s/calls/%s/gather",
		c.conversationsBase(), c.workspaceID, c.voiceChannelID, callID)

	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("create gather request: %w", err)
	}
	authKey := c.voiceAPIKey
	if authKey == "" {
		authKey = c.accessKeyID
	}
	req.Header.Set("Authorization", "AccessKey "+authKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("gather http: %w", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("gather API error %d: %s", resp.StatusCode, warnBody(respBody))
	}

	var result struct {
		ID string `json:"id"`
	}
	json.Unmarshal(respBody, &result) // best-effort; commandId may be empty

	slog.Info("voice gather sent", "callId", callID, "commandId", result.ID)

	// Schedule hangup after max gather duration: retries(4) × timeout(10s) + 15s buffer.
	// Bird keeps the call alive after gather — we must explicitly hang it up.
	// The completed webhook will then trigger GetGatherResult.
	hangupCtx, hangupCancel := context.WithTimeout(context.Background(), 60*time.Second)
	go func() {
		defer hangupCancel()
		if err := sleepWithContext(hangupCtx, 55*time.Second); err != nil {
			return // context cancelled (shutdown)
		}
		if err := c.HangupCall(callID); err != nil {
			slog.Debug("hangup after gather (may already be closed)", "callId", callID, "error", err)
		}
	}()

	return result.ID, nil
}

// GetGatherResult queries a gather command's result via GET /calls/{callId}/commands/{commandId}.
// Returns the DTMF keys pressed, or "" if the patient did not press anything.
func (c *Client) GetGatherResult(callID, commandID string) (string, error) {
	if commandID == "" {
		return "", fmt.Errorf("commandId is empty")
	}

	url := fmt.Sprintf("%s/workspaces/%s/channels/%s/calls/%s/commands/%s",
		c.conversationsBase(), c.workspaceID, c.voiceChannelID, callID, commandID)

	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return "", fmt.Errorf("create get-command request: %w", err)
	}
	authKey := c.voiceAPIKey
	if authKey == "" {
		authKey = c.accessKeyID
	}
	req.Header.Set("Authorization", "AccessKey "+authKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("get command http: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	// Sin el cuerpo crudo: trae los teléfonos en claro y, si existe, el enlace a la grabación (B-12).
	slog.Info("get gather command result", "callId", callID, "commandId", commandID,
		"status", resp.StatusCode, "body_len", len(body))

	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("get command API error %d: %s", resp.StatusCode, warnBody(body))
	}

	var result struct {
		Command string `json:"command"`
		Status  string `json:"status"`
		Result  struct {
			Keys string `json:"keys"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return "", fmt.Errorf("parse command result: %w", err)
	}
	return result.Result.Keys, nil
}

// HangupCall sends a hangup command to an active call via Bird Voice API.
func (c *Client) HangupCall(callID string) error {
	url := fmt.Sprintf("%s/workspaces/%s/channels/%s/calls/%s/hangup",
		c.conversationsBase(), c.workspaceID, c.voiceChannelID, callID)

	req, err := http.NewRequest("POST", url, bytes.NewReader([]byte("{}")))
	if err != nil {
		return fmt.Errorf("create hangup request: %w", err)
	}
	authKey := c.voiceAPIKey
	if authKey == "" {
		authKey = c.accessKeyID
	}
	req.Header.Set("Authorization", "AccessKey "+authKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("hangup http: %w", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body) // drain

	if resp.StatusCode >= 400 {
		return fmt.Errorf("hangup API error %d", resp.StatusCode)
	}
	slog.Info("call hung up", "callId", callID)
	return nil
}

// CallDetails holds the relevant fields from Bird's GET /calls/{id} response.
type CallDetails struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	Duration int    `json:"duration"`
	// callCommands contains the individual command results (gather keys, etc.)
	CallCommands []struct {
		Command string `json:"command"`
		Status  string `json:"status"`
		Result  struct {
			Keys string `json:"keys"`
		} `json:"result"`
	} `json:"callCommands"`
}

// GetCallDetails fetches the full call object from Bird, including callCommands.
// Used after a call completes to retrieve the gather (DTMF) result.
func (c *Client) GetCallDetails(callID string) (*CallDetails, error) {
	url := fmt.Sprintf("%s/workspaces/%s/channels/%s/calls/%s",
		c.conversationsBase(), c.workspaceID, c.voiceChannelID, callID)

	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("create get-call request: %w", err)
	}
	authKey := c.voiceAPIKey
	if authKey == "" {
		authKey = c.accessKeyID
	}
	req.Header.Set("Authorization", "AccessKey "+authKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("get call http: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("get call API error %d: %s", resp.StatusCode, warnBody(body))
	}

	// Sin el cuerpo crudo, por lo mismo que en GetGatherResult (B-12).
	slog.Info("get call details response", "callId", callID, "status", resp.StatusCode, "body_len", len(body))

	var details CallDetails
	if err := json.Unmarshal(body, &details); err != nil {
		return nil, fmt.Errorf("parse call details: %w", err)
	}
	return &details, nil
}

// GatherKeysFromCallDetails extracts the DTMF keys from a completed call's command results.
func GatherKeysFromCallDetails(details *CallDetails) string {
	for _, cmd := range details.CallCommands {
		if cmd.Command == "gather" {
			return cmd.Result.Keys
		}
	}
	return ""
}

// HasAvailableAgents returns true if at least one active agent belongs to one of the
// configured teams (Grupo A, Grupo B, or Call Center fallback).
// Used to conditionally show/hide the "Hablar con agente" button.
func (c *Client) HasAvailableAgents() bool {
	agents, err := c.ListActiveAgents()
	if err != nil {
		return false
	}
	if len(c.teamIDs) == 0 {
		return len(agents) > 0
	}
	for _, a := range agents {
		for _, t := range a.Teams {
			for _, wanted := range c.teamIDs {
				if t.ID == wanted {
					return true
				}
			}
		}
	}
	return false
}

// ListActiveAgents returns all agents with status "active" from Bird Inbox.
func (c *Client) ListActiveAgents() ([]AgentInfo, error) {
	return c.listAgents("active")
}

// ListAllAgents returns all agents regardless of status from Bird Inbox.
func (c *Client) ListAllAgents() ([]AgentInfo, error) {
	return c.listAgents("")
}

// listAgents fetches agents from Bird Inbox. statusFilter limits by agentStatuses (e.g. "active");
// pass "" to fetch all agents regardless of status.
func (c *Client) listAgents(statusFilter string) ([]AgentInfo, error) {
	reqURL := fmt.Sprintf("%s/workspaces/%s/agents", c.conversationsBase(), c.workspaceID)
	if statusFilter != "" {
		reqURL += "?agentStatuses=" + statusFilter
	}

	req, err := http.NewRequest("GET", reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create agents request: %w", err)
	}
	req.Header.Set("Authorization", "AccessKey "+c.accessKeyID)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("list agents: %w", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("list agents: status %d, body: %s", resp.StatusCode, warnBody(respBody))
	}

	var result AgentListResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("parse agents response: %w", err)
	}
	return result.Results, nil
}

// ErrContactHasAnotherConversation señala el 409 de Bird en el que reabrir ESTA conversación es
// imposible porque el CONTACTO ya tiene otra activa (código ResourceAlreadyExists). Se distingue del
// 409 de concurrencia sobre el feed item: aquel es transitorio y se reintenta, este NO se resuelve
// nunca reintentando la misma conversación — hay que asignar la conversación activa del contacto.
var ErrContactHasAnotherConversation = errors.New("contact already has another active conversation")

// contactConflictPhrase es lo que distingue, en el cuerpo de Bird, el 409 de contacto del de concurrencia.
const contactConflictPhrase = "another active conversation"

// isContactConversationConflict distingue el 409 de contacto del 409 de concurrencia: doPatchFeedItem
// lo marca al leer el cuerpo.
func isContactConversationConflict(err error) bool {
	return errors.Is(err, ErrContactHasAnotherConversation)
}

// AssignFeedItem assigns a conversation to a team+agent in Bird Inbox.
// First searches for the feed item by conversationId (feed item ID != conversation ID),
// then PATCHes using the actual feed item ID. Retries the search if not found yet.
//
// phone (opcional) permite rescatar el handoff cuando la conversación objetivo ya no se puede reabrir
// porque el contacto tiene OTRA activa: en ese caso se resuelve la conversación vigente del paciente y
// se asigna esa. Sin teléfono no hay a dónde redirigir y se devuelve ErrContactHasAnotherConversation.
func (c *Client) AssignFeedItem(ctx context.Context, conversationID, phone, teamID, agentID string) error {
	if conversationID == "" {
		return nil
	}
	switched := false // solo se redirige una vez, para no entrar en ciclo entre conversaciones

	payload := map[string]interface{}{
		"teamId": teamID,
	}
	if agentID != "" {
		payload["agentId"] = agentID
	}
	jsonBody, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal feed item assignment: %w", err)
	}

	// Search → PATCH with retries (feed item may not be indexed yet)
	for attempt := 0; attempt <= 3; attempt++ {
		if attempt > 0 {
			if err := sleepWithContext(ctx, time.Duration(attempt)*time.Second); err != nil {
				return err
			}
		}

		feedItemID, feedID, closed, err := c.searchFeedItem(conversationID)
		if err != nil {
			slog.Warn(
				"search_feed_item_failed",
				"attempt", attempt,
				"conversation_id", conversationID,
				"error", err,
			)
			continue
		}
		if feedItemID == "" {
			slog.Info(
				"feed_item_not_found_yet",
				"attempt", attempt,
				"conversation_id", conversationID,
			)
			continue
		}

		url := fmt.Sprintf("%s/workspaces/%s/feeds/%s/items/%s",
			c.conversationsBase(), c.workspaceID, feedID, feedItemID)

		// Conversación REABIERTA: el ticket está cerrado. Bird RECHAZA (400/422 "the item is closed or
		// archived") un PATCH que reabra Y asigne en la MISMA llamada — valida los campos de asignación
		// (teamId/agentId) contra el estado cerrado actual. Validado contra Bird real (2026-07-07,
		// ciclo 100 de auditoría): el reopen AISLADO {closed:false} devuelve 200 y deja la conversación
		// activa; solo entonces se puede asignar. Por eso se hace en DOS PATCH: 1) reabrir, 2) asignar.
		// (Antes: un solo PATCH combinado → 422 → handoff perdido, el paciente quedaba sin agente.)
		if closed {
			reopenBody, _ := json.Marshal(map[string]interface{}{"closed": false})
			rResp, rErr := c.doPatchFeedItem(url, reopenBody)
			if rErr != nil || rResp >= 400 {
				// Se registra SIEMPRE el body de Bird (via rErr) para diagnosticar el motivo sin
				// suposición (hoy el reason del flow-event lo pierde).
				slog.Warn("feed_item_reopen_failed", "status", rResp, "conversation_id", conversationID,
					"feed_item_id", feedItemID, "attempt", attempt, "error", rErr)
				// 409 de CONTACTO (ResourceAlreadyExists, "another active conversation exists for this
				// contact"): Bird no permite reabrir esta conversación porque el paciente ya tiene otra
				// activa. Reintentar la MISMA conversación está condenado (auditoría 2026-07-27: el
				// paciente terminaba en PICKUP MANUAL tras 3 reintentos inútiles). Se resuelve cuál es la
				// conversación vigente del contacto y se asigna ESA — que es donde el paciente está
				// escribiendo de verdad.
				if rResp == 409 && isContactConversationConflict(rErr) {
					if phone == "" || switched {
						return fmt.Errorf("assign feed item: reopen feed_item=%s: %w", feedItemID, ErrContactHasAnotherConversation)
					}
					active, lerr := c.LookupConversationByPhone(phone)
					if lerr != nil || active == "" || active == conversationID {
						slog.Warn("feed_item_contact_conflict_unresolved", "conversation_id", conversationID,
							"phone", utils.MaskPhone(phone), "lookup_error", lerr, "lookup_result", active)
						return fmt.Errorf("assign feed item: reopen feed_item=%s: %w", feedItemID, ErrContactHasAnotherConversation)
					}
					slog.Info("feed_item_switched_to_active_conversation", "phone", utils.MaskPhone(phone),
						"from_conversation_id", conversationID, "to_conversation_id", active)
					conversationID = active
					switched = true
					// La conversación vigente pasa a ser la de referencia para los envíos siguientes.
					c.CacheConversationID(phone, active)
					continue
				}

				// 409 Conflict = el estado del feed item cambió entre el searchFeedItem y el PATCH
				// (concurrencia: pacientes con muchas conversaciones reabren/cierran el hilo en paralelo,
				// verificado en auditoría — el mismo contacto acumula decenas de tickets). Reintentar el
				// ciclo con un searchFeedItem FRESCO: si el item ya quedó abierto, se asigna directo. Solo
				// se reintenta el 409 (transitorio); un ARCHIVED/400/422 es persistente y se propaga ya.
				if rResp == 409 && attempt < 3 {
					continue
				}
				return fmt.Errorf("assign feed item: reopen failed status=%d feed_item=%s: %w", rResp, feedItemID, rErr)
			}
			slog.Info("feed_item_reopened", "conversation_id", conversationID, "feed_item_id", feedItemID)
		}

		resp, err := c.doPatchFeedItem(url, jsonBody)
		if err != nil {
			return fmt.Errorf("assign feed item: %w", err)
		}
		if resp < 400 {
			slog.Info(
				"feed_item_assigned",
				"conversation_id", conversationID,
				"feed_item_id", feedItemID,
				"feed_id", feedID,
				"attempt", attempt,
			)
			return nil
		}
		return fmt.Errorf("assign feed item: status %d, feed_item=%s, feed=%s", resp, feedItemID, feedID)
	}
	return fmt.Errorf("assign feed item: no feed item found after retries, conversation_id=%s", conversationID)
}

// searchFeedItem finds the feed item ID for a conversation via POST /search/feed-items.
// Returns (feedItemID, feedID, error). Returns ("", "", nil) if no item found.
func (c *Client) searchFeedItem(conversationID string) (feedItemID, feedID string, closed bool, err error) {
	searchURL := fmt.Sprintf("%s/workspaces/%s/search/feed-items",
		c.conversationsBase(), c.workspaceID)

	searchPayload, _ := json.Marshal(map[string]interface{}{
		"conversationIds": []string{conversationID},
	})

	req, err := http.NewRequest("POST", searchURL, bytes.NewReader(searchPayload))
	if err != nil {
		return "", "", false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "AccessKey "+c.accessKeyID)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", "", false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return "", "", false, fmt.Errorf("search feed items: status %d, body: %s", resp.StatusCode, warnBody(respBody))
	}

	var result struct {
		Results []struct {
			ID     string `json:"id"`
			FeedID string `json:"feedId"`
			Closed bool   `json:"closed"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", "", false, fmt.Errorf("decode search response: %w", err)
	}

	// Preferir un feed item ABIERTO. Pero si la conversación fue REABIERTA, su único ticket puede
	// estar CERRADO: en ese caso se devuelve igualmente (closed=true) para que el caller lo REABRA
	// (PATCH closed:false) y pueda asignarlo — no se puede asignar a un equipo un ticket cerrado.
	// Antes esto devolvía "" y reventaba en "no feed item found after retries" (bug del handoff de
	// escalación para conversaciones reabiertas; confirmado contra Bird: feed item closed=true).
	var closedID, closedFeed string
	for _, item := range result.Results {
		if !item.Closed {
			return item.ID, item.FeedID, false, nil
		}
		if closedID == "" {
			closedID, closedFeed = item.ID, item.FeedID
		}
	}
	if closedID != "" {
		return closedID, closedFeed, true, nil
	}
	return "", "", false, nil
}

// doPatchFeedItem sends a PATCH request to the feed items endpoint. Returns status code.
func (c *Client) doPatchFeedItem(url string, jsonBody []byte) (int, error) {
	req, err := http.NewRequest("PATCH", url, bytes.NewReader(jsonBody))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "AccessKey "+c.accessKeyID)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { io.Copy(io.Discard, resp.Body); resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode == 404 {
			return 404, nil
		}
		// El 409 de contacto se reconoce aquí, sobre el cuerpo crudo: el recorte podría dejar fuera la frase.
		if strings.Contains(strings.ToLower(string(respBody)), contactConflictPhrase) {
			return resp.StatusCode, fmt.Errorf("%w: status %d, body: %s", ErrContactHasAnotherConversation, resp.StatusCode, warnBody(respBody))
		}
		return resp.StatusCode, fmt.Errorf("status %d, body: %s", resp.StatusCode, warnBody(respBody))
	}
	return resp.StatusCode, nil
}

// UnassignFeedItem removes agent/team assignment from a feed item in Bird Inbox.
// If closed=true, also closes the item (removes from agent's queue permanently).
// Non-blocking: logs errors but does not fail.
func (c *Client) UnassignFeedItem(phone, conversationID string, closed bool) error {
	if c.nectarKeyWithoutBridge(phone) {
		return ErrNectarBridgeOff
	}
	if _, ok := c.nectarConversation(phone, conversationID); ok {
		return nil
	}
	if conversationID == "" {
		return nil
	}

	feedItemID, feedID, _, err := c.searchFeedItem(conversationID)
	if err != nil {
		slog.Warn("unassign_search_failed", "error", err, "conversation_id", conversationID)
		return nil
	}
	if feedItemID == "" {
		slog.Warn("unassign_no_feed_item", "conversation_id", conversationID)
		return nil
	}

	url := fmt.Sprintf("%s/workspaces/%s/feeds/%s/items/%s",
		c.conversationsBase(), c.workspaceID, feedID, feedItemID)

	payload := map[string]interface{}{
		"agentId": nil,
		"teamId":  nil,
		"closed":  closed,
	}

	jsonBody, _ := json.Marshal(payload)
	resp, err := c.doPatchFeedItem(url, jsonBody)
	if err != nil {
		slog.Warn("unassign_feed_item_failed", "error", err, "conversation_id", conversationID)
		return nil
	}
	if resp >= 400 {
		slog.Warn("unassign_feed_item_error",
			"status", resp,
			"conversation_id", conversationID,
			"feed_item_id", feedItemID)
	}
	return nil
}

// CloseFeedItems searches for all feed items tied to a conversation and closes
// the open ones. This is the correct way to mark a ticket as "Cerrado" in Bird
// Inbox (Collaborations API → search/feed-items → PATCH closed:true).
// It finds items across ALL feeds (channel, team, agent) so it works regardless
// of which feed the agents are viewing.
func (c *Client) CloseFeedItems(phone, conversationID string) error {
	if c.nectarKeyWithoutBridge(phone) {
		return ErrNectarBridgeOff
	}
	if id, ok := c.nectarConversation(phone, conversationID); ok {
		// POST …/close. Un 404 significa que ya no era nuestra (la cerró alguien o ya está
		// cerrada): el objetivo está cumplido, no es un error.
		if err := c.nectar.Close(context.Background(), id); err != nil && !c.nectar.IsNotMine(err) {
			return err
		}
		return nil
	}
	if conversationID == "" {
		return nil
	}

	// 1. Search feed items by conversationId
	searchURL := fmt.Sprintf("%s/workspaces/%s/search/feed-items",
		c.conversationsBase(), c.workspaceID)

	searchPayload, _ := json.Marshal(map[string]interface{}{
		"conversationIds": []string{conversationID},
	})

	req, err := http.NewRequest("POST", searchURL, bytes.NewReader(searchPayload))
	if err != nil {
		slog.Warn("close_feed_items_search_request_failed", "error", err, "conversation_id", conversationID)
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "AccessKey "+c.accessKeyID)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		slog.Warn("close_feed_items_search_failed", "error", err, "conversation_id", conversationID)
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		slog.Warn("close_feed_items_search_error",
			"status", resp.StatusCode,
			"body", warnBody(respBody),
			"conversation_id", conversationID)
		return fmt.Errorf("search feed items: status %d", resp.StatusCode)
	}

	var result struct {
		Results []struct {
			ID     string `json:"id"`
			FeedID string `json:"feedId"`
			Closed bool   `json:"closed"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		slog.Warn("close_feed_items_decode_error", "error", err, "conversation_id", conversationID)
		return err
	}

	// 2. Close each open feed item
	closed := 0
	for _, item := range result.Results {
		if item.Closed {
			continue
		}

		patchURL := fmt.Sprintf("%s/workspaces/%s/feeds/%s/items/%s",
			c.conversationsBase(), c.workspaceID, item.FeedID, item.ID)

		patchBody, _ := json.Marshal(map[string]interface{}{"closed": true})

		patchReq, err := http.NewRequest("PATCH", patchURL, bytes.NewReader(patchBody))
		if err != nil {
			slog.Warn("close_feed_item_request_failed", "error", err, "item_id", item.ID, "feed_id", item.FeedID)
			continue
		}
		patchReq.Header.Set("Content-Type", "application/json")
		patchReq.Header.Set("Authorization", "AccessKey "+c.accessKeyID)

		patchResp, err := c.httpClient.Do(patchReq)
		if err != nil {
			slog.Warn("close_feed_item_failed", "error", err, "item_id", item.ID, "feed_id", item.FeedID)
			continue
		}
		patchResp.Body.Close()

		if patchResp.StatusCode >= 400 {
			slog.Warn("close_feed_item_error",
				"status", patchResp.StatusCode,
				"item_id", item.ID,
				"feed_id", item.FeedID,
				"conversation_id", conversationID)
		} else {
			closed++
			slog.Info("feed_item_closed",
				"item_id", item.ID,
				"feed_id", item.FeedID,
				"conversation_id", conversationID)
		}
	}

	if closed == 0 && len(result.Results) > 0 {
		slog.Debug("no_open_feed_items_to_close",
			"conversation_id", conversationID,
			"total_items", len(result.Results))
	}

	return nil
}

// pickLeastLoadedAgent filters agents by teamID and returns the least loaded one.
// Solo considera asesores con actividad "available": uno conectado pero ausente (busy/away)
// dejaría el chat en su cola personal, donde nadie más lo ve. Sin disponibles devuelve nil
// y el llamador prueba el equipo de respaldo o asigna solo al equipo.
func pickLeastLoadedAgent(agents []AgentInfo, teamID string) *AgentInfo {
	var best *AgentInfo
	for i := range agents {
		a := &agents[i]
		if a.Availability.Activity != "available" {
			continue
		}
		for _, t := range a.Teams {
			if t.ID == teamID {
				if best == nil || a.RootItemAssignedCount < best.RootItemAssignedCount {
					best = a
				}
				break
			}
		}
	}
	return best
}

// convMissTTL: cuánto se recuerda que un teléfono NO tiene conversación. No hace falta que sea
// corto para no quedarse ciego —CacheConversationID borra el recuerdo en cuanto Bird nos dice que
// la conversación existe—, pero se acota igual para que un cambio no observado se corrija solo.
const convMissTTL = 10 * time.Minute

// resolveConversationForSend obtiene el conversationID de un teléfono para un ENVÍO, por orden de
// coste: caché en memoria → fallo recordado → lookup por lista (hasta 10 páginas de 50).
// El orden importa: el propio código documenta la caché como la fuente FIABLE y el lookup por lista
// como poco fiable para pacientes recurrentes o en picos de tráfico (ver EscalateToAgent).
//
// La ESCALACIÓN no usa esta función: llama a LookupConversationByPhone directamente y consulta
// siempre. Un fallo recordado nunca debe poder devolverle una conversación vacía — ese fue el bug
// de "empty conversation ID".
func (c *Client) resolveConversationForSend(phone string) string {
	if phone == "" {
		return ""
	}
	if cached := c.GetCachedConversationID(phone); cached != "" {
		return cached
	}

	c.mu.RLock()
	missedAt, missed := c.convMiss[phone]
	c.mu.RUnlock()
	if missed && time.Since(missedAt) < convMissTTL {
		return "" // ya sabemos que no la hay; el envío sale por Channels API sin barrer la lista
	}

	fresh, err := c.LookupConversationByPhone(phone)
	if err != nil || fresh == "" {
		c.mu.Lock()
		if c.convMiss == nil {
			c.convMiss = make(map[string]time.Time)
		}
		c.convMiss[phone] = time.Now()
		c.sweepConvMissLocked()
		c.mu.Unlock()
		return ""
	}
	c.CacheConversationID(phone, fresh)
	return fresh
}

// sweepConvMissLocked purga los fallos vencidos. Se llama con c.mu tomado.
func (c *Client) sweepConvMissLocked() {
	if len(c.convMiss) < maxConvCacheEntries {
		return
	}
	for k, ts := range c.convMiss {
		if time.Since(ts) >= convMissTTL {
			delete(c.convMiss, k)
		}
	}
}

// LookupConversationByPhone queries Bird's Conversations API to find the active
// conversation for a phone number. Lists active conversations for the channel
// and matches by featuredParticipants contact identifierValue.
// Returns the conversation ID or "" if not found.
func (c *Client) LookupConversationByPhone(phone string) (string, error) {
	if c.nectarKeyWithoutBridge(phone) {
		return "", ErrNectarBridgeOff
	}
	if id, ok := c.nectarConversation(phone, ""); ok {
		return strconv.FormatInt(id, 10), nil // la clave de sesión YA es la conversación
	}
	if phone == "" {
		return "", nil
	}

	// Paginate through conversations to find the one matching this phone. La lista viene ordenada por
	// createdAt DESC. BUG-006: NO se filtra por status. Una conversación REABIERTA (paciente que ya tuvo
	// un chat cerrado y vuelve a escribir) puede estar 'cerrada' en Bird; con &status=active podía quedar
	// EXCLUIDA → el lookup devolvía "" → escalación "empty conversation ID". Sin el filtro se incluyen
	// todas y el orden createdAt DESC ya prefiere la más reciente; si solo existe la reabierta (cerrada),
	// se devuelve y el handoff la reabre (ver searchFeedItem/AssignFeedItem, BUG-007). 10 páginas (500
	// conversaciones) cubren picos; se cachea al primer acierto.
	baseURL := fmt.Sprintf("%s/workspaces/%s/conversations?channelId=%s&limit=50",
		c.conversationsBase(), c.workspaceID, c.channelID)

	// Contacto con nombre de usuario: el participante de su conversación lleva el BSUID
	// (`whatsapp_<portfolio>` = `CO.1…`), no el username. La comparación es EXACTA: SamePhone es
	// tolerante a formatos de teléfono y casaba identificadores ajenos que no son números.
	matches := func(value string) bool { return utils.SamePhone(value, phone) }
	if isUsernameIdentifier(phone) {
		bsuid := c.cachedBsuid(phone)
		if bsuid == "" {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			_, value, err := c.resolveBsuid(ctx, phone)
			cancel()
			if err != nil {
				slog.Warn("conversation_lookup_bsuid_failed", "phone", utils.MaskPhone(phone), "error", err)
			}
			bsuid = value
		}
		matches = func(value string) bool { return value != "" && (value == phone || value == bsuid) }
	}

	reqURL := baseURL
	pages := 0
	maxPages := 10 // safety limit: 500 conversations max

	for pages < maxPages {
		pages++

		req, err := http.NewRequest("GET", reqURL, nil)
		if err != nil {
			return "", fmt.Errorf("create conversation lookup request: %w", err)
		}
		req.Header.Set("Authorization", "AccessKey "+c.accessKeyID)

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return "", fmt.Errorf("lookup conversation: %w", err)
		}
		defer resp.Body.Close()

		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode >= 400 {
			return "", fmt.Errorf("lookup conversation: status %d, body: %s", resp.StatusCode, warnBody(respBody))
		}

		var result struct {
			Results []struct {
				ID                   string `json:"id"`
				FeaturedParticipants []struct {
					IdentifierValue string `json:"identifierValue"` // top-level (Bird actual)
					Contact         struct {
						IdentifierValue string `json:"identifierValue"`
					} `json:"contact"` // nested (legacy/alternative)
				} `json:"featuredParticipants"`
			} `json:"results"`
			// Bird devuelve nextPageToken en la RAÍZ de la respuesta, NO dentro de un objeto
			// "pagination". Leerlo del lugar equivocado dejaba el token siempre vacío → el loop
			// cortaba tras la página 1 (solo 50 conversaciones, las más recientes por createdAt) →
			// un paciente recurrente o en un pico de tráfico quedaba fuera → conversation_lookup_not_found
			// → escalación "empty conversation ID".
			NextPageToken string `json:"nextPageToken"`
		}
		if err := json.Unmarshal(respBody, &result); err != nil {
			return "", fmt.Errorf("parse conversation lookup: %w", err)
		}

		// Find conversation where a participant matches the phone.
		// Bird may place identifierValue at the top level OR nested in contact.
		for _, conv := range result.Results {
			for _, p := range conv.FeaturedParticipants {
				// Comparación TOLERANTE al formato (utils.SamePhone): Bird puede devolver el
				// identifierValue sin '+' o sin prefijo de país; la igualdad exacta fallaba y dejaba
				// la escalación sin conversation_id ("empty conversation ID").
				if matches(p.IdentifierValue) || matches(p.Contact.IdentifierValue) {
					slog.Info(
						"conversation_lookup_success",
						"phone", utils.MaskPhone(phone),
						"conversation_id", conv.ID,
						"page", pages,
					)
					c.CacheConversationID(phone, conv.ID)
					return conv.ID, nil
				}
			}
		}

		// No more pages
		if result.NextPageToken == "" || len(result.Results) == 0 {
			break
		}
		reqURL = baseURL + "&pageToken=" + result.NextPageToken
	}

	slog.Warn(
		"conversation_lookup_not_found",
		"phone", utils.MaskPhone(phone),
		"pages_searched", pages,
	)
	return "", nil
}

// EscalateToAgent assigns a conversation to the best available agent in Bird Inbox.
// Flow: resolve conversationID (API lookup if needed) → mark conversation →
// list active agents → pick least loaded in teamID →
// fallback to fallbackTeamID → assign to team without agent if nobody available.
// Devuelve el agente asignado (id, displayName) cuando se asigna a uno concreto; vacío si se asigna
// solo al equipo. Se usa para registrar el agente en la sesión (SLA por agente).
func (c *Client) EscalateToAgent(ctx context.Context, conversationID, phone, teamID, teamName, patientName, fallbackTeamID string) (agentID, agentName string, err error) {
	// If no conversationID or it might be stale, try API lookup by phone
	if phone != "" {
		if conversationID == "" {
			// Try cache first (conversation.created webhook may have arrived)
			if cached := c.GetCachedConversationID(phone); cached != "" {
				conversationID = cached
			}

			// Resolución del conversation_id. La fuente FIABLE es la CACHÉ, que se puebla con el webhook
			// outbound/conversación de Bird — incluido el del mensaje que la propia escalación acaba de
			// enviarle al paciente (escalation.go). Ese webhook tarda unos segundos, así que se SONDEA la
			// caché (barato, en memoria) con backoff antes de recurrir al lookup global. El lookup por
			// lista es poco fiable para pacientes recurrentes / tráfico alto: la lista va por createdAt y
			// el hilo del paciente puede caer fuera de las páginas (verificado contra Bird). pet_ct escala
			// instantáneamente, por eso necesita esta ventana para que llegue el webhook.
			for i := 0; i < convCachePollTries && conversationID == ""; i++ {
				if cached := c.GetCachedConversationID(phone); cached != "" {
					conversationID = cached
					break
				}
				if err := sleepWithContext(ctx, convCachePollInterval); err != nil {
					return "", "", err
				}
			}
			// Último recurso: lookup global por teléfono (un intento; ya esperamos el webhook arriba).
			if conversationID == "" {
				if lookedUp, lerr := c.LookupConversationByPhone(phone); lerr != nil {
					slog.Warn("conversation_lookup_failed", "phone", utils.MaskPhone(phone), "error", lerr)
				} else if lookedUp != "" {
					conversationID = lookedUp
				}
			}
		} else {
			// Verify the ID is still active via cache (populated by processMessage lookup)
			if cached := c.GetCachedConversationID(phone); cached != "" && cached != conversationID {
				slog.Info(
					"escalation_conversation_id_refreshed",
					"phone", utils.MaskPhone(phone),
					"old", conversationID,
					"new", cached,
				)
				conversationID = cached
			}
		}
	}

	if conversationID == "" {
		return "", "", ErrEmptyConversationID
	}

	slog.Debug(
		"escalate_to_agent_start",
		"conversation_id", conversationID,
		"team_id", teamID,
		"team_name", teamName,
	)

	// 1. Mark conversation name (visible in Bird Inbox, non-blocking)
	if err := c.MarkConversationEscalated(phone, conversationID, teamName, patientName); err != nil {
		slog.Warn("mark escalated failed (non-blocking)", "error", err)
	}

	// 2. List active agents; if none active, fall back to all agents (pick least loaded)
	agents, err := c.ListActiveAgents()
	if err != nil {
		slog.Warn(
			"list active agents failed, falling back to all agents",
			"conversation_id", conversationID,
			"team_id", teamID,
			"error", err,
		)
		agents, err = c.ListAllAgents()
		if err != nil {
			slog.Warn(
				"list all agents failed, assigning to team only",
				"conversation_id", conversationID,
				"team_id", teamID,
				"error", err,
			)
			return "", "", c.AssignFeedItem(ctx, conversationID, phone, teamID, "")
		}
	}
	if len(agents) == 0 {
		slog.Warn(
			"no agents found at all, assigning to team only",
			"conversation_id", conversationID,
			"team_id", teamID,
		)
		return "", "", c.AssignFeedItem(ctx, conversationID, phone, teamID, "")
	}

	// 3. Pick least loaded agent in target team
	agent := pickLeastLoadedAgent(agents, teamID)
	if agent != nil {
		slog.Info(
			"agent assigned",
			"conversation_id", conversationID,
			"agent_id", agent.ID,
			"agent_name", agent.DisplayName,
			"team_id", teamID,
			"workload", agent.RootItemAssignedCount,
		)
		return agent.ID, agent.DisplayName, c.AssignFeedItem(ctx, conversationID, phone, teamID, agent.ID)
	}

	// 4. Fallback: try fallback team (Call Center)
	if fallbackTeamID != "" && fallbackTeamID != teamID {
		agent = pickLeastLoadedAgent(agents, fallbackTeamID)
		if agent != nil {
			slog.Info(
				"agent assigned (fallback team)",
				"conversation_id", conversationID,
				"agent_id", agent.ID,
				"agent_name", agent.DisplayName,
				"team_id", fallbackTeamID,
				"original_team_id", teamID,
				"workload", agent.RootItemAssignedCount,
			)
			return agent.ID, agent.DisplayName, c.AssignFeedItem(ctx, conversationID, phone, fallbackTeamID, agent.ID)
		}
	}

	// 5. Agents online but none available (all busy/away) — assign to team, they'll pick up when free
	slog.Warn(
		"no available agents, assigning to team only",
		"conversation_id", conversationID,
		"team_id", teamID,
	)
	return "", "", c.AssignFeedItem(ctx, conversationID, phone, teamID, "")
}

// UpdateFeedItem updates a conversation's feed item in Bird Inbox.
// closed=true closes the item; teamID/agentID assign it to an agent.
func (c *Client) UpdateFeedItem(conversationID, messageID string, closed bool, teamID, agentID string) error {
	if conversationID == "" {
		return nil // No conversation to update
	}

	url := fmt.Sprintf("%s/workspaces/%s/conversations/%s/feed-items/%s",
		c.conversationsBase(), c.workspaceID, conversationID, messageID)

	payload := map[string]interface{}{
		"closed": closed,
	}
	if teamID != "" {
		payload["assignedTeamId"] = teamID
	}
	if agentID != "" {
		payload["assignedAgentId"] = agentID
	}

	jsonBody, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal feed item update: %w", err)
	}

	req, err := http.NewRequest("PATCH", url, bytes.NewReader(jsonBody))
	if err != nil {
		return fmt.Errorf("create feed item request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "AccessKey "+c.apiKeyWA)

	resp, err := c.sendWithRetry(req, 1)
	if err != nil {
		return fmt.Errorf("update feed item: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		slog.Warn("feed item update failed", "status", resp.StatusCode, "body", warnBody(respBody))
	}

	return nil
}

// TagConversation adds a tag/label to a conversation in Bird for categorization.
func (c *Client) TagConversation(phone, conversationID, tag string) error {
	if c.nectarKeyWithoutBridge(phone) {
		return ErrNectarBridgeOff
	}
	if _, ok := c.nectarConversation(phone, conversationID); ok {
		return nil
	}
	if conversationID == "" || tag == "" {
		return nil
	}

	url := fmt.Sprintf("%s/workspaces/%s/conversations/%s/tags",
		c.conversationsBase(), c.workspaceID, conversationID)

	payload := map[string]interface{}{
		"tag": tag,
	}

	jsonBody, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal tag: %w", err)
	}

	req, err := http.NewRequest("POST", url, bytes.NewReader(jsonBody))
	if err != nil {
		return fmt.Errorf("create tag request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "AccessKey "+c.apiKeyWA)

	resp, err := c.sendWithRetry(req, 1)
	if err != nil {
		slog.Warn("tag conversation failed", "conversation_id", conversationID, "tag", tag, "error", err)
		return nil // Non-critical, don't block flow
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		slog.Warn("tag conversation failed", "status", resp.StatusCode, "body", warnBody(respBody))
	}

	return nil
}

// sendMessage envía un payload JSON a la API de Bird con retry.
func (c *Client) sendMessage(url string, payload interface{}, phone ...string) (string, error) {
	// Gate de contactabilidad: la Channels API usa el identificador como receiver; si no es un
	// teléfono E.164 el 422 está garantizado. Cortar aquí cubre texto, botones, listas y templates.
	if len(phone) > 0 && phone[0] != "" && !utils.IsE164(phone[0]) {
		return "", fmt.Errorf("%w: %s", ErrNonContactable, utils.MaskPhone(phone[0]))
	}

	jsonBody, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal payload: %w", err)
	}

	req, err := http.NewRequest("POST", url, bytes.NewReader(jsonBody))
	if err != nil {
		return "", fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "AccessKey "+c.apiKeyWA)

	resp, err := c.sendWithRetry(req, 2)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	if resp.StatusCode >= 400 {
		return "", &APIError{Status: resp.StatusCode, Body: warnBody(respBody)}
	}

	var result struct {
		ID             string `json:"id"`
		ConversationID string `json:"conversationId"`
	}
	if err := json.Unmarshal(respBody, &result); err != nil {
		slog.Debug("could not parse bird response", "body", utils.MaskText(string(respBody)))
	}
	// El cuerpo repite el contacto del paciente: solo los ids (C-21).
	slog.Debug("bird_api_response", "status", resp.StatusCode, "id", result.ID, "conversation_id", result.ConversationID)

	// Cache conversationId from Channels API response.
	// This is the most reliable source: every message the bot sends returns it.
	if result.ConversationID != "" && len(phone) > 0 && phone[0] != "" {
		c.CacheConversationID(phone[0], result.ConversationID)
	}

	c.rememberOwnMessage(result.ID)
	return result.ID, nil
}

// sendWithRetry reintenta en 5xx con backoff cuadrático (1s, 4s, 9s). No retry en 4xx.
// Sleeps are context-aware for clean shutdown.
func (c *Client) sendWithRetry(req *http.Request, maxRetries int) (*http.Response, error) {
	var bodyBytes []byte
	if req.Body != nil {
		bodyBytes, _ = io.ReadAll(req.Body)
	}

	ctx := req.Context()

	for attempt := 0; attempt <= maxRetries; attempt++ {
		if bodyBytes != nil {
			req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			if attempt == maxRetries {
				return nil, fmt.Errorf("bird api after %d attempts: %w", maxRetries+1, err)
			}
			delay := time.Duration((attempt+1)*(attempt+1)) * time.Second
			slog.Warn("bird api retry (network)", "attempt", attempt+1, "delay", delay, "error", err)
			if err := sleepWithContext(ctx, delay); err != nil {
				return nil, fmt.Errorf("bird api retry cancelled: %w", err)
			}
			continue
		}

		// Handle rate limiting (429) with Retry-After header
		if resp.StatusCode == http.StatusTooManyRequests {
			if attempt == maxRetries {
				return resp, nil
			}
			resp.Body.Close()
			delay := parseRetryAfter(resp.Header.Get("Retry-After"))
			slog.Warn("bird api rate limited", "attempt", attempt+1, "retry_after", delay)
			if err := sleepWithContext(ctx, delay); err != nil {
				return nil, fmt.Errorf("bird api retry cancelled: %w", err)
			}
			continue
		}

		if resp.StatusCode < 500 {
			return resp, nil
		}

		resp.Body.Close()
		if attempt == maxRetries {
			return nil, fmt.Errorf("bird api 5xx after %d attempts: status %d", maxRetries+1, resp.StatusCode)
		}

		delay := time.Duration((attempt+1)*(attempt+1)) * time.Second
		slog.Warn("bird api retry", "attempt", attempt+1, "status", resp.StatusCode, "delay", delay)
		if err := sleepWithContext(ctx, delay); err != nil {
			return nil, fmt.Errorf("bird api retry cancelled: %w", err)
		}
	}
	return nil, fmt.Errorf("unreachable")
}

// sleepWithContext sleeps for the given duration or returns early if context is cancelled.
func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// parseRetryAfter parses the Retry-After header (integer seconds o HTTP-date).
// Returns 2s default if missing, unparseable, or out of range [1, 120].
func parseRetryAfter(value string) time.Duration {
	if value == "" {
		return 2 * time.Second
	}
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 && seconds <= 120 {
		return time.Duration(seconds) * time.Second
	}
	// #22 (auditoría): Retry-After también puede ser un HTTP-date (RFC 7231).
	if t, err := http.ParseTime(value); err == nil {
		if d := time.Until(t); d > 0 && d <= 120*time.Second {
			return d
		}
	}
	return 2 * time.Second
}
