# IVR de recordatorios por Telnyx — plan de implementación

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Segundo proveedor de IVR (Telnyx Call Control) elegido por `IVR_PROVIDER`, con la llamada conducida por el bot, grabación en Telnyx + servidor de Neuro y constancia consultable; Bird sigue igual por defecto.

**Architecture:** `internal/telnyx` es el transporte (API v2 y verificación de webhooks, sin negocio). `internal/ivr` es el motor: marca con cupos, conduce la conversación por los eventos y entrega la tecla a `NotificationManager.HandleVoiceGatherResult`, que ahora devuelve el resultado real para decirlo. Las grabaciones las maneja `ivr.RecordingService` sobre la tabla `ivr_recordings`.

**Tech Stack:** Go (stdlib `net/http`, `crypto/ed25519`), MySQL local (`neuro_bot`), golang-migrate (carpeta `migrations/`).

**Spec:** `docs/superpowers/specs/2026-12-02-ivr-telnyx-design.md` (aprobado 2026-12-02; confirmación de la cancelación aprobada por el dueño).

## Global Constraints

- `IVR_PROVIDER` por defecto `bird`; con `bird` el comportamiento es byte a byte el de hoy (Bird: otra tecla ≠1 sigue cancelando).
- Valor de `IVR_PROVIDER` distinto de `bird`/`telnyx` → `log.Fatalf` en `config.Load` (como `AGENTS_SOURCE`).
- `IVR_PROVIDER=telnyx` sin `TELNYX_API_KEY`, `TELNYX_PUBLIC_KEY`, `TELNYX_CONNECTION_ID` o `TELNYX_FROM_NUMBER` → IVR apagado + `slog.Error` al arrancar (no fatal).
- `TELNYX_ACCOUNT_VERIFIED` ≠ `true` con proveedor telnyx → entrada en `SecurityWarnings` (WARN, no fatal).
- Por defecto: `TELNYX_VOICE=AWS.Polly.Mia-Neural`, `TELNYX_BASE_URL=https://api.telnyx.com`, `TELNYX_MAX_CONCURRENT=2`, `IVR_RECORDINGS_DIR=/data/ivr-recordings`, `IVR_RECORDING_TELNYX_DAYS=30`, `IVR_RECORDING_LOCAL_DAYS=365`.
- Dial: `timeout_secs: 30`, `time_limit_secs: 120`, `record: "record-from-answer"`, `record_format: "mp3"`, `record_channels: "single"`.
- Gather: `valid_digits: "0123456789*#"`, `minimum_digits: 1`, `maximum_digits: 1`, `maximum_tries: 1`, `timeout_millis: 10000`, `terminating_digit: ""`.
- Webhook: `POST /api/webhooks/telnyx/voice`; firma Ed25519 sobre `"{telnyx-timestamp}|{cuerpo crudo}"`, tolerancia ±5 min; firma mala → 401; evento repetido (mismo `data.id`, TTL 1 h) → 200 sin efecto.
- Identificadores en inglés, comentarios en español (regla del repo). Nunca llaves ni teléfonos en código o tests (usar `+573000000000` y llaves generadas en el test).
- Commits con lefthook (nunca `--no-verify`); formatear solo los archivos tocados (`gofmt` + `go run mvdan.cc/gofumpt@latest -w <archivos>`); errcheck: `defer func() { _ = x.Close() }()`.
- Textos de la llamada (exactos, español neutro):
  - `NoticeText` = «Esta llamada puede ser grabada.»
  - `MenuText` = «Para confirmar tu cita, oprime 1. Para cancelarla, oprime 2.»
  - `ConfirmCancelText` = «Para confirmar la cancelación, oprime 2 otra vez. Si prefieres conservar y confirmar tu cita, oprime 1.»
  - `WaitText` = «Un momento, por favor.»
  - `ConfirmedText` = «¡Gracias! Tu cita quedó confirmada. Si necesitas las preparaciones, escríbenos por WhatsApp a este mismo número. Hasta pronto.»
  - `CancelledText` = «Listo, tu cita fue cancelada. Si quieres agendar de nuevo, escríbenos por WhatsApp. Hasta pronto.»
  - `ErrorText` = «No pudimos registrar tu respuesta en este momento. Te contactaremos por WhatsApp. Hasta pronto.»
  - `NoKeyText` = «No recibimos tu respuesta. Te escribiremos por WhatsApp. Hasta pronto.»
  - Saludo = el de `bird.Client.PlaceCall` hoy («Hola %s, te hablamos desde %s para recordarte tu cita el día %s a las %s[ en la dirección %s].»).

