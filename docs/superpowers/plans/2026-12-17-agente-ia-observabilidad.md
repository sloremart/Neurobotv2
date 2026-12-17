# Observabilidad del asistente con IA — plan de implementación

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** guardar enmascarado y 30 días lo que hace el asistente (mensajes, bloqueados, acciones, causa, costo, tiempos) y leerlo por la API interna y una skill.

**Architecture:** el núcleo (`internal/aiagent`) escribe por `Store` cada mensaje al momento en que lo decide; `local.AIAgentRepo` enmascara y guarda (migración 058); la API interna lee del mismo repositorio y calcula el costo con una tabla de precios compartida; una tarea diaria borra el texto vencido.

**Tech Stack:** Go 1.26, MySQL 8.4 (BD local), golang-migrate, `net/http` (rutas con `PathValue`).

**Spec:** `docs/superpowers/specs/2026-12-17-agente-ia-observabilidad-design.md` (aprobado por el dueño 2026-12-17).

## Global Constraints

- Rama `feat/agente-ia-observabilidad`, worktree `.claude/worktrees/agente-ia-obs`. Nada de push ni merge sin OK del dueño.
- Migración **058** (la 057 es de `feat/agendamiento-eeg`; se renumera al fusionar si hace falta).
- Nunca un documento, celular o correo en claro en la base ni en la API: todo texto guardado pasa por `utils.MaskAIAgentText` dentro del repositorio.
- Un fallo de la bitácora nunca cambia lo que recibe el paciente: `slog.Warn` y sigue. Con `convID == 0` no se escribe nada.
- `ai_agent_actions.detail` solo lleva valores de listas cerradas (opción del menú de retorno, CUPS decidido, número de llamadas); nunca texto libre.
- Texto de los mensajes ≤ 1.000 caracteres (runas), como `maxTranscriptRunes`.
- Retención: `AI_AGENT_TRANSCRIPT_DAYS` (por defecto 30; <1 = 30), tarea 02:40, `CatchupNighttime`.
- API: solo GET, con `INTERNAL_API_KEY`, rango como `summary` (`analyticsRangeFromRequest`, 7 días por defecto, máx. 92), sin teléfono.
- Modelo sin precio = costo `null`, nunca 0.
- Identificadores en inglés, comentarios en español. TDD: ver fallar cada prueba antes de implementar.
- Nunca `--no-verify`. Nunca stagear `.claude/`, `auditoria/`, `bin/`, `cmd/e2e/` ni los otros sin seguimiento.
- Pruebas (Go no está en el host): `MSYS_NO_PATHCONV=1 docker run --rm -v "$(pwd):/app" -w /app -v neurobot-go-mod:/go/pkg/mod -v neurobot-go-build:/root/.cache/go-build golang:1.26.11-alpine go test -p 2 <paquetes>` (abajo, `GOTEST <paquetes>`). Integración: igual con `-e LOCAL_TEST_DSN` y `go test -tags integration ./internal/repository/local/ -run AIAgent`.

## Review Focus

1. Un mensaje con correo y cédula juntos («mi correo es ana.p@x.co y mi cédula 1.000.234.567») → los dos tapados, el CUPS 890274 del mismo texto a la vista (Task 1).
2. Una conversación en la que `Start` falló (`convID == 0`) → el paciente recibe lo mismo y no se intenta ningún INSERT (Task 4).
3. La segunda lectura de la orden que falla o viene rechazada → sus tokens igual se guardan si hubo llamada (Task 4).
4. Filtro `outcome=open` → solo conversaciones con `outcome IS NULL` (Task 5).
5. Conversación con tokens de un modelo sin precio en la tabla → `cost_usd: null`, no la suma parcial (Task 6).

---

### Task 1: Enmascarado del texto del asistente

**Files:**
- Modify: `internal/utils/privacy.go`
- Test: `internal/utils/privacy_test.go`

**Interfaces:**
- Produces: `func MaskEmailsInText(text string) string`; `func MaskAIAgentText(text string) string` (= `MaskEmailsInText(MaskLongDigitRuns(text))`, sin recortar).

- [ ] **Step 1: pruebas que fallan**

