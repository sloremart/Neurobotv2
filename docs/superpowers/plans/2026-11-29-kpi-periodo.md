# KPIs parte 1 — período común, conversión oficial, metas y oportunidad de cita — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Que cada página principal del dashboard muestre el período elegido (día o mes) con variación contra el anterior, una sola conversión oficial, metas configurables en un solo lugar y el indicador nuevo de oportunidad de cita.

**Architecture:** El backend del dashboard gana un único parser de rango `[from, to)` (`internal/period`) y todas las consultas que hoy reciben `days` o `date` pasan a recibir `from, to`; `days`/`date` se traducen a rango por compatibilidad. Las metas viven en `internal/targets` (valores por defecto en código + sobrescritura por variable de entorno) y se sirven por `GET /api/targets`. El bot gana `GET /api/internal/siesa/oportunidad` (histograma agregado, sin PII) y rango de fechas en `slot-recovery` y `conciliacion`; el dashboard agrega el histograma (promedio, mediana, % en meta) en `GET /api/opportunity`. En el frontend, un store de período (zustand) + `PeriodSelector` + helpers puros probados con vitest.

**Tech Stack:** Go 1.25 (ambos repos), MySQL 8.4 (BD del bot), SQL Server (SIESA, solo lectura), React 18 + TS + TanStack Query + zustand + react-router v6, vitest (nuevo, dev).

**Spec:** `docs/superpowers/specs/2026-11-29-kpi-periodo-oportunidad-design.md` (Neurobotv2, commit 5d49668).

**Repos y rama:** `C:\laragon\www\CHATBOT\Neurobotv2` (bot) y `C:\laragon\www\CHATBOT\neuro-dashboard` (dashboard), rama `feat/kpi-periodo` en ambos (ya creadas desde `feat/migracion-nectar`).

## Global Constraints

- Rango: `from`/`to` en `YYYY-MM-DD`, **`to` exclusivo**, hora de Colombia (el proceso corre con `TZ=America/Bogota`; nunca `toISOString()` en el frontend para fechas).
- Tope del rango pedido con `from`/`to`: **92 días**; más → **400**. `days` (1..365, inválido = 30) se mantiene por compatibilidad (Informes y exportaciones).
- Sin PII en respuestas nuevas: solo conteos, días, asuntos/especialidades, contratos.
- SIESA solo lectura, por el bot, con `WITH (NOLOCK)`, `OPTION (MAXDOP 1)`, caché del `AnalyticsRepo` y `analyticsQueryTimeout` (10 s).
- No cambiar el flujo del bot.
- Conversión oficial = «Conversión de intención» (`intent_conv_pct` = agendadas ÷ entraron a agendar) + línea «de las citas que el bot dice haber dado, X % están en SIESA» (`siesa_real ÷ bot_created` de `/api/siesa/conversion`).
- Metas iniciales (meta / alerta): conversión de intención 30/20 ↑, confirmación de recordatorios 60/45 ↑, inasistencia 8/12 ↓, pérdida real 9/12 ↓, mensajes sin respuesta 200/500 ↓, conversión real 15/— ↑, registro exitoso 80/— ↑, escalaciones atendidas 80/— ↑, fricción real 15/30 ↓, oportunidad consulta 15/— ↓ (días), oportunidad imágenes y procedimientos 10/— ↓ (días).
- Asuntos de consulta (meta de consulta): **1, 7, 8, 9, 10, 11**; los demás usan la meta de imágenes y procedimientos.
- Oportunidad: excluye `estado='C'`; base = `fecha_usuario_desea_cita` solo si `> fecha_solicitud` y `<= fecha`, si no `fecha_solicitud`; días = `DATEDIFF(DAY, base, fecha)`, se descartan negativos; ventana por `fecha_solicitud`.
- Bloques que miran al futuro («Ocupación próximos 14 días», «Próximas citas») no siguen el período y van rotulados.
- Informes y exportaciones conservan sus períodos; solo leen las metas.
- El `web/` del dashboard no se commitea. Nunca `--no-verify`/`LEFTHOOK=0`. Push solo con autorización. Identificadores en inglés, comentarios en español.
- Bot: tests con `go test`; lefthook (gofumpt + revive en archivos nuevos: comentario de paquete) en cada commit. Dashboard: `bash scripts/dev.sh go` (build + test) y `bash scripts/dev.sh ts` (tsc) en Docker, un comando Docker a la vez.

## Review Focus

