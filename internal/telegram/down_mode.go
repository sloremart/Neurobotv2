package telegram

import (
	"fmt"
	"log/slog"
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
	"presencia: escritura fallida",
	"check expired notifications",
	"stale replay: query failed",
	"inbox replay",
	"inbox poison check failed",
	"inbox cleanup error",
	"flow_events insert batch",
	"persist pending notification",
}

// localDBTimeoutMessages son mensajes que ya dicen, sin atributo de error, que la base local no
// llegó a tiempo.
var localDBTimeoutMessages = []string{"bucle de fondo: la pasada venció su plazo"}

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
func isLocalDBError(msg, errText string) bool {
	for _, mark := range mysqlErrorMarks {
		if strings.Contains(errText, mark) {
			return true
		}
	}
	if (strings.Contains(errText, "context deadline exceeded") || strings.Contains(errText, "context canceled")) &&
		hasAnyPrefix(msg, localDBMessages) {
		return true
	}
	return hasAnyPrefix(msg, localDBTimeoutMessages)
}

// errorText devuelve el texto del atributo «error» o «err» del registro (o de los fijados con With).
func errorText(pre []slog.Attr, r slog.Record) string {
	var text string
	take := func(a slog.Attr) bool {
		if a.Key == "error" || a.Key == "err" {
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
}

// suppress cuenta el error y dice true si el modo está abierto (el error no sale).
func (d *downMode) suppress(msg string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.open {
		return false
	}
	d.counts[msg]++
	return true
}

// LocalDBChanged recibe del disyuntor de la base local que abrió o cerró (dbbreaker.OnChange). Al
// abrir sale UN aviso y los errores de la base local dejan de salir (se cuentan); al cerrar sale el
// resumen. No bloquea ni escribe al log: lo llama quien acaba de fallar una escritura.
func (h *AlertHandler) LocalDBChanged(open bool, at time.Time) {
	d := h.down
	d.mu.Lock()
	if open == d.open {
		d.mu.Unlock()
		return
	}
	var body string
	if open {
		d.open, d.since, d.lastReminder, d.counts = true, at, at, make(map[string]int)
		body = fmt.Sprintf("🔴 <b>Base local del bot no responde desde %s.</b>\nEl bot no puede atender; Néctar reintenta solo. "+
			"Revisar el servidor (disco, MySQL).", at.Format("15:04:05"))
	} else {
		body = downSummary(d.counts, at.Sub(d.since))
		d.open, d.counts = false, nil
	}
	d.mu.Unlock()
	go h.sendBlocking(withTimestamp(body, at))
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
		fmt.Fprintf(&b, "\n• %d × %s", r.n, escapeHTML(r.msg))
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

// maybeRemind recuerda, cada downReminderEvery, que la base local sigue caída.
func (h *AlertHandler) maybeRemind(now time.Time) {
	d := h.down
	d.mu.Lock()
	if !d.open || now.Sub(d.lastReminder) < downReminderEvery {
		d.mu.Unlock()
		return
	}
	d.lastReminder = now
	total := 0
	for _, n := range d.counts {
		total += n
	}
	body := fmt.Sprintf("🔴 <b>Base local del bot. Sigue caída (%s).</b>\nErrores silenciados hasta ahora: %d",
		minutesText(now.Sub(d.since)), total)
	d.mu.Unlock()
	go h.sendBlocking(withTimestamp(body, now))
}

// sendBlocking encola un aviso del modo esperando sitio hasta downNoticeWait.
func (h *AlertHandler) sendBlocking(msg string) {
	t := time.NewTimer(downNoticeWait)
	defer t.Stop()
	select {
	case h.ch <- msg:
	case <-t.C:
	}
}
