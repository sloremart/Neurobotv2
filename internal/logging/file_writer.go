package logging

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// DailyFileWriter writes to date-stamped log files with automatic rotation.
// Implements io.Writer so it can be used with io.MultiWriter.
type DailyFileWriter struct {
	dir        string
	prefix     string
	retainDays int
	maxBytes   int64 // 0 = sin tope de tamaño (solo rotación diaria)

	mu      sync.Mutex
	current logFile
	curDate string
	curSize int64

	// Líneas que el archivo no pudo escribir (disco lleno, sin permisos, de solo lectura) desde el
	// primer fallo de la racha. El fallo no sube a quien escribe el log: se cuenta y, al volver,
	// se deja un renglón con la cuenta y se avisa.
	lost        int64
	lostN       atomic.Int64 // espejo de lost para LostCount, que no espera al candado
	lostFrom    time.Time
	lostErr     string
	needNewline bool // la última escritura quedó a medias: el renglón siguiente empieza en línea nueva
	onRecovered func(lost int64, from, to time.Time, firstErr string)

	// Sustituibles en las pruebas; nil = os.OpenFile, os.Stderr y time.Now.
	open   func(path string) (logFile, error)
	errOut io.Writer
	now    func() time.Time
}

// logFile es lo que el writer usa de un archivo.
type logFile interface {
	io.Writer
	io.Closer
	Stat() (os.FileInfo, error)
}

// lostLinesMsg es el mensaje del renglón que deja constancia de las líneas perdidas.
const lostLinesMsg = "logging: líneas perdidas en el archivo"

// Lost devuelve cuántas líneas lleva sin poder escribir el archivo y desde cuándo (0 y la hora cero
// si está sano).
func (w *DailyFileWriter) Lost() (int64, time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lost, w.lostFrom
}

// LostCount es la cuenta de Lost sin tomar el candado: con el disco colgado dentro de una escritura,
// /health no se queda esperando.
func (w *DailyFileWriter) LostCount() int64 { return w.lostN.Load() }

// OnRecovered registra a quién avisar cuando el archivo vuelve a escribir tras perder líneas. Se
// llama en su propia goroutine, sin el candado: puede escribir al log.
func (w *DailyFileWriter) OnRecovered(fn func(lost int64, from, to time.Time, firstErr string)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.onRecovered = fn
}

func (w *DailyFileWriter) clock() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}

// noteLostLocked cuenta una línea perdida. La primera de la racha sale a stderr (docker logs), que
// es lo único que queda cuando el archivo no escribe.
func (w *DailyFileWriter) noteLostLocked(err error) {
	w.lost++
	w.lostN.Store(w.lost)
	if w.lost > 1 {
		return
	}
	w.lostFrom = w.clock()
	w.lostErr = err.Error()
	out := w.errOut
	if out == nil {
		out = os.Stderr
	}
	_, _ = fmt.Fprintf(out, "logging: el archivo de log no escribe, las líneas se pierden hasta que vuelva: %v\n", err)
}

// NewDailyFileWriter creates a writer that produces files like <dir>/<prefix>-YYYY-MM-DD.log.
// retainDays controls how many days of log files to keep (0 = keep all).
//
// maxBytes acota el tamaño de UN archivo (0 = sin tope). Con solo rotación diaria, un bucle caliente
// escribe sin freno hasta llenar el disco: el 28-jul-2026 una recursión llevó el archivo del día a
// 7,4 GB en dos horas (~3 MB/s), contra ~30 MB de un día normal. Al superar el tope, el archivo
// actual se archiva como <prefix>-YYYY-MM-DD.NN.log y se empieza uno nuevo, de modo que el nivel
// `debug` —que es el que permite diagnosticar— no sea un riesgo de disco.
func NewDailyFileWriter(dir, prefix string, retainDays int, maxBytes int64) (*DailyFileWriter, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create log dir: %w", err)
	}
	w := &DailyFileWriter{
		dir:        dir,
		prefix:     prefix,
		retainDays: retainDays,
		maxBytes:   maxBytes,
	}
	if err := w.rotate(); err != nil {
		return nil, err
	}
	// Cleanup old files on startup.
	go w.cleanup()
	return w, nil
}

// Write implements io.Writer. Thread-safe, rotates on date change or size limit. Nunca devuelve
// error: slog descartaría el registro igual, y un io.MultiWriter dejaría de escribir a los demás
// destinos. Lo que el archivo no puede escribir se cuenta (Lost) y se intenta reabrir en cada línea.
func (w *DailyFileWriter) Write(p []byte) (int, error) {
	notify := w.write(p)
	if notify != nil {
		go notify()
	}
	return len(p), nil
}