1. **Mes en curso comparado con el anterior**: el 29 de noviembre, «noviembre» = 1–29 nov y el anterior = 1–29 oct (mismo número de días); el 31 de marzo el anterior es 1–28/29 feb (recortado al fin de mes), nunca 1–31 feb ni marzo entero. Test en Task 8 (`previousRange`).
2. **Cambio de año y fechas locales**: día 2026-01-01 → anterior 2025-12-31; mes enero → anterior diciembre del año previo; las fechas se arman con la fecha local, no UTC (a las 20:00 de Bogotá `toISOString` ya es el día siguiente). Tests en Task 8.
3. **Períodos vacíos**: oportunidad sin citas → `avg_days`/`median_days`/`within_pct` = `null`, nunca `NaN` ni 0; línea de verificación con `bot_created = 0` → «sin citas del bot en el período», no «0 %». Tests en Task 7 y Task 8 (`verificationPct`).
4. **Cédula del bot sin configurar** (`bot_user_configured=false`): la oportunidad sale completa pero sin separar bot/asesores (todo cuenta como asesores) y la UI lo avisa. Test en Task 2 (handler) y Task 7.
5. **Meta por variable de entorno inválida o apagada**: `TARGET_X=abc` o negativa → vale el valor por defecto + un `slog.Warn` al arrancar que nombra la variable; `TARGET_X=off` → meta sin valor (tarjeta sin color, `within_pct` null para ese tipo). Tests en Task 6.

---

## Parte A — Bot (Neurobotv2)

### Task 1: `slot-recovery` y `conciliacion` aceptan rango

**Files:**
- Modify: `internal/repository/siesa/analytics_repo.go` (`BotAppointmentsWithCups` :356, `SlotRecovery` :414)
- Modify: `internal/api/internal_handler.go` (interfaz `SiesaAnalyticsReader` :114, `HandleSiesaSlotRecovery` :757, `HandleSiesaConciliacion` :808; helper nuevo junto a `clampAnalyticsRange` :253)
- Test: `internal/api/slot_recovery_test.go`, `internal/api/internal_handler_test.go` (fakes existentes)

**Interfaces:**
- Produces: `SlotRecovery(ctx, from, to string) (domain.SlotRecoveryData, error)`; `BotAppointmentsWithCups(ctx, botCedula, from, to string) ([]domain.BotAppointmentCup, error)`; `analyticsRangeFromRequest(r *http.Request, defaultDays int, now time.Time) (from, to string, err error)`. Las respuestas JSON ganan `"from"` y `"to"`; `"dias"` se mantiene (= días del rango).

- [ ] **Step 1: Tests que fallan**
  - `TestAnalyticsRangeFromRequest`: tabla con `now=2026-11-29`:
    - `?from=2026-11-01&to=2026-12-01` → `("2026-11-01","2026-12-01",nil)`;
    - `?dias=30` → `("2026-10-30","2026-11-30",nil)` (to = mañana);
    - sin parámetros, default 4 → `("2026-11-25","2026-11-30",nil)`;
    - `?from=2026-08-01&to=2026-11-29` (120 días) → error;
    - `?from=2026-11-10&to=2026-11-10` → error; `?from=x&to=2026-11-10` → error.
  - `TestHandleSiesaSlotRecovery_PassesRange` y `TestHandleSiesaConciliacion_PassesRange`: el fake guarda los argumentos; `?from=2026-11-01&to=2026-12-01` llega tal cual al repo; `?from=2026-01-01&to=2026-12-01` → 400 sin llamar al repo.
- [ ] **Step 2:** `go test ./internal/api/ -run 'AnalyticsRange|PassesRange'` → FAIL (no compila: firma vieja).
- [ ] **Step 3: Implementar.**
  - Helper: `from`+`to` presentes → validar formato, `to > from`, `to-from ≤ 92` días (constante nueva `maxRequestRangeDays = 92`), si no error; si no, `dias` (1..180, por defecto `defaultDays`) → `from = hoy-dias`, `to = mañana`.
  - Handlers: error → 400 con `invalid range`.
  - Repo `SlotRecovery`: `c1.fecha >= @p1 AND c1.fecha < @p2 AND c1.fecha < CAST(GETDATE() AS DATE)` en las dos consultas; clave de caché `slotrec|from|to`.
  - `BotAppointmentsWithCups`: `c.fecha_solicitud >= @p2 AND c.fecha_solicitud < @p3` en los dos lados del UNION; clave `bot:cedula:from|to`; se quita el tope interno de 30 días (lo acota el helper).
  - Actualizar fakes/llamadas que no compilen.
- [ ] **Step 4:** `go test ./internal/api/ ./internal/repository/siesa/` → PASS.
- [ ] **Step 5: Commit** `feat(siesa): slot-recovery y conciliación aceptan rango from/to`.

### Task 2: Endpoint de oportunidad de cita

**Files:**
- Modify: `internal/domain/analytics.go` (tipos nuevos)
- Modify: `internal/repository/siesa/analytics_repo.go` (función nueva)
- Modify: `internal/api/internal_handler.go` (interfaz + `HandleSiesaOportunidad`)
- Modify: `cmd/server/main.go:668` (ruta junto a las demás de SIESA)
- Test: `internal/api/oportunidad_test.go` (nuevo, con comentario de paquete si lo exige revive), `internal/repository/siesa/opportunity_integration_test.go` (nuevo, `//go:build integration`, `SIESA_DSN`)
- Modify: `CLAUDE.md` (una viñeta en ROBUSTEZ)

