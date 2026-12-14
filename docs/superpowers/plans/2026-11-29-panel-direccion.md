# Panel de dirección — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Una página «Dirección» que demuestra el peso del bot: pesos movidos (dos capas), horas de asesor ahorradas y agenda que llena, con tabla por especialidad.

**Architecture:** El bot expone `GET /api/internal/siesa/direccion` con agregados sin PII (valor de citas atendidas por asunto × bot con los criterios de «sin el bot», pendientes y ocupación del período), cruzando SIESA con su BD local. El dashboard (`GET /api/direction`) agrupa por especialidad, suma demanda sin cupo, tareas, horas y la referencia de Néctar de su MySQL, y una página React lo muestra con el período común y la variación.

**Tech Stack:** Go 1.26 (net/http, go-mssqldb, mysql), React + TS + TanStack Query + vitest.

**Spec:** `docs/superpowers/specs/2026-11-29-panel-direccion-design.md` (bot repo).

## Global Constraints

- Período [from, to) `YYYY-MM-DD`, `to` exclusivo, hora local, máx. 92 días; fuera de eso 400 (`analyticsRangeFromRequest` en el bot, `period.FromQuery` en el dashboard).
- Ningún dato de paciente ni ID de cita sale del bot: solo agregados.
- «Cita del bot» = `cod_user_asigna_cita` = `cfg.SIESAAssignUserCedula` (trim; "000000" o vacía = no configurada → `bot_user_configured=false`), aunque un asesor haya intervenido (decisión 6 del dueño).
- Consultas = asuntos 1, 7, 8, 9, 10, 11.
- Consultas SIESA: `WITH (NOLOCK)`, agregado o acotado al período, `OPTION (MAXDOP 1)`, caché del repo (`r.cached`/`r.store`).
- Minutos por defecto: agendar 8, reprogramar 5, confirmar 2, cancelar 3; `HORAS_ASESOR_MES=182`.
- Sin metas ni colores en el panel; solo `DeltaBadge` contra `previousRange`.
- Despliegue: bot antes que dashboard.
- Nunca `--no-verify`; identificadores en inglés, comentarios en español.
- Comandos: bot `go build ./... && go test ./...`; dashboard `go test ./...`, `bash scripts/dev.sh fe-test`, `bash scripts/dev.sh ts`. Integración SIESA del bot: `go test -tags integration ./internal/repository/siesa/ -run Direction` con el DSN de la réplica local (ver `opportunity_integration_test.go`).

## Review Focus

1. Cédula del bot sin configurar → el panel dice que falta configurarla; nunca «$0 movidos por el bot» como si fuera real.
2. El bot o SIESA caídos → las cifras de SIESA dicen «No se pudo leer SIESA» y las de la BD local (horas, demanda) se muestran igual.
3. Período sin cupos o sin citas → porcentajes «—» (null), nunca NaN ni 0 % engañoso.
4. Mes pasado → «por atender» no aparece; mes en curso → aparece.
5. Consulta con `Valor` 0 o sin fila → tarifa del contrato; sin ninguna tarifa → `sin_tarifa`, no suma.

---

## Bot (Neurobotv2, rama `feat/panel-direccion`)

### Task 1: Valor y ocupación del período en SIESA

**Files:**
- Modify: `internal/domain/analytics.go`
- Modify: `internal/repository/siesa/analytics_repo.go`
- Test: `internal/repository/siesa/direction_integration_test.go` (build tag `integration`)

**Interfaces:**
- Produces (domain):
  ```go
  type CitaValue struct {
      CitaID      string
      Asunto      int
      Bot         bool
      Attended    bool      // estado 'A'
      Value       float64   // 0 si no hay tarifa
      Priced      bool
      RequestedAt time.Time // fecha_solicitud, hora local
  }
  type OccupiedAsuntoRow struct { Asunto int `json:"asunto"`; Occupied int `json:"ocupados"`; OccupiedBot int `json:"ocupados_bot"` }
  type FreeAgendaRow struct { Asuntos []int `json:"asuntos"`; Free int `json:"libres"` }
  type PeriodOccupancy struct { Occupied []OccupiedAsuntoRow; Free []FreeAgendaRow }
  ```