```go
func TestMaskEmailsInText(t *testing.T) {
	cases := map[string]string{
		"escríbeme a ana.perez@gmail.com ya": "escríbeme a " + MaskEmail("ana.perez@gmail.com") + " ya",
		"sin correo 890274":                  "sin correo 890274",
		"dos: a@b.co y c_d@e.com.co":         "dos: " + MaskEmail("a@b.co") + " y " + MaskEmail("c_d@e.com.co"),
	}
	for in, want := range cases {
		if got := MaskEmailsInText(in); got != want {
			t.Errorf("MaskEmailsInText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMaskAIAgentText_KeepsCupsMasksDocAndEmail(t *testing.T) {
	got := MaskAIAgentText("mi correo es ana.p@x.co y mi cédula 1.000.234.567, orden 890274")
	if strings.Contains(got, "ana.p@x.co") || strings.Contains(got, "1.000.234.567") || !strings.Contains(got, "890274") {
		t.Fatalf("MaskAIAgentText = %q", got)
	}
}
```

- [ ] **Step 2:** `GOTEST ./internal/utils/` → FAIL (`undefined: MaskEmailsInText`).
- [ ] **Step 3:** implementar con una regexp de correo (`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`) que reemplaza cada coincidencia por `MaskEmail(coincidencia)`; `MaskAIAgentText` compone las dos.
- [ ] **Step 4:** `GOTEST ./internal/utils/` → PASS.
- [ ] **Step 5:** commit `feat(agente-ia): enmascarado del texto que guarda el asistente`.

### Task 2: Tabla de precios compartida

**Files:**
- Create: `internal/aiagent/pricing/pricing.go`, `internal/aiagent/pricing/pricing_test.go`
- Modify: `internal/aiagent/bench/runner.go` (quitar `modelPrice`/`modelPrices`, usar el paquete), las pruebas del banco que los nombren.

**Interfaces:**
- Produces: `type Price struct { Input, Output, CacheWrite, CacheRead float64; Note string }`; `func Lookup(model string) (Price, bool)`; `func Cost(model string, u llm.Usage) (float64, bool)` (USD; false si el modelo no está). Los valores son los de `modelPrices` hoy, sin cambio.

- [ ] **Step 1: prueba que falla**

```go
func TestCost(t *testing.T) {
	got, ok := Cost("claude-opus-5-5", llm.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000, CacheWriteTokens: 1_000_000, CacheReadTokens: 1_000_000})
	if !ok || math.Abs(got-(4+20+5+0.20)) > 1e-9 {
		t.Fatalf("Cost opus = %v, %v", got, ok)
	}
	if _, ok := Cost("modelo-sin-precio", llm.Usage{InputTokens: 1}); ok {
		t.Fatal("un modelo sin precio no tiene costo")
	}
}
```

- [ ] **Step 2:** `GOTEST ./internal/aiagent/pricing/` → FAIL (paquete no existe).
- [ ] **Step 3:** crear el paquete con la tabla movida tal cual (comentarios incluidos); `Result.CostUSD` del banco pasa a llamar `pricing.Cost` y el informe a `pricing.Lookup` para la nota.
- [ ] **Step 4:** `GOTEST ./internal/aiagent/...` → PASS (el banco sin claves de API se salta como siempre).
- [ ] **Step 5:** commit `refactor(agente-ia): precios de los modelos en un paquete compartido`.

### Task 3: Migración 058 y repositorio (escritura y retención)

**Files:**
- Create: `migrations/058_ai_agent_observability.up.sql`, `migrations/058_ai_agent_observability.down.sql`
- Modify: `internal/repository/local/ai_agent_repo.go`
- Test: `internal/repository/local/ai_agent_repo_integration_test.go`

