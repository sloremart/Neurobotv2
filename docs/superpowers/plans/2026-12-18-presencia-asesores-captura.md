# Presencia de los asesores — captura en el bot: plan de implementación

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** que el bot registre desde su despliegue cada cambio de presencia de los asesores de Néctar (chats) y de Bird (llamadas), los huecos sin dato, el directorio de asesores con su correo y las ventanas del turno de cada día, para que el dashboard los cruce con el desempeño.

**Architecture:** un servicio de fondo nuevo, `internal/presence`, lee cada 60 s `GET /api/bot/agents` de Néctar y `GET agents` de Bird (clave de voz). Por asesor escribe solo cuando cambia el estado. Una pasada buena después de más de 3 min sin otra deja un hueco. Una vez por hora escribe las ventanas abiertas del día por canal. Todo va a tablas nuevas de la BD local (migración 060), que el dashboard lee directo, como hoy con `nectar_agents`. El sincronizador de informes sigue siendo el único que escribe `nectar_agents` (ahora también `email` e `inactive_since`). La captura escribe sus propias tablas.

**Tech Stack:** Go 1.26 (en Docker `golang:1.26.11-alpine`), MySQL 8.4, golang-migrate. Integración con `-tags integration` y `LOCAL_TEST_DSN`.

**Spec:** `docs/superpowers/specs/2026-12-17-presencia-asesores-design.md`

**Plan hermano (después de este):** el reporte en el dashboard (`neuro-dashboard`), plan aparte, que lee las tablas que crea este.

## Global Constraints

- Identificadores en inglés y comentarios en español. TDD: cada prueba se ve fallar antes del código.
- Go solo en Docker: `MSYS_NO_PATHCONV=1 docker run --rm -v "$(pwd):/app" -w /app -v neurobot-go-mod:/go/pkg/mod -v neurobot-go-build:/root/.cache/go-build golang:1.26.11-alpine go test -p 2 ./...`.
- Commits con los hooks (nunca `--no-verify` ni `LEFTHOOK=0`). Nunca push ni merge sin OK del dueño.
- Nada de datos de pacientes en estas tablas. Correo y nombre de asesores solo en la BD del bot.
- La captura NUNCA cambia el estado de nadie: solo GET. No reutiliza `birdvoice.agentBoard` ni `repair()`.
- Bucles con MySQL: `utils.RunPass` por pasada y `utils.RowContext` por fila; la marca de algo ya leído con `utils.MarkContext`.
- Las lecturas de presencia a Néctar NO cuentan para el aviso URGENTE `nectar_down`.
- Un hueco (bot caído, Néctar o Bird sin responder) nunca se registra como ausencia: es hueco.
- Intervalo de lectura: 60 s. Umbral de hueco: 3 min. Retención: `AGENT_PRESENCE_RETENTION_DAYS` (por defecto 400).
- Estados normalizados: `available`, `busy`, `away`, `offline`, `unknown`.
- Zona: las ventanas del turno se calculan en America/Bogota (el proceso ya fija `time.Local`). Las horas se guardan como `DATETIME` en la hora del bot (DSN con `loc=America/Bogota` y `time_zone='-05:00'`).
- Migración nueva: la 060 (main está en la 059).

## Review Focus

1. **Arranque tras una caída larga:** el primer latido bueno después de horas sin bot debe dejar un hueco desde el último latido guardado. No debe dejar cambios de estado fechados en el pasado. → prueba `TestCapture_RestartAfterOutageRecordsGap` (Task 3).
2. **Asesor que desaparece de la lista de Néctar o de Bird:** no se borra del directorio (queda con `inactive_since`). Su presencia se cierra UNA vez con `unknown` y crudo `missing`, para que no siga contando como presente para siempre. → `TestCapture_AgentMissingFromListClosesAsUnknown` (Task 3).
6. **Asesor de Néctar «disponible» con la pestaña congelada o sin señal:** no cuenta como presente cuando Néctar dice `can_receive=false`. → `TestNectarStatus` (Task 2).
3. **Néctar con la clave global (403 `account_key_required`):** la fuente Néctar se detiene con un solo error y Bird sigue. → `TestCapture_AccountKeyRequiredStopsOnlyNectar` (Task 3).
4. **Correo con mayúsculas o espacios:** se guarda normalizado (minúsculas, sin espacios). Uno vacío es NULL, nunca `''`, para que dos vacíos no se unan. → `TestNormalizeEmail` (Task 2) y la prueba de integración del directorio (Task 2).
5. **Día con festivo, o un cambio de horario a media jornada:** la fila de ventanas del día se reescribe cuando cambian, y con `TESTING_ALWAYS_OPEN` no se escribe. → `TestShiftWindows_RewrittenWhenScheduleChanges` y `TestShiftWindows_SkippedWhenAlwaysOpen` (Task 4).