**Interfaces:**
- Consumes: `analyticsRangeFromRequest` (Task 1).
- Produces (contrato que consume Task 7):
  ```go
  type OpportunityAsuntoRow struct { Asunto int `json:"asunto"`; Bot bool `json:"bot"`; Days int `json:"dias"`; Count int `json:"citas"` }
  type OpportunityContractRow struct { Contract string `json:"contrato"`; Name string `json:"nombre"`; Consult bool `json:"consulta"`; Bot bool `json:"bot"`; Days int `json:"dias"`; Count int `json:"citas"` }
  type OpportunityData struct { ByAsunto []OpportunityAsuntoRow `json:"by_asunto"`; ByContract []OpportunityContractRow `json:"by_contrato"` }
  func (r *AnalyticsRepo) OpportunityHistogram(ctx context.Context, botCedula, from, to string) (domain.OpportunityData, error)
  ```
  `GET /api/internal/siesa/oportunidad?from&to` (por defecto últimos 30 días) → `{"from","to","bot_user_configured", "by_asunto":[...], "by_contrato":[...]}`.

- [ ] **Step 1: Comprobar SIESA local.** `docker start siesa_db` (un solo comando Docker) y con el contenedor efímero de herramientas (`MSYS_NO_PATHCONV=1`, ver memoria `local-prod-replica-setup`):
  - `SELECT TOP 0 * FROM contratos` → columna con el nombre del contrato (esperado `nombre`; si no existe, la que tenga el nombre legible). Anotar en el ledger.
  - `SELECT COUNT(*) FROM citas WHERE fecha_usuario_desea_cita > fecha_solicitud AND fecha_usuario_desea_cita <= fecha` y lo mismo fuera de ese rango → anotar cuántas usan la fecha deseada (sin PII).
- [ ] **Step 2: Tests que fallan** (`oportunidad_test.go`, fake del reader):
  - `TestHandleSiesaOportunidad_OK`: el fake devuelve 2 filas por asunto y 1 por contrato; respuesta 200 con `by_asunto` de largo 2, `from`/`to` del query y `bot_user_configured=true` con cédula `1029987853`.
  - `TestHandleSiesaOportunidad_BotNotConfigured`: cédula `""` → `bot_user_configured=false` y el repo recibe `""`.
  - `TestHandleSiesaOportunidad_BadRange`: `?from=2026-01-01&to=2026-12-01` → 400.
  - `TestHandleSiesaOportunidad_NoAnalytics`: reader nil → 503.
- [ ] **Step 3:** `go test ./internal/api/ -run Oportunidad` → FAIL.
- [ ] **Step 4: Implementar `OpportunityHistogram`.** Dos consultas agregadas (NOLOCK, MAXDOP 1, caché `opp:cedula:from|to`) sobre una expresión común:
  ```sql
  -- base y días (Global Constraints)
  base = CASE WHEN c.fecha_usuario_desea_cita > c.fecha_solicitud AND c.fecha_usuario_desea_cita <= c.fecha
              THEN c.fecha_usuario_desea_cita ELSE c.fecha_solicitud END
  dias = DATEDIFF(DAY, base, c.fecha)
  WHERE c.fecha_solicitud >= @from AND c.fecha_solicitud < @to AND ISNULL(c.estado,'') <> 'C'
    AND c.fecha_solicitud IS NOT NULL AND c.fecha IS NOT NULL   -- y dias >= 0
  bot = CASE WHEN @cedula <> '' AND c.cod_user_asigna_cita = @cedula THEN 1 ELSE 0 END
  ```
  - Por asunto: `GROUP BY c.asunto, bot, dias`.
  - Por contrato: `LEFT JOIN contratos ct ON ct.codigo = TRY_CAST(c.contrato AS INT)`, `consulta = c.asunto IN (1,7,8,9,10,11)`, `GROUP BY contrato, nombre, consulta, bot, dias`; nombre vacío → `Contrato <código>` (en Go).
  - Usar subconsulta/CTE para no repetir el CASE en GROUP BY.
  - Handler: igual que los demás de SIESA (503 sin reader, plazo `analyticsQueryTimeout`, `isClientAbort` → Info, error → 500).
- [ ] **Step 5: Test de integración** `TestOpportunityHistogram_Invariants` (se salta sin `SIESA_DSN`): sobre los últimos 30 días, `sum(by_asunto.citas) == sum(by_contrato.citas)`, ningún `dias < 0`, y la suma coincide con un `COUNT(*)` directo con el mismo WHERE.
- [ ] **Step 6:** `go test ./internal/api/ ./internal/repository/siesa/` → PASS; `go vet -tags integration ./internal/repository/siesa/` → compila. Si el DSN local está disponible, correr el de integración y anotar el resultado.
- [ ] **Step 7:** viñeta en `CLAUDE.md` ROBUSTEZ: «Oportunidad de cita (2026-11-29, spec …kpi-periodo…): `GET /api/internal/siesa/oportunidad?from&to` devuelve histogramas sin PII (asunto/contrato × bot × días); `slot-recovery` y `conciliacion` aceptan `from`/`to` (máx. 92 días; `dias` sigue)».
- [ ] **Step 8: Commit** `feat(siesa): endpoint de oportunidad de cita (histograma por asunto y contrato)`.

