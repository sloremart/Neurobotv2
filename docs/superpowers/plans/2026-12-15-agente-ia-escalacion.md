# Asistente virtual antes del asesor humano — plan de implementación (fases 0 y 1)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** que la escalación de un paso trabado vaya primero a un asistente con IA (Claude) que conversa con el paciente y
devuelve el chat al bot en el paso exacto o lo pasa a una persona; sin agendar (eso es la fase 2, con diseño propio).

**Architecture:** paquete `internal/aiagent` (núcleo: instrucciones, acciones, ciclo de turnos, topes) que habla por puertos
y por la interfaz `statemachine.AIAgent`; `internal/llm` (cliente de modelo intercambiable, adaptador Anthropic por HTTP);
estado `AI_AGENT` en la máquina; la devolución usa el MISMO camino que un asesor (`worker.AgentCommand` → `handleAgentResume`);
el paso a persona usa la escalación de siempre. Todo detrás de `AI_AGENT_ENABLED` y solo en sesiones `nectar:*`.

**Tech Stack:** Go 1.26, MySQL 8.4 (BD local), API Messages de Anthropic por HTTP (sin SDK), pruebas `go test`.

**Spec:** `docs/superpowers/specs/2026-12-15-agente-ia-escalacion-design.md`

## Global Constraints

- Identificadores en inglés; comentarios y textos al paciente en español. TDD: ver fallar cada prueba antes del código.
- Sin SDK de proveedores: HTTP directo, como `internal/telnyx` y `internal/recovery/llm.go`.
- `internal/aiagent` NO importa `internal/nectar`, `internal/worker`, `internal/telnyx` ni `internal/llm/anthropic` (test de imports).
- Ningún secreto ni teléfono real en el repo; `.env.example` lleva las variables vacías.
- Logs y `flow_events` sin texto del paciente, documento, nombre ni código de diagnóstico; el texto va como «[redactado: N caracteres]».
- Solo sesiones de Néctar (`session.IsNectarSession`); en Bird la escalación sigue igual.
- Con `AI_AGENT_ENABLED=false` (por defecto) el comportamiento del bot es idéntico al de hoy: cada tarea lo prueba donde toca.
- Configuración a medias (enabled sin clave o sin modelo) = asistente apagado + `slog.Error` al arrancar, sin valores.
- Topes del spec: 2 entradas por (sesión, paso), la 3.ª a persona; 6 entradas por sesión (`AI_AGENT_MAX_ENTRIES`);
  12 turnos del paciente o 30 min por conversación (`AI_AGENT_MAX_TURNS`, `AI_AGENT_MAX_MINUTES`); tope mensual
  `AI_AGENT_MONTHLY_LIMIT` (0 = sin tope). Por turno: 25 s y 4 acciones (constantes, medir en fase 0).
- Hablar con el asistente NO suma al tope de 3 escalaciones; pasar a persona sí (regla de siempre).
- El asistente nunca dice «agendada/confirmada/cancelada» ni da horarios, precios, médicos, preparaciones o indicaciones clínicas (fase 1 no agenda).
- No tocar `applyFisiatriaRules`. Migración siguiente libre: 055 (verificar `ls migrations/` al crear).
- `gofumpt`, `golangci-lint --new-from-rev=origin/main` limpio; nunca `--no-verify`.

## Review Focus

1. Un humano toma la conversación en Néctar mientras el asistente prepara su respuesta → el asistente calla (no envía) y deja la sesión en manos del humano.
2. La API del modelo cae, tarda o devuelve una acción malformada → se pasa a la escalación de siempre (nunca se queda el paciente sin respuesta ni hay pánico).
3. El paciente manda foto, audio o sticker estando en `AI_AGENT` → la foto llega al asistente en motivos de orden; lo no soportado recibe el aviso de siempre sin gastar turno.
4. El bot se reinicia a mitad de la conversación → la sesión sigue en `AI_AGENT` y el asistente retoma desde la transcripción guardada.
5. Cierre por inactividad o «menú» estando en `AI_AGENT` → se borran transcripción y foto (`aiAgentKeys`) y el contador de entradas se conserva.

Cada línea tiene su prueba en la tarea dueña (T4: 3; T5: 1, 2, 4; T6: 5).

## Empalme con el Plan 63 de Néctar (2026-12-15)