---

### Task 1: Migración 060 y lecturas de Bird y Néctar con correo

**Files:**
- Create: `migrations/060_agent_presence.up.sql`, `migrations/060_agent_presence.down.sql`
- Modify: `internal/birdvoice/client.go:90-103` (Agent y Availability)
- Modify: `internal/nectar/reports.go:69-76` (ReportAgent)
- Modify: `internal/nectar/urgent.go` (helper exportado)
- Test: `internal/birdvoice/client_test.go`, `internal/nectar/reports_test.go`, `internal/nectar/urgent_test.go`

**Interfaces:**
- Produces:
  - `birdvoice.Agent.Emails []string` (`json:"userEmails"`)
  - `birdvoice.Availability.Status string` (`json:"status"`)
  - `nectar.ReportAgent.Email string` (`json:"email"`, puede faltar)
  - `nectar.ReportAgent.CanReceive *bool` (`json:"can_receive"`). Nil si Néctar todavía no lo manda: lo pedimos a Néctar con la regla única `CanReceiveSQL` (activo, Disponible y vivo).
  - `nectar.WithoutDownCount(ctx context.Context) context.Context`: exporta el `withoutDownCount` que ya existe, sin cambiar su comportamiento.
  - `nectar.CountsTowardDown(ctx context.Context) bool`: false si el contexto lleva esa marca. La usan las pruebas de la captura.
  - Las tablas de abajo.

Tablas (las columnas y tipos son decisiones del plan; los índices son los mínimos):

```sql
-- Cambios de presencia: una fila por cambio (no por lectura).
CREATE TABLE agent_presence_changes (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  platform ENUM('nectar','bird') NOT NULL,
  agent_id VARCHAR(64) NOT NULL,           -- id en la plataforma (Néctar sin prefijo; uuid de Bird)
  status ENUM('available','busy','away','offline','unknown') NOT NULL,
  raw_status VARCHAR(80) NOT NULL,         -- Néctar: presence; Bird: "<status>/<activity>"
  seen_at DATETIME NOT NULL,               -- hora del bot
  platform_changed_at DATETIME NULL,       -- Bird: availability.updatedAt
  KEY idx_presence_agent (platform, agent_id, seen_at),
  KEY idx_presence_seen (seen_at)
);
-- Huecos sin dato por plataforma.
CREATE TABLE agent_presence_gaps (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  platform ENUM('nectar','bird') NOT NULL,
  gap_from DATETIME NOT NULL,
  gap_to DATETIME NOT NULL,
  KEY idx_gaps (platform, gap_from)
);
-- Latido: una fila por plataforma, se sobrescribe.
CREATE TABLE agent_presence_heartbeat (
  platform ENUM('nectar','bird') NOT NULL PRIMARY KEY,
  last_ok_at DATETIME NOT NULL
);
-- Directorio de Bird (Néctar ya tiene nectar_agents).
CREATE TABLE bird_agents (
  id VARCHAR(64) NOT NULL PRIMARY KEY,
  name VARCHAR(150) NOT NULL,
  email VARCHAR(190) NULL,
  active TINYINT(1) NOT NULL DEFAULT 1,
  inactive_since DATETIME NULL,
  synced_at DATETIME NOT NULL,
  KEY idx_bird_agents_email (email)
);
ALTER TABLE nectar_agents ADD COLUMN email VARCHAR(190) NULL, ADD COLUMN inactive_since DATETIME NULL,
  ADD KEY idx_nectar_agents_email (email);
-- Vínculos manuales (los escribe el dashboard; mandan sobre el correo).
CREATE TABLE agent_links (
  bird_agent_id VARCHAR(64) NOT NULL,
  nectar_agent_id BIGINT NOT NULL,
  linked TINYINT(1) NOT NULL,               -- 1 = unir, 0 = separar aunque el correo coincida
  changed_by VARCHAR(150) NOT NULL,
  changed_at DATETIME NOT NULL,
  PRIMARY KEY (bird_agent_id, nectar_agent_id)
);
CREATE TABLE agent_links_log (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  bird_agent_id VARCHAR(64) NOT NULL,
  nectar_agent_id BIGINT NOT NULL,
  linked TINYINT(1) NOT NULL,
  changed_by VARCHAR(150) NOT NULL,
  changed_at DATETIME NOT NULL
);
-- Ventanas del turno de cada día por canal: JSON [["08:00","12:00"],["14:00","18:00"]].
CREATE TABLE agent_shift_windows (
  day DATE NOT NULL,
  channel ENUM('chats','calls') NOT NULL,
  windows JSON NOT NULL,
  updated_at DATETIME NOT NULL,
  PRIMARY KEY (day, channel)
);
```

