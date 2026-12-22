# Caída de la base local — plan de implementación

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** que una caída de la base local (MySQL) del bot haga menos daño: el webhook de Néctar falla rápido y deja de tocar la base, los avisos guardados se despachan al llegar su reintento, Telegram recibe pocos avisos y el log en archivo no pierde líneas en silencio.

**Architecture:** un disyuntor en memoria (`internal/dbbreaker`) alimentado por los fallos reales de las dos escrituras del webhook de Néctar; el handler lo consulta antes de tocar MySQL y el `AlertHandler` de Telegram se suscribe a él. El despacho de avisos se vuelve idempotente dentro de la fila por conversación. Cambios locales en alertas y en el escritor del log.

**Tech Stack:** Go (módulo `github.com/neuro-bot/neuro-bot`), `database/sql` + `go-sql-driver/mysql` v1.8.1, `log/slog`, Docker Compose.

**Spec:** `docs/superpowers/specs/2026-12-21-caida-base-local-design.md`

## Global Constraints

- Identificadores en inglés, comentarios en español. TDD: cada prueba se ve fallar antes del código.
- No se toca la lógica del flujo de agendamiento ni el webhook de Bird/Telnyx.
- Ningún envío nuevo al paciente. Ningún mensaje se pierde ni se procesa dos veces.
- Sin secretos, teléfonos ni datos de pacientes en commits (repo público).
- Pruebas: `go test -p 2 -count=1 <paquetes>` (poca memoria). Sin `--no-verify`.
- Commits terminan con las dos líneas de atribución de la sesión. Nada de push ni merge.
- Valores fijos: 3 fallos seguidos abren; 15 s entre pruebas; prueba sin informe a los 10 s; plazo de escritura del webhook 3 s; `IsPending` 2 s; estado de entrega 8 s y cupo 8; ventana de agrupado 5 min; recordatorio de caída 15 min; `--max-connections=150`.

## Review Focus

1. Disyuntor abierto con la base ya sana y poco tráfico: la primera petición tras 15 s debe pasar y cerrar (Task 1, `TestBreaker_TrialSuccessCloses`).
2. Reintento HTTP y barredor del mismo aviso a la vez, con el mensaje para el NotificationManager: una sola entrega (Task 4, `TestDispatchNectar_HandledNotRedispatched`).
3. Un `context deadline exceeded` de SIESA durante la caída debe llegar a Telegram (Task 6, `TestDownMode_ForeignTimeoutStillSent`).
4. Escritura parcial del log seguida de una buena: dos renglones, no uno pegado (Task 7, `TestWrite_PartialThenGoodKeepsLinesApart`).
5. Petición que Néctar corta antes de los 3 s: la escritura no se cancela con el cliente (Task 2, `TestNotice_WriteNotCancelledByClient`).

---

### Task 1: Disyuntor (`internal/dbbreaker`)

**Files:**
- Create: `internal/dbbreaker/breaker.go`, `internal/dbbreaker/breaker_test.go`

**Interfaces:**
- Produces:
  - `func New(now func() time.Time) *Breaker` (`nil` → `time.Now`)
  - `func (b *Breaker) Allow() bool`, `Success()`, `Failure()`, `Open() bool`
  - `func (b *Breaker) OnChange(fn func(open bool, at time.Time))`
  - `func (b *Breaker) Report(err error)` — `nil` → `Success`; `IsDown(err)` → `Failure`; otro error → nada
  - `func IsDown(err error) bool`
  - constantes `FailuresToOpen = 3`, `TrialEvery = 15 * time.Second`, `TrialTimeout = 10 * time.Second`
  - todos los métodos toleran receptor `nil` (`Allow` → true, `Open` → false, el resto no hace nada)

