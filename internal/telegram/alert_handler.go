// Package telegram envía a Telegram las alertas del bot: cada slog.Error (AlertHandler) y los
// avisos de monitoreo.
package telegram

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/neuro-bot/neuro-bot/internal/utils"
)

const (
	dedupWindow = 5 * time.Minute
	channelSize = 100
)

// dedupEntry es el último envío de una alerta (su cuerpo, para poder publicar después el conteo) y
// cuántas repeticiones se suprimieron desde entonces.
type dedupEntry struct {
	sent       time.Time
	body       string
	suppressed int
}

// withRepeatCount añade al cuerpo cuántas repeticiones se suprimieron desde el aviso anterior.
func withRepeatCount(body string, suppressed int) string {
	times := "veces"
	if suppressed == 1 {
		times = "vez"
	}
	return fmt.Sprintf("%s\n<i>(se repitió %d %s más desde el aviso anterior)</i>", body, suppressed, times)
}

// AlertHandler wraps another slog.Handler and dispatches ERROR-level logs
// to Telegram asynchronously via a buffered channel.
type AlertHandler struct {
	inner  slog.Handler
	client *Client
	ch     chan string

	// mu y dedup se comparten con los handlers derivados (WithAttrs/WithGroup): el cerrojo es un
	// puntero para que todos protejan el mismo mapa.
	mu    *sync.Mutex
	dedup map[string]dedupEntry

	// down es el modo «base local caída» (down_mode.go), compartido también con los derivados.
	down *downMode

	// attrs and group collected via WithAttrs/WithGroup
	attrs []slog.Attr
	group string
}

// NewAlertHandler creates an AlertHandler that delegates to inner and sends
// ERROR logs to Telegram. Call Start() in a goroutine before use.
func NewAlertHandler(inner slog.Handler, client *Client) *AlertHandler {
	return &AlertHandler{
		inner:  inner,
		client: client,
		ch:     make(chan string, channelSize),
		mu:     &sync.Mutex{},
		dedup:  make(map[string]dedupEntry),
		down:   &downMode{},
	}
}

// Start reads from the alert channel and sends messages to Telegram.
// Blocks until ctx is cancelled.
func (h *AlertHandler) Start(ctx context.Context) {
	// Cada minuto: recordatorio del modo «base local caída»; cada 10, limpieza del agrupado.
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	ticks := 0

	for {
		select {
		case <-ctx.Done():
			// Drain remaining messages
			for {
				select {
				case msg := <-h.ch:
					_ = h.client.SendMessage(context.Background(), msg)
				default:
					return
				}
			}
		case msg := <-h.ch:
			_ = h.client.SendMessage(ctx, msg)
		case now := <-ticker.C:
			h.maybeRemind(now)
			if ticks++; ticks%10 == 0 {
				h.cleanupDedup()
			}
		}
	}
}