La migración down deshace todo en orden inverso, incluidas las columnas de `nectar_agents`.

- [ ] **Step 1: Pruebas que fallan**
  - `TestListAgents_ReadsEmailsAndStatus` (birdvoice): con un servidor de prueba que responde `{"results":[{"id":"a1","name":"Ana","userEmails":["Ana@X.com"],"availability":{"status":"away","activity":"not-available","updatedAt":"2026-12-18T10:00:00Z"}}]}`, verificar `Emails == ["Ana@X.com"]`, `Availability.Status == "away"` y `Activity == "not-available"`.
  - `TestGetAgents_ReadsEmail` (nectar): un agente con `"email":"b@x.com"` → `Email == "b@x.com"`; otro sin el campo → `""`.
  - `TestWithoutDownCount_DoesNotCountTowardNectarDown` (nectar): un 503 con `WithoutDownCount(ctx)` no suma al contador del URGENTE (usar el reporter falso de `urgent_test.go`). El mismo 503 sin marca suma 1. Además, `CountsTowardDown` da `false` con la marca y `true` sin ella.
- [ ] **Step 2: Correrlas**
  - Comando: `... go test -p 2 ./internal/birdvoice/ ./internal/nectar/ -run 'ReadsEmail|WithoutDownCount'`
  - Esperado: FAIL, porque los campos y la función no existen.
- [ ] **Step 3: Código**
  - Agregar los campos.
  - Exportar `WithoutDownCount`. Las llamadas internas siguen usando el mismo mecanismo.
  - Escribir la migración 060.
- [ ] **Step 4: Correr de nuevo.** Esperado: PASS. Además, la migración sube y baja sobre una MySQL 8.4.13 desechable con `migrate/migrate:v4.18.2` (`up`, `down 1`, `up`), sin errores. Borrar el contenedor al terminar.
- [ ] **Step 5: Commit**: `feat(presencia): migración 060 y lecturas de asesores con correo`.

### Task 2: Repositorio de presencia y directorio con correo

**Files:**
- Create: `internal/presence/model.go` (tipos y normalización)
- Create: `internal/repository/local/presence_repo.go`
- Modify: `internal/repository/local/nectar_reports_repo.go:215-237` (`ReplaceAgents`: escribe `email` e `inactive_since`)
- Test: `internal/presence/model_test.go`, `internal/repository/local/presence_repo_integration_test.go`, `internal/repository/local/nectar_reports_repo_integration_test.go`