- [ ] **Step 1: pruebas que fallan** (reloj falso `clock := &fakeClock{}` con `Add`):
  - `TestBreaker_OpensAfterThreeFailures`: 2× `Failure` → `Open()==false`, `Allow()==true`; 3.ª → `Open()==true`, `Allow()==false`.
  - `TestBreaker_SuccessResetsCount`: F, F, S, F, F → cerrado.
  - `TestBreaker_OneTrialAfterWait`: abierto; +14 s `Allow()==false`; +15 s primer `Allow()==true`, segundo `false`.
  - `TestBreaker_TrialSuccessCloses`: tras la prueba, `Success()` → `Open()==false`, `Allow()==true` repetido.
  - `TestBreaker_TrialFailureReopens`: tras la prueba, `Failure()` → abierto; +14 s `Allow()==false`; +15 s `true`.
  - `TestBreaker_TrialWithoutReportGrantsAnother`: prueba concedida, sin informe; +9 s `false`; +10 s `true`.
  - `TestBreaker_OnChangeInOrder`: abrir y cerrar → llamadas `[true, false]`, cada una una vez; una `Failure` estando abierto no avisa.
  - `TestBreaker_NilIsClosed`: `var b *Breaker` → `Allow()`, `!Open()`, `Report(err)` sin pánico.
  - `TestIsDown`: tabla — `context.DeadlineExceeded` (envuelto) true; `context.Canceled` false; `driver.ErrBadConn` true; `mysql.ErrInvalidConn` true; `&mysql.MySQLError{Number:1040}`, 1205, 1213 true; 1062 false; `&net.OpError{}` true; `errors.New("x")` false; `nil` false.
  - `TestBreaker_Report`: `Report(nil)` reinicia; 3× `Report(DeadlineExceeded)` abre; `Report(errors.New("x"))` no cuenta ni reinicia.
- [ ] **Step 2:** `go test -p 2 -count=1 ./internal/dbbreaker/` → FAIL (no compila: paquete vacío).
- [ ] **Step 3: implementar.** Un `sync.Mutex`; estado `closed|open|halfOpen`; `Open()` lee un `atomic.Bool`. `IsDown` usa `errors.Is`/`errors.As` (`*mysql.MySQLError`, `net.Error`). Los avisos de `OnChange` se llaman tras soltar el candado, en el orden en que cambió el estado (cola bajo un segundo mutex de entrega).
- [ ] **Step 4:** `go test -p 2 -count=1 -race ./internal/dbbreaker/` → PASS. (Si `-race` no está disponible en Windows sin cgo, correr sin `-race` y anotarlo.)
- [ ] **Step 5:** commit `feat(dbbreaker): disyuntor de la base local`.

### Task 2: Webhook — plazo propio de las escrituras y disyuntor

**Files:**
- Modify: `internal/api/webhook_handler.go` (campo y setter), `internal/api/nectar_handler.go` (`handleNectarNotice`), `cmd/server/main.go` (crear y conectar)
- Test: `internal/api/nectar_breaker_test.go` (nuevo)

**Interfaces:**
- Consumes: Task 1.
- Produces: `func (h *WebhookHandler) SetLocalDBBreaker(b *dbbreaker.Breaker)`; campo `dbBreaker *dbbreaker.Breaker`; campo `nectarWriteTimeout time.Duration` (0 → 3 s) para que la prueba lo acorte.

- [ ] **Step 1: pruebas que fallan** (reutilizan `newNectarHandler`, `memInbox`, `sinkRecorder`, `newNoticeRequest` y el firmado de `nectar_handler_test.go`):
  - `TestNotice_WriteNotCancelledByClient`: `memInbox` nuevo campo de prueba `onInsert func(ctx context.Context)`; la petición lleva un contexto ya cancelado; el inbox comprueba `ctx.Err()==nil` al insertar. Espera 200 y un mensaje encolado.
  - `TestNotice_WriteTimesOutAt3s`: handler con `nectarWriteTimeout = 30*time.Millisecond`; inbox cuyo insert espera `<-ctx.Done()` y devuelve `ctx.Err()`. Espera 500 y, tras 3 avisos distintos, `h.dbBreaker.Open()==true`.
  - `TestNotice_BreakerOpenReturns503WithoutTouchingDB`: disyuntor abierto (3× `Failure`); inbox que cuenta llamadas. Espera 503, cuerpo `{"status":"retry","reason":"local_db_down"}`, 0 llamadas a `InsertIfNotExists`, 0 mensajes en el sink.
  - `TestNotice_BreakerOpenFourthNoticeAnswersAgent`: aviso `conversacion_abierta_por_agente` con disyuntor abierto → 200 y cuerpo con `"respuesta_va_a":"agent"`, 0 llamadas al inbox.
  - `TestNotice_SuccessfulWriteClosesBreaker`: disyuntor en prueba (abierto + reloj +15 s) → aviso válido → 200, `Open()==false`.
  - `TestNotice_NonDownErrorDoesNotOpen`: inbox que devuelve `errors.New("boom")` 5 veces → 500 las cinco, `Open()==false`.
