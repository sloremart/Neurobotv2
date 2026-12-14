// Package scheduler corre las tareas programadas del bot (recordatorios, IVR, lista de espera,
// limpieza y retención) a su hora, con recuperación al arrancar y reintento acotado.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/config"
	"github.com/neuro-bot/neuro-bot/internal/observability"
)

// defaultTaskTimeout es el backstop por-ejecución (N-39): acota una tarea colgada sin matar las
// corridas largas legítimas (los recordatorios diarios sobre volúmenes reales tardan minutos).
const defaultTaskTimeout = 1 * time.Hour

// ErrNothingSent marca el error de una tarea que falló ANTES de su primer envío (p. ej. SIESA no
// respondió al leer las citas). Solo ese error se reintenta: un reintento tras un fallo parcial
// volvería a cobrar los envíos ya hechos.
var ErrNothingSent = errors.New("nothing sent")

// Reintento acotado de una tarea que falló antes de enviar (D-03): cada taskRetryInterval, a lo
// sumo taskMaxRetries veces y nunca después de taskRetryWindow desde su hora programada; manda el
// primer tope que se cumpla. La ventana mantiene el reintento dentro de las ventanas de negocio
// (IVR, WA diurno) y evita que same_day_reminders_HH se solape con la corrida de HH+1.
// Con CONFIRMATION_FOLLOWUP_ENABLED, un recordatorio de las 07:00 reintentado llega a su segundo
// seguimiento después de las 13:00 y ese día queda fuera del IVR.
const (
	taskRetryInterval = 5 * time.Minute
	taskMaxRetries    = 6
	taskRetryWindow   = 30 * time.Minute
)

// retryChain ubica un intento en la cadena de reintentos de una corrida: scheduledAt es el minuto de
// la corrida de su hora y attempt el número de intento (0 = esa corrida).
type retryChain struct {
	scheduledAt time.Time
	attempt     int
}

// runAtKey guarda en el ctx de un reintento la hora programada de su corrida (M-7).
type runAtKey struct{}

// taskNow es el «ahora» desde el que una tarea calcula su franja: en un reintento, la hora
// programada de la corrida que reintenta (M-7), para que la franja no se corra con el reintento; en
// la corrida de su hora y en el catch-up, time.Now() como siempre.
func taskNow(ctx context.Context) time.Time {
	if at, ok := ctx.Value(runAtKey{}).(time.Time); ok {
		return at.In(time.Local)
	}
	return time.Now()
}

// pendingRetry es el próximo reintento programado de una tarea.
type pendingRetry struct {
	task  ScheduledTask
	chain retryChain
	due   time.Time
}

// RunRepo persists the last successful execution of scheduled tasks.
type RunRepo interface {
	GetLastRun(ctx context.Context, taskName string) (time.Time, error)
	SetLastRun(ctx context.Context, taskName string, at time.Time) error
}

// ScheduledTask represents a task that runs at a specific time.
// CatchupMode define si una tarea perdida puede recuperarse al arrancar y bajo qué condición (L14).
type CatchupMode int

// Modos de catch-up de una tarea perdida al arrancar (L14).
const (
	CatchupAlways    CatchupMode = iota // default: recupera a cualquier hora (tareas internas)
	CatchupDaytime                      // recupera solo en ventana diurna (notificaciones WhatsApp)
	CatchupNever                        // nunca recupera (IVR: solo a su hora, tras el WA matutino)
	CatchupNighttime                    // recupera solo fuera de la ventana diurna (trabajo pesado de BD)
)

// lateStartMaxDelay es cuánto después de su hora puede arrancar todavía una tarea cuyo minuto no vio
// ningún tic: un salto del reloj de pared lo salta (D-14). Más tarde ya no se lanza.
const lateStartMaxDelay = 10 * time.Minute

type ScheduledTask struct {
	Name     string
	Hour     int
	Minute   int
	Weekdays []time.Weekday // nil = every day
	Fn       func(ctx context.Context) error
	Catchup  CatchupMode // política de recuperación al arranque (L14); zero-value = CatchupAlways
	// Timeout es el tope propio de la tarea; 0 = el general (defaultTaskTimeout).
	Timeout time.Duration
}

// catchupAllowed decide si una tarea perdida puede recuperarse a la hora dada (L14).
func catchupAllowed(mode CatchupMode, hour int) bool {
	switch mode {
	case CatchupNever:
		return false
	case CatchupDaytime:
		return hour >= config.PatientNoticeStartHour && hour < config.PatientNoticeEndHour
	case CatchupNighttime:
		return hour < config.PatientNoticeStartHour || hour >= config.PatientNoticeEndHour
	default: // CatchupAlways
		return true
	}
}