- Produces (repo):
  - `func (r *AnalyticsRepo) CitaValues(ctx context.Context, botCedula, from, to string, today string) ([]domain.CitaValue, error)` — citas con `fecha` en [from, to) que están atendidas (`estado='A'`), más las no canceladas con `fecha >= today` (pendientes, `Attended=false`). Valor: consulta → `citas_procedimientos_asuntos.Valor`; si falta o es 0, tarifa por `AsuntoPctos`→`contratos.manual`→`sis_proc_precios` (`Tipo_proc='256'`); procedimiento/imagen → Σ `citas_procedimientos.Cantidad` × tarifa del código exacto o, si no, del código base antes del guion (`ORDER BY` exacto primero, como `price_repo.go`). `Priced=false` y `Value=0` si no se encontró tarifa para ningún renglón. Todo en una consulta con CTEs, agregada por cita.
  - `func (r *AnalyticsRepo) PeriodOccupancy(ctx context.Context, botCedula, from, to string) (domain.PeriodOccupancy, error)` — cupos de `programacion_medico_detalle` con `Fecha` en [from, to) y agenda activa: ocupados (`IdCita` no nulo) por asunto de la cita y si la cita es del bot; libres (sin cita, `Bloqueado=0`, `SinProgramacion=0`) por la lista ordenada de asuntos de la agenda (`programacion_medico_relacion_asunto`; sin asuntos → lista vacía).
  - Ambas se agregan a `SiesaAnalyticsReader` en `internal/api/internal_handler.go` (y a los mocks de prueba que implementan la interfaz).

- [ ] **Step 1: Write the failing integration test**

`TestCitaValues_Replica`: en un rango de 30 días de la réplica con citas atendidas: hay filas; toda fila `Attended` tiene `Asunto>0`; las de consulta con tarifa tienen `Value>0`; ninguna fila `Attended=false` tiene fecha pasada (se valida comparando con una consulta directa de conteo de pendientes ≥ today). `TestPeriodOccupancy_Replica`: Σ ocupados ≥ Σ ocupados_bot; con `botCedula=""` todo `OccupiedBot==0`; cada `FreeAgendaRow.Asuntos` está ordenada ascendente. Más un caso de tarifa: una consulta con `cpa.Valor=0` de la réplica (buscarla con SQL en el test; `t.Skip` si no hay) sale con `Value>0` cuando su contrato tiene tarifa.

- [ ] **Step 2: Run to verify it fails**

Run: `go test -tags integration ./internal/repository/siesa/ -run "CitaValues|PeriodOccupancy" -v`
Expected: FAIL de compilación (`CitaValues` no definido).

- [ ] **Step 3: Implement types and both repo methods** (caché por clave `dirval:`/`dirocc:` + cédula + rango).

- [ ] **Step 4: Run to verify it passes**

Run: el mismo comando, con la réplica `siesa_db` arriba. Expected: PASS. Y `go build ./... && go test ./...` sin FAIL (mocks actualizados).

- [ ] **Step 5: Commit** `feat(siesa): valor de citas atendidas y ocupación del período`

### Task 2: Cruces con la BD local del bot

**Files:**
- Modify: `internal/repository/local/waiting_list_repo.go`
- Modify: `internal/repository/local/event_repo.go`
- Modify: `internal/api/internal_handler.go` (interfaces `WaitingListReader`, `EventKPIReader`)
- Test: `internal/repository/local/*_integration_test.go` existentes del paquete (mismo tag y DSN que ya usan)

**Interfaces:**
- Produces:
  - `func (r *WaitingListRepo) WLBookedAppointments(ctx context.Context, apptIDs []string) (map[string]bool, error)` — misma fuente doble que `CountWLBookings`; `CountWLBookings` pasa a ser `len` de esta (sin cambiar su resultado).
  - `func (r *EventRepo) ReminderRescheduledAppointments(ctx context.Context, apptIDs []string) (map[string]bool, error)` — IDs de `apptIDs` cuyo `appointment_created` lleva `reschedule_from` = el `appointment_id` de un `notification_reschedule_self_service`, o cuyo `appointment_created` está en una sesión con `notification_reschedule_confirmed`.
  - Ambas con lotes de ≤ 500 IDs por consulta; lista vacía → mapa vacío sin consulta.

- [ ] **Step 1: Write the failing tests**