- [ ] **Step 2:** `go test -p 2 -count=1 -run 'TestNotice_' ./internal/api/` → FAIL.
- [ ] **Step 3: implementar** en `handleNectarNotice`, después del bloque del aviso de versión y antes de `registerNoticeLine`:
  1. si `n.Kind != KindDeliveryStatus` y `!h.dbBreaker.Allow()`: cuarto aviso → `writeNectarReplyToAgent(w)`; otro → 503 con el cuerpo fijo, y `h.warnBreakerRejected()` (un `slog.Warn("nectar: aviso rechazado, la base local no responde", "rejected", n)` como mucho por minuto, contador atómico).
  2. `wctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), h.writeTimeout())`; `registerNoticeLine(wctx, …)` y `InsertIfNotExists(wctx, …)` usan `wctx`; tras cada una `h.dbBreaker.Report(err)`. El cuarto aviso sigue llamando a `handleOpenedByAgent` como hoy (su WAL no cambia).
  3. `cmd/server/main.go`: `localDBBreaker := dbbreaker.New(nil)` junto a la creación de `webhookHandler`; `webhookHandler.SetLocalDBBreaker(localDBBreaker)`.
- [ ] **Step 4:** `go test -p 2 -count=1 ./internal/api/ ./cmd/server/` → PASS (todas, no solo las nuevas).
- [ ] **Step 5:** commit `feat(nectar): el webhook falla rápido y deja de tocar la base caída`.

### Task 3: Webhook — estados de entrega fuera del WAL

**Files:**
- Modify: `internal/api/nectar_handler.go`
- Test: `internal/api/nectar_handler_test.go` (cambiar `TestHandleNectarNotice_DeliveryStatusAckedNotDispatched`), `internal/api/delivery_reset_test.go` (la aserción `isDone` de ~línea 196), `internal/api/nectar_breaker_test.go`

**Interfaces:**
- Produces: campo `deliverySlots chan struct{}` (cupo 8, creado en `NewWebhookHandler`); constante `nectarDeliveryTimeout = 8 * time.Second`; campo de prueba `deliveryDone func()` (nil en producción) llamado al terminar el trabajo de fondo.

- [ ] **Step 1: pruebas que fallan:**
  - `TestDeliveryStatus_NeverTouchesWAL`: inbox con `failing` puesto; aviso `estado_de_entrega` → 200, cabecera `Content-Length: 0`, 0 filas, 0 `MarkDone`.
  - `TestDeliveryStatus_RecordedInBackground`: `deliveryTracker` falso + contacto en caché (`h.nectarContacts.put`); status `read` → tras `deliveryDone`, `RecordSuccess` llamado una vez.
  - `TestDeliveryStatus_DuplicateEventIgnored`: el mismo aviso dos veces → un solo registro.
  - `TestDeliveryStatus_BreakerOpenIsDroppedWith200`: disyuntor abierto → 200 y el tracker sin llamadas.
  - `TestDeliveryStatus_NoSlotIsDropped`: `deliverySlots` lleno → 200 y sin registro.
  - Ajustar las dos pruebas existentes: ya no exigen `isDone`; exigen 0 filas en el WAL.
- [ ] **Step 2:** `go test -p 2 -count=1 -run 'DeliveryStatus|Delivery' ./internal/api/` → FAIL.
- [ ] **Step 3: implementar** `handleDeliveryNotice(w, r, n)`, llamado en `handleNectarNotice` justo antes del bloque del disyuntor de la Task 2 cuando `n.Kind == KindDeliveryStatus`: `claim` → cabecera `Content-Length: 0` + 200 → si `Open()` o sin cupo, fin → goroutine con `context.WithTimeout(context.WithoutCancel(r.Context()), nectarDeliveryTimeout)` que llama a `recordNectarDelivery` y libera el cupo. `dispatchNectar` conserva su `case KindDeliveryStatus` (replay de filas viejas).
- [ ] **Step 4:** `go test -p 2 -count=1 ./internal/api/` → PASS.
- [ ] **Step 5:** commit `fix(nectar): los estados de entrega no pasan por el WAL ni dan error`.

### Task 4: Reintento de un aviso guardado y despacho idempotente

**Files:**
- Modify: `internal/repository/local/inbox_repo.go` (`IsPending`), `internal/api/webhook_handler.go` (interfaz opcional), `internal/api/nectar_handler.go`
- Test: `internal/api/nectar_retry_test.go` (nuevo), `internal/repository/local/inbox_repo_integration_test.go` si existe (build tag `integration`; si no existe, no se crea)