**Interfaces:**
- Consumes: `utils.MaskAIAgentText` (Task 1).
- Produces (métodos de `*AIAgentRepo`):
  - `Start(ctx, sessionID, convID, reason, step, model string) (int64, error)` — guarda `model`.
  - `AddTurn(ctx, id int64, u llm.Usage) error` — sin cambio.
  - `AddOrderUsage(ctx, id int64, model string, u llm.Usage) error` — suma a `order_input_tokens`/`order_output_tokens` (entrada = `InputTokens+CacheWriteTokens+CacheReadTokens`) y fija `order_model`.
  - `AddMessage(ctx, id int64, role, text string) error` — enmascara, recorta a 1.000 runas, `seq` = siguiente de la conversación (`COALESCE(MAX(seq),0)+1` en el mismo INSERT…SELECT); texto vacío tras `TrimSpace` no inserta.
  - `LogAction(ctx, id int64, name, result, detail string, ms int) error`.
  - `Finish(ctx, id int64, outcome, cause, summary string) error` — como hoy solo la primera vez (`outcome IS NULL`); `cause` NULL si vacío; `handoff_summary` = `MaskAIAgentText(summary)` recortado a 500 runas, NULL si vacío.
  - `PurgeTranscripts(ctx, cutoff time.Time) (int64, error)` — borra los `ai_agent_messages` de las conversaciones con `started_at < cutoff` (como dice el spec: `DELETE … WHERE conversation_id IN (SELECT id FROM ai_agent_conversations WHERE started_at < ?) LIMIT 1000`, en lotes hasta que no quede), y pone `handoff_summary = NULL` en las conversaciones con `started_at < cutoff`; devuelve los mensajes borrados.
- Esquema 058: tabla `ai_agent_messages` (`id` BIGINT PK auto, `conversation_id` BIGINT NOT NULL FK → `ai_agent_conversations(id)` ON DELETE CASCADE, `seq` INT NOT NULL, `role` VARCHAR(20) NOT NULL, `text` TEXT NOT NULL, `created_at` DATETIME NOT NULL; `UNIQUE(conversation_id, seq)`, que también sirve a la limpieza por conversación), utf8mb4 como la 055. `ai_agent_conversations` + `cause VARCHAR(40) NULL`, `model VARCHAR(80) NULL`, `handoff_summary TEXT NULL`, `order_model VARCHAR(80) NULL`, `order_input_tokens INT NOT NULL DEFAULT 0`, `order_output_tokens INT NOT NULL DEFAULT 0`. `ai_agent_actions` + `detail VARCHAR(40) NULL`. El down quita todo eso.

- [ ] **Step 1: pruebas de integración que fallan** (ampliar `TestAIAgentRepo_Lifecycle` y añadir):

```go
func TestAIAgentRepo_MessagesMaskedAndOrdered(t *testing.T) {
	// Start(…, "claude-sonnet-5-5"); AddMessage bot "hola", paciente "cédula 1023456789 correo a@b.co, orden 890274",
	// paciente "   " (no inserta); leer filas por seq:
	// seq 1,2 solamente; la 2 no contiene "1023456789" ni "a@b.co" y sí "890274"; model guardado.
}

func TestAIAgentRepo_FinishCauseSummaryAndOrderUsage(t *testing.T) {
	// AddOrderUsage(id, "claude-opus-5-5", Usage{InputTokens:10, CacheReadTokens:5, OutputTokens:3}) dos veces →
	// order_input_tokens=30, order_output_tokens=6, order_model="claude-opus-5-5".
	// LogAction(id, "devolver_al_bot", "ok", "doc_confirmar", 12) → detail guardado.
	// Finish(id, "person", "assistant", "llamar al 3001234567") → cause="assistant", summary sin "3001234567";
	// un 2.º Finish(id, "error", "guard", "x") no pisa nada.
}

func TestAIAgentRepo_PurgeTranscripts(t *testing.T) {
	// Dos conversaciones; UPDATE de prueba deja started_at y created_at de sus mensajes de una en hace 31 días.
	// PurgeTranscripts(now-30d) → borra solo los mensajes de la conversación vieja (aunque uno de ellos tenga created_at reciente), su handoff_summary = NULL, la otra intacta;
	// la fila de conversación vieja, sus tokens y sus acciones (también las "bloqueado") siguen.
}
```

(El cuerpo de cada prueba lo escribe el implementador con lo de los comentarios como aserciones; limpieza con `t.Cleanup` como la prueba existente.)