## Review Focus

1. Webhook `call.gather.ended` repetido o desordenado (Telnyx no garantiza orden): la cita se confirma/cancela UNA vez y el paciente oye un solo resultado.
2. El paciente cuelga mientras SIESA aplica (tras oprimir 1 o el segundo 2): la respuesta se aplica igual y no hay bucle de comandos fallidos contra una llamada colgada.
3. Nunca se cancela sin el segundo 2: timeout, otra tecla o colgar en la pregunta de confirmación dejan la cita intacta.
4. `call.hangup` que nunca llega: el cupo de marcado se libera a los 150 s y la tanda sigue.
5. Grabación: enlace vencido (403 de S3) → enlace nuevo con `GetRecording`; la retención jamás borra la copia de Telnyx sin copia local.

---

### Task 1: Configuración y guarda de salida compartida

**Files:**
- Modify: `internal/config/config.go` (campos + `Load`), `internal/config/security_warnings.go`, `internal/bird/client.go:1305-1320`, `.env.example`
- Test: `internal/config/ivr_provider_test.go`, `internal/config/security_warnings_test.go`, `internal/bird/guard_outbound_call_test.go`

**Interfaces:**
- Produces:
  - `config.Config` campos: `IVRProvider string`, `TelnyxAPIKey`, `TelnyxPublicKey`, `TelnyxConnectionID`, `TelnyxFromNumber`, `TelnyxVoice`, `TelnyxBaseURL string`, `TelnyxMaxConcurrent int`, `TelnyxAccountVerified bool`, `IVRRecordingsDir string`, `IVRRecordingTelnyxDays`, `IVRRecordingLocalDays int`.
  - `func parseIVRProvider(raw string) (string, error)` (vacío → `"bird"`), constantes `IVRProviderBird = "bird"`, `IVRProviderTelnyx = "telnyx"`.
  - `func (c *Config) TelnyxConfigured() bool` (las cuatro obligatorias presentes).
  - `func (c *Client) GuardOutboundCall(to string) error` en `bird`: devuelve `ErrIVRNotificationsDisabled`, `ErrOutboundNotWhitelisted` o `ErrSendRateLimited` en ese orden (lo que hoy hace el inicio de `PlaceCall`); `PlaceCall` la llama.

- [ ] **Step 1: Tests que fallan**
  - `TestParseIVRProvider`: `""`→`bird`, `"bird"`, `"telnyx"`, `" Telnyx "`→`telnyx`; `"twilio"` → error.
  - `TestTelnyxConfigured`: falso si falta cualquiera de las cuatro.
  - `TestSecurityWarnings_TelnyxNotVerified`: proveedor telnyx + `TelnyxAccountVerified=false` → un aviso que contiene `TELNYX_ACCOUNT_VERIFIED`; con `true` o proveedor bird → ninguno nuevo.
  - `TestGuardOutboundCall`: con IVR apagado → `ErrIVRNotificationsDisabled`; fuera de lista blanca → `ErrOutboundNotWhitelisted`; dentro → `nil`. Y `PlaceCall` con IVR apagado sigue devolviendo `ErrIVRNotificationsDisabled` (regresión).
- [ ] **Step 2:** `go test ./internal/config/ ./internal/bird/ -run 'IVRProvider|TelnyxConfigured|TelnyxNotVerified|GuardOutboundCall'` → FAIL (no compila).
- [ ] **Step 3:** Implementar. `Load` lee las variables con los valores por defecto de Global Constraints y hace `log.Fatalf("IVR_PROVIDER inválida: %v", err)` como `AGENTS_SOURCE`. `.env.example`: bloque comentado «IVR por Telnyx» con cada variable vacía y una línea de qué es.
- [ ] **Step 4:** Mismo comando → PASS; `go test ./internal/config/ ./internal/bird/` → PASS.
- [ ] **Step 5:** Commit `feat(ivr): configuración de Telnyx y guarda de salida compartida`.

### Task 2: Cliente de Telnyx y verificación de webhooks

**Files:**
- Create: `internal/telnyx/client.go`, `internal/telnyx/webhook.go`
- Test: `internal/telnyx/client_test.go`, `internal/telnyx/webhook_test.go`