**Interfaces:**
- Produces:
  - `func (r *InboxRepo) IsPending(ctx context.Context, id string) (bool, error)` — `SELECT status FROM message_inbox WHERE id = ?`; sin fila → false.
  - en `api`: `type pendingChecker interface { IsPending(ctx context.Context, id string) (bool, error) }` (aserción de tipo sobre `h.inboxRepo`; si no la cumple, se comporta como hoy).
  - campo `nectarHandled nectarSeen` (reutiliza el tipo: `claim` para anotar; método nuevo `func (s *nectarSeen) has(id string, now time.Time) bool`).
  - constante `nectarPendingCheckTimeout = 2 * time.Second`.

- [ ] **Step 1: pruebas que fallan** (`memInbox` gana `IsPending`: pendiente = está en `rows` y no en `done`; y `failDone error` para que `MarkDone` falle):
  - `TestRetry_PendingRowIsDispatched`: fila insertada a mano en `memInbox` (simula el INSERT tardío), sin despacho previo; llega el aviso → 200 y 1 mensaje en el sink.
  - `TestRetry_DoneRowIsNotDispatched`: fila en `rows` y en `done` → 200, 0 mensajes.
  - `TestRetry_SecondRetryNotDispatchedTwice`: fila pendiente; el aviso llega dos veces → 1 mensaje (lo frena `claim`).
  - `TestRetry_InFlightNotDispatched`: sink que cumple `IsInFlight` → true → 0 mensajes.
  - `TestRetry_IsPendingErrorAcksWithoutDispatch`: `IsPending` devuelve error → 200, 0 mensajes.
  - `TestDispatchNectar_HandledNotRedispatched`: notificador falso con pending y botón válido; `memInbox.failDone` puesto; primer `DispatchNectarNotice` → `GoHandleResponse` 1 vez; segundo `DispatchNectarNotice` del mismo cuerpo → sigue en 1 y se intentó `MarkDone` otra vez.
  - `TestDispatchNectar_EnqueuedIsNotMarkedHandled`: mensaje normal encolado; segundo `DispatchNectarNotice` → el sink lo recibe otra vez (el dedupe es del pool, no de `nectarHandled`).
  - `TestDispatchNectar_SkipsWhenInFlightAfterQueue`: sink con `IsInFlight` true → `dispatchNectar` directo no encola.
- [ ] **Step 2:** `go test -p 2 -count=1 -run 'TestRetry_|TestDispatchNectar_' ./internal/api/` → FAIL.
- [ ] **Step 3: implementar.**
  - Rama `!inserted`: `pending` = `IsPending` con contexto de 2 s (error → false); si `pending && !h.nectarNoticeInFlight(id) && h.nectarSeenIDs.claim(id, now)` → sigue al camino normal (200, flush, `RecordInbound`, `dispatchNectar`); si no → 200. Log `slog.Info("nectar: aviso duplicado (reintento)", "event_id", …, "kind", …, "pending", pending, "dispatched", dispatched)`.
  - `dispatchNectar`, tras `done := h.nectarOrder.enter(...)`: `if h.nectarNoticeInFlight(n.EventID) { return }`; `if h.nectarHandled.has(n.EventID, now) { markDone; return }`. El `slog.Info("nectar: aviso", …)` se mueve después de estas dos guardas.
  - `nectarHandled.claim(n.EventID, now)` en los tres finales propios: lista blanca que descarta, `routeNectarInbound` true, y el cierre común de los kinds sin mensaje ni comando (apertura en replay, estado de entrega, kind desconocido). No en `sink.Enqueue` ni en `enqueueNectarCommand`.
- [ ] **Step 4:** `go test -p 2 -count=1 ./internal/api/ ./internal/repository/local/ ./cmd/server/` → PASS.
- [ ] **Step 5:** commit `fix(nectar): despachar el aviso guardado al llegar su reintento`.

### Task 5: Alertas — agrupar por clase

**Files:**
- Modify: `internal/telegram/alert_handler.go`
- Test: `internal/telegram/alert_class_test.go` (nuevo)

**Interfaces:**
- Produces: `func (h *AlertHandler) classKey(r slog.Record) string` (sustituye a `hashMessage(body)` en `Handle`); `var instanceAttrKeys = map[string]bool{…}` con las 14 claves del diseño; `func normalizeForClass(s string) string`.