// write hace la escritura con el candado y devuelve, si el archivo acaba de volver, el aviso a lanzar.
func (w *DailyFileWriter) write(p []byte) (notify func()) {
	w.mu.Lock()
	defer w.mu.Unlock()

	now := w.clock()
	today := now.Format("2006-01-02")
	switch {
	case today != w.curDate || w.current == nil || w.lost > 0:
		// Día nuevo, sin archivo (no se pudo abrir) o tras un fallo: se abre de nuevo.
		newDay := today != w.curDate
		if err := w.rotateLocked(today); err != nil {
			w.noteLostLocked(err)
			return nil
		}
		if newDay {
			// #32 (auditoría): limpiar logs viejos en cada rotación diaria, no solo al arranque (en procesos
			// longevos, sin esto crecían sin límite). Async para no sostener el lock.
			go w.cleanup()
		}
	case w.maxBytes > 0 && w.curSize+int64(len(p)) > w.maxBytes:
		if err := w.rollBySizeLocked(today); err != nil {
			w.noteLostLocked(err)
			return nil
		}
	}

	if w.lost > 0 {
		lost, from, firstErr := w.lost, w.lostFrom, w.lostErr
		if err := w.writeLocked(w.lossLine(lost, from, now, firstErr)); err != nil {
			w.noteLostLocked(err)
			return nil
		}
		w.lost, w.lostFrom, w.lostErr = 0, time.Time{}, ""
		w.lostN.Store(0)
		if fn := w.onRecovered; fn != nil {
			notify = func() { fn(lost, from, now, firstErr) }
		}
	}
	if err := w.writeLocked(p); err != nil {
		w.noteLostLocked(err)
	}
	return notify
}

// writeLocked escribe en el archivo actual y suma al tamaño solo lo escrito de verdad.
func (w *DailyFileWriter) writeLocked(p []byte) error {
	if w.needNewline {
		if _, err := w.current.Write([]byte("\n")); err != nil {
			return err
		}
		w.curSize++
		w.needNewline = false
	}
	n, err := w.current.Write(p)
	w.curSize += int64(n)
	if err != nil && n > 0 {
		w.needNewline = true
	}
	return err
}

// lossLine es el renglón JSON, con la forma de los del log, que deja constancia de lo perdido.
func (w *DailyFileWriter) lossLine(lost int64, from, to time.Time, firstErr string) []byte {
	b, err := json.Marshal(struct {
		Time  time.Time `json:"time"`
		Level string    `json:"level"`
		Msg   string    `json:"msg"`
		Lost  int64     `json:"lost"`
		From  time.Time `json:"from"`
		To    time.Time `json:"to"`
		Error string    `json:"error"`
	}{to, "ERROR", lostLinesMsg, lost, from, to, firstErr})
	if err != nil {
		b = []byte(`{"level":"ERROR","msg":"` + lostLinesMsg + `"}`)
	}
	return append(b, '\n')
}

// rollBySizeLocked archiva el archivo actual con sufijo numérico y abre uno nuevo con el nombre del
// día. El archivo "sin sufijo" es siempre el más reciente, y los sufijos ordenan cronológicamente
// antes que él (.01 < .02 < sin sufijo), que es lo que espera el lector al ordenar por nombre.
func (w *DailyFileWriter) rollBySizeLocked(date string) error {
	if w.current != nil {
		_ = w.current.Close()
		w.current = nil
	}
	live := filepath.Join(w.dir, fmt.Sprintf("%s-%s.log", w.prefix, date))
	archived := filepath.Join(w.dir, fmt.Sprintf("%s-%s.%02d.log", w.prefix, date, w.nextArchiveSeq(date)))
	if err := os.Rename(live, archived); err != nil {
		// Si el rename falla (permisos, archivo en uso), seguir escribiendo en el archivo actual es
		// preferible a perder logs: se reabre y se sigue, aunque supere el tope.
		return w.rotateLocked(date)
	}
	return w.rotateLocked(date)
}

// nextArchiveSeq devuelve el siguiente número de secuencia libre para el día dado.
func (w *DailyFileWriter) nextArchiveSeq(date string) int {
	matches, err := filepath.Glob(filepath.Join(w.dir, fmt.Sprintf("%s-%s.*.log", w.prefix, date)))
	if err != nil {
		return 1
	}
	return len(matches) + 1
}

// Close closes the current log file.
func (w *DailyFileWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.current != nil {
		return w.current.Close()
	}
	return nil
}

// Dir returns the log directory path.
func (w *DailyFileWriter) Dir() string { return w.dir }

// Prefix returns the filename prefix.
func (w *DailyFileWriter) Prefix() string { return w.prefix }

func (w *DailyFileWriter) rotate() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.rotateLocked(w.clock().Format("2006-01-02"))
}

func (w *DailyFileWriter) rotateLocked(date string) error {
	if w.current != nil {
		_ = w.current.Close()
		w.current = nil // si abrir falla, no queda un archivo cerrado como actual
	}
	path := filepath.Join(w.dir, fmt.Sprintf("%s-%s.log", w.prefix, date))
	open := w.open
	if open == nil {
		open = func(path string) (logFile, error) {
			return os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644) //nolint:gosec // la ruta la arma el writer con su directorio y su prefijo
		}
	}
	f, err := open(path)
	if err != nil {
		return fmt.Errorf("open log file %s: %w", path, err)
	}
	w.current = f
	w.curDate = date
	// El archivo puede venir con contenido (reinicio del bot a mitad del día): el tope de tamaño se
	// mide sobre lo que YA tiene, no desde cero, o un proceso que reinicia mucho nunca rotaría.
	w.curSize = 0
	if st, err := f.Stat(); err == nil {
		w.curSize = st.Size()
	}
	return nil
}

func (w *DailyFileWriter) cleanup() {
	if w.retainDays <= 0 {
		return
	}
	cutoff := time.Now().AddDate(0, 0, -w.retainDays)
	entries, err := os.ReadDir(w.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(w.dir, e.Name()))
		}
	}
}