- [ ] **Step 2:** levantar la BD local con la 058 (el bot local corre las migraciones al arrancar: `database.RunMigrations`; nunca SQL directo con psql/mysql contra la base) y correr la integración → FAIL (métodos/columnas no existen). Si no hay BD local disponible, registrar el `Ruling` y seguir; la prueba debe correr antes del despliegue (va en la lista de pendientes).
- [ ] **Step 3:** escribir la migración y los métodos. Ajustar a la vez a quien llama a `Start`/`LogAction`/`Finish` para que compile: `cmd/server/ai_agent_wiring.go` (`aiAgentFinisher` y `aiAgentAbandoned` → `Finish(ctx, id, aiAgentOutcomeAbandoned, "inactivity", "")`) y, de forma provisional, el núcleo (`Task 4` lo completa): pasar `""` en los parámetros nuevos.
- [ ] **Step 4:** `GOTEST ./...` → PASS; integración → PASS.
- [ ] **Step 5:** commit `feat(agente-ia): migración 058 y bitácora de mensajes, causa y lectura de la orden`.

### Task 4: El núcleo registra mensajes, bloqueados, causa, tiempos y la lectura de la orden

**Files:**
- Modify: `internal/aiagent/ports.go`, `internal/aiagent/agent.go`, `internal/aiagent/order.go`, `cmd/server/ai_agent_wiring.go` (`ReadOrderCode`), `internal/aiagent/bench/runner.go` (sus falsos)
- Test: `internal/aiagent/agent_test.go`, `internal/aiagent/order_test.go`, `cmd/server/ai_agent_wiring_test.go` (junto a `TestAIAgentPorts_ReadOrderCode`)

**Interfaces:**
- Consumes: los métodos de Task 3 (mismas firmas).
- Produces:
  - `Store` = `Start(ctx, sessionID, convID, reason, step, model string) (int64, error)`, `AddTurn`, `AddOrderUsage(ctx, id int64, model string, u llm.Usage) error`, `AddMessage(ctx, id int64, role, text string) error`, `LogAction(ctx, id int64, name, result, detail string, ms int) error`, `Finish(ctx, id int64, outcome, cause, summary string) error`, `TryReserveMonth`.
  - `OrderReading` gana `Model string` y `Usage llm.Usage` (los llena `aiAgentPorts.ReadOrderCode` en todo camino que llamó al modelo, también rechazo, corte y JSON ilegible).
  - Roles nuevos: `roleBlocked = "bloqueado"`. `guardCategory` y `priceWords` pasan de `bench/runner.go` a `internal/aiagent/guard.go` como `GuardCategory(why string) string` (el banco la usa desde ahí); valores: `vacío`, `demasiado largo`, `enlace`, `correo`, `número que no está en la conversación`, `promesa`, `precio`. Acción de turno: `actionTurn = "turno"` (resultado `"ok"`, `detail` = número de llamadas al modelo del turno, `ms` = desde la entrada a `converse` hasta su salida).
  - Ayudas privadas: `(a *Agent) logMessage(ctx, st *stay, role, text string)`; `addTurn`/`logAction`/`finish` con la firma nueva; `stay` gana `firstTurn bool` (lo pone `Enter`) y `errCause string` (lo pone `modelError`).

Qué se registra y dónde (cada uno con `logMessage`, en el momento):
- `Enter`: `bot` con `CtxLastBotMsg`; `paciente` con `patientText(msg)` si no es virtual. `Start` con `a.cfg.ModelFor(st.reason)`.
- `Turn`: `paciente` justo después de `st := a.load(sess)` (mensaje no virtual), antes de cualquier salida.
- `reply`: DESPUÉS de la comprobación `humanOwns` (si una persona tomó, no sale nada y no se registra nada), si `st.firstTurn`, primero `bot` con `PresentationText` (es lo que `Enter` antepone), luego `asistente`.
- `converse`, guard: la respuesta que no pasa → mensaje `bloqueado` con texto `"(" + why + ") " + resp.Text` Y una acción `bloqueado` (resultado `"guard"`, `detail` = `GuardCategory(why)`, `ms` 0). La acción sobrevive a la retención: el conteo de bloqueadas sale de ahí, no de los mensajes. Lo mismo para el «mensaje» de `pasar_a_persona`/`terminar` que no pasa.
- `pasar_a_persona`/`terminar`: «mensaje» que pasa el guard → `asistente`; no vacío que no pasa → `bloqueado` con su porqué.
- `returnRejected`: la nota → `sistema`.
- `handOff(…, summary)` → `Finish(…, outcome, cause, summary)`; la causa guardada es `st.errCause` si `modelError` la puso (`guard`, `refusal`, `unavailable`, `max_tokens`, `invalid_action`, `too_many_actions`), si no la de `handOff`. `leaveToMenu` guarda su `cause`; `takeover` → `"human_took_over"`; `ReturnApplied` → `"return_applied"`.
- `devolver_al_bot` → `detail` = la opción; `leer_orden` `decided` → `detail` = el código.
- `decideOrderCode`: tras `ReadOrderCode`, si `reading.Model != ""` → `AddOrderUsage` (también con error o sin confianza).

