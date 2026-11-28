# Indicadores IPS — plan de implementación

> **Para quien ejecute:** SUB-SKILL REQUERIDO: usar superpowers:subagent-driven-development (recomendado) o
> superpowers:executing-plans para implementar este plan tarea por tarea. Los pasos usan casillas (`- [ ]`).

**Objetivo:** el reporte descargable del dashboard gana la hoja y la sección «Indicadores IPS» con tres bloques:
- bot;
- asesores (en total y por asesor);
- llamadas de Bird Voice.

**Arquitectura:**
- **El bot** graba el motivo de cada escalación (migración 051) y su endpoint de llamadas suma también los totales por llamada padre.
- **El dashboard** calcula los bloques desde la base del bot, con el mismo patrón y caché de `internal/kpi`. Los cuelga del `Report` y los exporta en Excel, PDF y pantalla.

**Tecnologías:**
- bot: Go 1.26 (MySQL `neuro_bot`, cliente Bird);
- dashboard: Go con excelize, más React/TypeScript (`@react-pdf/renderer`).

**Spec:** `docs/superpowers/specs/2026-11-28-indicadores-ips-design.md`, en Neurobotv2. Leerla completa, sobre todo la sección «Decisiones mías tras la revisión».

## Restricciones globales

- **Ramas:** `feat/indicadores-ips` en `C:\laragon\www\CHATBOT\Neurobotv2` y en `C:\laragon\www\CHATBOT\neuro-dashboard`. Nunca main.
- **Prohibido:** `--no-verify`, `LEFTHOOK=0`, push, merge, abrir `.env` e imprimir secretos.
- **No agregar a ningún commit:**
  - `auditoria/`, `bin/`, `cmd/e2e/`, `docs/CASO-*`, `docs/MAPA-*`;
  - `internal/api/test_handler.go`, `scripts/restore-local-db.sh`, `seed-kpis`, `.claude/`;
  - `docs/superpowers/plans/2026-10-29-ivr-recordatorio-fallido.md`;
  - `web/` del dashboard.
- **Código:** identificadores en inglés y comentarios en español. Archivos con LF: el hook de gofumpt falla con CRLF.
- **Lista «esperado cerrar»:** exactamente `siau`, `poliza`, `entidad_soat`, `medicamento_endovenoso`, `particular_liga`.
- **Lista «el paciente pidió»:** exactamente `paciente_pidio_asesor`, `siau`.
- **Llamadas:** la entrante es la llamada PADRE (sin `parentId`, que no viene de `client:`); se cuenta en el período de su propio `createdAt`.
  - **Contestada:** algún hijo (`parentId` = id del padre) con `to` que empieza por `client:` y `status = completed`.
  - **Si no:** no contestada.
  - **Tope de páginas:** si se toca, `partial: true`.
- **Abiertas y sin desenlace:** una escalación con `outcome` NULL cuenta como «abierta» si tiene menos de 48 h y como «sin desenlace» si tiene 48 h o más.
  - **% esperado** = (devueltas + cerradas con motivo de «cerrar») / (recibidas − abiertas − sin desenlace).
- **Base sin la columna 051:** todo «sin motivo», sin error.
- **Bot sin `totals`:** las llamadas salen como «N/D».
- **Ventanas:** se reutiliza `reports.Windows` (hora local; `from 00:00:00` a `to 23:59:59`, como `GetBreakdownWindow`).
- **Commits:** terminan con
  ```
  Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
  Claude-Session: https://claude.ai/code/session_0161GETGGb472iRRuXqsjaE3
  ```

## Foco de revisión

1. **Llamada padre a las 23:59 y su hijo contestado a las 00:01 del día siguiente:** cuenta como entrante y contestada en el día del padre, aunque el hijo caiga en otra página. Test en la Tarea 2.
2. **Sesión con varias escalaciones de motivos distintos:** la partición del bloque bot usa la PRIMERA (`MIN(escalated_at)`); en el bloque asesores cuenta cada una. Test en la Tarea 3.
3. **Escalación de notificación de Néctar** (`registerNectarNotifEscalation`): graba el motivo con que se escaló (`detail`), no vacío. Test en la Tarea 1.
4. **Período sin datos:** el bloque sale con ceros, sin división por cero (% = 0) y sin error. Test en la Tarea 3.
5. **Excel con un bot viejo** (sin `totals`) **y una base sin la 051:** el libro se genera, con «N/D» en llamadas y todo «sin motivo». Test en la Tarea 4.

---

