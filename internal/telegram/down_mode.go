package telegram

import (
	"fmt"
	"log"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// downReminderEvery es cada cuánto se recuerda que la base local sigue caída.
	downReminderEvery = 15 * time.Minute
	// downNoticeWait es cuánto espera un aviso del modo a que haya sitio en el canal: estos no se
	// descartan como una alerta corriente.
	downNoticeWait = 5 * time.Second
	// downNoticeDelay es cuánto debe seguir caída la base para avisar el 🔴. Un corte más corto (la
	// base aletea: tres fallos abren y el siguiente acierto cierra) no da 🔴 ni 🟢: se junta en el
	// aviso de cortes breves, como mucho uno por dedupWindow.
	downNoticeDelay = 20 * time.Second
	// downSummaryTop es cuántos mensajes silenciados lista el resumen de vuelta.
	downSummaryTop = 5
)

// mysqlErrorMarks son textos que solo produce la base local (MySQL). «bad connection» no está: lo
// da también el driver de SIESA.
var mysqlErrorMarks = []string{"Error 1040", "Error 1205", "Error 1213", "invalid connection"}

// localDBMessages son los mensajes (por prefijo) de operaciones que SOLO tocan la base local: con
// ellos, un plazo vencido o una cancelación es de la base local. Un plazo vencido de SIESA, Néctar,
// Telnyx u OpenAI no está aquí y sale como siempre.
var localDBMessages = []string{
	"nectar: inbox persist failed",
	"inbox persist failed",
	"inbox mark done failed",
	"nectar: no se pudo registrar la línea de la conversación",
	"inactivity close failed",
	"inactivity check error",
	"escalated sessions check error",
	"presencia: escritura fallida",
	"check expired notifications",
	"stale replay: query failed",
	"inbox replay",
	"inbox poison check failed",
	"inbox cleanup error",
	"flow_events insert batch",
	"persist pending notification",
}

// localDBTimeoutMessages son mensajes que dicen, sin atributo de error, que una pasada de fondo no
// llegó a tiempo; es de la base local solo si su bucle (atributo «loop») está en localDBLoops: los
// de informes de Néctar, llamadas, pendientes de SIESA o presencia hablan con otros servicios.
var localDBTimeoutMessages = []string{"bucle de fondo: la pasada venció su plazo"}

var localDBLoops = map[string]bool{
	"inactive-sessions": true, "escalated-sessions": true, "notification-expiry": true, "stale-replay": true,
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// isLocalDBError dice si un error es de la base local del bot: los únicos que el modo «base local
// caída» silencia. Ante la duda, false (el error sale, agrupado por clase).
func isLocalDBError(msg, errText, loop string) bool {
	for _, mark := range mysqlErrorMarks {
		if strings.Contains(errText, mark) {
			return true
		}
	}
	if (strings.Contains(errText, "context deadline exceeded") || strings.Contains(errText, "context canceled")) &&
		hasAnyPrefix(msg, localDBMessages) {
		return true
	}
	return localDBLoops[loop] && hasAnyPrefix(msg, localDBTimeoutMessages)
}

// errorText devuelve el texto del atributo «error» o «err» del registro (o de los fijados con With).
func errorText(pre []slog.Attr, r slog.Record) string { return attrText(pre, r, "error", "err") }

// attrText devuelve el texto del primer atributo del registro con alguna de las claves.
func attrText(pre []slog.Attr, r slog.Record, keys ...string) string {
	var text string
	take := func(a slog.Attr) bool {
		if slices.Contains(keys, a.Key) {
			text = a.Value.Resolve().String()
			return false
		}
		return true
	}
	for _, a := range pre {
		if !take(a) {
			return text
		}
	}
	r.Attrs(take)
	return text
}

// downMode es el estado del modo «base local caída», compartido por el handler y sus derivados.
type downMode struct {
	mu           sync.Mutex
	open         bool
	since        time.Time
	lastReminder time.Time
	counts       map[string]int
	noticed      bool // ya salió el 🔴 de esta caída (si no, al cerrar es un corte breve)
	seq          int  // número de la caída: la espera de una anterior no avisa la actual

	// Cortes breves aún sin avisar, y cuándo salió su último aviso.
	blips          int
	blipSilenced   int
	lastBlipNotice time.Time

	// noticeDelay: 0 = downNoticeDelay; negativo = avisar al abrir (pruebas).
	noticeDelay time.Duration

	// Los avisos del modo salen por una sola cola, en orden: una goroutine por aviso los cruzaba
	// (el 🟢 antes que el 🔴).
	queue     chan string
	startOnce sync.Once
}

// suppress cuenta el error y dice true si el modo está abierto (el error no sale).
func (d *downMode) suppress(key string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.open {
		return false
	}
	d.counts[key]++
	return true
}

// enqueueLocked deja un aviso del modo en su cola. No bloquea: se llama con el candado.
func (h *AlertHandler) enqueueLocked(body string, at time.Time) {
	d := h.down
	d.startOnce.Do(func() {
		d.queue = make(chan string, 32)
		go func() {
			for msg := range d.queue {
				h.sendBlocking(msg)
			}
		}()
	})
	select {
	case d.queue <- withTimestamp(body, at):
	default:
		log.Println("WARN: telegram: cola de avisos de la base local llena, aviso descartado")
	}
}

// LocalDBChanged recibe del disyuntor de la base local que abrió o cerró (dbbreaker.OnChange). Si
// sigue abierta pasados downNoticeDelay sale UN 🔴; desde que abre, los errores de la base local
// dejan de salir (se cuentan); al cerrar sale el 🟢 con el resumen, o se anota un corte breve. No
// bloquea ni escribe al log: lo llama quien acaba de fallar una escritura.
func (h *AlertHandler) LocalDBChanged(open bool, at time.Time) {
	d := h.down
	d.mu.Lock()
	defer d.mu.Unlock()
	if open == d.open {
		return
	}
	if open {
		d.seq++
		d.open, d.since, d.lastReminder, d.counts, d.noticed = true, at, at, make(map[string]int), false
		delay := d.noticeDelay
		if delay == 0 {
			delay = downNoticeDelay
		}
		if delay < 0 {
			h.noticeOpenLocked(at)
			return
		}
		seq := d.seq
		time.AfterFunc(delay, func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.open && d.seq == seq && !d.noticed {
				h.noticeOpenLocked(time.Now())
			}
		})
		return
	}
	total := 0
	for _, n := range d.counts {
		total += n
	}
	if d.noticed {
		h.enqueueLocked(downSummary(d.counts, at.Sub(d.since)), at)
	} else {
		d.blips++
		d.blipSilenced += total
		h.flushBlipsLocked(at)
	}
	d.open, d.counts = false, nil
}