**Interfaces:**
- Produces:
  - `func NewClient(baseURL, apiKey string, hc *http.Client) *Client` (hc nil → timeout 15 s, `CheckRedirect` que devuelve `http.ErrUseLastResponse`).
  - `type DialRequest struct { ConnectionID, To, From, ClientState, CommandID string; TimeoutSecs, TimeLimitSecs int; Record bool }`
  - `func (c *Client) Dial(ctx context.Context, r DialRequest) (callControlID string, err error)`
  - `type GatherRequest struct { Payload, Voice, ClientState, CommandID string; TimeoutMillis int }`
  - `func (c *Client) GatherUsingSpeak(ctx context.Context, callControlID string, g GatherRequest) error`
  - `func (c *Client) Speak(ctx context.Context, callControlID, payload, voice, clientState, commandID string) error`
  - `func (c *Client) Hangup(ctx context.Context, callControlID, commandID string) error`
  - `type Recording struct { ID, MP3URL string; DurationMillis int64 }`; `func (c *Client) GetRecording(ctx context.Context, id string) (Recording, error)`; `func (c *Client) DeleteRecording(ctx context.Context, id string) error`
  - `func (c *Client) Download(ctx context.Context, url string, maxBytes int64, w io.Writer) (int64, error)` (sin la llave de API; solo `https://`; más de `maxBytes` → error)
  - `type APIError struct { Status int; Code string }` (Code = primer `errors[].code`); `var ErrCallLimit` (403 con código `D1`, `errors.Is`).
  - `func VerifyWebhook(body []byte, h http.Header, publicKeyB64 string, now time.Time) error`
  - `type Event struct { ID, Type, CallControlID, ClientState, Digits, Status, HangupCause, RecordingID, RecordingMP3URL string; DurationMillis int64; OccurredAt time.Time }`; `func ParseEvent(body []byte) (Event, error)` (lee `data.event_type`, `data.id`, `data.payload.*`; `recording_urls.mp3`; `client_state` queda en base64 tal cual).

- [ ] **Step 1: Tests que fallan** (servidor `httptest`)
  - `TestDial_SendsSpecFields`: el cuerpo trae `connection_id`, `to`, `from`, `timeout_secs:30`, `time_limit_secs:120`, `record:"record-from-answer"`, `record_format:"mp3"`, `record_channels:"single"`, `command_id`, `client_state`; encabezado `Authorization: Bearer <llave>`; devuelve `data.call_control_id`.
  - `TestGather_SendsSpecFields`: `valid_digits:"0123456789*#"`, `minimum_digits:1`, `maximum_digits:1`, `maximum_tries:1`, `timeout_millis:10000`, `terminating_digit:""`, `voice`, `payload`.
  - `TestCommand_Retries5xxOnceWithSameCommandID`: 502 y luego 200 → éxito, 2 llamadas, mismo `command_id`; 422 → error sin reintento; dos 502 → error.
  - `TestDial_CallLimit`: 403 `{"errors":[{"code":"D1"}]}` → `errors.Is(err, ErrCallLimit)`.
  - `TestDownload_NoAuthHeaderAndSizeCap`: la descarga no lleva `Authorization`; cuerpo > tope → error; URL `http://` → error.
  - `TestVerifyWebhook`: con una llave generada (`ed25519.GenerateKey`) firma `ts|body` → nil; cuerpo alterado → error; timestamp a 6 min → error; encabezados vacíos → error.
  - `TestParseEvent`: muestras de `call.answered`, `call.gather.ended` (digits `"1"`, status `valid`), `call.hangup` (`hangup_cause:"normal_clearing"`), `call.recording.saved` (`recording_id`, `recording_urls.mp3`).
- [ ] **Step 2:** `go test ./internal/telnyx/` → FAIL.
- [ ] **Step 3:** Implementar con `net/http` y `encoding/json`; cuerpos JSON con `omitempty` salvo `terminating_digit` (debe viajar `""`).
- [ ] **Step 4:** `go test ./internal/telnyx/` → PASS.
- [ ] **Step 5:** Commit `feat(telnyx): cliente de Call Control y verificación de webhooks`.

### Task 3: Resultado real de la respuesta y registro de llamada ampliado

**Files:**
- Modify: `internal/notifications/manager.go` (`HandleVoiceGatherResult`, `CallTracker`), `internal/repository/local/call_repo.go`, `internal/api/webhook_handler.go` (ignora el retorno)
- Create: `migrations/053_ivr_telnyx.up.sql`, `migrations/053_ivr_telnyx.down.sql`
- Test: `internal/notifications/voice_outcome_test.go`, `internal/repository/local/call_repo_integration_test.go` (build tag `integration`)