- [ ] **Step 1: pruebas que fallan** (el `fakeStore` de `agent_test.go` gana `messages []string` como `"rol:texto"`, `orderUsages`, `models`, `causes`, `summaries`, `details`, y guarda `actions` con el detalle):

```go
func TestRecords_EnterReplyOrder(t *testing.T)            // siembra bot, paciente, luego bot=PresentationText y asistente, en ese orden
func TestRecords_GuardBlockedThenReply(t *testing.T)      // 1.ª respuesta con precio inventado → mensaje "bloqueado:(…) …", acción "bloqueado:guard:precio", luego "asistente:…"
func TestRecords_NothingLoggedOnTakeoverAtReply(t *testing.T) // HumanOwns=true al responder → sin "bot:"+PresentationText ni "asistente:"
func TestRecords_DoubleGuardCauseIsGuard(t *testing.T)    // causes == ["guard"], finished == ["error"]
func TestRecords_HandOffMessageBlocked(t *testing.T)      // «mensaje» que no pasa el guard → "bloqueado:…", summary guardado
func TestRecords_TurnRowPerConverse(t *testing.T)         // un turno con una respuesta → actions contiene "turno:ok:1"
func TestRecords_ReturnOptionDetail(t *testing.T)         // devolver_al_bot opción X → "devolver_al_bot:ok:X"
func TestRecords_PatientMessageBeforeMenuExit(t *testing.T) // «menú» en Turn → messages termina en "paciente:menú", causes == ["menu"]
func TestRecords_NoStoreWritesWithoutConvID(t *testing.T) // Start devuelve 0: sin AddMessage/LogAction/Finish; mensajes al paciente iguales que con id
func TestReadOrder_UsageStoredEvenWhenNotConfident(t *testing.T) // OrderReading{Model:"m-orden", Usage:{InputTokens:9}} sin confianza → orderUsages == [{m-orden 9}]
```

y en `cmd/server`: `TestReadOrderCode_ReturnsUsageOnRefusal` (modelo falso con `StopRefusal` y `Usage{InputTokens: 5}` → `OrderReading{Model: orderModel, Usage.InputTokens: 5}`).

- [ ] **Step 2:** `GOTEST ./internal/aiagent/ ./cmd/server/` → FAIL por las aserciones nuevas.
- [ ] **Step 3:** implementar lo de la lista. Las pruebas existentes siguen pasando sin cambiar lo que recibe el paciente.
- [ ] **Step 4:** `GOTEST ./...` → PASS.
- [ ] **Step 5:** commit `feat(agente-ia): el asistente registra mensajes, bloqueados, causa, tiempos y la lectura de la orden`.

### Task 5: Lectura del repositorio

**Files:**
- Modify: `internal/repository/local/ai_agent_repo.go`
- Test: `internal/repository/local/ai_agent_repo_integration_test.go`

**Interfaces:**
- Produces:

```go
type AIAgentFilter struct{ Reason, Outcome, Cause string } // Outcome "open" = outcome IS NULL; vacío = sin filtro
type AIAgentConversationRow struct {
	ID                                       int64
	SessionID, Reason, Step                  string
	StartedAt                                time.Time
	EndedAt                                  *time.Time
	Outcome, Cause, Model, OrderModel        string // "" si NULL; Outcome "" = abierta
	Turns                                    int
	Usage                                    llm.Usage // tokens de la conversación
	OrderInputTokens, OrderOutputTokens      int
	MaxTurnMs, Blocked                       int // MAX(ms) de acciones "turno"; COUNT de acciones "bloqueado" (sigue después de la retención)
}
type AIAgentMessageRow struct{ Seq int; Role, Text string; CreatedAt time.Time }
type AIAgentActionRow struct{ Name, Result, Detail string; Ms int; CreatedAt time.Time }
type AIAgentConversationDetail struct {
	AIAgentConversationRow
	HandoffSummary string
	Messages       []AIAgentMessageRow // por seq
	Actions        []AIAgentActionRow  // por id
}
func (r *AIAgentRepo) ListConversations(ctx context.Context, from, to time.Time, f AIAgentFilter) (rows []AIAgentConversationRow, truncated bool, err error) // started_at en [from,to), por started_at, tope 1000; devuelve también truncated=true si había más (pide 1001)
func (r *AIAgentRepo) GetConversation(ctx context.Context, id int64) (AIAgentConversationDetail, bool, error) // false si no existe
```