// Scheduler executes tasks at configured times using a 1-minute ticker.
type Scheduler struct {
	tasks       []ScheduledTask
	timezone    *time.Location
	runRepo     RunRepo // optional — persists run times for crash catch-up
	wg          sync.WaitGroup
	taskTimeout time.Duration

	retryMu sync.Mutex
	retries map[string]pendingRetry // por nombre de tarea (D-03)
}

// NewScheduler creates a new scheduler with the given timezone.
func NewScheduler(tz *time.Location) *Scheduler {
	return &Scheduler{timezone: tz, taskTimeout: defaultTaskTimeout}
}

// SetRunRepo injects the repo for persisting task run times.
func (s *Scheduler) SetRunRepo(repo RunRepo) {
	s.runRepo = repo
}

// SetTaskTimeout sobreescribe el backstop por-ejecución (N-39). <=0 lo ignora.
func (s *Scheduler) SetTaskTimeout(d time.Duration) {
	if d > 0 {
		s.taskTimeout = d
	}
}

// Wait drena las tareas en vuelo hasta `timeout`. Se llama en el apagado, tras cancelar el ctx
// (las tareas paran rápido por N-38), para que ninguna goroutine muera a media escritura ni se
// pierda un last-run ya completado. Devuelve true si todas drenaron a tiempo.
func (s *Scheduler) Wait(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		slog.Warn("scheduler: in-flight tasks did not drain within timeout", "timeout", timeout)
		return false
	}
}

// runTask ejecuta una tarea en su propia goroutine, trackeada por el WaitGroup (N-37) y acotada
// por un timeout por-ejecución (N-39). Persiste el last-run solo si la tarea terminó con éxito.
// chain ubica el intento en su cadena de reintentos; nil en el catch-up, que no se reintenta (ya
// tiene su propia política horaria L14).
func (s *Scheduler) runTask(ctx context.Context, task ScheduledTask, runAt time.Time, label string, chain *retryChain) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				slog.Error("PANIC in "+label,
					"task", task.Name,
					"error", fmt.Sprintf("%v", r),
					"stack", string(debug.Stack()),
				)
			}
		}()

		// N-39: timeout por-ejecución como backstop. Hereda la cancelación del ctx de la app,
		// así que en el apagado la tarea para rápido (sleeps cancelables, N-38).
		timeout := s.taskTimeout
		if task.Timeout > 0 {
			timeout = task.Timeout
		}
		if timeout <= 0 {
			timeout = defaultTaskTimeout // robustez ante construcción por literal
		}
		taskCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		if chain != nil && chain.attempt > 0 {
			taskCtx = context.WithValue(taskCtx, runAtKey{}, chain.scheduledAt)
		}

		slog.Info(label+" starting", "task", task.Name)
		start := time.Now()
		trace := observability.TraceTask(task.Name, runAt.Format("20060102"))
		if err := task.Fn(taskCtx); err != nil {
			elapsed := time.Since(start)
			dur := elapsed.Milliseconds()
			// El choque con otra corrida de los recordatorios en curso (una manual) no es un fallo: Warn,
			// sin task_failed ni aviso a Telegram, y el reintento de siempre por si la otra muere a medias.
			if errors.Is(err, ErrRemindersRunning) {
				// El Warn dice lo que scheduleRetry va a decidir: misma función, mismos criterios.
				_, plan := planRetry(ctx, chain, runAt.Add(elapsed), err)
				slog.Warn(label+": otra corrida en curso", "task", task.Name, "duration_ms", dur,
					"retry", plan == retryScheduled)
				s.scheduleRetry(ctx, task, chain, runAt.Add(elapsed), err)
				return
			}
			slog.Error(label+" failed", "task", task.Name, "error", err,
				"duration_ms", dur)
			attrs := map[string]interface{}{"duration_ms": dur, "retryable": errors.Is(err, ErrNothingSent)}
			if chain != nil {
				attrs["attempt"] = chain.attempt
			}
			if s.scheduleRetry(ctx, task, chain, runAt.Add(elapsed), err) {
				attrs["retries_exhausted"] = true
			}
			observability.Emit(trace, "scheduler", "task_failed", observability.EmitOpts{
				Reason: err.Error(),
				Attrs:  attrs,
			})
			return
		}
		dur := time.Since(start).Milliseconds()
		slog.Info(label+" completed", "task", task.Name,
			"duration_ms", dur)
		observability.Emit(trace, "scheduler", "task_completed", observability.EmitOpts{
			Attrs: map[string]interface{}{"duration_ms": dur},
		})

		// Persistir el last-run con un ctx INDEPENDIENTE y acotado: una tarea que SÍ terminó debe
		// registrar su corrida aunque el apagado esté cancelando el ctx de la app, para no
		// re-ejecutarse (y re-notificar) en el siguiente arranque.
		if s.runRepo != nil {
			// WithoutCancel: deriva del ctx de la app (conserva valores) pero NO se cancela en el
			// apagado, así una tarea que terminó persiste su last-run para no re-ejecutarse.
			pctx, pcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			if err := s.runRepo.SetLastRun(pctx, task.Name, runAt); err != nil {
				slog.Error("persist "+label+" run", "task", task.Name, "error", err)
			}
			pcancel()
		}
	}()
}

