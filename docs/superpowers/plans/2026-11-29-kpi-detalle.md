# Vistas de detalle — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Tres vistas de detalle para mejora interna: por entidad (Agendamiento), inasistencia por especialidad / quién agendó / recordatorio (Operación SIESA), y demanda por hora + espera de asesor (Sesiones y Escalación).

**Architecture:** El bot expone `GET /api/internal/siesa/detalle` con agregados sin PII: cortes de citas por asunto y por contrato (× bot) y la clasificación por recordatorio, que cruza SIESA con `notification_history` por (autoid, fecha). El dashboard agrupa por especialidad, une la tabla por entidad con la oportunidad existente y agrega dos lecturas locales (mapa de calor de sesiones y escalaciones por hora).

**Tech Stack:** Go 1.26 (net/http, go-mssqldb, mysql), React + TS + TanStack Query + vitest.

**Spec:** `docs/superpowers/specs/2026-11-29-kpi-detalle-design.md` (bot repo).

## Global Constraints

- Período [from, to) `YYYY-MM-DD` por **fecha de la cita**, `to` exclusivo, máx. 92 días; fuera de eso 400.
- Inasistencia = definición de `NoShowByDay`: citas pasadas (fecha < hoy) no canceladas; atendida = estado `A`; sin cerrar = no `C`/`A` y (`AsistenciaConfirmada=1` o estado `CC`); inasistencia = el resto. % = inasistencias / (atendidas + sin cerrar + inasistencias). Canceladas = estado `C`, aparte.
- «Cita del bot» = `cod_user_asigna_cita` = `cfg.SIESAAssignUserCedula` (trim; "000000" o vacía = no configurada → `bot_user_configured=false`).
- Recordatorio solo WhatsApp (IVR omitido); categorías y orden de prioridad: `confirmo` > `otra_respuesta` > `sin_respuesta` > `no_consta`; `sin_dato` para citas con fecha < hoy − 44 días.
- Estados → categoría: `confirmed` → confirmo; `reschedule_requested`, `cancel_requested`, `cancelled`, `escalated_agent`, `acknowledged`, `responded` y cualquier otro no listado → otra_respuesta; `expired`, `timeout`, `no_response`, `escalated_to_ivr` con `unsent=0` → sin_respuesta; `unsent=1` o sin aviso → no_consta.
- Un aviso cubre todas las citas del mismo paciente (autoid) en la misma fecha que la cita guardada.
- Ningún dato de paciente ni ID de cita sale del bot.
- Sin metas nuevas; período común con `PeriodSelector`.
- Bot antes que dashboard. Nunca `--no-verify`. Identificadores en inglés, comentarios en español.
- Comandos: bot `go build ./... && go test ./...`; integración SIESA `SIESA_DSN='sqlserver://sa:Siesa2026Analysis@localhost:1433?database=ZeusSalud_Neuro&encrypt=disable' go test -tags integration ./internal/repository/siesa/`; local `LOCAL_TEST_DSN='nbitest:nbitest@tcp(127.0.0.1:3306)/neuro_bot_itest?parseTime=true'`; dashboard `go test ./...`, `KPI_TEST_DSN='nbitest:nbitest@tcp(127.0.0.1:3306)/' go test -tags integration ./internal/kpi/`, `bash scripts/dev.sh fe-test|ts|build-fe`.

## Review Focus

1. Cédula del bot sin configurar → el corte bot/asesor y «% del bot» dicen que falta configurarla, no «0 %».
2. Bot o SIESA caídos → las vistas de SIESA dicen «No se pudo leer SIESA»; mapa de calor y espera por hora se ven igual.
3. Período sin citas pasadas (mes futuro, hoy) → porcentajes «—», nunca NaN.
4. Paciente con dos citas el mismo día y un solo aviso → ambas citas en la categoría del aviso.
5. Período más viejo que 44 días → todas las citas en «sin dato de recordatorio», con la nota.

---