---

## Parte B — Dashboard backend (neuro-dashboard)

### Task 3: Parser de período

**Files:**
- Create: `internal/period/period.go`, `internal/period/period_test.go`

**Interfaces:**
- Produces:
  ```go
  type Range struct { From, To string } // To exclusivo
  const MaxDays = 92
  // FromQuery: from+to → validados (formato, To>From, ≤MaxDays); si no date → [date, date+1);
  // si no days (1..365, inválido = defaultDays) → [hoy-days, mañana); si no, defaultDays>0 → igual con defaultDays,
  // defaultDays==0 → [hoy, mañana).
  func FromQuery(q url.Values, now time.Time, defaultDays int) (Range, error)
  func Day(date string) (Range, error)
  func (r Range) Days() int
  ```
- [ ] **Step 1: Test** `TestFromQuery` (tabla, `now = 2026-11-29 10:00` local): from/to válidos; 93 días → error; 92 → ok; `to==from` → error; `date=2026-12-31` → `{2026-12-31, 2027-01-01}`; `days=30` → `{2026-10-30, 2026-11-30}`; `days=0` con default 30 → default; vacío con default 0 → `{2026-11-29, 2026-11-30}`; `date=2026-13-01` → error. `TestRangeDays`.
- [ ] **Step 2:** `bash scripts/dev.sh go` → FAIL (paquete no existe).
- [ ] **Step 3:** implementar.
- [ ] **Step 4:** `bash scripts/dev.sh go` → PASS.
- [ ] **Step 5: Commit** `feat(period): parser único de rango from/to`.

### Task 4: Consultas por rango (las de `date`)

**Files:**
- Modify: `internal/kpi/repository.go` (`GetDailyKPIs` :30, `GetNotificationBreakdown` :205, `GetAppointmentBreakdown` :241, `GetSessionStatusBreakdown` :1083, `GetSessionsByHour` :1103, `GetTopEscalationStates` :1131, `GetMultiTrend` :430, `GetTopCups` :1160, `GetOCRStats` :1268, `GetBlockReasons` :1315, `GetPatientStats` :1196, `GetTopEntities` :1221, `GetFunnel` :293, `GetFlowStats` :1746), `internal/kpi/line.go` (`SessionsByLineFor` :239), `internal/kpi/handlers.go` (Overview 25, FlowStats 58, Funnel 81, Sessions 100, Appointments 130, Notifications 161, OCR 444, Patients 475), `internal/export/*` y `internal/reports/*` solo donde dejen de compilar.
- Test: `internal/kpi/handlers_period_test.go` (nuevo); integración existente actualizada a las firmas nuevas.

**Interfaces:**
- Consumes: `period.FromQuery`, `period.Range` (Task 3).
- Produces: cada función de la lista pasa de `(ctx, date string, …)` o `(ctx, from, to string, …)` con `BETWEEN` a `(ctx, from, to string, …)` con `col >= ? AND col < ?`. `GetMultiTrend(ctx, types []string, from, to string)` devuelve un punto por día del rango. `DailyKPIs.Date` se conserva = `from` (y se agrega `To string json:"to"`). Los handlers usan `period.FromQuery(q, time.Now(), 0)` (y `7`/`30` donde hoy son los defaults de FlowStats/Funnel) y responden 400 con el mensaje del error.

- [ ] **Step 1: Test que falla** `TestPeriodHandlers_RejectBadRange`: para cada handler de la lista, `?from=2026-01-01&to=2026-12-01` → 400 (con `Handler{repo: nil}`: el parseo va antes de tocar el repo).
- [ ] **Step 2:** `bash scripts/dev.sh go` → FAIL (responden 200/500 o paniquean).
- [ ] **Step 3: Implementar.** Transformación mecánica: `created_at >= ? AND created_at < ? + INTERVAL 1 DAY` con `(date, date)` → `created_at >= ? AND created_at < ?` con `(from, to)`; `BETWEEN ? AND ?` → lo mismo (la semántica pasa a `to` exclusivo: el frontend ya no manda `to` inclusivo, ver Task 9-11). Claves de caché `…:from|to:line`. Los handlers que antes mezclaban el día con `GetMultiTrend(…, 7|30)` usan el mismo rango del período. `?date=` sigue funcionando (Informes/exportaciones/compatibilidad).
- [ ] **Step 4:** `bash scripts/dev.sh go` → PASS; `bash scripts/dev.sh vet` y `go vet -tags integration ./internal/kpi/` compilan.
- [ ] **Step 5: Commit** `feat(kpi): las vistas por día aceptan rango from/to`.