- [ ] **Step 1:** pruebas de integración que fallan: `TestAIAgentRepo_ListFilters` (tres conversaciones: una abierta, una `person`/`assistant`, una `error`/`guard`; `Outcome:"open"` → solo la abierta; `Cause:"guard"` → solo esa; `MaxTurnMs` y `Blocked` correctos) y `TestAIAgentRepo_GetConversation` (mensajes por `seq`, acciones con detalle, inexistente → `false`).
- [ ] **Step 2:** integración → FAIL.
- [ ] **Step 3:** implementar con subconsultas correlacionadas para `MaxTurnMs` y `Blocked`.
- [ ] **Step 4:** integración → PASS; `GOTEST ./internal/repository/...` → PASS.
- [ ] **Step 5:** commit `feat(agente-ia): lectura de las conversaciones del asistente`.

### Task 6: API interna

**Files:**
- Create: `internal/api/ai_agent_conversations.go`, `internal/api/ai_agent_conversations_test.go`
- Modify: `cmd/server/main.go` (dos rutas junto a la de `summary`)

**Interfaces:**
- Consumes: Task 5 (`ListConversations`, `GetConversation`), Task 2 (`pricing.Cost`).
- Produces: `type AIAgentConversationsReader interface { ListConversations(...); GetConversation(...) }`; `NewAIAgentConversationsHandler(reader) *AIAgentConversationsHandler` con `List(w, r)` y `Detail(w, r)`. Rutas `GET /api/internal/ai-agent/conversations` y `GET /api/internal/ai-agent/conversations/{id}`.
- JSON de cada fila (lista y cabecera del detalle): `id, session_id, reason, step, started_at, ended_at (null), outcome ("open" si abierta), cause (null), model, order_model (null), turns, input_tokens, output_tokens, cache_write_tokens, cache_read_tokens, order_input_tokens, order_output_tokens, cost_usd (null), max_turn_ms, blocked`. Lista: `{"from","to","truncated","conversations":[…]}`. Detalle: la fila + `handoff_summary` (null), `messages:[{seq, role, text, at}]`, `actions:[{name, result, detail (null), ms, at}]`.
- `cost_usd` = `pricing.Cost(model, Usage)` + (si hay tokens de la orden) `pricing.Cost(order_model, Usage{InputTokens: order_input, OutputTokens: order_output})`; cualquier parte con tokens y sin precio → `null`. Los tokens de la orden van a precio de entrada sin caché (la columna no distingue; se acepta).
- `Detail` registra `slog.Info("ai agent conversation read", "id", id)` sin contenido. `id` no numérico → 400; inexistente → 404.

- [ ] **Step 1:** pruebas que fallan con un lector falso: `TestAIAgentConversations_ListRangeAndFilters` (pasa `reason`/`outcome`/`cause` al filtro; rango de 93 días → 400; sin rango → últimos 7 días), `TestAIAgentConversations_CostNullWhenModelUnpriced`, `TestAIAgentConversations_CostSumsOrder` (opus conversación + opus orden con valores fijos → suma exacta), `TestAIAgentConversations_DetailNotFoundAndBadID` (404, 400), `TestAIAgentConversations_NoPhoneInJSON` (el JSON no tiene clave `phone` ni `conversation_id`).
- [ ] **Step 2:** `GOTEST ./internal/api/` → FAIL.
- [ ] **Step 3:** implementar y registrar las rutas en `main.go` con `aiAgentRepo`.
- [ ] **Step 4:** `GOTEST ./internal/api/ ./cmd/server/` → PASS.
- [ ] **Step 5:** commit `feat(agente-ia): API interna para revisar las conversaciones del asistente`.