### Tarea 1 (bot): motivo de la escalación grabado

**Archivos:**
- Crear: `migrations/051_escalation_reason.up.sql`, `migrations/051_escalation_reason.down.sql`
- Modificar:
  - `internal/repository/local/escalation_repo.go` (`Create`);
  - `internal/statemachine/escalation_reasons.go`;
  - `internal/statemachine/handlers/escalation.go` (interfaz `EscalationCreator` y llamada de la línea ~525);
  - `internal/notifications/manager.go` (interfaz de la línea ~408 y llamada de la línea ~1804);
  - `internal/notifications/confirmation.go` (`registerNectarNotifEscalation` y su llamador de la línea ~459);
  - los dobles de prueba que implementan `Create`.
- Tests:
  - `internal/statemachine/escalation_reasons_test.go`;
  - el integration test del repositorio de escalaciones (`internal/repository/local/*escalation*_integration_test.go`, o el archivo de integración que ya prueba `EscalationRepo`);
  - `internal/statemachine/handlers/escalation_test.go`;
  - `internal/notifications/*_test.go`.

**Interfaces:**
- Produce:
  - `func (r *EscalationRepo) Create(ctx context.Context, sessionID, phone, fromState, reason, teamID, agentID, agentName string) error`. Graba `reason` en `escalations.escalation_reason`; vacío = NULL.
  - `func EscalationExpectsAgentClose(reason string) bool` en `sm`.
  - `func EscalationPatientRequested(reason string) bool` en `sm`.
  - `var ExpectsAgentCloseReasons = []string{...}` y `var PatientRequestedReasons = []string{...}` exportadas, con las listas exactas de las Restricciones globales; las dos funciones las consultan.

- [ ] **Paso 1: tests que fallan.**
  - `TestEscalationExpectsAgentClose`: true para las 5 de la lista; false para `paciente_pidio_asesor`, `ocr_sin_codigo` y `""`.
  - `TestEscalationPatientRequested`: true para `paciente_pidio_asesor` y `siau`; false para `poliza` y `""`.
  - **Integración del repositorio:** `Create(ctx, sid, phone, "VALIDATE_OCR", "ocr_sin_codigo", ...)` deja `escalation_reason = 'ocr_sin_codigo'`; con `reason = ""` deja NULL.
  - **Handler:** una escalación con `CtxEscalationReason = "poliza"` llama al doble de `Create` con `reason == "poliza"`.
  - **Notificaciones:** `escalateNotifToAgent` pasa `sm.EscalationReasonNotifFreeText`; `registerNectarNotifEscalation` pasa el `detail` con que se escaló.
- [ ] **Paso 2:** `go test ./internal/statemachine/... ./internal/notifications/...` falla (no compila: firma o funciones inexistentes).
- [ ] **Paso 3: implementar.**
  - **Migración 051:** `ALTER TABLE escalations ADD COLUMN escalation_reason VARCHAR(64) NULL;` y su down con `DROP COLUMN`.
  - **Firma nueva** en el repositorio, en las dos interfaces y en todos los dobles.
  - **Handler:** pasa `sess.GetContext(sm.CtxEscalationReason)`, leído en esa línea. Verificar que nada lo borra antes, por ejemplo la limpieza de `escalation_note`.
  - **`registerNectarNotifEscalation`:** recibe un parámetro `reason string`; su llamador le pasa `detail`.
  - **Bloque de ESCALACIONES en CLAUDE.md:** una línea que diga que `escalations.escalation_reason` (migración 051) guarda el motivo y que las listas viven en `escalation_reasons.go`.
- [ ] **Paso 4:** `go build ./... && go test ./...` en verde. Además el integration test del repositorio con su DSN, como indica el archivo; si no hay base, dejarlo dicho en el reporte.
- [ ] **Paso 5: commit.** `feat(escalaciones): grabar el motivo de cada escalación (migración 051)`

### Tarea 2 (bot): totales de llamadas por llamada padre

**Archivos:**
- Modificar: `internal/api/internal_handler.go` (`HandleBirdAgentCalls` y una función pura nueva junto a `aggregateAgentCalls`).
- Test: `internal/api/agent_calls_test.go`.

**Interfaces:**
- Produce:
  - `type InboundCallTotals struct { Inbound int \`json:"inbound"\`; Answered int \`json:"answered"\`; Unanswered int \`json:"unanswered"\`; Partial bool \`json:"partial"\` }`.
  - `func aggregateInboundCalls(calls []bird.CallRecord, from, to time.Time) InboundCallTotals`. Es pura y recibe TODAS las piernas leídas.
  - **Respuesta del endpoint:** `{"agents": …, "truncated": …, "totals": InboundCallTotals}`, en el mismo JSON cacheado. `totals.partial = truncated`.