### Task 5: Consultas por rango (las de `days`) y proxies de SIESA

**Files:**
- Modify: `internal/kpi/repository.go` (`GetChannelEffectiveness` :468, `GetEscalationSLAByAgent` :583, `GetSessionOutcomes` :636, `GetSessionBreakdown` :718 + `breakdownSQL` :742, `GetEscalationSLA` :983, `GetEscalationByState` :1048, `GetRecoveryKPIs` :1797, `GetRescheduleSummary` :518, `GetWaitingListEffectiveness` :1528, `GetSlotRecoveryFunnel` :2012), `internal/kpi/line.go` (`AgentSLAByLine` 220, `SessionBreakdownByLine` 227, `EscalationSLAByLine` 209, `fillNectarMeta` 129), handlers 247-582, `internal/catalog/handlers.go` (proxies)
- Test: `internal/kpi/handlers_period_test.go` (ampliar), `internal/catalog/siesa_proxy_test.go` (nuevo, con `newBotStub` como `agenda/handlers_test.go`)

**Interfaces:**
- Consumes: Task 3.
- Produces: las funciones listadas pasan de `days int` a `from, to string` (`col >= ? AND col < ?`); handlers con `period.FromQuery(q, time.Now(), 30)`. Proxies: `slot-recovery` y `conciliacion` permiten `from`,`to`,`dias`; `conversion` y `bot-share` reciben `from`/`to` exclusivo y el proxy resta un día a `to` antes de llamar al bot (esos dos endpoints del bot usan `to` inclusivo). Helper: `func inclusiveTo(rawQuery string) (string, error)`.

- [ ] **Step 1: Tests que fallan**
  - ampliar `TestPeriodHandlers_RejectBadRange` con los handlers de esta lista;
  - `TestBreakdownSQL_UsesRange`: el SQL generado contiene `< ?` y no `INTERVAL ? DAY`;
  - `TestSiesaProxy_ConversionMakesToInclusive`: `/api/siesa/conversion?from=2026-11-01&to=2026-12-01` → el stub recibe `from=2026-11-01&to=2026-11-30`;
  - `TestSiesaProxy_SlotRecoveryForwardsRange`: `from`/`to` llegan tal cual.
- [ ] **Step 2:** `bash scripts/dev.sh go` → FAIL.
- [ ] **Step 3:** implementar (`days` sigue aceptado vía `FromQuery`). Los llamadores de Informes/exportaciones que usen estas funciones pasan su propio rango.
- [ ] **Step 4:** `bash scripts/dev.sh go` → PASS.
- [ ] **Step 5: Commit** `feat(kpi): consultas por días pasan a rango; proxies SIESA con from/to`.

### Task 6: Metas en un solo lugar

**Files:**
- Create: `internal/targets/targets.go`, `internal/targets/defaults.go`, `internal/targets/targets_test.go`
- Modify: `internal/config/config.go` (no hace falta campo: `targets.Load(os.LookupEnv)` se llama en `main.go`), `cmd/server/main.go` (ruta `GET /api/targets` protegida como las demás), `internal/reports/reports.go` (:582 `stateFor` y usos :619-638, :721, :731), `internal/reports` `Collector` (campo `Targets targets.Set`)

**Interfaces:**
- Produces:
  ```go
  type Target struct { Key string `json:"key"`; Goal *float64 `json:"goal"`; Alert *float64 `json:"alert"`; HigherIsBetter bool `json:"higher_is_better"`; Unit string `json:"unit"` }
  type Set map[string]Target
  func Defaults() Set
  func Load(lookup func(string) (string, bool)) (Set, []string /*avisos*/)
  func (s Set) State(key string, value float64) string // "success" | "warning" | "danger" | "default"
  func Handler(s Set) http.HandlerFunc // {"targets":[...]} ordenado por clave
  ```
  Claves (y unidad): `conversion_intencion` %, `confirmacion_recordatorios` %, `inasistencia` %, `perdida_real` %, `mensajes_sin_respuesta` msgs, `conversion_real` %, `registro_exitoso` %, `escalaciones_atendidas` %, `friccion_real` %, `conversion_lista_espera` %, `confirmacion_proxima` %, `oportunidad_consulta` días, `oportunidad_otros` días. Valores: Global Constraints; además `conversion_lista_espera` 50/30 ↑ y `confirmacion_proxima` 50/30 ↑ (hoy escritos en WaitingList.tsx:169 y Siesa.tsx:140). La inasistencia de Operación SIESA (hoy 10/20 en Siesa.tsx:182) pasa a `inasistencia` 8/12.
  Variables: `TARGET_<CLAVE EN MAYÚSCULAS>` = meta, `TARGET_<CLAVE>_ALERTA` = alerta; vacía = defecto; `off` = sin valor; no numérica o negativa = defecto + aviso con el nombre de la variable (sin valor).
  `State`: ↑ → `value >= goal` success, `alert != nil && value >= alert` warning, si no danger (sin alerta: debajo de la meta = warning); ↓ simétrico con `<=`; sin meta → `default`.