**Interfaces:**
- Produces (en `internal/presence`):
  - `type Platform string`, con `const Nectar Platform = "nectar"` y `const Bird Platform = "bird"`.
  - `type Status string`, con las cinco constantes: `StatusAvailable`, `StatusBusy`, `StatusAway`, `StatusOffline`, `StatusUnknown`.
  - `type Reading struct { AgentID, Name, Email string; Active bool; Status Status; Raw string; PlatformChangedAt *time.Time }`
  - `func NormalizeEmail(s string) string`: minúsculas y sin espacios; vacío da `""`.
  - `func NectarStatus(presence string, canReceive *bool) Status`
  - `func NectarRaw(presence string, canReceive *bool) string`: la presencia tal cual, más `/sin_senal` cuando `canReceive` es false.
  - `func BirdStatus(status, activity string) Status`
  - `type Store interface`:
    - `LastStatuses(ctx, p Platform) (map[string]Status, error)`: el último estado guardado de cada asesor.
    - `SaveChanges(ctx, p Platform, at time.Time, rs []Reading) error`: inserta una fila por lectura.
    - `Heartbeat(ctx, p Platform) (*time.Time, error)`
    - `SetHeartbeat(ctx, p Platform, at time.Time) error`
    - `SaveGap(ctx, p Platform, from, to time.Time) error`
    - `SaveBirdAgents(ctx, at time.Time, rs []Reading) error`: upsert. Un asesor que ya no viene en la lista queda con `active=0` y conserva el `inactive_since` que tenía; la primera vez se fija `inactive_since = at`. Si vuelve, `active=1` e `inactive_since=NULL`.
    - `SaveShiftWindows(ctx, day time.Time, channel string, windows [][2]string, at time.Time) (changed bool, err error)`: escribe solo si el JSON cambió.
    - `Purge(ctx, before time.Time) error`: borra cambios y huecos anteriores a `before`.
  - `local.NewPresenceRepo(db *sql.DB) *PresenceRepo`, que implementa `presence.Store`.
- `NectarStatus`:
  - Néctar guarda tres estados: `available`, `away` y `offline` (`nectar/internal/agents/agents.go:91-95`). La columna NO dice si el asesor puede recibir: una pestaña congelada sigue `available` (`assignment/candidates.go:614-638`).
  - `available` y `online` dan available, salvo `canReceive` false, que da away. `busy` da busy, `away` da away y `offline` da offline.
  - Cualquier otro valor da unknown. Sin importar mayúsculas.
- `BirdStatus`. La regla es esta, porque el código y la lectura real se contradicen. El valor crudo se guarda siempre, así que se puede reinterpretar:

```text
activity "available"      → available
activity "in-call"        → busy
si no, por status (o lastStatusSet si status viene vacío):
  "away" | "out-of-office" → away
  "offline" | "inactive"   → offline
  "active"                 → available   (status activo sin activity: lo dice la plataforma)
  otro / vacío             → unknown
```

- [ ] **Step 1: Pruebas unitarias que fallan**
  - `TestNormalizeEmail`, tabla:
    - `" Ana@X.COM "` → `"ana@x.com"`
    - `""` → `""`
    - `"a b@x.com"` → `"ab@x.com"`
  - `TestNectarStatus` y `TestBirdStatus`, con una tabla que cubre cada fila de las reglas de arriba. Debe incluir `("away","not-available")` → away, que es la lectura real del 2026-12-17. En Néctar: `("available", nil)` → available; `("available", &false)` → away, con crudo `available/sin_senal`; `("available", &true)` → available.
- [ ] **Step 2: Pruebas de integración que fallan** (`//go:build integration`, con `openLocalTestDB`):
  - `TestPresenceRepo_ChangesAndLastStatuses`: guardar dos lecturas de `a1` (available a las 10:00, away a las 10:05) y una de `a2`. `LastStatuses` devuelve `{a1: away, a2: …}`.
  - `TestPresenceRepo_HeartbeatAndGaps`: `Heartbeat` empieza en nil; `SetHeartbeat` dos veces sobrescribe; `SaveGap` guarda `gap_from` y `gap_to` exactos.
  - `TestPresenceRepo_BirdAgentsKeepsMissingAsInactive`, en tres pasadas:
    1. `[a1, a2]`
    2. `[a1]`: `a2` queda con `active=0` e `inactive_since = t2`.
    3. `[a1]` otra vez: `inactive_since` sigue en `t2`.
    - Además, un correo vacío se guarda NULL.
  - `TestPresenceRepo_ShiftWindowsOnlyWhenChanged`: la misma ventana dos veces da `changed=false` la segunda vez; otra ventana da `true`.
  - `TestPresenceRepo_Purge`: borra solo lo anterior a `before`.
  - `TestNectarReportsRepo_ReplaceAgentsWritesEmailAndInactiveSince`: un asesor con `Active=false` recibe `inactive_since` una sola vez, y su correo se guarda normalizado (NULL si viene vacío).