- [ ] **Paso 0: verificar la forma real** (solo lectura, sin imprimir teléfonos).
  - Si el bot local tiene la clave de Bird, pedir una página con `GET /api/internal/agents/bird-calls` o, mejor, un script efímero que llame a `ListCalls` y muestre de una entrante con hijos solo `id`, `parentId`, `direction`, `status` y si `from`/`to` empiezan por `client:`.
  - Anotarlo como comentario en el test.
  - Si no hay clave, seguir la regla de las Restricciones globales y decirlo en el reporte.
- [ ] **Paso 1: tests que fallan.**
  - `TestAggregateInboundCalls_TwoLegsOneAnswered`: padre P y dos hijos hacia `client:a` (`no-answer`) y `client:b` (`completed`) → `{Inbound:1, Answered:1, Unanswered:0}`.
  - `TestAggregateInboundCalls_NoChild`: padre sin hijos → `{1, 0, 1}`.
  - `TestAggregateInboundCalls_ChildNextDay`: padre a las 23:59 del día D, dentro de la ventana [D, D]; hijo `completed` a las 00:01 de D+1 → `{1, 1, 0}`.
  - `TestAggregateInboundCalls_AgentOutboundIgnored`: pierna con `from = client:x` y sin padre → `{0, 0, 0}`.
  - `TestAggregateInboundCalls_ParentOutsideWindow`: padre del día anterior con hijo dentro de la ventana → `{0, 0, 0}`.
- [ ] **Paso 2:** `go test ./internal/api/ -run AggregateInbound` falla.
- [ ] **Paso 3: implementar.**
  - `HandleBirdAgentCalls` acumula las piernas de todas las páginas en un slice y, al final, calcula `aggregateInboundCalls(all, from, to)`.
  - El agregado por asesor no cambia.
- [ ] **Paso 4:** `go test ./...` en verde.
- [ ] **Paso 5: commit.** `feat(llamadas): totales de llamadas entrantes por llamada padre`

### Tarea 3 (dashboard): cálculo de los bloques

**Archivos:**
- Crear: `internal/kpi/ips.go` (consultas y tipos) y `internal/kpi/ips_integration_test.go`.
- Crear: `internal/kpi/escalation_reasons.go`, con las dos listas copiadas del bot, y `internal/kpi/escalation_reasons_test.go`, que compara contra `testdata/bot_escalation_reasons.txt`.
- Crear: `internal/kpi/testdata/bot_escalation_reasons.txt`. Es la copia fija: una línea por motivo, `close:<motivo>` o `patient:<motivo>`.
- Modificar (en el bot): `internal/statemachine/escalation_reasons_test.go`. Añade `TestReasonListsMatchDashboardCopy`, que escribe las dos listas en ese formato y lo compara con `../neuro-dashboard/internal/kpi/testdata/bot_escalation_reasons.txt` si el archivo existe; si no existe, `t.Skip`. **Este paso se commitea en el bot.**

**Interfaces:**
- Consume: la columna `escalations.escalation_reason` (Tarea 1).
- Produce, en `kpi`:
```go
type IPSBotBlock struct {
    Inbound, NotifReplies, ResolvedByBot, Escalated, EscalatedPatientAsked, EscalatedBotCouldNot,
    EscalatedNoReason, AbandonedByUser, InProgress int
}
type IPSAgentRow struct {
    AgentID, AgentName string
    Received, Returned, ClosedExpected, ClosedUnexpected, ClosedNoReason, NoResponse, Open, NoOutcome int
    ExpectedPct float64
}
type IPSAgentsBlock struct { Total IPSAgentRow; ByAgent []IPSAgentRow; HasReason bool }
func (r *Repository) GetIPSBot(ctx context.Context, from, to string) (IPSBotBlock, error)
func (r *Repository) GetIPSAgents(ctx context.Context, from, to string) (IPSAgentsBlock, error)
```

**Definiciones exactas**, con la ventana sobre `sessions.created_at` o `escalations.escalated_at`:

- **`NotifReplies`:** sesiones con algún `chat_events.event_type LIKE 'notification\_%'` de su `session_id`, o con alguna escalación `from_state = 'NOTIF_PENDING'`.
  - **`Inbound`:** las demás sesiones del período.
  - Las cifras de abajo son SOLO de las `Inbound`.