// Enabled delegates to the inner handler.
func (h *AlertHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

// Handle processes a log record: always delegates to inner, and if ERROR
// level, formats and dispatches to Telegram channel.
func (h *AlertHandler) Handle(ctx context.Context, r slog.Record) error {
	// Always delegate to inner handler first
	err := h.inner.Handle(ctx, r)

	// Only alert on ERROR level
	if r.Level < slog.LevelError {
		return err
	}

	// Con la base local caída, sus errores no salen uno por uno: se cuentan para el resumen.
	if loop := attrText(h.attrs, r, "loop"); isLocalDBError(r.Message, errorText(h.attrs, r), loop) {
		key := r.Message
		if loop != "" {
			key += " [" + loop + "]"
		}
		if h.down.suppress(key) {
			return err
		}
	}

	body := h.formatBody(r)
	if body == "" {
		return err
	}

	// Dedup check: sobre la alerta sin la hora, para que el mismo error repetido segundos después
	// no vuelva a salir. Otro mensaje u otros detalles dan otro hash y sí salen.
	hash := h.classKey(r)
	h.mu.Lock()
	defer h.mu.Unlock()
	entry := h.dedup[hash]
	if !entry.sent.IsZero() && time.Since(entry.sent) < dedupWindow {
		entry.suppressed++
		h.dedup[hash] = entry
		return err
	}
	msg := body
	if entry.suppressed > 0 {
		msg = withRepeatCount(body, entry.suppressed)
	}

	// Non-blocking send to channel. La marca de dedup solo se escribe si la alerta se encola: una
	// descartada por el canal lleno no silencia las siguientes (H7).
	select {
	case h.ch <- withTimestamp(msg, r.Time):
		h.dedup[hash] = dedupEntry{sent: time.Now(), body: body}
	default:
		// Channel full, drop alert (don't block the application).
		// Use log.Println instead of slog to avoid infinite recursion (this IS the slog handler).
		log.Println("WARN: telegram alert channel full, dropping alert")
	}

	return err
}

// WithAttrs returns a new handler with additional attributes.
func (h *AlertHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &AlertHandler{
		inner:  h.inner.WithAttrs(attrs),
		client: h.client,
		ch:     h.ch,
		mu:     h.mu,
		dedup:  h.dedup,
		down:   h.down,
		attrs:  append(slices.Clip(h.attrs), attrs...), // Clip: los hermanos no comparten el arreglo (H4)
		group:  h.group,
	}
}

// WithGroup returns a new handler with the given group name.
func (h *AlertHandler) WithGroup(name string) slog.Handler {
	return &AlertHandler{
		inner:  h.inner.WithGroup(name),
		client: h.client,
		ch:     h.ch,
		mu:     h.mu,
		dedup:  h.dedup,
		down:   h.down,
		attrs:  h.attrs,
		group:  name,
	}
}

// formatMessage es la alerta completa, tal como sale a Telegram.
func (h *AlertHandler) formatMessage(r slog.Record) string {
	return withTimestamp(h.formatBody(r), r.Time)
}

// withTimestamp añade la hora del record al pie de la alerta.
func withTimestamp(body string, t time.Time) string {
	return body + "\n<i>" + t.Format("2006-01-02 15:04:05") + "</i>"
}

// formatBody arma la alerta sin la hora: es lo que se deduplica.
func (h *AlertHandler) formatBody(r slog.Record) string {
	var b strings.Builder

	b.WriteString("<b>ERROR | neuro-bot</b>\n")
	b.WriteString("━━━━━━━━━━━━━━━━━\n")
	// K3: el propio mensaje puede llevar PII inline (cédula/teléfono) que no está en un attr
	// con clave reconocible → redactar secuencias largas de dígitos antes de enviar a Telegram.
	b.WriteString(escapeHTML(redactPII(r.Message)))
	b.WriteString("\n")

	// trace_id prominente (Fase 2 observabilidad): permite saltar directo al recorrido completo
	// con GET /api/internal/flow-trace?trace_id=<...>. No es PII.
	if tid := traceIDFromRecord(h.attrs, r); tid != "" {
		b.WriteString("<b>trace:</b> <code>")
		b.WriteString(escapeHTML(tid))
		b.WriteString("</code>\n")
	}

	// Collect attributes
	var details []string

	// Pre-handler attrs
	for _, a := range h.attrs {
		details = append(details, formatAttr(a))
	}

	// Record attrs
	r.Attrs(func(a slog.Attr) bool {
		details = append(details, formatAttr(a))
		return true
	})

	if len(details) > 0 {
		b.WriteString("\n<b>Detalles:</b>\n")
		for _, d := range details {
			b.WriteString("• ")
			b.WriteString(d)
			b.WriteString("\n")
		}
	}

	return b.String()
}

// alertOnlySensitiveKeys son las claves que, además de las de la política común
// (utils.IsSensitiveLogKey), no salen en claro a Telegram: cuerpos que en stdout se conservan
// para diagnosticar los errores de Bird y Néctar (Ley 1581, K3).
var alertOnlySensitiveKeys = map[string]bool{"content": true, "body": true}

// isSensitiveAlertKey dice si el valor de la clave se redacta entero antes de enviarlo.
func isSensitiveAlertKey(key string) bool {
	return utils.IsSensitiveLogKey(key) || alertOnlySensitiveKeys[strings.ToLower(key)]
}

// digitRunRe captura secuencias de 6+ dígitos (cédulas, teléfonos) que podrían ser PII,
// aunque vengan embebidas en un mensaje o en el valor de una clave no listada (K3).
var digitRunRe = regexp.MustCompile(`\d{6,}`)

// redactPII enmascara secuencias largas de dígitos dentro de un texto libre, dejando los
// extremos como pista. No toca claves estructuradas (esas se redactan por nombre en formatAttr).
func redactPII(s string) string {
	return digitRunRe.ReplaceAllStringFunc(s, redactValue)
}

// redactValue enmascara un valor dejando solo extremos como pista (p.ej. "10***89").
// Opera sobre runas (no bytes) para no partir caracteres UTF-8 multibyte (ej. "Iván").
func redactValue(s string) string {
	r := []rune(s)
	if len(r) <= 4 {
		return "***"
	}
	return string(r[:2]) + "***" + string(r[len(r)-2:])
}

// maxAttrRunes es el largo máximo de un valor en la alerta; el valor entero queda en el log.
const maxAttrRunes = 160

// jsonCodeRe captura un código de error corto (p. ej. "already_open") que vale la pena conservar.
var jsonCodeRe = regexp.MustCompile(`"(code|error)"\s*:\s*"([A-Za-z0-9_.-]{1,40})"`)

// omitJSONBody sustituye el primer cuerpo JSON del texto (el que Bird y Néctar incrustan en sus
// errores, que puede repetir el contacto con su nombre) por su largo y su código de error. Un JSON
// que empieza bien pero no cierra es un cuerpo recortado y se omite hasta el final (R1-2); un «{»
// que no abre un objeto JSON (p. ej. un struct impreso con %v) se deja como está (H6).
func omitJSONBody(s string) string {
	for start := 0; start < len(s); {
		i := strings.Index(s[start:], "{")
		if i < 0 {
			return s
		}
		i += start
		end := len(s)
		var body map[string]interface{}
		dec := json.NewDecoder(strings.NewReader(s[i:]))
		if err := dec.Decode(&body); err == nil {
			end = i + int(dec.InputOffset())
		} else if !strings.HasPrefix(s[i:], `{"`) {
			start = i + 1
			continue
		}
		label := fmt.Sprintf("[cuerpo omitido: %d caracteres", utf8.RuneCountInString(s[i:end]))
		if m := jsonCodeRe.FindStringSubmatch(s[i:end]); m != nil {
			label += ", " + m[1] + "=" + m[2]
		}
		return s[:i] + label + "]" + s[end:]
	}
	return s
}

// trimForAlert quita el cuerpo HTTP incrustado (omitJSONBody) y recorta el resto a maxAttrRunes
// (C-16).
func trimForAlert(s string) string {
	s = omitJSONBody(s)
	if r := []rune(s); len(r) > maxAttrRunes {
		s = string(r[:maxAttrRunes]) + "…"
	}
	return s
}

const (
	// modulePrefix identifica los frames del propio bot en un stack de Go.
	modulePrefix = "github.com/neuro-bot/neuro-bot/"
	// maxStackRunes acota el stack de un PANIC; el cliente corta además el mensaje entero.
	maxStackRunes = 1500
)

// stackForAlert reduce el stack de un PANIC a la cabecera de la goroutine y los frames del módulo
// (función + archivo:línea), que es lo que ubica el fallo. Sin frames del módulo lo deja entero.
// No lleva PII: son rutas y direcciones (H1).
func stackForAlert(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	kept := lines[:1]
	for i := 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], modulePrefix) {
			kept = append(kept, lines[i])
			if i+1 < len(lines) {
				kept = append(kept, lines[i+1])
			}
		}
	}
	if len(kept) > 1 {
		s = strings.Join(kept, "\n")
	}
	if r := []rune(s); len(r) > maxStackRunes {
		s = string(r[:maxStackRunes]) + "…"
	}
	return s
}