- [ ] **Step 1: Tests que fallan**
  - `TestDefaults_MatchSpec`: cada clave con su meta/alerta/dirección.
  - `TestLoad_Overrides`: `TARGET_OPORTUNIDAD_CONSULTA=20` → goal 20; `TARGET_INASISTENCIA_ALERTA=15` → alert 15; `TARGET_FRICCION_REAL=off` → goal nil; `TARGET_PERDIDA_REAL=abc` → defecto + 1 aviso que contiene `TARGET_PERDIDA_REAL`; `=-3` → igual.
  - `TestState`: conversión 31→success, 25→warning, 19→danger; inasistencia 8→success, 12→warning, 12.1→danger; conversión real 14→warning (sin alerta); meta nil → default.
  - `TestReports_UseTargets`: un Snapshot con `IntentConvPct=25` y `Targets` con meta 20 da state `success` (antes `warning` con 30).
- [ ] **Step 2:** `bash scripts/dev.sh go` → FAIL.
- [ ] **Step 3:** implementar; en `main.go` registrar los avisos con `slog.Warn("target override ignored", "var", name)`; `reports` toma las metas del `Set` (se borran los literales 30/20, 60/45, 8/12, 9/12, 200/500 y el texto «(9%)» pasa a usar la meta). Los umbrales del informe de asesores (agent.go) quedan como están (no están en el spec).
- [ ] **Step 4:** `bash scripts/dev.sh go` → PASS.
- [ ] **Step 5: Commit** `feat(targets): metas configurables y GET /api/targets`.

### Task 7: Oportunidad en el dashboard

**Files:**
- Create: `internal/specialty/specialty.go` (+ test): se mueve `specialtyByAsunto`/`specialtyForAsunto` de `internal/kpi/friction.go:65`; `kpi` lo usa desde ahí.
- Create: `internal/opportunity/opportunity.go`, `internal/opportunity/handler.go`, `internal/opportunity/opportunity_test.go`
- Modify: `cmd/server/main.go` (ruta `GET /api/opportunity`), `internal/catalog/handlers.go` solo si hace falta exponer el `BotClient`.

**Interfaces:**
- Consumes: contrato del bot (Task 2), `targets.Set` (Task 6), `period.FromQuery` (Task 3), `BotClient.SiesaKPI(ctx, path, rawQuery)`.
- Produces:
  ```go
  func specialty.ForAsunto(id int) string
  func specialty.IsConsult(asunto int) bool // 1,7,8,9,10,11
  type Agg struct { Count int `json:"citas"`; AvgDays *float64 `json:"avg_days"`; MedianDays *float64 `json:"median_days"`; WithinPct *float64 `json:"within_pct"` }
  type Row struct { Name string `json:"name"`; All, Bot, Agents Agg }  // json: all, bot, agents
  type Result struct { From, To string; BotUserConfigured bool; Total Agg; BySpecialty, ByEntity []Row } // json snake_case
  func Aggregate(data botData, goalConsult, goalOther *float64) Result
  ```
  `GET /api/opportunity?from&to` (default 30 días; 400 por rango) → `Result`. Filas ordenadas por `All.Count` desc. Mediana exacta del histograma (par = promedio de los dos centrales). `WithinPct` solo sobre citas cuyo tipo tiene meta; si ninguna, nil. Sin citas → todo nil. `bot_user_configured=false` → `Bot` vacío y todo en `Agents`.

- [ ] **Step 1: Tests que fallan**
  - `TestAggregate_MedianOddEven`: histograma {2 días×1, 5×1, 9×1} → mediana 5, promedio 5.33; {2×1, 4×1} → 3.
  - `TestAggregate_WithinByType`: asunto 8 (consulta) con 14 y 16 días, asunto 4 (RM) con 9 y 11; metas 15/10 → `within_pct` 50.
  - `TestAggregate_NilGoal`: meta de consulta nil → solo cuentan las de RM.
  - `TestAggregate_Empty`: sin filas → Count 0 y punteros nil.
  - `TestAggregate_SpecialtyGroups`: asuntos 1 y 7 caen en una sola fila «Fisiatría».
  - `TestAggregate_BotNotConfigured`.
  - `TestHandler_ProxiesRange`: con stub del bot, `?from=2026-11-01&to=2026-12-01` llega igual al bot y la respuesta trae `by_specialty`.
- [ ] **Step 2:** `bash scripts/dev.sh go` → FAIL.
- [ ] **Step 3:** implementar; el friction test existente sigue pasando con el mapa movido.
- [ ] **Step 4:** `bash scripts/dev.sh go` → PASS.
- [ ] **Step 5: Commit** `feat(opportunity): oportunidad de cita por especialidad, entidad y canal`.

---

## Parte C — Dashboard frontend

### Task 8: Base del período, metas y variación