- **`Escalated`:** con al menos una fila en `escalations`. Se parte por el `escalation_reason` de la primera:
  - `PatientAsked` si está en la lista «el paciente pidió»;
  - `NoReason` si es NULL;
  - `BotCouldNot` en los demás casos.
- **`ResolvedByBot`:** `status = 'completed'` sin escalación.
- **`AbandonedByUser`:** `status = 'abandoned'` sin escalación.
- **`InProgress`:** el resto.

**Asesores:**
- **`Returned`:** `outcome = 'returned'`.
- **Cerradas:** `outcome IN ('expired','completed')` y (`first_agent_msg_at` no nulo u `outcome = 'completed'`). Se reparten así:
  - `ClosedExpected` si el motivo está en «cerrar»;
  - `ClosedNoReason` si es NULL;
  - `ClosedUnexpected` en los demás casos.
- **`NoResponse`:** `agent_no_show`, o `expired` sin `first_agent_msg_at`.
- **`Open` / `NoOutcome`:** `outcome` NULL; menos de 48 h o 48 h o más.
- **`ExpectedPct`:** la fórmula de las Restricciones globales; 0 si el denominador es 0.

**Agrupación:** por `agent_id`; NULL → `AgentID = ""` y `AgentName = "Sin asignar"`. El nombre es el último `agent_name` no vacío de sus filas.

**Base sin la columna:** se detecta con `information_schema`, cacheado como `hasNectarSchema` y con la clave `"ips_reason_schema"`. Sin la columna, `escalation_reason` se trata como NULL y `HasReason = false`.

- [ ] **Paso 1: tests de integración que fallan.** Patrón de `line_integration_test.go`: base propia, `KPI_TEST_DSN`.
  - `TestIPSBot_Partition`: 1 sesión de notificación, 1 completada sin escalar, 1 abandonada sin escalar y 1 escalada cuya primera escalación es `siau` y la segunda `ocr_sin_codigo` → `NotifReplies 1, Inbound 3, ResolvedByBot 1, AbandonedByUser 1, Escalated 1, EscalatedPatientAsked 1`.
  - `TestIPSAgents_Outcomes`: devuelta; `expired` con mensaje y motivo `poliza` → `ClosedExpected`; `expired` con mensaje y motivo `ocr_sin_codigo` → `ClosedUnexpected`; `completed` sin mensaje → cerrada; `agent_no_show` → `NoResponse`; NULL de hace 1 h → `Open`; NULL de hace 3 días → `NoOutcome`. Comprobar `ExpectedPct` = (1+1)/(7−2), con la cerrada `completed` de motivo NULL contada en `ClosedNoReason`.
  - `TestIPS_EmptyWindow`: todo en cero y `ExpectedPct = 0`.
  - `TestIPSAgents_NoReasonColumn`: base sin la 051 → sin error, `HasReason = false` y las cerradas en `ClosedNoReason`.
  - `TestReasonListsMatchBot` (unitario): las listas de `kpi` coinciden con el testdata.
- [ ] **Paso 2:** `KPI_TEST_DSN=... go test -tags integration ./internal/kpi/ -run IPS` falla. Sin una base disponible, correr al menos el unitario y decirlo.
- [ ] **Paso 3: implementar** `ips.go` con consultas agregadas (una por bloque; la del bloque asesores agrupa por `agent_id`) y el caché del repositorio, con clave que incluya `from|to`.
- [ ] **Paso 4:** `go test ./...` en verde y los de integración con DSN. En el bot, `go test ./internal/statemachine/ -run ReasonLists` en verde.
- [ ] **Paso 5: commits.**
  - Dashboard: `feat(indicadores): cálculo de los bloques bot y asesores`.
  - Bot: `test(escalaciones): paridad de las listas de motivos con el dashboard`.

### Tarea 4 (dashboard): reporte, Excel, PDF y pantalla

**Archivos:**
- Modificar:
  - `internal/reports/reports.go`: tipo `IPSIndicators`, campo en `Report` y lectura de `totals` en `fetchAgentCalls`;
  - `internal/reports/handler.go`: `build` llena los bloques del período actual y del anterior;
  - `internal/reports/excel.go`: hoja nueva **«Indicadores IPS»**. Ya existe una hoja «Indicadores»; no tocarla;
  - `frontend/src/lib/reportPdf.tsx`: sección «Indicadores IPS»;
  - `frontend/src/pages/Reports.tsx`: el bloque en pantalla y los tipos de TS.