- [ ] **Step 1: pruebas que fallan** (cliente falso como en `alert_handler_test.go`):
  - `TestClass_DifferentEventIDsGroup`: 10 `slog.Error("nectar: inbox persist failed", "event_id", uuid_i, "error", "context deadline exceeded")` → 1 mensaje en el canal; tras vencer la ventana (manipulando `dedup[k].sent`) y `cleanupDedup` → un mensaje con «se repitió 9 veces más».
  - `TestClass_DifferentMySQLCodesSplit`: `error` = `Error 1040 (08004): Too many connections` y `Error 1205 (HY000): Lock wait timeout` → 2 mensajes.
  - `TestClass_DifferentTaskSplits`: mismo mensaje, `task` distinto → 2 (igual que `TestAlertHandler_DedupIgnoresTime`).
  - `TestClass_LongNumbersAndUUIDsNormalized`: `error` que solo difiere en un UUID, en un hex de 32 o en un número de 7 dígitos → 1.
  - `TestClass_ShortStatusCodesSplit`: `status 404` y `status 500` → 2.
  - `TestClass_InstanceKeysIgnored`: tabla con cada clave de `instanceAttrKeys` → 1.
  - `TestClass_FirstBodySentWhole`: el mensaje enviado contiene el `event_id` del primer caso.
- [ ] **Step 2:** `go test -p 2 -count=1 -run TestClass_ ./internal/telegram/` → FAIL.
- [ ] **Step 3: implementar.** `classKey` = sha256 de `r.Message` + por cada atributo (los de `h.attrs` y los del registro) que no esté en `instanceAttrKeys`: `key=normalizeForClass(valor como texto)`. `normalizeForClass`: regex UUID → `#`, `[0-9a-fA-F]{16,}` → `#`, `\d{5,}` → `#`. `Handle` usa `classKey(r)`; el resto igual.
- [ ] **Step 4:** `go test -p 2 -count=1 ./internal/telegram/` → PASS (incluidas las existentes).
- [ ] **Step 5:** commit `fix(telegram): agrupar las alertas por clase de error`.

### Task 6: Alertas — modo «base local caída»

**Files:**
- Modify: `internal/telegram/alert_handler.go`, `cmd/server/main.go`
- Create: `internal/telegram/down_mode.go`, `internal/telegram/down_mode_test.go`

**Interfaces:**
- Consumes: `dbbreaker.Breaker.OnChange` (Task 1), `classKey` (Task 5).
- Produces:
  - `type downMode struct` (puntero compartido en `AlertHandler.down`, copiado por `WithAttrs`/`WithGroup`): `open bool`, `since time.Time`, `counts map[string]int`, `lastReminder time.Time`, candado propio.
  - `func (h *AlertHandler) LocalDBChanged(open bool, at time.Time)` — firma compatible con `OnChange`.
  - `func isLocalDBError(msg, errText string) bool`; `var localDBMessages = []string{…}` (prefijos).
  - constantes `downReminderEvery = 15 * time.Minute`, `downNoticeWait = 5 * time.Second`.
  - `localDBMessages` (prefijos exactos, sacados del código): `"nectar: inbox persist failed"`, `"inbox persist failed"`, `"inbox mark done failed"`, `"nectar: no se pudo registrar la línea de la conversación"`, `"inactivity close failed"`, `"inactivity check error"`, `"presencia: escritura fallida"`, `"check expired notifications"`, `"ai agent summary"`, `"bucle de fondo: la pasada venció su plazo"`, `"session error"`, `"stale replay: query failed"`, `"inbox replay"`, `"inbox poison check failed"`, `"inbox cleanup error"`.