`TestWLBookedAppointments`: inserta una entrada de lista de espera con `appointment_id='A1'` y un `flow_events` `lista_espera/booked` `ref_id='A2'`; con `["A1","A2","A3"]` devuelve `{A1:true, A2:true}`; `CountWLBookings` con la misma lista sigue dando 2. `TestReminderRescheduledAppointments`: sesión S1 con `notification_reschedule_self_service {appointment_id:"OLD1"}` y `appointment_created {appointment_id:"N1", reschedule_from:"OLD1"}`; sesión S2 con `notification_reschedule_confirmed` y `appointment_created {appointment_id:"N2", reschedule_from:"OLD2"}`; sesión S3 con `appointment_created {appointment_id:"N3", reschedule_from:"OLD3"}` sin recordatorio → `{N1:true, N2:true}`.

- [ ] **Step 2: Run to verify they fail** (`go test -tags integration ./internal/repository/local/ -run "WLBooked|ReminderRescheduled" -v` → no compila).
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run to verify they pass**, más `go build ./... && go test ./...`.
- [ ] **Step 5: Commit** `feat(local): citas de lista de espera y salvadas por recordatorio`

### Task 3: Endpoint `/api/internal/siesa/direccion`

**Files:**
- Create: `internal/api/direction.go` (agregación pura + handler)
- Modify: `cmd/server/main.go` (ruta)
- Modify: `CLAUDE.md` (bullet en ROBUSTEZ junto al de oportunidad)
- Test: `internal/api/direction_test.go`

**Interfaces:**
- Consumes: Task 1 y Task 2; `SlotRecovery(ctx, from, to)` (`RefillCitaIDs`); `h.cfg.Hours().Open(t time.Time) bool`.
- Produces (respuesta JSON; el dashboard la consume tal cual):
  ```go
  type DirectionCriterion struct { Citas int `json:"citas"`; Value float64 `json:"valor"` }
  type DirectionValueRow struct {
      Asunto      int     `json:"asunto"`
      Bot         bool    `json:"bot"`
      Citas       int     `json:"citas"`      // atendidas
      Value       float64 `json:"valor"`
      Unpriced    int     `json:"sin_tarifa"`
      WithoutBot  DirectionCriterion `json:"sin_bot"`       // deduplicado; ceros si !Bot
      OutOfHours  DirectionCriterion `json:"fuera_horario"`
      WaitingList DirectionCriterion `json:"lista_espera"`
      Reminder    DirectionCriterion `json:"recordatorio"`
  }
  type DirectionResponse struct {
      From              string                     `json:"from"`
      To                string                     `json:"to"`
      BotUserConfigured bool                       `json:"bot_user_configured"`
      ValueByAsunto     []DirectionValueRow        `json:"value_by_asunto"`
      PendingBot        DirectionCriterion         `json:"pending_bot"`
      OccupiedByAsunto  []domain.OccupiedAsuntoRow `json:"occupied_by_asunto"`
      FreeByAgenda      []domain.FreeAgendaRow     `json:"free_by_agenda"`
  }
  func aggregateDirection(values []domain.CitaValue, refill, wl, reminder map[string]bool, open func(time.Time) bool) (rows []DirectionValueRow, pending DirectionCriterion)
  ```
  Criterio lista de espera = `refill[id] && wl[id]`. Listas nunca `null` (vacías `[]`).

- [ ] **Step 1: Write the failing tests**

`TestAggregateDirection`: tres citas del bot atendidas, asunto 8: C1 $100 pedida a las 22:00 (fuera), C2 $50 en refill y wl, C3 $30 sin criterio; C4 del bot atendida asunto 8, $20, fuera de horario Y en reminder; C5 de asesor atendida asunto 8 $70 pedida a las 22:00; C6 del bot pendiente $40; C7 del bot atendida sin tarifa. Con `open` = 7–19 h. Espera fila (8, bot): `Citas=5, Value=200, Unpriced=1, WithoutBot={3, 170}, OutOfHours={2, 120}, WaitingList={1, 50}, Reminder={1, 20}`; fila (8, !bot): `Citas=1, Value=70`, criterios en cero; `pending={1, 40}`. C2 solo en `refill` (sin `wl`) no cuenta en lista de espera (caso aparte).
`TestHandleSiesaDireccion_RangeTooLong`: `from=2026-01-01&to=2026-06-01` → 400. `TestHandleSiesaDireccion_NoCedula`: cédula "000000" → 200, `bot_user_configured=false`, y el repo se llamó con cédula vacía. `TestHandleSiesaDireccion_NoAnalytics`: sin `siesaAnalytics` → 503.