**Interfaces:**
- Produces:
  - `type VoiceOutcome string` con `VoiceConfirmed="confirmed"`, `VoiceCancelled="cancelled"`, `VoiceError="error"`, `VoiceNoKey="no_key"`, `VoiceUnknownCall="unknown_call"`, `VoiceTestCall="test"`.
  - `func (m *NotificationManager) HandleVoiceGatherResult(callID, keys string) VoiceOutcome` (mismo comportamiento; devuelve el resultado; `takePending` fallido → `VoiceUnknownCall`; sin cambio de semántica de teclas).
  - `type VoiceCaller interface { PlaceCall(to string, params map[string]string) (string, error) }` en `notifications`.
  - `CallTracker` gana `UpdateCallDetails(ctx context.Context, callID string, d CallDetails) error` con `type CallDetails struct { Provider, Keys, HangupCause string; AnsweredAt *time.Time; DurationSec *int }` (campos vacíos/nil no se tocan); `CallRepo` lo implementa.
  - Migración 053: `communication_calls` → `bird_call_id VARCHAR(255)`, columnas `provider VARCHAR(10) NULL`, `dtmf_keys VARCHAR(10) NULL`, `hangup_cause VARCHAR(40) NULL`, `answered_at TIMESTAMP NULL`; tabla `ivr_recordings` (`call_id VARCHAR(255) PK`, `telnyx_recording_id VARCHAR(64) NOT NULL UNIQUE`, `appointment_id VARCHAR(50) NULL`, `local_path VARCHAR(255) NULL`, `bytes BIGINT NULL`, `duration_ms BIGINT NULL`, `recorded_at TIMESTAMP NOT NULL`, `downloaded_at`, `telnyx_deleted_at`, `local_deleted_at TIMESTAMP NULL`, `attempts INT NOT NULL DEFAULT 0`, `last_error VARCHAR(255) NULL`, índices por `recorded_at` y `downloaded_at`). Down revierte todo.

- [ ] **Step 1: Tests que fallan**
  - `TestHandleVoiceGatherResult_ReturnsOutcome`: con los dobles que ya usa `voice_gather_test.go`: `"1"` y confirmación ok → `VoiceConfirmed`; `"1"` con `ConfirmBlock` que falla → `VoiceError`; `"2"` ok → `VoiceCancelled`; `""` → `VoiceNoKey`; callID desconocido → `VoiceUnknownCall`; llamada de prueba → `VoiceTestCall`.
  - Integración `TestCallRepo_UpdateCallDetails`: inserta, actualiza `Provider="telnyx"`, `Keys="1"`, `HangupCause="normal_clearing"` y lee las columnas; un id de 120 caracteres entra.
- [ ] **Step 2:** `go test ./internal/notifications/ -run ReturnsOutcome` → FAIL.
- [ ] **Step 3:** Implementar; los llamados de Bird (`webhook_handler.go`) descartan el retorno con `_ =`.
- [ ] **Step 4:** `go test ./internal/notifications/ ./internal/api/` → PASS; con Docker arriba: `make test-integration` (o `go test -tags integration ./internal/repository/local/ -run CallRepo`) → PASS.
- [ ] **Step 5:** Commit `feat(ivr): resultado real de la respuesta y registro de llamada ampliado (migración 053)`.

### Task 4: Motor de la llamada (`internal/ivr`)

**Files:**
- Create: `internal/ivr/engine.go` (marcado, cupos, tabla de llamadas), `internal/ivr/conversation.go` (eventos), `internal/ivr/texts.go`
- Test: `internal/ivr/engine_test.go`, `internal/ivr/conversation_test.go`

**Interfaces:**
- Consumes: Task 2 (`telnyx.DialRequest`, `GatherRequest`, `Event`, `ErrCallLimit`), Task 3 (`notifications.VoiceOutcome`, `CallDetails`).
- Produces:
  - `type CallAPI interface { Dial(...); GatherUsingSpeak(...); Speak(...); Hangup(...) }` (firmas de Task 2; `*telnyx.Client` la cumple).
  - `type Guard interface { GuardOutboundCall(to string) error }`
  - `type Applier interface { HandleVoiceGatherResult(callID, keys string) notifications.VoiceOutcome; HandleVoiceCallCompleted(callID string) }`
  - `type DetailsTracker interface { UpdateCallDetails(ctx context.Context, callID string, d notifications.CallDetails) error }`
  - `type RecordingSink interface { OnRecordingSaved(ctx context.Context, callID string, ev telnyx.Event) }`
  - `type Config struct { ConnectionID, From, Voice string; MaxConcurrent int; SlotWait, SlotHold, WaitTextAfter time.Duration }` (por defecto 3 min, 150 s, 3 s).
  - `func NewEngine(api CallAPI, guard Guard, cfg Config) *Engine`; `SetApplier(Applier)`, `SetTracker(DetailsTracker)`, `SetRecordings(RecordingSink)`.
  - `func (e *Engine) PlaceCall(to string, params map[string]string) (string, error)` (cumple `notifications.VoiceCaller`).
  - `func (e *Engine) HandleEvent(ev telnyx.Event)` (no bloquea: encola en una goroutine por evento con candado por llamada) y `func (e *Engine) Shutdown(ctx context.Context) error` (espera esas goroutines).
  - `var ErrNoCallSlot`.