- [ ] **Step 1: pruebas que fallan:**
  - `TestIsLocalDBError`: tabla — (`"cualquier cosa"`, `"Error 1040 (08004): Too many connections"`) true; 1205 y 1213 true; `"invalid connection"` true; (`"nectar: inbox persist failed"`, `"context deadline exceeded"`) true; (`"siesa: query failed"`, `"context deadline exceeded"`) false; (`"send message error"`, `"i/o timeout"`) false; (`"bucle de fondo: la pasada venció su plazo, la siguiente arranca normal"`, `""`) true; (`"inbox persist failed"`, `"Error 1406"`) false.
  - `TestDownMode_OpenSendsOneNotice`: `LocalDBChanged(true, t0)` → 1 mensaje que contiene «Base local del bot no responde desde» y la hora `15:04:05` de `t0`.
  - `TestDownMode_SuppressesLocalDBErrors`: abierto; 20 errores de base local con ids distintos → 0 mensajes más; el mapa `dedup` no crece.
  - `TestDownMode_ForeignTimeoutStillSent`: abierto; `slog.Error("siesa: query failed", "error", "context deadline exceeded")` → 1 mensaje.
  - `TestDownMode_CloseSendsSummary`: abierto en `t0`, 7 errores silenciados (5 de un mensaje, 2 de otro), `LocalDBChanged(false, t0+12min)` → 1 mensaje con «Base local de vuelta tras 12 min», «Errores silenciados: 7» y los dos mensajes con su conteo, el de 5 primero.
  - `TestDownMode_NoBurstAfterClose`: tras cerrar, `cleanupDedup` con todo vencido → 0 mensajes.
  - `TestDownMode_ReminderEvery15Min`: abierto; el tic de `Start` con `now = since+15min` → 1 recordatorio «Sigue caída (15 min)»; a los 16 min, ninguno; a los 30, otro. (Función `maybeRemind(now)` llamada desde el ticker; el ticker de `Start` pasa de 10 min a 1 min y `cleanupDedup` sigue corriendo cada 10.)
  - `TestDownMode_SharedAcrossClones`: `h2 := h.WithAttrs(...)`; abrir en `h`; un error de base por `h2` se silencia.
  - `TestDownMode_NoticeNotDroppedWhenChannelFull`: canal lleno; `LocalDBChanged(true, …)`; al vaciar un hueco antes de 5 s, el aviso entra.
  - `TestDownMode_ClosedBehavesAsBefore`: sin abrir, un error de base local sale como siempre.
- [ ] **Step 2:** `go test -p 2 -count=1 -run 'TestDownMode_|TestIsLocalDBError' ./internal/telegram/` → FAIL.
- [ ] **Step 3: implementar.** En `Handle`, tras `inner.Handle` y el filtro de nivel: si `h.down.isOpen()` y `isLocalDBError(r.Message, textoDelAtributoError(r))` → `h.down.count(r.Message)` y `return`. Los tres avisos (inicio, recordatorio, resumen) se arman con `withTimestamp` y se envían con `go h.sendBlocking(msg)` (select con `time.After(downNoticeWait)`). `main.go`: donde se crea `alertHandler`, guardarlo en una variable accesible y, tras crear `localDBBreaker` (Task 2), `localDBBreaker.OnChange(alertHandler.LocalDBChanged)` si Telegram está configurado.
- [ ] **Step 4:** `go test -p 2 -count=1 ./internal/telegram/ ./cmd/server/` → PASS.
- [ ] **Step 5:** commit `feat(telegram): un aviso al caer la base local y otro al volver`.

### Task 7: Log en archivo — contar y avisar lo perdido

**Files:**
- Modify: `internal/logging/file_writer.go`, `cmd/server/main.go` (`initLogger`, `/health`)
- Test: `internal/logging/file_writer_lost_test.go` (nuevo)

**Interfaces:**
- Produces:
  - `func (w *DailyFileWriter) Lost() (int64, time.Time)`
  - `func (w *DailyFileWriter) OnRecovered(fn func(lost int64, from, to time.Time, firstErr string))`
  - campo de prueba `open func(path string) (logFile, error)` con `type logFile interface { io.Writer; io.Closer; Stat() (os.FileInfo, error) }` (por defecto `os.OpenFile`), para inyectar un archivo que falla.
  - `initLogger` devuelve el `*logging.DailyFileWriter` (o nil) para `/health` y para `OnRecovered`.

- [ ] **Step 1: pruebas que fallan** (archivo falso con `failWrites int`, `partial int`):
  - `TestWrite_FailureIsCountedAndSwallowed`: 3 escrituras que fallan → cada `Write` devuelve `(len(p), nil)`; `Lost()` = 3 y la hora de la primera.
  - `TestWrite_RecoveryWritesLossLineFirst`: 2 fallan, la 3.ª funciona → el archivo real tiene, en orden, un renglón JSON con `"msg":"logging: líneas perdidas en el archivo"`, `"lost":2`, `"level":"ERROR"`, `time` que `time.Parse(time.RFC3339Nano, …)` acepta, y luego la 3.ª línea; `Lost()` = 0.
  - `TestWrite_ReopensFileAfterFailure`: tras un fallo, la siguiente escritura llama a `open` otra vez.
  - `TestWrite_PartialThenGoodKeepsLinesApart`: escritura parcial (n < len, err) y luego una buena → el contenido tiene un `\n` entre el trozo y el renglón de pérdida.
  - `TestWrite_RotationFailureIsCounted`: `open` falla al cambiar de día → `(len(p), nil)` y `Lost()` = 1.
  - `TestOnRecovered_CalledOnceOutsideLock`: el callback llama a `w.Write` (se bloquearía si corriera con el candado) y avisa por un canal; se recibe una sola vez con `lost=2`.
  - `TestLost_ZeroWhenHealthy`.