// retryPlan es la decisión sobre el reintento de un intento que falló.
type retryPlan int

const (
	retryNone      retryPlan = iota // no se reintenta: sin cadena, apagado o error que ya envió algo
	retryExhausted                  // la cadena se rinde: tope de intentos o fuera de la ventana
	retryScheduled                  // hay reintento
)

// planRetry decide si el intento que terminó en endedAt se reintenta y cuándo. Solo se reintenta un
// error marcado con ErrNothingSent (nada salió: reintentar no duplica envíos), nunca en el apagado
// (ctx cancelado) ni en el catch-up (chain nil). El reintento sale taskRetryInterval después del
// minuto en que terminó el intento, así que un intento colgado que termina fuera de la ventana no se
// reintenta. Lo usan scheduleRetry y el Warn del choque para no divergir.
func planRetry(ctx context.Context, chain *retryChain, endedAt time.Time, err error) (time.Time, retryPlan) {
	if chain == nil || ctx.Err() != nil || !errors.Is(err, ErrNothingSent) {
		return time.Time{}, retryNone
	}
	due := endedAt.Truncate(time.Minute).Add(taskRetryInterval)
	if chain.attempt >= taskMaxRetries || due.After(chain.scheduledAt.Add(taskRetryWindow)) {
		return due, retryExhausted
	}
	return due, retryScheduled
}

// scheduleRetry programa el reintento de un intento que falló (D-03) y devuelve true si la cadena
// se rinde. Lo lanza evaluateTasks en el tick que cumple due: no hay timers ni goroutines que drenar.
func (s *Scheduler) scheduleRetry(ctx context.Context, task ScheduledTask, chain *retryChain, endedAt time.Time, err error) bool {
	due, plan := planRetry(ctx, chain, endedAt, err)
	switch plan {
	case retryNone:
		return false
	case retryExhausted:
		slog.Error("scheduler task retries exhausted", "task", task.Name,
			"attempts", chain.attempt+1, "scheduled_at", chain.scheduledAt, "error", err)
		return true
	}
	next := retryChain{scheduledAt: chain.scheduledAt, attempt: chain.attempt + 1}
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	if s.retries == nil {
		s.retries = make(map[string]pendingRetry)
	}
	s.retries[task.Name] = pendingRetry{task: task, chain: next, due: due}
	slog.Warn("scheduler task retry scheduled", "task", task.Name,
		"attempt", next.attempt, "due", due)
	return false
}

// takeDueRetries saca los reintentos vencidos a now. Uno que vence pero ya no cabe en su ventana
// (el tick llegó tarde) se descarta. Se compara por minuto, la granularidad del tick.
func (s *Scheduler) takeDueRetries(now time.Time) []pendingRetry {
	minute := now.Truncate(time.Minute)
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	var due []pendingRetry
	for name, r := range s.retries {
		if minute.Before(r.due) {
			continue
		}
		delete(s.retries, name)
		if minute.After(r.chain.scheduledAt.Add(taskRetryWindow)) {
			slog.Error("scheduler task retries exhausted: retry outside its window", "task", name,
				"attempt", r.chain.attempt, "scheduled_at", r.chain.scheduledAt)
			continue
		}
		due = append(due, r)
	}
	return due
}

// AddTask registers a task to be executed at the configured time.
func (s *Scheduler) AddTask(task ScheduledTask) {
	s.tasks = append(s.tasks, task)
}

// Start begins the scheduler loop. Blocks until ctx is cancelled.
func (s *Scheduler) Start(ctx context.Context) {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	lastRun := s.startLastRun(time.Now().In(s.timezone))

	for {
		select {
		case <-ctx.Done():
			slog.Info("scheduler stopped")
			return
		case <-ticker.C:
			now := time.Now().In(s.timezone)
			s.evaluateTasks(ctx, now, lastRun)
		}
	}
}

// startLastRun arma el mapa de lastRun al arrancar: lo programado antes de este momento cuenta como
// visto hoy. Eso lo decide RunMissedTasks con el last-run persistido (corrió, ya había corrido o su
// política lo impide); sin esto, el primer tic tras un reinicio lo tomaría por un minuto saltado y
// volvería a enviar lo ya enviado.
func (s *Scheduler) startLastRun(now time.Time) map[string]time.Time {
	lastRun := make(map[string]time.Time, len(s.tasks))
	for _, task := range s.tasks {
		if !now.Before(task.scheduledOn(now)) {
			lastRun[task.Name] = now
		}
	}
	return lastRun
}