- [ ] **Step 3: Correrlas**
  - Unitarias: `go test ./internal/presence/`.
  - Integración: levantar una MySQL desechable migrada hasta la 060 y correr `go test -tags integration ./internal/repository/local/ -run 'Presence|ReplaceAgentsWritesEmail'` con `LOCAL_TEST_DSN`.
  - Esperado: FAIL.
- [ ] **Step 4: Implementar** `model.go`, `presence_repo.go` y el cambio en `ReplaceAgents` (usa `presence.NormalizeEmail`).
- [ ] **Step 5: Correr de nuevo.** Esperado: PASS. También todo el paquete `local` con `-tags integration`, para que no se rompa ninguna prueba existente de `nectar_agents`.
- [ ] **Step 6: Commit**: `feat(presencia): repositorio de presencia y correo en los directorios`.

### Task 3: Servicio de captura

**Files:**
- Create: `internal/presence/capture.go`
- Test: `internal/presence/capture_test.go`

**Interfaces:**
- Consumes: todo lo de la Task 2, más `nectar.ReportAgent`, `nectar.ErrAccountKeyRequired`, `nectar.WithoutDownCount` y `birdvoice.Agent`.
- Produces:
  - `type NectarSource interface { GetAgents(ctx context.Context) ([]nectar.ReportAgent, error) }`
  - `type BirdSource interface { ListAgents(ctx context.Context) ([]birdvoice.Agent, error) }`
  - `type Config struct { Every, GapAfter time.Duration; Retention time.Duration; Shift ShiftConfig }`. `ShiftConfig` es de la Task 4; aquí puede ir vacía.
  - `func New(n NectarSource, b BirdSource, store Store, cfg Config) *Capture`. Cualquiera de las dos fuentes puede ser nil, y entonces esa plataforma no se lee.
  - `func (c *Capture) Run(ctx context.Context)`: un tic por `Every`, cada uno con `utils.RunPass(ctx, "presencia", 50*time.Second, c.pass)`.
  - `func (c *Capture) RunOnce(ctx context.Context, now time.Time)`: una pasada; existe para las pruebas.
- **Lógica de una plataforma en una pasada:**
  1. Leer. A Néctar se le pasa `nectar.WithoutDownCount(ctx)`. Si falla, no se escribe nada de esa plataforma: el hueco lo deja la siguiente pasada buena. Un `ErrAccountKeyRequired` apaga Néctar para siempre, con un solo `slog.Error`, sin valores.
  2. Leer el latido. Si es nil (primera vez), no hay hueco. Si `now - latido > GapAfter`, se guarda el hueco `(latido, now)`.
  3. Leer `LastStatuses`. Guardar en `SaveChanges(now)` solo las lecturas cuyo estado normalizado cambió, o que no tenían estado. Si hubo hueco, todas cuentan como cambio, para que el estado después del hueco quede registrado aunque sea el mismo.
  4. Un asesor que estaba en `LastStatuses` con un estado distinto de `unknown` y ya no viene en la lista recibe UNA fila `unknown` con crudo `missing`. Las pasadas siguientes no repiten esa fila. Un asesor de Néctar con `Active=false` es `offline`, porque Néctar ya lo devuelve así.
  5. Bird: `SaveBirdAgents(now, lecturas)`. Néctar no escribe directorio: lo hace el sincronizador.
  6. `SetHeartbeat(now)`.
- Una vez por día (el primer tic después de las 03:00), `Purge(now - Retention)`.
- Cada escritura usa `utils.RowContext`.