### Task 7: Retención diaria y configuración

**Files:**
- Modify: `internal/config/config.go`, `internal/scheduler/tasks.go`, `cmd/server/main.go` (inyectar el repo en `scheduler.Tasks`), `.env.example`, `docs/OBSERVABILIDAD.md`
- Test: `internal/config/config_test.go`, `internal/scheduler/tasks_test.go` (o el archivo de pruebas de la retención de PII)

**Interfaces:**
- Consumes: `PurgeTranscripts` (Task 3).
- Produces: `cfg.AIAgentTranscriptDays int` (`AI_AGENT_TRANSCRIPT_DAYS`, por defecto 30, <1 = 30); `type AIAgentTranscriptPurger interface { PurgeTranscripts(ctx context.Context, cutoff time.Time) (int64, error) }`; campo `Tasks.AIAgentTranscripts AIAgentTranscriptPurger` (opcional, nil = tarea muda); tarea `ai_agent_transcript_retention`, 02:40, `CatchupNighttime`, función `(t *Tasks) purgeAIAgentTranscripts(ctx) error` con corte `now − días` y un `slog.Info` con el número borrado.

- [ ] **Step 1:** pruebas que fallan: `TestConfig_AIAgentTranscriptDays` (sin variable 30; "45" → 45; "0" → 30) y `TestPurgeAIAgentTranscripts_Cutoff` (purgador falso recibe `cutoff` = ahora − 30 días ±1 s; nil → sin error) y que `RegisterAll` registra la tarea a las 02:40 con `CatchupNighttime`.
- [ ] **Step 2:** `GOTEST ./internal/config/ ./internal/scheduler/` → FAIL.
- [ ] **Step 3:** implementar; `.env.example` con la variable comentada (por defecto 30) junto a las `AI_AGENT_*`; en `docs/OBSERVABILIDAD.md` una sección corta: qué se guarda, enmascarado, 30 días, las dos rutas.
- [ ] **Step 4:** `GOTEST ./...` → PASS.
- [ ] **Step 5:** commit `feat(agente-ia): retención de 30 días del texto del asistente`.

### Task 8: Skill `revisar-asistente-ia`

**Files:**
- Create (en el checkout principal, SIN seguimiento como `revisar-dia-sin-cita`): `C:/laragon/www/CHATBOT/Neurobotv2/.claude/skills/revisar-asistente-ia/SKILL.md`

- [ ] **Step 1:** leer `C:/laragon/www/CHATBOT/Neurobotv2/.claude/skills/revisar-dia-sin-cita/SKILL.md` y copiar su forma (lectura de la clave sin imprimirla, solo GET a `https://app.colibrixa.com/api/internal/...`, nada de PII en el informe).
- [ ] **Step 2:** escribir la skill: pide la lista del día (`/ai-agent/conversations?from=D&to=D+1`), lee cada detalle y su traza (`/api/internal/sessions/...` por `session_id`), clasifica en: bien resuelta, pasó a persona con razón, pasó a persona sin necesidad, respuesta bloqueada, error del modelo, orden perdida («[el paciente envió una imagen]» en mensajes), sin clasificar; deja `auditoria/asistente-ia/AAAA-MM-DD.md` con conteos, costo del día y un renglón por conversación (id, motivo, clase, una frase sin nombres ni números). No se commitea.
- [ ] **Step 3:** verificación: la descripción de la skill dispara con «revisa el asistente de hoy»; no hay ningún `curl` que no sea GET ni ningún `echo` de la clave.

---

**Límite aceptado:** los avisos fijos sin firma que el bot manda al salir del asistente («Te voy a conectar con un agente…», el aviso de asistente no disponible) no se guardan como mensaje: el spec no los pide y la causa de la salida ya dice cuál salió.

**Pendiente antes de desplegar (no es tarea del plan):** correr la integración 055-058 contra la BD local (`make docker-test-integration` con `LOCAL_TEST_DSN`), renumerar la 058 si EEG se fusiona antes, y desplegar con o antes del encendido del asistente, fuera de 7:00-18:00 y con OK del dueño.