- [ ] **Step 2: Run to verify they fail** (`go test ./internal/api/ -run Direccion -v` / `-run AggregateDirection`).
- [ ] **Step 3: Implement** `aggregateDirection` y `HandleSiesaDireccion` (patrón de `HandleSiesaOportunidad`: `analyticsRangeFromRequest(r, 30, time.Now())`, `analyticsQueryTimeout`, `isClientAbort`; `today` = fecha local de hoy; IDs de citas del bot atendidas → `SlotRecovery`, `WLBookedAppointments`, `ReminderRescheduledAppointments`; si `waitingListRepo` o `eventRepo` son nil, mapas vacíos). Ruta `GET /api/internal/siesa/direccion`. Bullet de CLAUDE.md: qué devuelve, que la cita del bot cuenta aunque intervenga un asesor, y el horario de hoy para fechas pasadas.
- [ ] **Step 4: Run to verify they pass**, más `go build ./... && go test ./...`.
- [ ] **Step 5: Commit** `feat(siesa): endpoint del panel de dirección`

---

## Dashboard (neuro-dashboard, rama `feat/panel-direccion` desde `feat/migracion-nectar`)

### Task 4: Configuración de minutos y jornada

**Files:**
- Create: `internal/direction/config.go`
- Test: `internal/direction/config_test.go`

**Interfaces:**
- Produces:
  ```go
  type Config struct {
      MinSchedule, MinReschedule, MinConfirm, MinCancel float64 // minutos por tarea
      HoursPerMonth float64
  }
  func LoadConfig(lookup func(string) (string, bool)) (Config, []string) // warnings nombran solo la variable
  ```
  Variables: `MINUTOS_ASESOR_AGENDAR` (8), `MINUTOS_ASESOR_REPROGRAMAR` (5), `MINUTOS_ASESOR_CONFIRMAR` (2), `MINUTOS_ASESOR_CANCELAR` (3), `HORAS_ASESOR_MES` (182). Vacía = defecto; inválida, negativa, NaN o Inf = defecto + warning; `HORAS_ASESOR_MES=0` = defecto + warning (evita división por cero).

- [ ] **Step 1: Write the failing test** `TestLoadConfig`: sin variables → los cinco defectos y sin warnings; `MINUTOS_ASESOR_AGENDAR=10` → 10; `MINUTOS_ASESOR_CONFIRMAR=abc` → 2 y un warning que contiene `MINUTOS_ASESOR_CONFIRMAR` y no `abc`; `-1`, `NaN`, `Inf` → defecto + warning; `HORAS_ASESOR_MES=0` → 182 + warning.
- [ ] **Step 2: Run to verify it fails** (`go test ./internal/direction/ -run LoadConfig -v`).
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run to verify it passes.**
- [ ] **Step 5: Commit** `feat(direction): minutos por tarea y jornada configurables`

### Task 5: Datos locales del panel

**Files:**
- Create: `internal/kpi/direction.go`
- Test: `internal/kpi/direction_test.go` (pruebas puras) y, si el paquete ya tiene integración MySQL, un caso ahí.

**Interfaces:**
- Consumes: `frictionCatalogMap.specialty(code)`, `r.frictionCatalog(ctx)` (mismo paquete), `r.cache`.
- Produces:
  ```go
  type TaskCounts struct { Schedule, Reschedule, Confirm, Cancel int } // json: agendar, reprogramar, confirmar, cancelar
  type DirectionLocal struct {
      Tasks            TaskCounts     `json:"tasks"`
      DemandBySpecialty map[string]int `json:"demand_by_specialty"`
      NectarMedianMin  *float64       `json:"nectar_median_min"`
  }
  func (r *Repository) GetDirectionLocal(ctx context.Context, from, to string) (DirectionLocal, error)
  func demandBySpecialty(rows []demandRow, cat frictionCatalogMap) map[string]int // demandRow{SessionID, CupsCode string}
  func medianMinutes(durations []float64) *float64
  ```
  - Tareas por fecha del evento en [from, to): agendar = `appointment_created` sin `reschedule_from` (vacío o ausente); reprogramar = con `reschedule_from`; confirmar = `notification_confirmed` + `notification_confirmed_ivr`; cancelar = `notification_cancel_confirmed` + `notification_cancelled_ivr` + `appointment_cancelled`. Se excluye la tarea si existe `escalations` de la misma `session_id` con `first_agent_msg_at` no nulo y `<=` `created_at` del evento (los eventos con sesión vacía, como los del IVR, nunca se excluyen).
  - Demanda: `waiting_list_joined`, `slots_none_fit`, `no_slots_found` del período con su `cups_code`; una sesión cuenta una vez por especialidad; especialidad desconocida → `specialty.Other`.
  - La exclusión por asesor usa solo `escalations.first_agent_msg_at`: el sincronizador de Néctar ya la llena para las escalaciones `nectar:*` (CLAUDE.md, D5), así que cubre las dos líneas.
  - Néctar: mediana de `TIMESTAMPDIFF(SECOND, first_response_at, closed_at)/60` de `nectar_waiting_cycles` con `closed_at` en el período (convertido a UTC como en `line.go`) y ambas fechas no nulas; sin la tabla o sin filas → nil.