- [ ] **Step 1: Pruebas que fallan**, con un `Store` en memoria y fuentes falsas:
  - `TestCapture_WritesOnlyChanges`: tres pasadas con el mismo estado y luego un cambio. Resultado: 2 filas por asesor.
  - `TestCapture_GapWhenPassesStop`: pasada a las 10:00, falla la fuente a las 10:01 y 10:02, pasada buena a las 10:05. Resultado:
    - Un hueco (10:00, 10:05).
    - En la pasada de las 10:05, una fila por asesor aunque el estado sea el mismo.
    - Ninguna fila con estado `offline` ni `away` por el fallo.
  - `TestCapture_RestartAfterOutageRecordsGap`: el store trae un latido de hace 6 h y un `Capture` nuevo hace su primera pasada. Resultado: un hueco (latido, now) y ninguna fila con `seen_at` anterior a `now`.
  - `TestCapture_AgentMissingFromListClosesAsUnknown`: `a2` estaba available y desaparece de la lista en dos pasadas seguidas. Resultado:
    - Una sola fila `unknown`/`missing` para `a2`.
    - En Bird, `SaveBirdAgents` la recibe sin `a2`.
  - `TestCapture_AccountKeyRequiredStopsOnlyNectar`:
    - Néctar devuelve `ErrAccountKeyRequired`. Después de dos pasadas, Néctar se llamó 1 vez y Bird 2.
    - Hay un solo log de error. Comprobarlo con un `slog` capturado, como en las pruebas de `nectarreports`.
  - `TestCapture_NectarReadDoesNotCountTowardDown`: la fuente Néctar falsa registra `nectar.CountsTowardDown(ctx)` en cada llamada, y debe ser `false`.
  - `TestCapture_OneSourceFailingDoesNotStopTheOther`: Bird falla y Néctar escribe; luego al revés.
  - `TestCapture_PurgesOncePerDay`: dos tics después de las 03:00 del mismo día hacen 1 purga; el día siguiente, otra.
- [ ] **Step 2: Correr** `go test ./internal/presence/ -run Capture`. Esperado: FAIL.
- [ ] **Step 3: Implementar** `capture.go`.
- [ ] **Step 4: Correr de nuevo.** Esperado: PASS. Además `go test -race ./internal/presence/`.
- [ ] **Step 5: Commit**: `feat(presencia): servicio de captura cada minuto con latido y huecos`.

### Task 4: Ventanas del turno de cada día

**Files:**
- Create: `internal/presence/shift.go`
- Test: `internal/presence/shift_test.go`

**Interfaces:**
- Produces:
  - `type ShiftConfig struct { Chats, Calls func(time.Time) bool; Disabled bool }`. Los dos son el «está abierto a esta hora» de cada canal. `Disabled` se activa con `TESTING_ALWAYS_OPEN`.
  - `func DayWindows(day time.Time, open func(time.Time) bool) [][2]string`
- `DayWindows`:
  - Recorre el día minuto a minuto, de 00:00 a 23:59 en `time.Local`, y junta los minutos abiertos seguidos en ventanas `["HH:MM","HH:MM"]`. El fin es el primer minuto cerrado; si sigue abierto a las 23:59, el fin es `"24:00"`.
  - Un día sin ventanas da `[]`, no nil, para que el JSON sea `[]`.
- **En `Capture`:**
  - Una vez por hora, y en la primera pasada tras el arranque, guarda las ventanas de HOY de los dos canales con `SaveShiftWindows(today, "chats"|"calls", …)`.
  - Con `Disabled`, o con la función del canal en nil, no escribe ese canal.
- [ ] **Step 1: Pruebas que fallan**
  - `TestDayWindows_SplitsMorningAndAfternoon`: abierto de 08:00 a 12:00 y de 14:00 a 18:00. Resultado: `[["08:00","12:00"],["14:00","18:00"]]`.
  - `TestDayWindows_ClosedDay` → `[]`.
  - `TestDayWindows_OpenUntilMidnight` → `[["20:00","24:00"]]`.
  - `TestShiftWindows_RewrittenWhenScheduleChanges`: a las 07:00 el horario dice 08-18; a las 10:00 dice 08-12, por un festivo cargado tarde. El store recibe las dos escrituras y el segundo resultado es el que vale. Con `changed=false`, no se cuenta como nueva.
  - `TestShiftWindows_SkippedWhenAlwaysOpen`: `Disabled` → ninguna llamada a `SaveShiftWindows`.
- [ ] **Step 2: Correr.** Esperado: FAIL.
- [ ] **Step 3: Implementar** `shift.go` y su uso en `Capture`.
- [ ] **Step 4: Correr de nuevo.** Esperado: PASS.
- [ ] **Step 5: Commit**: `feat(presencia): ventanas del turno de cada día por canal`.