## Bot (Neurobotv2, rama `feat/kpi-detalle`)

### Task 1: Citas pasadas del período y paciente/fecha de citas sueltas (SIESA)

**Files:**
- Create: `internal/repository/siesa/detail_repo.go`, `internal/repository/siesa/detail_integration_test.go` (tag `integration`)
- Modify: `internal/domain/analytics.go`, `internal/api/internal_handler.go` (interfaz `SiesaAnalyticsReader`), `internal/api/internal_handler_test.go` (mock)

**Interfaces:**
- Produces:
  ```go
  // domain
  type CitaOutcome struct {
      CitaID, Contract, ContractName string
      PatientID string    // autoid
      Date      string    // YYYY-MM-DD
      Asunto    int
      Bot       bool
      Cancelled bool      // estado C
      Past      bool      // fecha < hoy
      Attended, Unclosed bool // estado A; sin cerrar (definición NoShowByDay)
  }
  type PatientDate struct{ PatientID, Date string }
  // repo
  func (r *AnalyticsRepo) CitaOutcomes(ctx context.Context, botCedula, from, to, today string) ([]domain.CitaOutcome, error)
  func (r *AnalyticsRepo) CitaPatientDates(ctx context.Context, citaIDs []string) (map[string]domain.PatientDate, error) // lotes de 500
  ```
  `CitaOutcomes`: todas las citas con `fecha` en [from, to) (también canceladas), contrato con nombre como `OpportunityHistogram` (alias, nombre, «Contrato <código>»), una consulta NOLOCK + MAXDOP 1, caché `detout:`. `CitaPatientDates`: autoid y fecha de esos IDs (sin caché).

- [ ] **Step 1: Write failing integration tests** `TestCitaOutcomes_Replica` (rango 2026-10-01..2026-11-01, today 2026-11-29): hay filas; Σ `!Cancelled && Past` con `Attended` = COUNT directo de `estado='A'` en el rango; ninguna fila con `Attended && Unclosed`; todas con `PatientID` y `Date`; sin cédula ninguna `Bot`. `TestCitaPatientDates_Replica`: para 3 IDs tomados de `CitaOutcomes` devuelve su autoid y fecha; ID inexistente ausente; lista vacía → mapa vacío.
- [ ] **Step 2: Run to verify fail** (no compila).
- [ ] **Step 3: Implement** tipos, métodos, interfaz y mock.
- [ ] **Step 4: Run** integración + `go build ./... && go test ./...`.
- [ ] **Step 5: Commit** `feat(siesa): citas del período con su resultado para las vistas de detalle`

### Task 2: Avisos de confirmación y horario por hora

**Files:**
- Modify: `internal/repository/local/notification_repo.go` (+ test de integración del paquete), `internal/config/business_hours.go` (+ test), `internal/api/internal_handler.go` (nueva interfaz de lectura de avisos)

**Interfaces:**
- Produces:
  ```go
  // domain
  type ReminderRecord struct{ CitaID, Status string; Unsent bool }
  // local
  func (r *NotificationRepo) ConfirmationReminders(ctx context.Context, since time.Time) ([]domain.ReminderRecord, error)
  // config: celdas [día 0=domingo..6][hora 0..23] con alguna ventana de atención abierta (sin festivos; semana cerrada = todo false)
  func (b BusinessHours) OpenHourGrid() [7][24]bool
  // api
  type ReminderReader interface { ConfirmationReminders(ctx context.Context, since time.Time) ([]domain.ReminderRecord, error) }
  func (h *InternalHandler) SetReminderReader(r ReminderReader)
  ```
  `ConfirmationReminders`: `notification_history` con `type='confirmation'`, `appointment_id` no vacío y `created_at >= since`.