- [ ] **Step 1: Write the failing tests** `TestDemandBySpecialty`: S1 con CUPS de neurología dos veces y uno de fisiatría → neurología 1, fisiatría 1; S2 con un CUPS desconocido → `specialty.Other` 1. `TestMedianMinutes`: `[]` → nil; `[3,1,2]` → 2; `[1,2,3,4]` → 2.5.
- [ ] **Step 2: Run to verify they fail** (`go test ./internal/kpi/ -run "DemandBySpecialty|MedianMinutes" -v`).
- [ ] **Step 3: Implement** `GetDirectionLocal` con caché `direction:<from>|<to>`.
- [ ] **Step 4: Run to verify they pass**, más `go test ./...`.
- [ ] **Step 5: Commit** `feat(kpi): datos locales del panel de dirección`

### Task 6: `GET /api/direction`

**Files:**
- Create: `internal/direction/direction.go` (agregación pura), `internal/direction/handler.go`
- Modify: `cmd/server/main.go` (`direction.LoadConfig(os.LookupEnv)` con warn log; ruta)
- Test: `internal/direction/direction_test.go`

**Interfaces:**
- Consumes: respuesta del bot de Task 3 (decodificada en `BotData`, espejo de `DirectionResponse`); `kpi.DirectionLocal`; `Config`; `specialty.ForAsunto`.
- Produces:
  ```go
  type Money struct {
      BotValue, WithoutBotValue, TotalValue, PendingValue float64 // json: bot_value, sin_bot_value, total_value, pending_value
      Unpriced int `json:"sin_tarifa"`
      Criteria map[string]Criterion `json:"criteria"` // fuera_horario, lista_espera, recordatorio
  }
  type Hours struct {
      Tasks kpi.TaskCounts `json:"tasks"`; Hours float64 `json:"hours"`; FTE float64 `json:"fte"`
      Minutes map[string]float64 `json:"minutes"`; HoursPerMonth float64 `json:"hours_per_month"`
      NectarMedianMin *float64 `json:"nectar_median_min"`
  }
  type Agenda struct { Occupied, OccupiedBot, Free int; OccupancyPct, BotPct *float64 }
  type SpecialtyRow struct { Name string; Occupied, OccupiedBot, Free, Demand int; OccupancyPct, BotPct *float64; BotValue, WithoutBotValue float64 }
  type Result struct {
      From, To string; BotUserConfigured bool `json:"bot_user_configured"`; SiesaError bool `json:"siesa_error"`
      Money *Money `json:"money"`; Agenda *Agenda `json:"agenda"`; Hours Hours `json:"hours"`
      BySpecialty []SpecialtyRow `json:"by_specialty"`; Total SpecialtyRow `json:"total"`
  }
  func Aggregate(bot *BotData, local kpi.DirectionLocal, cfg Config, days int) Result // bot nil = SIESA no disponible
  const MixedAgendas = "Agendas mixtas"
  ```
  - json en snake_case para todos los campos.
  - Horas = (agendar×MinSchedule + reprogramar×MinReschedule + confirmar×MinConfirm + cancelar×MinCancel)/60; FTE = horas / (HoursPerMonth × days / 30).
  - Libres de una agenda: si todos sus asuntos dan la misma `specialty.ForAsunto`, a esa; si dan varias, a `MixedAgendas`; lista vacía → `specialty.Other`.
  - Porcentajes nil cuando el denominador es 0.
  - `bot == nil` → `SiesaError=true`, `Money=nil`, `Agenda=nil`; filas por especialidad solo con demanda.
  - Filas ordenadas por `Occupied+Free` desc, luego nombre; `Total` = suma (porcentajes recalculados).
  - Handler: `period.FromQuery(q, now, 30)` → 400; bot deshabilitado o error → `Aggregate(nil, …)` con 200 (las cifras locales se ven); error de la BD local → 500.