Comportamiento (la spec manda; esto fija lo que la spec deja abierto):
- `PlaceCall`: guarda → cupo (espera ≤ `SlotWait`, si no `ErrNoCallSlot`) → `Dial` con `command_id` = UUID v5 de `to|appointment_date|appointment_time|fecha de hoy`; ante `ErrCallLimit` o error 5xx espera 20 s y reintenta, máx. 2; si falla, libera el cupo. Guarda en la tabla: params (saludo armado), etapa `ringing`, intentos 0. El cupo se libera con `call.hangup` o a los `SlotHold`.
- Etapas: `ringing` → (`call.answered`) gather con `NoticeText`+saludo+`MenuText`, etapa `menu`, intento 1.
- `menu` + digits `1` → aplicar `"1"`; `2` → gather `ConfirmCancelText`, etapa `confirm_cancel`, intento 1; otra tecla/`timeout`: intento 1 → gather solo `MenuText` (intento 2); intento 2 → aplicar `""` y decir `NoKeyText`.
- `confirm_cancel` + `2` → aplicar `"2"`; `1` → aplicar `"1"`; otra/`timeout`: intento 1 → repetir `ConfirmCancelText` (intento 2); intento 2 → aplicar `""` + `NoKeyText`. Nunca `"2"` sin el segundo 2.
- Aplicar: corre fuera del candado del evento pero marca la llamada `applying` (un segundo `gather.ended` se ignora); si pasa `WaitTextAfter`, `Speak(WaitText)`; con el resultado, `Speak` del texto (`VoiceConfirmed`→`ConfirmedText`, `VoiceCancelled`→`CancelledText`, `VoiceNoKey`→`NoKeyText`, cualquier otro→`ErrorText`) con `client_state` base64 de `{"s":"final"}`; `UpdateCallDetails` con `Keys`.
- `call.speak.ended` con `client_state` final → `Hangup`.
- `call.hangup` → `Applier.HandleVoiceCallCompleted`, `UpdateCallDetails` (`HangupCause`, duración), libera cupo, borra la entrada. Si la llamada está `applying`, no se cancela el aplicar; los comandos que fallen contra una llamada colgada (422) solo se registran en Debug.
- `call.recording.saved` → `RecordingSink.OnRecordingSaved`.
- Llamada desconocida (reinicio): `gather.ended` `1` → aplicar y decir; `2` → gather `ConfirmCancelText` (crea entrada en `confirm_cancel`); otro evento → `Hangup` (salvo `hangup`/`recording.saved`, que siguen su curso).
- Deduplicación por `ev.ID` (TTL 1 h) antes de todo.