- [ ] **Step 1: Write failing tests** `TestConfirmationReminders` (integración local): inserta 3 filas (confirmation/confirmed, confirmation/escalated_to_ivr unsent=1, waiting_list/confirmed) y una vieja → devuelve solo las 2 de confirmation recientes con su `Unsent`. `TestOpenHourGrid`: con `DefaultBusinessHours()` el martes 10 h está abierto y el martes 23 h y el domingo 3 h cerrados; `BusinessHours{closed: true}` todo cerrado.
- [ ] **Step 2: Run to verify fail.**
- [ ] **Step 3: Implement** (hora abierta si alguna ventana cubre algún minuto de esa hora: `start < (h+1)*60 && end > h*60`); cablear `SetReminderReader` en `cmd/server/main.go` con el `NotificationRepo`.
- [ ] **Step 4: Run** tests + suite.
- [ ] **Step 5: Commit** `feat(detalle): avisos de confirmación y horario por hora`

### Task 3: Endpoint `/api/internal/siesa/detalle`

**Files:**
- Create: `internal/api/detail.go`, `internal/api/detail_test.go`
- Modify: `cmd/server/main.go` (ruta), `CLAUDE.md` (bullet en ROBUSTEZ junto a los de oportunidad y dirección)

**Interfaces:**
- Consumes: Task 1 y 2.
- Produces (JSON que consume el dashboard):
  ```go
  type DetailCounts struct {
      Citas       int `json:"citas"`        // no canceladas, todo el período
      Canceladas  int `json:"canceladas"`
      Pasadas     int `json:"citas_pasadas"` // no canceladas y pasadas
      Atendidas   int `json:"atendidas"`
      SinCerrar   int `json:"sin_cerrar"`
      Inasist     int `json:"inasistencias"`
  }
  type DetailAsuntoRow struct { Asunto int `json:"asunto"`; Bot bool `json:"bot"`; DetailCounts }
  type DetailContractRow struct { Contract string `json:"contrato"`; Name string `json:"nombre"`; Bot bool `json:"bot"`; DetailCounts }
  type DetailReminderRow struct { Category string `json:"categoria"`; DetailCounts }
  type DetailResponse struct {
      From string `json:"from"`; To string `json:"to"`; BotUserConfigured bool `json:"bot_user_configured"`
      ByAsunto []DetailAsuntoRow `json:"by_asunto"`; ByContract []DetailContractRow `json:"by_contrato"`
      ByReminder []DetailReminderRow `json:"by_recordatorio"`
      Horario *[7][24]bool `json:"horario,omitempty"`
  }
  func classifyReminder(status string, unsent bool) string // categoría según Global Constraints
  func aggregateDetail(citas []domain.CitaOutcome, reminderByKey map[domain.PatientDate]string, cutoff string) (asunto []DetailAsuntoRow, contract []DetailContractRow, reminder []DetailReminderRow)
  ```
  El handler: `analyticsRangeFromRequest(r, 30, now)`; `today` local; `CitaOutcomes`; avisos con `since = from − 45 días`; `CitaPatientDates` de los IDs de los avisos; para cada (autoid, fecha) la mejor categoría (prioridad de Global Constraints); `cutoff = hoy − 44 días` (citas con fecha < cutoff → `sin_dato`); `Horario` desde `h.cfg.Hours().OpenHourGrid()`. Listas nunca `null`. Sin lector de avisos: todas las pasadas en `no_consta` salvo las anteriores al corte.

- [ ] **Step 1: Write failing tests** `TestClassifyReminder` (tabla con cada estado de Global Constraints, `escalated_to_ivr` unsent=0 → sin_respuesta, unsent=1 → no_consta, `algo_nuevo` → otra_respuesta). `TestAggregateDetail`: paciente P1 con dos citas el 2026-11-10 (asunto 8, bot) y un aviso «confirmo» bajo una de ellas → las dos en `confirmo`; P2 con aviso `sin_respuesta` y otro `confirmo` el mismo día → `confirmo`; P3 sin aviso → `no_consta`; cita del 2026-10-01 con cutoff 2026-10-16 → `sin_dato`; una cancelada suma solo en `Canceladas`; una futura suma en `Citas` y no en `Pasadas`. `TestHandleSiesaDetalle_RangeTooLong` (400), `_NoCedula` (`bot_user_configured=false`, cédula vacía al repo, listas `[]`), `_NoAnalytics` (503).
- [ ] **Step 2: Run to verify fail.**
- [ ] **Step 3: Implement** + ruta + CLAUDE.md.
- [ ] **Step 4: Run** tests + suite.
- [ ] **Step 5: Commit** `feat(siesa): endpoint de las vistas de detalle`