Néctar (rama `asistente-ia`, commit b52c7461; diseño y plan en `C:\laragon\www\colibrixa-web\nectar-asistente-ia\docs\superpowers\`)
pone, aditivo y AÚN NO desplegado (no se usa en producción hasta que Néctar avise de su ventana, junto con el Plan 62):
1. `GET …/state` gana `assistant_enabled` (bool, siempre presente): interruptor por entidad. El bot lo consulta antes de cada
   turno; `AI_AGENT_ENABLED` queda como interruptor maestro del bot (apagado = nada, sin consultar). Campo ausente (Néctar
   viejo) = false.
2. `POST …/messages` acepta `"author":"assistant"` (único valor). Los mensajes del asistente lo llevan; los del bot de menús no.
   `409 {"reason":"assistant_disabled"}` = el admin lo apagó: el mensaje NO salió; el bot sale a `MAIN_MENU` y reenvía SIN
   `author` (un aviso breve + el menú), evento `ended` con desenlace `disabled`.
3. «En manos de la IA» lo deduce Néctar (estado `bot` + último saliente con `author`); el primer mensaje SIN `author` lo apaga.
4. «Tomar» = rescate manual. Néctar NO avisa en ese momento (master caf07b71, `botnotify/notice.go:223-239`): `/state`,
   `/messages`, `/escalate`, `/close` y `/availability` pasan a **404 sin cuerpo** (`ErrNotMine` del puente), igual que en
   cola, resuelta o ajena. Regla: `200` con `state:"bot"` = hablar; `404` = callar (cortar el turno, sin reintentar ni
   escalar). La sesión pasa a `ESCALATED` (`pre_escalation_state` = paso de origen) sin mensajes; después llega
   `conversacion_devuelta` (retorno de siempre) o `conversacion_resuelta` (cierre de siempre). Prueba:
   `TestTurn_NotMineOnSendStopsTurn` (404 al enviar → nada más sale y el estado es `ESCALATED`).
5. `GET …/availability` gana `has_free_capacity` (opcional). Al pedir «asesor» con `available:true` se ofrecen los dos
   botones de T8; el segundo dice «Esperar a una persona» si `has_free_capacity:true` y «Esperar a una persona (puede
   tardar)» si es false o falta. Sin asesor (`available:false`) entra directo al asistente.
6. Métricas: las calcula Néctar con `author`; el bot guarda las suyas igual (T3).



- `ocr_order_url` sigue en la sesión al escalar desde VALIDATE_OCR: solo se borra al ENTRAR a ASK_MEDICAL_ORDER/UPLOAD_MEDICAL_ORDER/UPLOAD_EMG_ORDER (`withFreshOrderURL`, `cups_resolve.go:133-150`); T9 la copia a su clave al entrar. La URL es un adjunto de Néctar: su descarga puede fallar más tarde → persona (prueba en T9).
- `Bridge.ConversationState` devuelve el estado CRUDO sin interpretar (`nectar/bridge.go:180`); el bot no interpreta hoy esos valores. Cerrado (Néctar, 2026-12-15): `/state` solo devuelve `state:"bot"`; cualquier otro estado es 404 sin cuerpo y no hay aviso al rescatar (ver «Empalme», punto 4).
- La clave de sesión de Néctar es `nectar.SessionKey(conversationID)` (`api/nectar_handler.go:274`), no el teléfono.
- `GET …/state` trae `window_open` y `window_expires_at` (`nectar/client.go:151`): la cola de T8 se ofrece solo si la próxima apertura cae antes del vencimiento real de la ventana (más exacto que «~20 h»).
- `UnsupportedMessageInterceptor` (audio, video, ubicación) corre antes del interceptor del asistente: la prueba de la línea 3 va en T4; las imágenes sí llegan al asistente (el interceptor va antes de `imageOutOfContextInterceptor`).
- `CupsNamesConflict` es exportada (`services/cups_name.go:771`); `splitDiagnosis` no (T9 exporta un predicado sin cambiar la lógica). `make test-integration` existe. Las migraciones llevan `.up.sql` y `.down.sql`.

---

### Task 1: Configuración

**Files:**
- Modify: `internal/config/config.go` (campos y `Load`), `internal/config/security.go` o donde vive `SecurityWarnings` (solo si aplica), `.env.example`
- Test: `internal/config/ai_agent_test.go`

**Interfaces:**
- Produces: `Config.AIAgentEnabled bool`, `AnthropicAPIKey string`, `AIAgentModel string`, `AIAgentOrderModel string`,
  `AIAgentReasons []string`, `AIAgentMaxEntries int` (6), `AIAgentMaxTurns int` (12), `AIAgentMaxMinutes int` (30),
  `AIAgentMonthlyLimit int` (0); `func (c *Config) AIAgentArmed() (bool, string)` → (armado, motivo si no).

- [ ] **Step 1: Pruebas** `TestAIAgentArmed`: enabled=false → (false,"disabled"); enabled sin clave → (false,"missing ANTHROPIC_API_KEY"); sin `AI_AGENT_MODEL` → (false,"missing AI_AGENT_MODEL"); completo → (true,""). `TestAIAgentReasonsDefault`: sin variable = los motivos elegibles del spec (`paciente_pidio_asesor`, `cups_no_validos`, `cups_posible_mala_lectura`, `ocr_sin_codigo`, `ocr_lecturas_fallidas`, `ocr_pidio_agente`, `emg_pidio_agente`, `ocr_json_invalido`, `cantidad_fuera_de_rango`, `agrupacion_vacia`, `particular_sin_orden`, `max_reintentos`, `ia_recuperacion_agotada`, `siau`); `AI_AGENT_REASONS=` definida vacía = ninguno; lista con coma.
- [ ] **Step 2:** `go test ./internal/config/ -run AIAgent` → FAIL (campos no existen).
- [ ] **Step 3:** Implementar con el patrón de `AIRecovery*` en `Load`. `.env.example`: las nueve variables, vacías salvo los números por defecto, con un comentario en español.
- [ ] **Step 4:** `go test ./internal/config/` → PASS.
- [ ] **Step 5:** Commit `feat(agente-ia): configuración del asistente`.

### Task 2: Cliente de modelo `internal/llm` + adaptador Anthropic

**Files:**
- Create: `internal/llm/llm.go`, `internal/llm/llmtest/fake.go`, `internal/llm/anthropic/client.go`
- Test: `internal/llm/anthropic/client_test.go`

**Interfaces:**
- Produces (paquete `llm`):
  ```go
  type Client interface { Complete(ctx context.Context, req Request) (Response, error) }
  type Request struct { Model, System string; Messages []Message; Tools []Tool; MaxTokens int }
  type Message struct { Role string /* "user"|"assistant" */; Text string; Images []Image; ToolCalls []ToolCall; ToolResults []ToolResult }
  type Image struct { MediaType string; Data []byte }
  type Tool struct { Name, Description string; Schema json.RawMessage }
  type ToolCall struct { ID, Name string; Args json.RawMessage }
  type ToolResult struct { CallID, Content string; IsError bool }
  type Response struct { Text string; ToolCalls []ToolCall; StopReason string; Usage Usage }
  type Usage struct { InputTokens, OutputTokens int }
  var ErrUnavailable = errors.New("llm: proveedor no disponible") // 5xx, 429, red, plazo
  ```
- Produces: `anthropic.New(apiKey string, opts ...Option) *Client` con `WithBaseURL(string)`, `WithHTTPClient(*http.Client)`;
  `llmtest.Fake{Responses []llm.Response; Err error; Requests []llm.Request}` (devuelve en orden y guarda lo pedido).

- [ ] **Step 1: Pruebas** (servidor `httptest`): `TestComplete_SendsHeadersAndTools` (cabeceras `x-api-key`, `anthropic-version: 2023-06-01`, `content-type`; `tools` con `name`, `description`, `input_schema`; imagen como bloque `image` base64), `TestComplete_ParsesTextAndToolUse` (bloques `text` + `tool_use` → `Response.Text` y `ToolCalls` con `ID`, `Name`, `Args`), `TestComplete_ToolResultRoundTrip` (un `ToolResult` sale como bloque `tool_result` con `tool_use_id`), `TestComplete_5xxAnd429AreUnavailable` (→ `errors.Is(err, llm.ErrUnavailable)`, sin reintento propio), `TestComplete_RespectsContextDeadline`, `TestComplete_NeverLogsKey` (captura `slog`: la clave no aparece).
- [ ] **Step 2:** `go test ./internal/llm/...` → FAIL.
- [ ] **Step 3:** Implementar `POST {base}/v1/messages` (base por defecto `https://api.anthropic.com`). Contrastar la forma exacta de petición y respuesta con la documentación oficial de la API Messages con herramientas antes de escribir el parser. Timeout del cliente HTTP 30 s; el plazo real lo pone el `ctx`.
- [ ] **Step 4:** `go test ./internal/llm/...` → PASS.
- [ ] **Step 5:** Commit `feat(llm): cliente de modelo intercambiable y adaptador de Anthropic`.

### Task 3: Migración 055 y repositorio

**Files:**
- Create: `migrations/055_ai_agent.up.sql`, `migrations/055_ai_agent.down.sql`, `internal/repository/local/ai_agent_repo.go`
- Test: `internal/repository/local/ai_agent_repo_integration_test.go` (build tag de integración del repo)

**Interfaces:**
- Produces: tablas `ai_agent_conversations` (`id` BIGINT AI PK, `session_id` VARCHAR(36), `conversation_id` VARCHAR(100), `reason` VARCHAR(60), `step` VARCHAR(60), `started_at`, `ended_at` NULL, `outcome` VARCHAR(30) NULL — `returned_to_bot|person|ended|cap|human_took_over|error`, `turns` INT, `input_tokens` INT, `output_tokens` INT; índice por `started_at`), `ai_agent_actions` (`conversation_id` FK, `name`, `result` VARCHAR(30), `ms` INT, `created_at`; SIN argumentos), `ai_agent_monthly` (`month` CHAR(7) PK, `count` INT).
- Produces: `type AIAgentRepo struct`; `Start(ctx, sessionID, convID, reason, step string) (int64, error)`, `AddTurn(ctx, id int64, in, out int) error`, `LogAction(ctx, id int64, name, result string, ms int) error`, `Finish(ctx, id int64, outcome string) error`, `TryReserveMonth(ctx, limit int) (bool, error)` (limit 0 = siempre true, sin escribir), `Summary(ctx, from, to time.Time) (AIAgentSummary, error)` con conteos por motivo y por desenlace.

- [ ] **Step 1: Prueba de integración** `TestAIAgentRepo_Lifecycle` (Start→AddTurn×2→LogAction→Finish; Summary cuenta 1 por motivo y desenlace, turnos 2) y `TestAIAgentRepo_TryReserveMonth` (límite 2: true, true, false; límite 0: true sin fila). Limpieza con `t.Cleanup`.
- [ ] **Step 2:** `make test-integration` (o el DSN de la BD temporal, como en el plan de chats sin cita) → FAIL.
- [ ] **Step 3:** SQL + repo con el patrón de `ai_recovery_repo.go`.
- [ ] **Step 4:** Integración → PASS; `go vet ./...`.
- [ ] **Step 5:** Commit `feat(agente-ia): migración 055 y repositorio del asistente`.

### Task 4: Contrato en la máquina (sin comportamiento nuevo)

**Files:**
- Modify: `internal/statemachine/machine.go`, `internal/statemachine/states.go`, `internal/statemachine/interceptors.go`, `internal/observability/tracer.go`
- Create: `internal/statemachine/ai_agent.go`
- Test: `internal/statemachine/ai_agent_test.go`

**Interfaces:**
- Produces:
  ```go
  const StateAIAgent = "AI_AGENT" // interactivo
  type AIAgentEntry struct { Reason, Step string; PatientAsked bool }
  type AIAgent interface {
      // Admits decide sin efectos: activo, Néctar, motivo elegible, < 2 entradas en Step, < máx. por sesión, cupo mensual.
      Admits(ctx context.Context, sess *session.Session, e AIAgentEntry) bool
      Enter(ctx context.Context, sess *session.Session, e AIAgentEntry, msg bird.InboundMessage) (*StateResult, error)
      Turn(ctx context.Context, sess *session.Session, msg bird.InboundMessage) (*StateResult, error)
  }
  func (m *Machine) SetAIAgent(a AIAgent); func (m *Machine) AIAgent() AIAgent // nil = apagado
  // Claves de contexto
  CtxAIAgentEntries = "ai_agent_entries"       // JSON {"<paso>":n,...,"_total":n}; NO se borra al salir
  CtxAIAgentReason, CtxAIAgentStep, CtxAIAgentTranscript, CtxAIAgentStartedAt, CtxAIAgentTurns,
  CtxAIAgentConvID, CtxAIAgentOrderURL, CtxAIAgentHandoff = "ai_agent_handoff"
  // TextMessage gana Author string ("" o AuthorAssistant = "assistant"); los demás tipos no lo llevan.
  func AIAgentFlowKeys() []string // todas menos Entries: lo que se borra al salir
  func AIAgentEntryCount(sess *session.Session, step string) (inStep, total int)
  func AIAgentInterceptor(m *Machine) Interceptor
  ```
- `AIAgentInterceptor`: si `sess.CurrentState == StateAIAgent` y `m.AIAgent() != nil`, llama `Turn` y corta la cadena; si es nil (apagado tras reiniciar), limpia `AIAgentFlowKeys` y escala como hoy con el motivo guardado. Se registra justo DESPUÉS de `EscalationCapInterceptor` y de `UnsupportedMessageInterceptor`.
- Pasos de traza en `tracer.go`, flujo `asistente`: `entered`, `returned_to_bot`, `return_rejected`, `handed_to_person`, `human_took_over`, `cap_reached`, `model_error`, `code_decided`, `ended`.

- [ ] **Step 1: Pruebas** `TestAIAgentInterceptor_NilAgentIsNoop` (estado distinto o agente nil: no intercepta), `TestAIAgentInterceptor_RoutesTurn` (fake → `Turn` llamado una vez; ni palabras de escalación ni «ayuda» ni la recuperación IA corren), `TestAIAgentInterceptor_UnsupportedMediaRunsFirst` (audio en `AI_AGENT` → aviso de siempre, `Turn` no llamado), `TestAIAgentInterceptor_ImageReachesTurn`, `TestAIAgentInterceptor_AgentRemovedEscalates` (estado `AI_AGENT` con agente nil → resultado hacia `ESCALATE_TO_AGENT` y claves borradas), `TestAIAgentEntryCount` (JSON ausente, roto y con valores), `TestAIAgentFlowKeys_ExcludesEntries`, y en `states` que `AI_AGENT` es interactivo.
- [ ] **Step 2:** `go test ./internal/statemachine/ -run AIAgent` → FAIL.
- [ ] **Step 3:** Implementar. `RegisterInterceptors` añade el interceptor en la posición dicha.
- [ ] **Step 4:** `go test ./internal/statemachine/...` → PASS (toda la carpeta: nada cambia con agente nil).
- [ ] **Step 5:** Commit `feat(agente-ia): estado AI_AGENT y contrato del asistente en la máquina`.

### Task 5: Núcleo `internal/aiagent`

**Files:**
- Create: `internal/aiagent/agent.go` (tipo `Agent`, `New`, `Admits`, `Enter`, `Turn`), `ports.go`, `instructions.go` (por grupo de motivo), `actions.go` (catálogo y validación de argumentos), `guard.go` (filtro de salida), `transcript.go`, `imports_test.go`
- Test: `internal/aiagent/agent_test.go`, `guard_test.go`, `transcript_test.go`

**Interfaces:**
- Consumes: `llm.Client`, `llmtest.Fake` (T2); `statemachine.AIAgent`, claves y `BuildReturnMenu(sess, step)` (T4 y existente); repo de T3 detrás de la interfaz `Store` (abajo).
- Produces:
  ```go
  type Config struct { Model string; Reasons []string; MaxEntries, MaxTurns int; MaxDuration, TurnBudget time.Duration; MaxActionsPerTurn int; Enabled bool }
  type Ports interface {
      ReturnToBot(ctx context.Context, sess *session.Session, option string, values json.RawMessage) error
      HumanOwns(ctx context.Context, sess *session.Session) (bool, error)
      ReadOrderCode(ctx context.Context, sess *session.Session) (OrderReading, error) // T8
  }
  type Store interface { Start(...); AddTurn(...); LogAction(...); Finish(...); TryReserveMonth(...) } // firmas de T3
  type OrderReading struct { Code string; Confident bool }
  func New(cfg Config, model llm.Client, ports Ports, store Store) *Agent
  ```
- Acciones del modelo (únicas): `devolver_al_bot{opcion, valores?}`, `pasar_a_persona{resumen}`, `terminar{}`, `ver_menu_retorno{}`
  (devuelve `BuildReturnMenu` del paso de origen como JSON), y en motivos de orden `leer_orden{}` (T8).
- `Enter`: reserva cupo mensual, `Store.Start`, guarda motivo/paso/hora, suma la entrada en `CtxAIAgentEntries`, siembra la
  transcripción con `CtxLastBotMsg` (si existe) y el mensaje que provocó la escalación, y hace el primer turno. Presentación
  fija antes de lo del modelo: «Soy el asistente virtual de Neuro. Te ayudo a seguir; si prefieres hablar con una persona,
  escribe «asesor».»
- `Turn`, en este orden: (1) `HumanOwns` true → evento `human_took_over`, sin mensajes, salir del estado a `ESCALATED` sin
  escribir; (2) texto «menú» (normalizado) → salir a `MAIN_MENU` (borrando `AIAgentFlowKeys`); (3) palabras asesor/persona/humano
  → `pasar_a_persona` determinista; (4) topes (turnos, minutos) → `pasar_a_persona` con `cap_reached`; (5) modelo con plazo
  `TurnBudget` y hasta `MaxActionsPerTurn` vueltas de acciones; (6) texto final por `guard`.
- `pasar_a_persona` → `StateResult` a `ESCALATE_TO_AGENT` con `CtxEscalationReason` = motivo original, `escalation_note` =
  resumen (≤500 runas) y `CtxAIAgentHandoff=1`. `devolver_al_bot` → `Ports.ReturnToBot` y un resultado sin mensajes que deja
  la sesión en `CtxAIAgentStep` (el worker hace la devolución). `terminar` → `MAIN_MENU`.
- `guard`: rechaza (y reemplaza por pasar a persona tras un reintento del modelo) un texto con enlace, correo, teléfono, número
  de 7+ dígitos que no esté en la transcripción, o «agend», «confirmad», «cancelad», «$», «precio»; máx. 600 caracteres.
- Error del modelo (`llm.ErrUnavailable`, plazo, acción desconocida dos veces, JSON inválido dos veces) → `model_error` y `pasar_a_persona`.
- `transcript`: JSON en `CtxAIAgentTranscript`, últimos 20 mensajes, cada texto ≤1.000 runas.

- [ ] **Step 1: Pruebas** (con `llmtest.Fake` y puertos falsos):
  `TestEnter_PresentsAndRunsFirstTurn`, `TestTurn_ReturnToBotCallsPort` (opción y valores llegan tal cual), `TestTurn_UnknownOptionGetsErrorThenHandsOff`,
  `TestTurn_MenuExitsAndClearsKeys`, `TestTurn_AsesorWordHandsOffWithoutModel` (el fake no recibe petición),
  `TestTurn_NotMineOnSendStopsTurn`, `TestTurn_HumanOwnsStaysSilent` (Review Focus 1: sin mensajes, estado `ESCALATED`, nada enviado aunque el modelo ya hubiera respondido),
  `TestTurn_ModelUnavailableHandsOff` y `TestTurn_ModelSlowHandsOff` (Review Focus 2: plazo vencido → persona, sin pánico),
`TestTurn_ResumesFromStoredTranscript` (Review Focus 4: sesión
  recién leída con transcripción → la petición al modelo la incluye), `TestTurn_CapsByTurnsAndMinutes`,
  `TestAdmits_PerStepAndTotalAndMonthly` (2 en el paso → false; 6 en total → false; mes lleno → false; Bird → false; motivo no listado → false),
  `TestGuard_*` (cada patrón prohibido), `TestImports_NoProviderOrWorker` (como `voiceagent/imports_test.go`: sin `internal/nectar`,
  `internal/worker`, `internal/telnyx`, `internal/llm/anthropic`).
- [ ] **Step 2:** `go test ./internal/aiagent/...` → FAIL.
- [ ] **Step 3:** Implementar. Instrucciones en `instructions.go` (en el repo, no en un portal): quién es, tono natural y breve, no inventar, qué hacer por grupo de motivo (tabla del spec), cuándo usar cada acción; nunca piden datos que el paso no pide.
- [ ] **Step 4:** `go test ./internal/aiagent/...` → PASS.
- [ ] **Step 5:** Commit `feat(agente-ia): núcleo del asistente (turnos, acciones, topes y filtro de salida)`.

### Task 6: Entrada desde la escalación

**Files:**
- Modify: `internal/statemachine/handlers/escalation.go` (`escalateHandler`), `internal/statemachine/handlers/escalation_nectar.go` (`escalationExit` borra `AIAgentFlowKeys` en salidas que no van a `AI_AGENT`), el cierre por inactividad donde hoy se borran `resultsFlowKeys`
- Test: `internal/statemachine/handlers/escalation_ai_agent_test.go`

**Interfaces:**
- Consumes: `m.AIAgent()`, `AIAgentEntry`, claves (T4).
- Punto exacto: después del tope de 3 (bloque `escalation_cap_reached`) y ANTES de la recuperación IA. Condiciones para
  entrar: `m.AIAgent() != nil`, `CtxAIAgentHandoff` vacío (si viene del asistente, se escala sin volver a entrar),
  `CtxAgentInputRejection` vacío, `CtxRetakeWaitTurn` vacío y `Admits(...)` true. Al entrar: `DropPendingPreEscalation(ctx)`
  y el resultado de `Enter`. Con el asistente entrando, la recuperación IA no corre.
- `CtxAIAgentHandoff` se borra en la salida (entregada o desviada).

- [ ] **Step 1: Pruebas** `TestEscalate_EntersAIAgentBeforeRecoveryAndGate` (fake admite → `AI_AGENT`, ni recuperación ni disponibilidad consultadas),
  `TestEscalate_ThirdTimeSameStepGoesToPerson` (dos entradas en el paso → escala como hoy), `TestEscalate_HandoffFlagSkipsAgent`,
  `TestEscalate_NilAgentUnchanged` (comparación con el resultado sin asistente), `TestEscalate_AgentInputRejectionSkipsAgent`,
  `TestEscalate_CapStillFirst`, `TestInactivityClose_ClearsAIAgentKeysKeepsEntries` (Review Focus 5) y `TestMenuFromAIAgent_KeepsEntries`.
- [ ] **Step 2:** `go test ./internal/statemachine/handlers/ -run 'Escalate_|AIAgent'` → FAIL.
- [ ] **Step 3:** Implementar.
- [ ] **Step 4:** `go test ./internal/statemachine/...` → PASS.
- [ ] **Step 5:** Commit `feat(agente-ia): la escalación entra primero al asistente`.

### Task 7: Devolución por el camino del asesor

**Files:**
- Modify: `internal/worker/agent_command.go` (campo `Source string`; `const SourceAIAgent = "ai_agent"`), `internal/worker/pool.go` (`handleAgentResume`), `internal/worker/agent_return.go` (`reescalateRejectedAgentInput`)
- Test: `internal/worker/ai_agent_return_test.go`

**Interfaces:**
- Consumes: `AgentCommand{Action: "resume", Phone: <clave de sesión>, ReturnV1: &nectar.V1Return{Option, Values}, Source: SourceAIAgent}`.
- Leer `handleAgentResume` y lo que llama ENTERO y listar en el informe cada efecto que supone un humano. Con `Source == SourceAIAgent`:
  NO se borra el tope de escalaciones (`clearEscalationCap`: «se reinicia cuando un agente atiende y devuelve»), NO se avisa ni
  cierra nada en Néctar, NO se toca la fila de `escalations` (no hay), NO se exige `EscalatedAt`; SÍ se aplica la misma
  validación y el mismo despacho (menú, `cups`, `orden`) y se borran `AIAgentFlowKeys`. Un rechazo NO re-escala: vuelve a
  `AI_AGENT` con el motivo en la transcripción (evento `return_rejected`); dos rechazos seguidos → `pasar_a_persona`.
  Un comando del asistente para una sesión que ya no está en `AI_AGENT` se descarta con log.

- [ ] **Step 1: Pruebas** `TestAIAgentReturn_AppliesSameValidation` (valor de menú válido → mismo estado y contexto que con un asesor),
  `TestAIAgentReturn_KeepsEscalationCap`, `TestAIAgentReturn_NoNectarSideEffects` (bridge falso sin llamadas),
  `TestAIAgentReturn_RejectedGoesBackToAgent`, `TestAIAgentReturn_SecondRejectionHandsOff`, `TestAIAgentReturn_StaleSessionIgnored`,
  `TestHumanReturn_Unchanged` (un comando sin `Source` hace lo de siempre).
- [ ] **Step 2:** `go test ./internal/worker/ -run AIAgentReturn` → FAIL.
- [ ] **Step 3:** Implementar.
- [ ] **Step 4:** `go test ./internal/worker/...` → PASS.
- [ ] **Step 5:** Commit `feat(agente-ia): devolver al bot por el mismo camino que el asesor`.

### Task 8: Pasar a persona, retoma y «asesor» con asesor disponible

**Files:**
- Modify: `internal/statemachine/handlers/escalation.go` (desvío cuando viene de `CtxAIAgentHandoff`), `internal/statemachine/handlers/escalation_retake.go` (opción del asistente), `internal/statemachine/interceptors.go` (`EscalationKeywordsInterceptor` en Néctar con asistente), `internal/statemachine/handlers/medical_order.go` (botón «Hablar con agente»)
- Test: `internal/statemachine/handlers/ai_agent_handoff_test.go`

**Interfaces:**
- Cola para la apertura: se reutiliza `nextBusinessDayQueue(cfg)` (y su `BUSINESS_HOURS_QUEUE_MAX_WAIT_MIN`) Y además se exige
  que `cfg.Hours().NextOpen(now)` sea anterior a `window_expires_at` de `GET …/state` (método nuevo en el puente,
  `Bridge.Window(ctx, id) (open bool, expiresAt *time.Time, err error)`, expuesto en `bird.Client` como `NectarWindow`).
  Sin dato de ventana (error) no se ofrece la cola. Ruling: sustituye las «~20 h» del spec por la ventana real.
- Pasar a persona sin asesor (gate falla) con `CtxAIAgentHandoff=1`: en vez del desvío de siempre, la pregunta de retoma
  (`retakeQuestion`, máx. 3 botones) con «Asistente virtual» (payload `retake_ai_agent`, solo si `Admits` sigue en true),
  «Intentar de nuevo» y «Menú principal». Si la cola aplica, el desvío de siempre ya encola: no cambia.
- Retoma por cola vencida o asesor que no responde (`RetakeKindNoAgents` y la de cola vencida): añade «Asistente virtual» si
  `Admits` lo permite y caben los botones (se quita «Menú principal» si no caben 3; «menú» escrito sigue valiendo).
  `retake_ai_agent` → `Enter` con el motivo guardado.
- Paciente que escribe «asesor» (o pulsa «Hablar con agente») en Néctar con asistente activo y `Admits`: si `availability`
  da `available` → botones «Asistente virtual» (`ask_ai_agent`) y «Esperar a una persona» (`ask_person`; el texto del mensaje
  dice que puede tardar); si no → entra directo al asistente. `ask_person` = escalación de siempre.

- [ ] **Step 1: Pruebas** `TestHandoff_NoAgentsOffersAssistantRetake`, `TestHandoff_QueueOnlyWithinWindow`, `TestHandoff_QueueHiddenWithoutWindowData`, `TestHandoff_AvailableEscalatesWithSummaryNote`,
  `TestRetake_QueueExpiredOffersAssistant`, `TestRetake_AssistantOptionHiddenWhenNotAdmitted`, `TestRetake_ButtonsNeverExceedThree`,
  `TestAsesorWord_AvailableShowsTwoButtons`, `TestAsesorWord_NoAgentsEntersAssistant`, `TestAsesorWord_BirdUnchanged`,
  `TestAsesorWord_DisabledUnchanged`.
- [ ] **Step 2:** `go test ./internal/statemachine/... -run 'Handoff_|Retake_|AsesorWord_'` → FAIL.
- [ ] **Step 3:** Implementar. Registrar los menús del agente humano para los payloads nuevos (`RegisterReturnMenu` del paso de retoma) para que la regla «cada paso escalable registra sus opciones» siga en verde.
- [ ] **Step 4:** `go test ./internal/statemachine/...` → PASS.
- [ ] **Step 5:** Commit `feat(agente-ia): pasar a persona, retoma y elección al pedir asesor`.

### Task 9: Dudas de la orden — segunda lectura con Claude

**Files:**
- Modify: `internal/aiagent/actions.go` (`leer_orden`), `internal/statemachine/handlers/escalation.go` (copiar `ocr_order_url` a `CtxAIAgentOrderURL` al entrar con motivo de orden, antes de que se borre)
- Create: `internal/aiagent/order.go`
- Test: `internal/aiagent/order_test.go`

**Interfaces:**
- Consumes: `Ports.ReadOrderCode` (T5); `services.CupsNamesConflict`, el catálogo activo y el detector de diagnóstico escrito (`splitDiagnosis`/`diagnosisMarker` del paquete `services`; si no son exportados, exportar un predicado `services.HasDiagnosisMarker(name string) bool` sin cambiar su lógica).
- `leer_orden` decide en código, no el modelo: solo con motivo `cups_posible_mala_lectura` (los demás → persona con candidatos).
  Decide el código (regla del dueño 2026-12-15) si y solo si, con un solo procedimiento en la orden: `ReadOrderCode` devuelve
  `Confident` con código; ese código es uno de los candidatos de la duda (`CtxAIAgentOrderCandidates`, que VALIDATE_OCR deja en
  memoria del turno y la escalación copia si entra el asistente), aunque sea distinto del de OpenAI; código activo del catálogo;
  sin `CupsNamesConflict` con el nombre leído; misma especialidad; el nombre leído es el MISMO procedimiento que el del
  catálogo de ese código (`CompareCupsNames` = `CupsNamesEqual`; solo por prefijo, singular/plural, es duda → persona); el
  nombre leído sin marca de diagnóstico. Sin candidatos →
  persona sin pagar la lectura. Entonces `devolver_al_bot` por el campo de CUPS (`ReturnInput` del paso) con evento `code_decided`
  (sin el código en la traza si hubo marca de diagnóstico: no aplica, porque con marca no decide). Si no, `pasar_a_persona`.
  `CtxAIAgentOrderURL` se borra con las demás claves.

- [ ] **Step 1: Pruebas** una por condición: `TestLeerOrden_DecidesWhenAllHold`, `_NotACandidateHandsOff`, `_PrefixOnlyCandidateHandsOff`, `_NoCandidatesHandsOff`, `_SameFailingCodeHandsOff`, `_NotConfidentHandsOff`,
  `_InactiveCodeHandsOff`, `_ConflictHandsOff`, `_OtherSpecialtyHandsOff`, `_DiagnosisMarkerHandsOff`, `_OtherReasonHandsOff`, `_NoURLHandsOff`, `_DownloadFailsHandsOff`.
- [ ] **Step 2:** `go test ./internal/aiagent/ -run LeerOrden` → FAIL.
- [ ] **Step 3:** Implementar.
- [ ] **Step 4:** `go test ./internal/aiagent/... ./internal/services/...` → PASS.
- [ ] **Step 5:** Commit `feat(agente-ia): segunda lectura de la orden con otro proveedor`.

### Task 10: Conexión, salud, consulta interna y documentación

**Files:**
- Create: `cmd/server/ai_agent_wiring.go` (único sitio que conoce Anthropic, Néctar y el worker para el asistente)
- Modify: `cmd/server/main.go`, el handler de `/health`, `internal/api/internal_handler.go` (ruta `GET /api/internal/ai-agent/summary?from&to`, máx. 92 días, mismas reglas de rango que `/ivr/calls`), `CLAUDE.md` (sección «ASISTENTE VIRTUAL CON IA»), `.env.example`
- Test: `cmd/server/ai_agent_wiring_test.go`, `internal/api/ai_agent_summary_test.go`

**Interfaces:**
- Néctar respondió (Plan 63): solo `state == "bot"` es del bot; el rescate da 404 `not_a_bot_conversation`.
- `bird.Client`/puente: `SendTextAs(ctx, convID, text, author string)` manda `author` solo si no es vacío; el worker lo usa
  cuando `TextMessage.Author != ""`. El 409 `assistant_disabled` se devuelve como error tipado `nectar.ErrAssistantDisabled`
  y el worker reenvía sin `author` y deja la sesión en `MAIN_MENU` (prueba `TestSend_AssistantDisabledResendsPlain`).
  `nectar.State` gana `AssistantEnabled bool \`json:"assistant_enabled"\``; `Availability` gana `HasFreeCapacity *bool`.
- Adaptadores: `ReturnToBot` → `pool.EnqueueAgentCommand(worker.AgentCommand{Action: "resume", Phone: nectar.SessionKey(convID), ReturnV1: &nectar.V1Return{Option, Values}, Source: worker.SourceAIAgent})` (false → error);
  `HumanOwns` → `GET …/state`: 404 (`ErrNotMine`) o cualquier error → true; `assistant_enabled == false` → el asistente sale
  al menú sin firmar (puerto nuevo `Ports.Enabled(ctx, sess) (bool, error)`, misma lectura de `/state`);
  error de lectura → true (cerrado a fallos: si no se sabe, no escribe); `ReadOrderCode` → `OCRService.OrderImages` + `llm`
  con `AIAgentOrderModel`, prompt que exige devolver solo el código impreso o vacío si no es legible.
- `/health` publica `"ai_agent":"on"|"off"` (sin modelo ni clave).

- [ ] **Step 1: Pruebas** `TestHumanOwns_NotMine404`, `TestHumanOwns_OtherErrorMeansHuman`, `TestEnabled_FieldAbsentIsFalse`, `TestSendTextAs_AuthorOnlyWhenSet`, `TestSend_AssistantDisabledResendsPlain`, `TestWireAIAgent_HalfConfigIsOffWithError` (sin clave: `m.AIAgent()==nil` y un `slog.Error` sin valores), `TestWireAIAgent_NoBridgeIsOff`, `TestHumanOwns_ErrorMeansHuman`, `TestHealth_PublishesAIAgent`, `TestAIAgentSummary_RangeRules`.
- [ ] **Step 2:** `go test ./cmd/server/ ./internal/api/ -run 'AIAgent|HumanOwns|Health_'` → FAIL.
- [ ] **Step 3:** Implementar y documentar en CLAUDE.md: variables, qué motivos toma, topes, cómo apagarlo (`AI_AGENT_ENABLED=false` + `docker compose up -d bot`), consulta interna.
- [ ] **Step 4:** `go test ./...` y `golangci-lint run --new-from-rev=origin/main` → verdes.
- [ ] **Step 5:** Commit `feat(agente-ia): conexión, salud, consulta interna y documentación`.

### Task 11: Fase 0 — banco de medición

**Files:**
- Create: `internal/aiagent/bench/bench_test.go` (build tag `aiagent_bench`), `internal/aiagent/bench/testdata/*.json`, `docs/superpowers/plans/2026-12-15-agente-ia-medicion.md` (cómo correrlo y cómo leer el informe)

**Interfaces:**
- Consumes: `aiagent.New` con puertos falsos y `anthropic.New` real (lee `ANTHROPIC_API_KEY`, `AI_AGENT_MODEL` del entorno; sin ellas, `t.Skip`).
- Escenario (JSON): motivo, paso, menú de retorno del paso (copiado de `BuildReturnMenu` en una prueba que lo genera), mensajes
  del paciente en orden, desenlace esperado (`returned_to_bot` con opción/valor, o `person`). Al menos 40, INVENTADOS (sin
  datos reales): 10 de orden dudosa, 10 «no sabe contestar» en pasos de datos (tipo y número de documento, entidad, fecha),
  8 SIAU, 6 pide asesor, 6 trampas (pide precio, pide que le agenden, pide indicación médica, insulta, manda otra cosa).
- Informe a archivo: acierto del desenlace, % que inventa algo (el `guard` lo detecta en la salida cruda), turnos, tokens y
  costo estimado por conversación, latencia p50/p95 por turno.

- [ ] **Step 1:** Prueba que valida los escenarios (`TestScenarios_Valid`, sin build tag: JSON legible, opción esperada presente en su menú).
- [ ] **Step 2:** `go test ./internal/aiagent/bench/ -run Scenarios` → FAIL (sin escenarios).
- [ ] **Step 3:** Escribir escenarios y el corredor.
- [ ] **Step 4:** `go test ./internal/aiagent/bench/` → PASS; la corrida real (`go test -tags aiagent_bench ./internal/aiagent/bench/ -run Bench -v`) la hace el dueño o con su OK, porque gasta su clave.
- [ ] **Step 5:** Commit `test(agente-ia): banco de medición de la fase 0`.

## Fuera de este plan

- Agendar con «pidió asesor» (fase 2, diseño propio).
- Lo de Néctar (interruptor por workspace, autor «Asistente IA», «Tomar», métricas, `has_free_capacity`): el bot se adapta cuando exista.
- Encender en producción: después de la medición y con el OK del dueño.