- [ ] **Step 2:** `go test -p 2 -count=1 -run 'TestWrite_|TestOnRecovered_|TestLost_' ./internal/logging/` → FAIL.
- [ ] **Step 3: implementar** según el diseño §4; el callback se lanza con `go fn(...)` tras soltar el candado. `main.go`: `fw.OnRecovered(func(n int64, from, to time.Time, e string) { slog.Error("logging: líneas perdidas en el archivo", "lost", n, "from", from.Format(time.RFC3339), "to", to.Format(time.RFC3339), "error", e) })`; en `/health`, si `fw != nil` y `Lost()` > 0 → `health["log_file"] = "error"` (sin tocar `status`).
- [ ] **Step 4:** `go test -p 2 -count=1 ./internal/logging/ ./cmd/server/` → PASS.
- [ ] **Step 5:** commit `fix(logging): contar y avisar las líneas que el archivo no pudo escribir`.

### Task 8: Conexiones de MySQL y documentación

**Files:**
- Modify: `docker-compose.yml` (`--max-connections=50` → `150`), `CLAUDE.md` (secciones NÉCTAR y ROBUSTEZ)

- [ ] **Step 1:** cambiar el valor en `docker-compose.yml`. Verificar: `grep -n "max-connections" docker-compose*.yml` → `docker-compose.yml: --max-connections=150`, `docker-compose.high-load.yml: --max-connections=200`.
- [ ] **Step 2:** `CLAUDE.md`: (a) en «Estado de entrega»: ya no se cierra fila del WAL; se acusa con 200 sin WAL ni registro de línea y se procesa en segundo plano; (b) en la línea vieja: el registro de línea y el WAL del webhook tienen plazo propio de 3 s; (c) párrafo nuevo en ROBUSTEZ «Base local caída (2026-12-21)»: disyuntor (3 fallos, prueba cada 15 s, 503 `local_db_down`, cuarto aviso «agent»), reintento de fila pendiente, despacho idempotente (`nectarHandled`), alertas por clase y modo caída, log con líneas perdidas y `log_file` en `/health`, `max-connections` 150 y que aplicarlo recrea `db`.
- [ ] **Step 3:** `go build ./... && go vet ./internal/api/ ./internal/telegram/ ./internal/logging/ ./internal/dbbreaker/ ./cmd/server/` → sin salida. `go test -p 2 -count=1 ./internal/... ./cmd/...` → PASS.
- [ ] **Step 4:** commit `chore: más conexiones para la base local y CLAUDE.md al día`.

---

## Correcciones de la refutación del plan (mandan sobre lo de arriba)

**Task 1**
- `Success()` en cualquier estado cierra (la base respondió). `Failure()` estando abierto no alarga los 15 s; en medio abierto reabre. Pruebas: `TestBreaker_SuccessWhileOpenCloses`, `TestBreaker_FailureWhileOpenDoesNotExtend`.
- `-race` no está disponible aquí (sin cgo); lo corre el CI.
- Riesgo anotado: un plazo vencido esperando conexión del pool (base sana pero saturada) cuenta como fallo.

**Task 2**
- `registerNoticeLine` pasa a devolver `(wrote bool, err error)`. Al disyuntor se informa SOLO lo que tocó MySQL: el registro cuando `wrote || err != nil`, y el INSERT siempre (un `!inserted` es éxito).
- `TestNotice_SuccessfulWriteClosesBreaker` se acompaña de `TestNotice_TrialThatFailsKeepsOpen` (medio abierto + inbox que vence el plazo → sigue abierto) y `TestNotice_KnownLineDoesNotResetFailures` (sin línea vieja, 3 INSERT fallidos seguidos abren).
- Un solo `wctx` de 3 s para registro + INSERT (3 s en total).
- Cuarto aviso: `handleOpenedByAgent` recibe `wctx` (su INSERT deja de colgar sin plazo) y su INSERT se informa al disyuntor. Prueba `TestNotice_FourthNoticeInsertHasDeadline`.
- Aviso duplicado en memoria que tomó la prueba del medio abierto y no escribe: la prueba vence sola a los 10 s (aceptado).
- `memInbox` gana `onInsert func(ctx context.Context) error`, contador `inserts`, `failDone error`, contador `doneCalls`. Las pruebas llaman `SetLocalDBBreaker(dbbreaker.New(clock.Now))`.
- Prueba del Warn: `TestNotice_BreakerRejectedWarnsOncePerMinute` (5 rechazos seguidos → un Warn con `rejected=5` al minuto siguiente o uno inmediato y ninguno más: se implementa «el primero sale ya, los demás se cuentan y salen con el siguiente pasado 1 min»).