func formatAttr(a slog.Attr) string {
	val := a.Value.String()
	switch {
	case a.Key == "stack":
		val = redactPII(stackForAlert(val))
	case isSensitiveAlertKey(a.Key):
		// Clave reconocida como sensible → redactar el valor completo.
		val = redactValue(val)
	default:
		// K3: claves no listadas todavía pueden traer PII embebida (p.ej. un documento dentro
		// de un mensaje de error) → enmascarar secuencias largas de dígitos por si acaso.
		val = redactPII(trimForAlert(val))
	}
	return fmt.Sprintf("<code>%s</code>: %s", escapeHTML(a.Key), escapeHTML(val))
}

// traceIDFromRecord extrae el atributo "trace_id" del record (o de los attrs pre-cargados).
func traceIDFromRecord(pre []slog.Attr, r slog.Record) string {
	for _, a := range pre {
		if a.Key == "trace_id" {
			return a.Value.String()
		}
	}
	var tid string
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "trace_id" {
			tid = a.Value.String()
			return false
		}
		return true
	})
	return tid
}

func escapeHTML(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return s
}

// instanceAttrKeys son los atributos que identifican UN caso (o lo cuentan) y no la causa: no
// entran en la clave del agrupado. Con ellos, una sola causa daba una alerta por aviso.
var instanceAttrKeys = map[string]bool{
	"event_id": true, "conversation_id": true, "session_id": true, "session": true, "id": true,
	"call_id": true, "message_id": true, "appointment_id": true, "trace_id": true, "phone": true,
	"duration_ms": true, "waited": true, "attempts": true, "count": true,
	"callId": true, "commandId": true, "msg_conv_id": true, "conv_id": true, "agenda_id": true,
	"dest_agenda_id": true, "entry_id": true, "patient_id": true, "recording_id": true,
	"appointment_ids": true, "ids": true, "attempt": true, "queue_size": true, "key": true,
	"lost":  true, // líneas de log perdidas: otra cuenta, la misma causa
	"stack": true, // cada traza trae otra goroutine y otras direcciones
}