## Dashboard (neuro-dashboard, rama `feat/kpi-detalle`)

### Task 4: Lecturas locales: mapa de calor y escalaciones por hora

**Files:**
- Create: `internal/kpi/detail_local.go`, `internal/kpi/detail_local_integration_test.go`
- Modify: `internal/kpi/handlers.go`, `cmd/server/main.go`

**Interfaces:**
- Produces:
  ```go
  type HeatmapCell struct { Weekday int `json:"dia"`; Hour int `json:"hora"`; Sessions int `json:"sesiones"` } // Weekday: 0=domingo (DAYOFWEEK−1)
  type HourEscalation struct { Hour int `json:"hora"`; Escalated int `json:"escaladas"`; MedianWaitMin *float64 `json:"mediana_espera_min"`; NeverAttendedPct *float64 `json:"nunca_atendidas_pct"` }
  func (r *Repository) GetSessionHeatmap(ctx context.Context, from, to string) ([]HeatmapCell, error)  // solo celdas con datos
  func (r *Repository) GetEscalationsByHour(ctx context.Context, from, to string) ([]HourEscalation, error) // 24 filas siempre
  // handlers: GET /api/sessions/heatmap, GET /api/escalation/by-hour (period.FromQuery, 400)
  ```
  Mapa: `session_started` con `JSON_EXTRACT(event_data,'$.proactive') IS NULL`. Por hora: `HOUR(escalated_at)`; mediana de `TIMESTAMPDIFF(SECOND, escalated_at, first_agent_msg_at)/60` de las atendidas (en Go); % nunca = sin `first_agent_msg_at` y outcome en (`agent_no_show`,`expired`) ÷ (atendidas + esas); nil sin denominador. Caché con `r.cache.do`.

- [ ] **Step 1: Write failing integration test** `TestDetailLocal`: 2 sesiones iniciadas el mismo día a las 10 h (una proactiva) → una celda con 1; escalaciones a las 9 h: atendida a los 4 min, atendida a los 10 min, `agent_no_show` sin respuesta, una abierta (outcome NULL) → hora 9: escaladas 4, mediana 7, nunca 33,3 %; otra hora sin datos con mediana y % nil; 24 filas.
- [ ] **Step 2: Run to verify fail.**
- [ ] **Step 3: Implement** + handlers + rutas (añadir los dos al mapa de `TestPeriodHandlers_RejectBadRange`).
- [ ] **Step 4: Run** tests + suite.
- [ ] **Step 5: Commit** `feat(kpi): mapa de calor de sesiones y espera de asesor por hora`

### Task 5: `GET /api/detail`

**Files:**
- Create: `internal/detail/detail.go`, `internal/detail/handler.go`, `internal/detail/detail_test.go`
- Modify: `cmd/server/main.go`