- [ ] **Step 1: Tests que fallan** (dobles: `fakeAPI` que registra comandos, `fakeApplier` con resultado configurable y demora, guarda falsa)
  - `TestPlaceCall_GuardBlocks`: la guarda devuelve error → no hay `Dial`, se devuelve el error.
  - `TestPlaceCall_WaitsForSlot`: `MaxConcurrent=1`; la 2.ª `PlaceCall` espera hasta el `call.hangup` de la 1.ª; con `SlotWait` corto y sin hangup → `ErrNoCallSlot`.
  - `TestPlaceCall_SlotReleasedAfterHold` (Review Focus 4): sin `call.hangup`, tras `SlotHold` (corto en el test) la siguiente marca.
  - `TestPlaceCall_RetriesCallLimit`: `ErrCallLimit` una vez y luego ok → éxito (espera de reintento inyectable en el test).
  - `TestConversation_Confirm`: answered → gather con texto que empieza por `NoticeText` y contiene el saludo y `MenuText`; digits `1` → `Applier("1")`; `Speak(ConfirmedText)` final; speak.ended final → `Hangup`.
  - `TestConversation_CancelNeedsSecondTwo` (Review Focus 3): `2` → gather `ConfirmCancelText`, sin aplicar; `2` → `Applier("2")` + `CancelledText`. Variantes: `1` en confirmación → `Applier("1")`; timeout dos veces → `Applier("")` + `NoKeyText`, nunca `"2"`; hangup en confirmación → solo `HandleVoiceCallCompleted`.
  - `TestConversation_RepeatThenNoKey`: tecla `9` → gather solo `MenuText`; timeout → `Applier("")` + `NoKeyText`.
  - `TestConversation_ErrorOutcomeSaysErrorText`: el applier devuelve `VoiceError` → `ErrorText` (nunca `ConfirmedText`).
  - `TestConversation_DuplicateAndOutOfOrder` (Review Focus 1): el mismo `gather.ended` dos veces (mismo ID) y otro con ID distinto mientras aplica → `Applier` una vez, un solo speak final.
  - `TestConversation_HangupWhileApplying` (Review Focus 2): applier lento; llega `call.hangup` → el applier termina y su resultado queda; el `Speak` que falla (fake devuelve 422) no se reintenta en bucle; la entrada se borra.
  - `TestConversation_WaitText`: applier tarda > `WaitTextAfter` → `Speak(WaitText)` antes del final.
  - `TestConversation_UnknownCall`: `gather.ended` `1` de una llamada no registrada → `Applier("1")` + texto; `call.answered` desconocido → `Hangup`.
- [ ] **Step 2:** `go test ./internal/ivr/` → FAIL.
- [ ] **Step 3:** Implementar. Tiempos inyectables por campos del `Config`/`Engine` para tests rápidos (sin `time.Sleep` largos).
- [ ] **Step 4:** `go test -race ./internal/ivr/` → PASS.
- [ ] **Step 5:** Commit `feat(ivr): motor de la llamada por Telnyx (cupos, menú, confirmación de cancelación, resultado real)`.

### Task 5: Webhook, elección de proveedor y arranque

**Files:**
- Create: `internal/api/telnyx_handler.go`
- Modify: `internal/scheduler/tasks.go` (campo `VoiceCaller notifications.VoiceCaller`, usado en `sendVoiceReminders` en vez de `BirdClient.PlaceCall`), `internal/api/internal_handler.go` (prueba de llamada por `voiceCaller`; errores de Telnyx → 502, `ErrNoCallSlot` → 503), `cmd/server/main.go`, `cmd/server/shutdown.go`
- Test: `internal/api/telnyx_handler_test.go`, `internal/scheduler/voice_caller_test.go`, `cmd/server/ivr_provider_test.go`

**Interfaces:**
- Consumes: Task 1 (config, `GuardOutboundCall`), Task 2 (`VerifyWebhook`, `ParseEvent`, `NewClient`), Task 4 (`NewEngine`, `HandleEvent`, `Shutdown`, `PlaceCall`).
- Produces:
  - `func NewTelnyxHandler(publicKey string, engine EventHandler, now func() time.Time) *TelnyxHandler` con `type EventHandler interface { HandleEvent(telnyx.Event) }`; `func (h *TelnyxHandler) HandleVoice(w http.ResponseWriter, r *http.Request)`: `MaxBytesReader` 1 MiB, verifica, parsea, `HandleEvent`, 200. Firma mala → 401; JSON roto con firma válida → 200 y Warn (no reintenta).
  - `func voiceCallerFor(cfg *config.Config, birdClient *bird.Client, engine *ivr.Engine) notifications.VoiceCaller` en `cmd/server` (telnyx configurado → engine; si no → birdClient).
  - `/health` añade `ivr_provider` (`bird`, `telnyx` u `off` si telnyx sin configurar).

- [ ] **Step 1: Tests que fallan**
  - `TestTelnyxHandler_ValidSignature` → 200 y el engine falso recibe el evento.
  - `TestTelnyxHandler_BadOrStaleSignature` (Review: replay) → 401 y nada llega al engine.
  - `TestVoiceCallerFor`: bird por defecto; telnyx configurado → engine; telnyx a medias → bird NO (IVR apagado: devuelve un caller que siempre da `bird.ErrIVRNotificationsDisabled`) y `ivr_provider=off`.
  - `TestSendVoiceReminders_UsesVoiceCaller`: la tarea llama al `VoiceCaller` inyectado con el teléfono y los params de siempre.