- Tests: `internal/reports/excel_test.go` y `internal/reports/reports_test.go`.

**Interfaces:**
- Consume: `GetIPSBot` y `GetIPSAgents` (Tarea 3), y `totals` del bot (Tarea 2).
- Produce:
  - `type IPSCalls struct { Inbound, Answered, Unanswered int; Partial bool }`.
  - `type IPSIndicators struct { Bot, PrevBot kpi.IPSBotBlock; Agents, PrevAgents kpi.IPSAgentsBlock; Calls, PrevCalls *IPSCalls }`. `Calls` es nil cuando el bot no trae `totals` y se pinta «N/D».
  - En `Report`: `IPS *IPSIndicators \`json:"ips,omitempty"\``.
  - `fetchAgentCalls` devuelve también `*IPSCalls`, nil si falta `totals`. Las llamadas existentes se ajustan.

**Contenido de la hoja y de la sección**, en este orden y con estos rótulos:

- **Bot:**
  - Chats entrantes;
  - Respuestas a notificaciones;
  - Resueltos por el bot;
  - Escalados — el paciente pidió asesor;
  - Escalados — el bot no pudo seguir;
  - Escalados — sin motivo (anteriores al despliegue);
  - Abandonados por el usuario;
  - En curso.
- **Asesores, total:**
  - Escalaciones recibidas;
  - Respondidas y devueltas al bot;
  - Cerradas por el asesor (esperado);
  - Cerradas por el asesor sin devolver (no esperado);
  - Cerradas sin motivo registrado;
  - Sin respuesta;
  - Abiertas;
  - Sin desenlace (+48 h);
  - % esperado.
  - Debajo, una tabla por asesor con las mismas columnas.
- **Llamadas (Bird Voice):**
  - Llamadas entrantes;
  - Contestadas;
  - No contestadas.
  - Con la nota «parcial» si `Partial`, y «N/D» si falta el bloque.

Cada fila lleva valor actual, período anterior y Δ%, con `deltaPct` existente; la tabla por asesor va sin comparación. Las cifras de chats y escalaciones van con cantidad y % del total del bloque.

- [ ] **Paso 1: tests que fallan.**
  - `TestBuildWorkbook_IPSSheet`: con un `Report` con `IPS` lleno, el libro tiene la hoja «Indicadores IPS», la celda del rótulo «Chats entrantes» con su valor y la fila «% esperado».
  - `TestBuildWorkbook_IPSWithoutCalls`: con `Calls` nil, la fila «Llamadas entrantes» muestra «N/D» y el libro se genera.
  - `TestFetchAgentCalls_Totals`: una respuesta con `totals` → `IPSCalls` lleno; sin `totals` → nil, y los agentes siguen leyéndose.
- [ ] **Paso 2:** `go test ./internal/reports/` falla.
- [ ] **Paso 3: implementar en el backend.**
  - **Errores de `GetIPS*`:** se registran con `slog.Warn` y el reporte sale sin `IPS`. Nunca tumban el reporte.
- [ ] **Paso 4: implementar en el frontend.**
  - La sección del PDF y el bloque de `Reports.tsx` siguen el estilo de las secciones existentes (tablas del PDF y `KpiGrid` o tabla en pantalla).
  - `npm run build` en `frontend/` sin errores de tipos.
- [ ] **Paso 5:** `go test ./...` en verde, `npm run build` en verde y lint del frontend si el repo lo tiene (`npm run lint`).
- [ ] **Paso 6: commit.** `feat(indicadores): hoja y sección «Indicadores IPS» en el reporte`

### Tarea 5: verificación de punta a punta en local

- [ ] **Bot local con la rama:**
  - `docker compose up -d --build bot`, que aplica la 051;
  - `SHOW COLUMNS FROM escalations LIKE 'escalation_reason'` devuelve la fila.
- [ ] **Dashboard local con la rama**, apuntando a esa base:
  - descargar el reporte semanal y abrir la hoja «Indicadores IPS» con un script de Go o Python que liste sus filas, sin datos personales;
  - las cifras de asesores deben cuadrar con un `SELECT outcome, COUNT(*) FROM escalations WHERE escalated_at BETWEEN …` de la misma ventana.
- [ ] Anotar en el reporte las cifras de la copia de producción para la última semana con datos. Son la primera lectura que verá el dueño.
- [ ] Sin commit, salvo arreglos encontrados, que van con su test.