**Files:**
- Modify: `frontend/package.json` (devDependency `vitest`, script `"test": "vitest run"`), `scripts/dev.sh` (subcomando `fe-test` que corre `npm test` en node:20-alpine)
- Create: `frontend/src/lib/period.ts`, `frontend/src/lib/period.test.ts`, `frontend/src/stores/period.ts`, `frontend/src/components/PeriodSelector.tsx`, `frontend/src/lib/targets.ts`, `frontend/src/lib/targets.test.ts`, `frontend/src/components/DeltaBadge.tsx`
- Modify: `frontend/src/components/StatCard.tsx` (prop opcional `delta?: ReactNode`)

**Interfaces:**
- Produces:
  ```ts
  type Period = { mode: "day"; date: string } | { mode: "month"; month: string } // "YYYY-MM-DD" | "YYYY-MM"
  type DateRange = { from: string; to: string } // to exclusivo
  function periodRange(p: Period, today: string): DateRange        // mes en curso → to = mañana
  function previousRange(p: Period, today: string): DateRange      // día → día anterior; mes → mismo número de días del mes anterior, recortado a su fin
  function shiftPeriod(p: Period, n: number): Period
  function periodLabel(p: Period): string                          // "29 nov 2026" | "Noviembre 2026"
  function comparisonLabel(p: Period, today: string): string       // "vs. 28 nov" | "vs. 1–29 oct"
  function isCurrentOrFuture(p: Period, today: string): boolean
  function rangeDays(r: DateRange): string[]                       // días del rango, para series
  const usePeriod: zustand { period: Period; setPeriod(p: Period): void } // por defecto mes en curso
  function usePeriodRanges(): { period: Period; cur: DateRange; prev: DateRange }
  type Target = { key: string; goal: number|null; alert: number|null; higher_is_better: boolean; unit: string }
  function useTargets(): Record<string, Target> | undefined     // TanStack Query /api/targets, staleTime largo
  function stateFor(t: Target|undefined, value: number|null): "success"|"warning"|"danger"|"default" // misma regla que Task 6
  function deltaInfo(cur: number|null, prev: number|null, higherIsBetter: boolean): { pct: number|null; good: boolean|null }
  function verificationPct(siesaReal: number, botCreated: number): number | null // botCreated 0 → null
  <PeriodSelector modes?: ("day"|"month")[] />   // ◀ etiqueta ▶, Día/Mes, siguiente deshabilitado en el actual, muestra comparisonLabel
  <DeltaBadge cur prev higherIsBetter />          // ▲/▼ con % y color bueno/malo; nada si prev null o 0
  ```
  `today` sale de `lib/date.ts` `today()` (fecha local).

- [ ] **Step 1: Tests que fallan** (`period.test.ts`, `targets.test.ts`):
  - `periodRange({mode:"month",month:"2026-11"},"2026-11-29")` → `{from:"2026-11-01",to:"2026-11-30"}`; mes pasado octubre → `{2026-10-01, 2026-11-01}`.
  - `previousRange` mes en curso 29-nov → `{2026-10-01, 2026-10-30}`; con today `2027-03-31` y mes marzo → `{2027-02-01, 2027-03-01}`; día `2026-01-01` → `{2025-12-31, 2026-01-01}`; mes pasado octubre → septiembre completo.
  - `shiftPeriod` enero −1 → diciembre del año anterior.
  - `stateFor` con los casos de `TestState` (Task 6); `deltaInfo(12,10,false)` → `{pct:20, good:false}`; `deltaInfo(5,0,true)` → `pct:null`; `verificationPct(0,0)` → null; `verificationPct(9,10)` → 90.
- [ ] **Step 2:** `bash scripts/dev.sh fe-test` → FAIL.
- [ ] **Step 3:** implementar (fechas con aritmética sobre año/mes/día en texto o `Date.UTC` para sumar días; nunca `new Date().toISOString()` para la fecha de hoy).
- [ ] **Step 4:** `bash scripts/dev.sh fe-test` → PASS; `bash scripts/dev.sh ts` → sin errores.
- [ ] **Step 5: Commit** `feat(frontend): período común, metas y variación (base)`.

### Task 9: Resumen y Conversión

**Files:**
- Modify: `frontend/src/pages/Overview.tsx`, `frontend/src/pages/Conversion.tsx`

**Interfaces:**
- Consumes: Task 8 (`PeriodSelector`, `usePeriodRanges`, `useTargets`, `stateFor`, `DeltaBadge`, `verificationPct`), `/api/overview|session-breakdown|escalation/sla|flow-stats|funnel?from&to`, `/api/siesa/conversion|bot-share?from&to`, `/api/opportunity?from&to`.