- [ ] **Step 2:** `go test ./internal/api/ ./internal/scheduler/ ./cmd/server/ -run 'Telnyx|VoiceCaller'` → FAIL.
- [ ] **Step 3:** Implementar. `main`: con telnyx configurado crea `telnyx.NewClient`, `ivr.NewEngine` (guarda = `birdClient`), `SetApplier(notifyManager)`, `SetTracker(callRepo)`; ruta `POST /api/webhooks/telnyx/voice`; `Shutdown` del engine en el apagado ordenado junto al del pool (dentro del margen de `stop_grace_period`).
- [ ] **Step 4:** `go test ./internal/api/ ./internal/scheduler/ ./cmd/server/` → PASS.
- [ ] **Step 5:** Commit `feat(ivr): webhook de Telnyx y elección de proveedor del IVR`.

### Task 6: Grabaciones en los dos lados

**Files:**
- Create: `internal/ivr/recordings.go`, `internal/repository/local/ivr_recording_repo.go`
- Modify: `cmd/server/main.go` (servicio + dos bucles con `safeGo`), `docker-compose.yml` (volumen `ivr-recordings` en `/data/ivr-recordings` del bot; `bot-logs-init` hace `chown -R 10001:10001 /app/logs /data/ivr-recordings` con el volumen montado)
- Test: `internal/ivr/recordings_test.go`, `internal/repository/local/ivr_recording_repo_integration_test.go` (tag `integration`)

**Interfaces:**
- Consumes: Task 2 (`GetRecording`, `DeleteRecording`, `Download`, `Event`), Task 3 (tabla `ivr_recordings`), Task 4 (`RecordingSink`).
- Produces:
  - `type RecordingRepo interface { Upsert(ctx, RecordingRow) error; MarkDownloaded(ctx, callID, path string, bytes int64) error; MarkAttempt(ctx, callID, errText string) error; PendingDownloads(ctx, maxAttempts int) ([]RecordingRow, error); DueTelnyxDelete(ctx, before time.Time) ([]RecordingRow, error); MarkTelnyxDeleted(ctx, callID string) error; DueLocalDelete(ctx, before time.Time) ([]RecordingRow, error); MarkLocalDeleted(ctx, callID string) error; Get(ctx, callID string) (*RecordingRow, error) }` y `type RecordingRow struct { CallID, TelnyxRecordingID, AppointmentID, LocalPath, LastError string; Bytes, DurationMs int64; Attempts int; RecordedAt time.Time; DownloadedAt, TelnyxDeletedAt, LocalDeletedAt *time.Time }`; `local.IVRRecordingRepo` la implementa.
  - `func NewRecordingService(api RecordingAPI, repo RecordingRepo, dir string, telnyxDays, localDays int) *RecordingService` con `type RecordingAPI interface { GetRecording; DeleteRecording; Download }`.
  - `OnRecordingSaved(ctx, callID string, ev telnyx.Event)` (fila + descarga inmediata), `RetryDownloads(ctx) error` (enlace nuevo con `GetRecording`, máx. 20 intentos; al 20.º `slog.Error`), `ApplyRetention(ctx, now time.Time) error`, `LocalFile(ctx, callID string) (path string, ok bool, err error)`.
  - Archivo: `<dir>/AAAA/MM/<sha256(callID)[:32]>.mp3` (el `call_control_id` trae `:` y otros caracteres no aptos para nombre), escrito a `.tmp` y `os.Rename`; tope 50 MiB.
  - Bucles en `main`: `RetryDownloads` cada 10 min; `ApplyRetention` al arrancar y cada 24 h.

- [ ] **Step 1: Tests que fallan** (repo en memoria, API falsa, `t.TempDir()`)
  - `TestOnRecordingSaved_DownloadsAndMarks`: el archivo existe con el contenido y la fila queda descargada.
  - `TestRetryDownloads_ExpiredLinkFetchesNew` (Review Focus 5): la URL del evento devuelve 403; `RetryDownloads` pide `GetRecording` y descarga de la URL nueva.
  - `TestRetryDownloads_GivesUpAt20`: tras 20 intentos fallidos la fila sale de pendientes.
  - `TestApplyRetention_NeverDeletesTelnyxWithoutLocal` (Review Focus 5): fila vieja sin descarga → no hay `DeleteRecording`; con descarga → `DeleteRecording` y `MarkTelnyxDeleted`; fila con más de `localDays` → archivo borrado y `MarkLocalDeleted`.
  - Integración `TestIVRRecordingRepo_Lifecycle`: Upsert → PendingDownloads → MarkDownloaded → DueTelnyxDelete/DueLocalDelete por fecha.