**Interfaces:**
- Consumes: respuesta del bot (Task 3) como `BotData`; `opportunity` para la oportunidad por entidad (`opportunity.Aggregate` ya existente, vía el mismo `botSource`).
- Produces:
  ```go
  type Rates struct { Pasadas, Atendidas, SinCerrar, Inasist int; NoShowPct *float64 } // json snake_case
  type GroupRow struct { Name string; Rates }
  type EntityRow struct { Name string; Citas int; BotPct, NoShowPct, CancelPct *float64; OppMedianDays *float64 }
  type Result struct {
      From, To string; BotUserConfigured bool; SiesaError bool
      BySpecialty, ByCreator, ByReminder []GroupRow; Entities []EntityRow; EntityTotal EntityRow
      Horario *[7][24]bool
  }
  func Aggregate(bot *BotData, oppByEntity map[string]float64, cutoffNote string) Result // bot nil = SIESA caída
  const CreatorBot, CreatorAgent = "Bot", "Asesor"
  ```
  Especialidad con `specialty.ForAsunto`; quién agendó sumando por `bot`; recordatorio con rótulos «Confirmó», «Respondió de otra forma», «Se le envió y no respondió», «No consta envío», «Sin dato de recordatorio» en ese orden; entidades ordenadas por citas desc con la mediana de oportunidad unida por nombre (nil si no está); `NoShowPct = Inasist / (Atendidas+SinCerrar+Inasist)`; `CancelPct = Canceladas / (Citas+Canceladas)`. Handler: `period.FromQuery(q, now, 30)`; pide `/api/internal/siesa/detalle` y `/api/internal/siesa/oportunidad` (si la segunda falla, columna nil); bot caído → `Aggregate(nil, …)` con 200.

- [ ] **Step 1: Write failing tests** `TestAggregate_Specialty` (asuntos 8 y 9 → una fila Neurología sumada; %), `TestAggregate_Creator` (bot/asesor), `TestAggregate_ReminderOrder` (las 5 filas en el orden fijado aunque falte alguna categoría), `TestAggregate_Entities` (orden, unión con oportunidad, `CancelPct`, total), `TestAggregate_ZeroDenominators` (todo nil), `TestAggregate_SiesaDown`.
- [ ] **Step 2: Run to verify fail.**
- [ ] **Step 3: Implement** + ruta.
- [ ] **Step 4: Run** tests + suite.
- [ ] **Step 5: Commit** `feat(detail): endpoint de las vistas de detalle`

### Task 6: Interfaz

**Files:**
- Create: `frontend/src/lib/detail.ts`, `frontend/src/lib/detail.test.ts`, `frontend/src/components/DetailTables.tsx`, `frontend/src/components/Heatmap.tsx`
- Modify: `frontend/src/pages/Appointments.tsx` (sección «Por entidad»), `frontend/src/pages/Siesa.tsx` (tres tablas de inasistencia), `frontend/src/pages/Sessions.tsx` (mapa de calor), `frontend/src/pages/Escalation.tsx` (espera por hora)

**Interfaces:**
- Consumes: `/api/detail`, `/api/sessions/heatmap`, `/api/escalation/by-hour`.
- Produces (`lib/detail.ts`): tipos espejo; `heatGrid(cells: HeatmapCell[]): number[][]` (7×24, 0 donde no hay); `heatLevel(v: number, max: number): number` (0..4); `DAY_LABELS` lun–dom (orden de la vista: lunes primero, mapeando 0=domingo al final); textos de ayuda (`NO_SHOW_HELP`, `REMINDER_HELP` con «solo WhatsApp; el IVR se omite» y la nota de 44 días, `ENTITY_HELP` con «oportunidad por fecha de solicitud»).

- [ ] **Step 1: Write failing tests** `heatGrid` (celda dia=1 hora=10 → fila lunes, columna 10; domingo dia=0 → última fila), `heatLevel` (0 con max 0; max → 4; mitad → 2).
- [ ] **Step 2: Run to verify fail** (`bash scripts/dev.sh fe-test`).
- [ ] **Step 3: Implement** tablas (fila de total, «—» para nil, `pctOrDash` de `lib/direction`), mapa de calor (escala de un solo color, celdas fuera de `horario` con borde punteado si viene), avisos «No se pudo leer SIESA» / «falta la cédula del bot», `StatGroup`/«…» al cargar.
- [ ] **Step 4: Run** `fe-test`, `ts`, `build-fe`.
- [ ] **Step 5: Commit** `feat(detail): vistas de detalle en Agendamiento, Operación SIESA, Sesiones y Escalación`