- [ ] **Step 1: Write the failing tests** `TestAggregate_Money`: dos filas del bot (asunto 8 valor 200 sin_bot 170; asunto 2 valor 100) y una de asesor (asunto 8 valor 70) → `BotValue=300, WithoutBotValue=170, TotalValue=370`, criterios sumados. `TestAggregate_Hours`: tareas 10/2/30/4 con los defectos → `Hours=(80+10+60+12)/60=2.7`; días 30, 182 h → `FTE≈0.0148`. `TestAggregate_MixedAgenda`: libres con asuntos `[8,9]` → neurología; `[8,15]` → `MixedAgendas`. `TestAggregate_ZeroDenominators`: sin cupos → `OccupancyPct` y `BotPct` nil. `TestAggregate_SiesaDown`: `bot=nil` con demanda local → `SiesaError`, `Money==nil`, filas con demanda y `Hours` calculadas.
- [ ] **Step 2: Run to verify they fail** (`go test ./internal/direction/ -v`).
- [ ] **Step 3: Implement** agregación, handler (mismo `botSource` que `opportunity`) y cableado en `main.go`.
- [ ] **Step 4: Run to verify they pass**, más `go test ./...`.
- [ ] **Step 5: Commit** `feat(direction): endpoint del panel de dirección`

### Task 7: Página «Dirección»

**Files:**
- Create: `frontend/src/lib/direction.ts`, `frontend/src/lib/direction.test.ts`, `frontend/src/pages/Direction.tsx`
- Modify: `frontend/src/nav.ts` (primer ítem `{ path: "/direccion", label: "Dirección", icon: Briefcase }`), `frontend/src/App.tsx` (ruta lazy)

**Interfaces:**
- Consumes: `/api/direction` (Task 6); `usePeriodRanges`, `PeriodSelector`, `StatCard` (`delta`), `DeltaBadge`, `DataTable`/tabla de `OpportunityTables` como referencia de estilo.
- Produces (`lib/direction.ts`): tipos espejo de `Result`; `fmtCOPShort(v: number): string` («$48,2 M», «$950 mil», «$0»); `fmtCOP(v: number): string` (completo es-CO, sin decimales); `fmtHours(h: number): string` («312 h»); `fmtFTE(f: number): string` («≈ 1,9 personas a tiempo completo»); `pctOrDash(v: number | null): string`; `moneyHint(m: Money | null, siesaError: boolean, botConfigured: boolean): string`; `DIRECTION_HELP` (textos de ayuda de cada tarjeta: cómo se mide, «valor estimado a tarifa del contrato», «N citas sin tarifa no suman», «se usa el horario de atención de hoy», «los criterios pueden solaparse», «las tareas en que un asesor respondió antes no cuentan», minutos usados).

- [ ] **Step 1: Write the failing tests** (`direction.test.ts`): `fmtCOPShort(48_200_000)` → `"$48,2 M"`; `fmtCOPShort(950_000)` → `"$950 mil"`; `fmtCOPShort(0)` → `"$0"`; `fmtCOP(1234567)` → `"$1.234.567"`; `pctOrDash(null)` → `"—"`; `moneyHint(null, true, true)` → `"No se pudo leer SIESA."`; `moneyHint(null, false, false)` contiene `"cédula del bot"`; `fmtFTE(1.94)` → `"≈ 1,9 personas a tiempo completo"`.
- [ ] **Step 2: Run to verify they fail** (`bash scripts/dev.sh fe-test`).
- [ ] **Step 3: Implement** lib y página: encabezado con `PeriodSelector`; dos consultas (`cur` y `prev`); tres `StatCard` — pesos («$X movidos por el bot», pista «$Y no habrían ocurrido sin él · de $T atendidos en total» y «por atender: $Z» solo si `pending_value>0`; desglose de criterios en el `title`), horas (`fmtHours`, `fmtFTE`, referencia Néctar «una atención en Néctar dura N min (mediana)» o «sin datos de Néctar en el período»), agenda (`BotPct`, pista con ocupación total); cada una con `DeltaBadge` (`higherIsBetter`); tabla por especialidad con fila total. Sin colores de meta. Aviso arriba si `!bot_user_configured` o `siesa_error`.
- [ ] **Step 4: Run to verify they pass**: `bash scripts/dev.sh fe-test`, `bash scripts/dev.sh ts`, `bash scripts/dev.sh build-fe`.
- [ ] **Step 5: Commit** `feat(direction): página del panel de dirección`