- [ ] **Step 2:** `go test ./internal/ivr/ -run Recording` → FAIL.
- [ ] **Step 3:** Implementar; `Engine.SetRecordings(service)` en `main`.
- [ ] **Step 4:** `go test -race ./internal/ivr/` → PASS; integración con Docker → PASS; `docker compose config` sin errores.
- [ ] **Step 5:** Commit `feat(ivr): grabaciones en Telnyx y en el servidor con retención`.

### Task 7: Constancia en la API interna y traza

**Files:**
- Create: `internal/api/ivr_internal.go`
- Modify: `internal/repository/local/call_repo.go` (lecturas), `internal/observability/tracer.go` (catálogo), `internal/ivr/engine.go` / `recordings.go` (emitir), `cmd/server/main.go` (rutas)
- Test: `internal/api/ivr_internal_test.go`, `internal/repository/local/call_repo_integration_test.go`

**Interfaces:**
- Consumes: Task 3 (columnas), Task 6 (`LocalFile`, `Get`).
- Produces:
  - `CallRepo.ListCalls(ctx, from, to time.Time, phone, appointmentID string, limit int) ([]CallRecord, error)` y `CallRepo.DailySummary(ctx, from, to time.Time) ([]CallDaySummary, error)` con `CallRecord{CallID, Phone, AppointmentID, Provider, Status, Result, Keys, HangupCause string; CreatedAt time.Time; AnsweredAt *time.Time; DurationSec *int; HasLocalRecording, HasTelnyxRecording bool}` (LEFT JOIN `ivr_recordings`) y `CallDaySummary{Day string; Calls, Answered, Confirmed, Cancelled, NoKey, Errors, Recordings int}`.
  - Rutas con `INTERNAL_API_KEY`: `GET /api/internal/ivr/calls?from&to[&phone|&appointment_id]` (teléfono enmascarado con `utils.MaskPhone` en la salida; rango máx. 92 días, más = 400), `GET /api/internal/ivr/calls/summary?from&to`, `GET /api/internal/ivr/recordings/{call_id}` (sirve el mp3 local con `audio/mpeg`; si no hay local pero sí en Telnyx, 302 a un enlace fresco de `GetRecording`; si no, 404; cada acceso → `slog.Info("ivr_recording_accessed", call_id, ip)`).
  - Pasos del catálogo `notif_recordatorio`: `ivr_answered`, `ivr_no_key`, `ivr_recording_saved`, `ivr_recording_failed` (más los existentes).

- [ ] **Step 1: Tests que fallan**
  - `TestIVRCalls_RangeAndMask`: 93 días → 400; la respuesta enmascara el teléfono.
  - `TestIVRRecording_ServesLocalOr302Or404`.
  - `TestCatalog` existente (`TestCatalog_CoversEveryEmitInTree`) sigue verde con los pasos nuevos.
  - Integración `TestCallRepo_ListAndSummary`.
- [ ] **Step 2:** `go test ./internal/api/ -run IVR` → FAIL.
- [ ] **Step 3:** Implementar y emitir los pasos desde engine/recordings.
- [ ] **Step 4:** `go test ./...` → PASS (suite completa); integración con Docker → PASS.
- [ ] **Step 5:** Commit `feat(ivr): constancia diaria y grabaciones en la API interna`.

### Task 8: Documentación y verificación final

**Files:**
- Modify: `CLAUDE.md` (sección «IVR POR TELNYX»), `docs/OBSERVABILIDAD.md`, `docs/GUIA-AUDITORIA.md`, `docs/PLAN-PASO-A-NECTAR.md` (nota: el IVR puede salir de Bird Voice con `IVR_PROVIDER=telnyx`)
- Create: `docs/GUIA-TELNYX.md` (alta de cuenta, KYC, Call Control App con webhook `https://app.colibrixa.com/api/webhooks/telnyx/voice`, Outbound Voice Profile con Colombia, número verificado, variables, prueba con `test-voice-call`, volver a Bird)

- [ ] **Step 1:** Escribir los documentos (sin llaves ni teléfonos).
- [ ] **Step 2:** `go vet ./...`, `go test ./...`, `go test -race ./internal/ivr/ ./internal/telnyx/` → PASS; lint del hook en los archivos nuevos.
- [ ] **Step 3:** Commit `docs(ivr): guía de Telnyx y referencias`.