var (
	classUUIDRe   = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	classHexRe    = regexp.MustCompile(`\b[0-9a-fA-F]{16,}\b`)
	classDigitsRe = regexp.MustCompile(`\d{7,}`)
	// Ids cortos que solo se reconocen por lo que los rodea: un tramo de ruta («/conversations/3124/»),
	// la clave de sesión («nectar:3124») y «conversación 3124». Un estado HTTP o un puerto no casan.
	classPathIDRe  = regexp.MustCompile(`/\d+\b`)
	classNamedIDRe = regexp.MustCompile(`(?i)\b(nectar:|conversaci[oó]n |conversation )\d+`)
	classTimeRe    = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}[0-9.:Z+-]*`)
)

// normalizeForClass quita de un valor lo que cambia de un caso a otro (UUID, hashes, números
// largos). Los códigos cortos —un error de MySQL, un estado HTTP, un código de Meta, un puerto—
// se conservan: separan causas.
func normalizeForClass(v string) string {
	v = classUUIDRe.ReplaceAllString(v, "#")
	v = classTimeRe.ReplaceAllString(v, "#")
	v = classPathIDRe.ReplaceAllString(v, "/#")
	v = classNamedIDRe.ReplaceAllString(v, "${1}#")
	v = classHexRe.ReplaceAllString(v, "#")
	return classDigitsRe.ReplaceAllString(v, "#")
}

// classKey es la clave del agrupado: el mensaje y los atributos que dicen QUÉ falló, sin los que
// dicen a quién le tocó. Dos errores de la misma clase en la ventana salen como una alerta (la
// del primer caso, entera) más el conteo.
func (h *AlertHandler) classKey(r slog.Record) string {
	var b strings.Builder
	b.WriteString(r.Message)
	add := func(a slog.Attr) {
		if instanceAttrKeys[a.Key] {
			return
		}
		b.WriteByte(0)
		b.WriteString(a.Key)
		b.WriteByte('=')
		b.WriteString(normalizeForClass(a.Value.Resolve().String()))
	}
	for _, a := range h.attrs {
		add(a)
	}
	r.Attrs(func(a slog.Attr) bool {
		add(a)
		return true
	})
	sum := sha256.Sum256([]byte(b.String()))
	return fmt.Sprintf("%x", sum[:8])
}

// cleanupDedup borra las entradas vencidas. Si un error se repitió y no volvió, publica antes el
// conteo pendiente; con el canal lleno conserva la entrada para la próxima limpieza (R1-4).
func (h *AlertHandler) cleanupDedup() {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	for k, e := range h.dedup {
		if now.Sub(e.sent) <= dedupWindow {
			continue
		}
		if e.suppressed > 0 {
			select {
			case h.ch <- withTimestamp(withRepeatCount(e.body, e.suppressed), now):
			default:
				continue
			}
		}
		delete(h.dedup, k)
	}
}