// noticeOpenLocked envía el 🔴 de la caída en curso.
func (h *AlertHandler) noticeOpenLocked(at time.Time) {
	d := h.down
	d.noticed = true
	h.enqueueLocked(fmt.Sprintf("🔴 <b>Base local del bot no responde desde %s.</b>\nEl bot no puede atender; Néctar reintenta solo. "+
		"Revisar el servidor (disco, MySQL).", d.since.Format("15:04:05")), at)
}

// flushBlipsLocked avisa los cortes breves acumulados, como mucho una vez por dedupWindow.
func (h *AlertHandler) flushBlipsLocked(now time.Time) {
	d := h.down
	if d.blips == 0 || (!d.lastBlipNotice.IsZero() && now.Sub(d.lastBlipNotice) < dedupWindow) {
		return
	}
	cuts := "1 corte breve"
	if d.blips > 1 {
		cuts = fmt.Sprintf("%d cortes breves", d.blips)
	}
	h.enqueueLocked(fmt.Sprintf("🟡 <b>Base local del bot: %s</b> (menos de %d s cada uno; ya responde).\nErrores silenciados: %d",
		cuts, int(downNoticeDelay/time.Second), d.blipSilenced), now)
	d.lastBlipNotice, d.blips, d.blipSilenced = now, 0, 0
}

// downSummary arma el aviso de vuelta: cuánto duró y qué se silenció, lo más frecuente primero.
func downSummary(counts map[string]int, lasted time.Duration) string {
	type row struct {
		msg string
		n   int
	}
	rows := make([]row, 0, len(counts))
	total := 0
	for m, n := range counts {
		rows = append(rows, row{m, n})
		total += n
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].n != rows[j].n {
			return rows[i].n > rows[j].n
		}
		return rows[i].msg < rows[j].msg
	})
	var b strings.Builder
	fmt.Fprintf(&b, "🟢 <b>Base local de vuelta tras %s.</b>\nErrores silenciados: %d", minutesText(lasted), total)
	for i, r := range rows {
		if i == downSummaryTop {
			break
		}
		fmt.Fprintf(&b, "\n• %d × %s", r.n, escapeHTML(redactPII(r.msg)))
	}
	return b.String()
}

// minutesText escribe una duración en minutos enteros («12 min»; menos de uno, «menos de 1 min»).
func minutesText(d time.Duration) string {
	if d < time.Minute {
		return "menos de 1 min"
	}
	return fmt.Sprintf("%d min", int(d/time.Minute))
}

// maybeRemind corre cada minuto: saca los cortes breves pendientes y recuerda, cada
// downReminderEvery, que la base local sigue caída.
func (h *AlertHandler) maybeRemind(now time.Time) {
	d := h.down
	d.mu.Lock()
	defer d.mu.Unlock()
	h.flushBlipsLocked(now)
	if !d.open || !d.noticed || now.Sub(d.lastReminder) < downReminderEvery {
		return
	}
	d.lastReminder = now
	total := 0
	for _, n := range d.counts {
		total += n
	}
	h.enqueueLocked(fmt.Sprintf("🔴 <b>Base local del bot. Sigue caída (%s).</b>\nErrores silenciados hasta ahora: %d",
		minutesText(now.Sub(d.since)), total), now)
}

// sendBlocking encola un aviso del modo esperando sitio hasta downNoticeWait.
func (h *AlertHandler) sendBlocking(msg string) {
	t := time.NewTimer(downNoticeWait)
	defer t.Stop()
	select {
	case h.ch <- msg:
	case <-t.C:
		log.Println("WARN: telegram: canal de alertas lleno, aviso de la base local descartado")
	}
}