**Task 3**
- `nectarContact`: si `ctx.Err() != nil` al volver del GET (venció el padre, no Néctar), NO se marca la línea inalcanzable; y la lectura de la línea (`nectarLines.Line`) se acota a 2 s con su propio contexto. Prueba `TestNectarContact_ParentDeadlineDoesNotMarkLineUnreachable`.
- El `ctx` base (`WithoutCancel(r.Context())`) se calcula antes de lanzar la goroutine.
- `TestNectarDeliveryStatus_CountsOnlyTheNumber` (`delivery_reset_test.go`) se ajusta: espera `deliveryDone` tras cada `postNotice` y ya no exige `isDone`.

**Task 4**
- `TestHandleNectarNotice_WALDuplicateAfterRestartIsAcked` se reescribe: tras un reinicio el replay de arranque ya encoló el mensaje → `inFlightSink` con `IsInFlight` true → 0 despachos; comentario al día.
- `nectarSeen.has` comprueba `now.Sub(at) <= nectarSeenTTL`.
- Prueba de integración de `IsPending` en `inbox_repo_integration_test.go` (tag `integration`; no se corre aquí sin DSN: se deja escrita y se dice).
- Aceptado y escrito en el comentario del código: un comando encolado por el replay de arranque no figura en `IsInFlight`; su reintento HTTP lo re-despacha y el worker lo ignora (ya es así).

**Task 5**
- Se normalizan UUID, hex de 16+ y corridas de **7+** dígitos (no 5): `131026` ≠ `132000` y los puertos siguen separando. Prueba `TestClass_MetaCodesSplit`.
- `classKey` usa `a.Value.Resolve()`; un `slog.Group` entra entero como texto.
- `hashMessage` se borra si queda sin uso.

**Task 6**
- Regla exacta de `isLocalDBError(msg, errText)`: (1) `errText` con marca MySQL (`Error 1040`, `Error 1205`, `Error 1213`, `invalid connection`) → true; (2) `errText` con `context deadline exceeded` o `context canceled` Y `msg` con prefijo en `localDBMessages` → true; (3) `msg` con prefijo en `localDBTimeoutMessages` (solo `"bucle de fondo: la pasada venció su plazo"`) → true; si no, false. Sin «bad connection» (también lo da SIESA).
- `localDBMessages` añade `"flow_events insert batch"` y `"persist pending notification"`; quita `"bucle de fondo…"` (va en la otra lista), `"session error"` y `"ai agent summary"` (no comprobado que sean siempre de la base local: salen agrupados, que es el fallo seguro).
- El texto de `error` se saca del atributo `error` o `err`, resuelto.
- `LocalDBChanged` no llama a slog y no bloquea: solo cambia estado y lanza la goroutine de envío.
- Si el bot se apaga con el disyuntor abierto no hay resumen (aceptado; se anota en CLAUDE.md).
- `alertHandler` se declara fuera del `if` en `main.go`.

**Task 7**
- Guarda `if w.current == nil` → cuenta como perdida e intenta reabrir; prueba `TestWrite_SizeRollOpenFailureNoPanic`.
- Se reabre con `rotateLocked(today)`.
- `curSize` suma solo lo escrito de verdad. El renglón propio se arma con `json.Marshal`.
- Línea a stderr: prueba `TestWrite_FirstFailureGoesToStderrOnce` con un `io.Writer` inyectable (`errOut`, por defecto `os.Stderr`).
- `/health`: no se cambia la firma de `healthHandlerWith`; se añade una variable de paquete `logFileLost func() int64` en `cmd/server` (nil = sin dato) que `initLogger` rellena, leída FUERA del bloque cacheado.
- `OnRecovered` en `main` NO emite otro `slog.Error` al archivo duplicado: usa `slog.Error` igualmente (Telegram lo necesita); el duplicado en el archivo se acepta.

**Task 8**
- CLAUDE.md, además: l.~419 (el estado de entrega no registra línea; con el disyuntor abierto 503 / «agent»), l.~576 (`/health` publica `log_file`).