- [ ] **Step 1: Resumen.**
  - `PeriodSelector` en `PageHeader.actions` (sustituye a `DateField`).
  - Cada consulta pide `cur` y, para las tarjetas principales, también `prev` (queryKey con el rango).
  - Tarjeta principal «Conversión de intención» con meta (`conversion_intencion`), `DeltaBadge` y debajo la línea «De las citas que el bot dice haber dado, X % están en SIESA» (`verificationPct`; null → «Sin citas del bot en el período»).
  - «Conversión bruta» pasa a detalle con hint «citas creadas ÷ conversaciones».
  - Tarjeta «Oportunidad de cita»: mediana de días del total, hint con promedio y % en meta, `DeltaBadge` (↓ es bueno).
  - Pérdida real con `perdida_real`.
  - Las series diarias usan `rangeDays(cur)`; en modo Día se ocultan con el texto «Elige Mes para ver la evolución diaria».
- [ ] **Step 2: Conversión.**
  - Mismo selector y rango para todos los bloques (adiós `daysAgo(7)`/`daysAgo(30)`).
  - Tarjeta principal «Conversión de intención» + línea de verificación.
  - «Conversión real (SIESA ÷ conversaciones)» y «Conversión sesión→cita (bruta)» como detalle, con fórmula en el hint y meta `conversion_real` para la primera.
  - Se borra el literal 15.
- [ ] **Step 3:** `bash scripts/dev.sh ts` y `bash scripts/dev.sh build-fe` → sin errores.
- [ ] **Step 4:** con el dashboard local corriendo, abrir Resumen y Conversión en noviembre y en un día: el número de conversión de intención es el mismo en las dos páginas para el mismo período (captura o nota en el ledger). Si el entorno local no está disponible, anotar «verificación visual pendiente» en el ledger.
- [ ] **Step 5: Commit** `feat(frontend): Resumen y Conversión siguen el período; conversión oficial`.

### Task 10: Sesiones, Citas (con oportunidad), Notificaciones, OCR y Pacientes

**Files:**
- Modify: `frontend/src/pages/Sessions.tsx`, `Appointments.tsx`, `Notifications.tsx`, `Ocr.tsx`, `Patients.tsx`
- Create: `frontend/src/components/OpportunityTables.tsx`

**Interfaces:**
- Consumes: Task 8, `/api/opportunity` (Task 7).
- Produces: `<OpportunityTables data={Result} targets={...} />`: dos tablas (por especialidad, por entidad) con columnas citas, mediana, promedio, % en meta para «Todos», «Bot» y «Asesores» lado a lado; aviso si `bot_user_configured=false`; hint con la regla de la fecha deseada y «una cita reprogramada mide desde su nueva solicitud».

- [ ] **Step 1:** cada página: `PeriodSelector`, consultas con `cur` (y `prev` en sus tarjetas principales), se quitan `daysAgo(30)`, `days:7|30` y los literales de meta (`registro_exitoso` en Pacientes, `confirmacion_recordatorios`/`mensajes_sin_respuesta` donde se muestren).
- [ ] **Step 2:** Citas: bloque «Oportunidad de cita» con `OpportunityTables`.
- [ ] **Step 3:** `bash scripts/dev.sh ts` y `build-fe` → sin errores.
- [ ] **Step 4:** verificación visual como Task 9 Step 4 (Citas con el bloque de oportunidad lleno con la copia local de SIESA).
- [ ] **Step 5: Commit** `feat(frontend): Sesiones, Citas, Notificaciones, OCR y Pacientes siguen el período`.

### Task 11: Escalación, Lista de espera, Recuperación IA, Recuperación de cupos, Operación SIESA y Fricción

**Files:**
- Modify: `frontend/src/pages/Escalation.tsx`, `WaitingList.tsx`, `Recovery.tsx`, `SlotRecovery.tsx`, `Siesa.tsx`, `Friccion.tsx`, `frontend/src/lib/friction.ts` (se quitan `shiftMonth`/`monthLabel` si quedan sin uso)

- [ ] **Step 1:** cada página con `PeriodSelector` y rango común.
  - Escalación: el rótulo «7 días» desaparece; todo sigue el período; metas `escalaciones_atendidas` y `friccion_real`.
  - Lista de espera: `conversion_lista_espera`.
  - Operación SIESA: no-show, conciliación y citas por estado del período, con `inasistencia` y `confirmacion_proxima`; «Ocupación próximos 14 días» y «Próximas citas» quedan igual, con el rótulo «(próximos días, no sigue el período)».
  - Recuperación de cupos: `dias` → `from`/`to`.
  - Fricción: `PeriodSelector modes={["month"]}`; en modo Día usa el mes de ese día; comparación con el mes anterior como hoy.
- [ ] **Step 2:** `bash scripts/dev.sh ts`, `build-fe` y `fe-test` → sin errores.
- [ ] **Step 3:** `grep -rn "daysAgo(\|days: *[0-9]\|dias: *[0-9]" frontend/src/pages` → solo los bloques a futuro de Siesa.tsx (y Reports/Agenda, fuera de alcance).
- [ ] **Step 4:** verificación visual de dos páginas (Escalación y Operación SIESA) en un mes pasado.
- [ ] **Step 5: Commit** `feat(frontend): el resto de páginas sigue el período común`.