// scheduledOn es la hora programada de la tarea en la fecha civil de at.
func (t ScheduledTask) scheduledOn(at time.Time) time.Time {
	return time.Date(at.Year(), at.Month(), at.Day(), t.Hour, t.Minute, 0, 0, at.Location())
}

// RunMissedTasks checks if any tasks should have run today but haven't.
// Only catches up tasks from the current day to avoid running stale historical tasks.
// Call once at startup, before Start().
func (s *Scheduler) RunMissedTasks(ctx context.Context) {
	if s.runRepo == nil {
		return
	}

	now := time.Now().In(s.timezone)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.timezone)

	for _, task := range s.tasks {
		// Check weekday filter
		if task.Weekdays != nil {
			found := false
			for _, wd := range task.Weekdays {
				if wd == now.Weekday() {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}

		// Only catch up if the scheduled time has already passed today
		scheduledToday := time.Date(now.Year(), now.Month(), now.Day(), task.Hour, task.Minute, 0, 0, s.timezone)
		if now.Before(scheduledToday) {
			continue
		}

		// Check DB for last run
		lastRun, err := s.runRepo.GetLastRun(ctx, task.Name)
		if err != nil {
			slog.Error("check missed task", "task", task.Name, "error", err)
			continue
		}

		// If last run was before today, the task was missed
		if !lastRun.Before(today) {
			continue // already ran today
		}

		// L14: política de catch-up. El IVR (CatchupNever) solo corre a su hora (13:00, como
		// seguimiento del WA matutino); recuperarlo tarde llamaría a pacientes fuera de hora y, si el
		// WA acaba de recuperarse en el mismo arranque, justo después del WhatsApp (sin ventana de
		// respuesta). Las notificaciones WA (CatchupDaytime) solo se recuperan en horario diurno.
		if !catchupAllowed(task.Catchup, now.Hour()) {
			slog.Warn("scheduler catch-up: skipped by policy",
				"task", task.Name, "mode", task.Catchup, "hour", now.Hour())
			continue
		}

		slog.Warn("scheduler catch-up: missed task detected",
			"task", task.Name,
			"last_run", lastRun,
			"scheduled_at", scheduledToday,
		)

		s.runTask(ctx, task, time.Now(), "scheduler catch-up", nil)
	}
}

// evaluateTasks checks all registered tasks against the given time and runs matching ones.
// lastRun is updated in place to prevent double execution.
//
// Una tarea toca si ya pasó su hora, hasta lateStartMaxDelay después, y hoy no se lanzó (D-14). Pasado
// su minuto exacto es un arranque tardío, que sigue la política de catch-up (L14): CatchupNever solo
// corre a su minuto.
func (s *Scheduler) evaluateTasks(ctx context.Context, now time.Time, lastRun map[string]time.Time) []string {
	var executed []string

	// D-03: reintentos vencidos de tareas que fallaron antes de enviar. En el apagado no se lanzan.
	if ctx.Err() == nil {
		for _, r := range s.takeDueRetries(now) {
			executed = append(executed, r.task.Name)
			s.runTask(ctx, r.task, now, "scheduler retry", &r.chain)
		}
	}

	for _, task := range s.tasks {
		scheduled := task.scheduledOn(now)
		delay := now.Sub(scheduled)
		if delay < 0 || delay > lateStartMaxDelay {
			continue
		}

		// Check weekday filter
		if task.Weekdays != nil {
			found := false
			for _, wd := range task.Weekdays {
				if wd == now.Weekday() {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}

		// Una vez al día. La vieja guarda de 2 min sobra: el tope de 10 min no cruza la medianoche
		// (now y la hora programada son de la misma fecha), así que la misma fecha lo cubre todo.
		key := task.Name
		if last, ok := lastRun[key]; ok && sameDate(last, now) {
			continue
		}
		label := "scheduler task"
		if delay >= time.Minute {
			if !catchupAllowed(task.Catchup, now.Hour()) {
				continue
			}
			label = "scheduler late start"
			slog.Warn("scheduler: tarea lanzada tarde, su minuto no tuvo tic", "task", task.Name, "scheduled_at", scheduled)
		}
		lastRun[key] = now
		executed = append(executed, task.Name)

		s.runTask(ctx, task, now, label, &retryChain{scheduledAt: scheduled})
	}

	return executed
}

// sameDate dice si dos instantes caen en la misma fecha civil, en la zona de b.
func sameDate(a, b time.Time) bool {
	ay, am, ad := a.In(b.Location()).Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}