### Task 5: Configuración, cableado y documentación

**Files:**
- Modify: `internal/config/config.go`. Variables nuevas:
  - `AGENT_PRESENCE_ENABLED`, por defecto `true`.
  - `AGENT_PRESENCE_RETENTION_DAYS`, por defecto 400. Un valor menor que 1 vuelve al de por defecto, con un Warn.
- Create: `cmd/server/presence_wiring.go`
- Modify: `cmd/server/main.go`: arrancar la captura junto a `startNectarReports`, después de `wireNectarRuntime`.
- Modify: `.env.example`, `CLAUDE.md` (una sección corta, «PRESENCIA DE ASESORES»), `docs/OBSERVABILIDAD.md` (retención de presencia: 400 días, dato laboral).
- Test: `internal/config/presence_config_test.go`, `cmd/server/presence_wiring_test.go`

**Interfaces:**
- Consumes: `presence.New`, `presence.ShiftConfig` y `local.NewPresenceRepo`.
- Produces: `func newPresenceCapture(cfg *config.Config, bridge *nectar.Client, store presence.Store, birdOpen func(time.Time) bool) *presence.Capture`. Devuelve nil si no hay ninguna fuente o si está apagada.
- **Reglas del cableado:**
  - Fuente Néctar: el cliente PRINCIPAL del puente (`bridgeClient`) solo si `Configured()`. Nunca el de la línea vieja.
  - Fuente Bird: un `birdvoice.NewClient("https://api.bird.com", cfg.BirdWorkspaceID, cfg.BirdAPIKeyVoice, "", "")` propio, solo si `BirdAPIKeyVoice` y `BirdWorkspaceID` no están vacías. No depende de `BIRD_INBOUND_ENABLED`.
  - `Shift.Chats = cfg.Hours().Open`, evaluado en cada llamada (sigue el horario vivo).
  - `Shift.Calls`: el `schedule.Open` de `birdInboundFromConfig` cuando la voz entrante está armada; si no, nil (no se escriben ventanas de llamadas).
  - `Shift.Disabled = cfg.TestingAlwaysOpen`.
  - Log de arranque, sin valores: «presencia de asesores: captura activa», con `nectar=on|off` y `bird=on|off`.
- [ ] **Step 1: Pruebas que fallan**
  - `TestPresenceConfig_Defaults`: sin variables, `true` y `400`.
  - `TestPresenceConfig_BadRetentionFallsBack`: `0` da 400.
  - `TestNewPresenceCapture_NilWithoutSources`: sin puente y sin clave de voz → nil.
  - `TestNewPresenceCapture_NilWhenDisabled`: con `AGENT_PRESENCE_ENABLED=false` → nil.
  - `TestNewPresenceCapture_BirdOnly`: sin puente y con la clave de voz → no nil.
- [ ] **Step 2: Correr.** Esperado: FAIL.
- [ ] **Step 3: Implementar.** Seguir el patrón de `newNectarReportsSyncer` y arrancar con `safeGo("agent-presence", …)`.
- [ ] **Step 4: Verificar**
  - Suite completa `go test -p 2 ./...` en verde.
  - `go vet ./...`, y `go vet -tags integration ./...` también en verde.
  - `gofmt -l .` vacío.
- [ ] **Step 5: Comprobación real, solo lectura.** Con la clave de voz de `.env.prod`, leída sin imprimirla, un GET a `https://api.bird.com/workspaces/<ws>/agents?limit=100`. Imprimir solo:
  - las parejas `status/activity` y cuántos asesores tienen cada una;
  - cuántos traen `userEmails`.
  - Ningún nombre ni correo.
  - Anotar en el PR qué parejas se vieron y si alguna cae en `unknown`. Si es así, se agrega a `BirdStatus` con su prueba ANTES del commit.
- [ ] **Step 6: Commit**: `feat(presencia): cableado, variables y documentación`.

## Fuera de este plan

- El reporte, la pantalla de vínculos y la escritura de `agent_links` desde el dashboard van en el plan del dashboard.
- Los «fantasmas» de Bird y marcar tramos busy sin llamadas son del reporte o de una versión posterior (spec, «Riesgos»).
