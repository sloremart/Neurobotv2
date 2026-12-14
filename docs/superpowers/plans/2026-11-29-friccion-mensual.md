# Fricción mensual Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Vista «Fricción» del dashboard, mes a mes: dónde escala o abandona el paciente y qué no se agendó por especialidad, con el cambio mínimo en el bot para que el abandono guarde sus CUPS.

**Architecture:** El bot enriquece el evento `session_closed_inactivity` (paso + CUPS) leyendo dos claves de `session_context` en la misma consulta de sesiones inactivas. El dashboard calcula al vuelo, desde la BD del bot, un endpoint `GET /api/friction?month=YYYY-MM` (mes pedido + anterior, total y por línea) y una página nueva `Friccion.tsx`.

**Tech Stack:** Go 1.26, MySQL 8.4 (JSON_TABLE), React + TypeScript + Tailwind (frontend del dashboard).

**Spec:** `docs/superpowers/specs/2026-11-29-friccion-mensual-design.md` (repo Neurobotv2).

## Global Constraints

- Ramas `feat/friccion-mensual` en Neurobotv2 y neuro-dashboard, desde `feat/migracion-nectar`. Nunca main, sin push sin autorización.
- Nada de PII nueva en `chat_events` ni en la respuesta del endpoint: conteos, estados, CUPS, especialidades.
- No tocar la lógica del flujo del bot; solo el evento. Sin migración.
- Una sesión cuenta UNA vez por mes en la tabla por paso: si escaló en el mes, en `escalated` del paso de su PRIMERA escalación del mes; si no, en `abandoned` del paso donde quedó. «Escaló y no volvió» = `escalations.outcome='expired'`, como detalle.
- Por especialidad, una sesión cuenta una vez por especialidad distinta; abandono sin CUPS = fila «Antes de la orden».
- Especialidad = mapa fijo asunto→especialidad en el código del dashboard (1,7,15 Fisiatría; 8,9,16 Neurología; 10,11 Neuropediatría; 2 RX; 3 TAC; 4 RM; 5 Mamografía; 6 Ecografía; 12 PET/CT; 13 Polisomnografía; 14 EEG/Videotelemetría; 17 Sedación; otro o sin catálogo = «Otra»). Asunto desde `cups_procedimientos` (BD del bot), nunca SIESA.
- Línea: como el resto del dashboard, por prefijo del teléfono (`lineFilter`, `nectar:%`), respuesta `ByLine`.
- Lista de espera: todas las entradas con `created_at` en el mes, cualquier estado, por su `cups_code`.
- Variación siempre visible; aviso de datos parciales en especialidad si algún mes empieza antes del despliegue del bot (fecha configurable en el frontend como constante `FRICTION_BOT_DATA_SINCE`, vacía hasta desplegar = aviso siempre).
- El `web/` del dashboard no se commitea. Commits con lefthook (Docker), nunca `--no-verify`.

## Review Focus

1. CUPS con sufijo (`891901-72`) o código fuera del catálogo: debe caer en la especialidad de su base o en «Otra», nunca perderse ni duplicar la sesión.
2. Mes sin datos o futuro (`month=2027-05`) y `month` malformado: vacío con ceros / 400, nunca 500.
3. Sesión con dos escalaciones en el mes en pasos distintos: cuenta una vez (la primera).
4. Abandono histórico sin `state` en el evento: toma `sessions.current_state`; sin ninguno, «unknown».
5. `ocr_cups_json` corrupto o enorme en el bot: el cierre ocurre igual y el evento sale con lo que se pueda (tope 20 códigos).

---

### Task 1: Bot — el cierre por inactividad guarda paso y CUPS

**Files:**
- Modify: `internal/session/types.go` (InactiveSession), `internal/repository/local/session_repo.go:394` (FindInactiveSessions), `internal/session/manager.go` (checkInactiveSession), `internal/testutil/mocks.go` si hace falta
- Create: `internal/session/inactivity_cups.go`
- Test: `internal/session/inactivity_cups_test.go`, `internal/session/manager_test.go`

**Interfaces:**
- Produces: `InactiveSession.CupsCode string`, `InactiveSession.OCRCupsJSON string`; `func inactivityCupsCodes(cupsCode, ocrJSON string) []string`; evento `session_closed_inactivity` con `idle_minutes`, `state`, `cups_code` (omitido si vacío) y `cups_codes` (lista, omitida si vacía).

- [ ] **Step 1: Tests de `inactivityCupsCodes`**
  - `("890274", "")` → `["890274"]`
  - `("", `[{"cups_code":"883101"},{"cups_code":"891901-72"},{"cups_code":"883101"}]`)` → `["883101","891901-72"]` (orden de aparición, sin duplicados)
  - `("883101", `[{"cups_code":"890274"}]`)` → `["883101","890274"]` (el en curso primero)
  - `("", "no-json")` → `nil`; códigos que no casan `^[0-9A-Za-z-]{1,20}$` se descartan; más de 20 → solo los 20 primeros.
- [ ] **Step 2: Test en manager_test**: una sesión inactiva con `CurrentState="SHOW_SLOTS"`, `CupsCode="883101"` se cierra y el tracker recibe `session_closed_inactivity` con `state="SHOW_SLOTS"`, `cups_code="883101"`, `cups_codes=["883101"]`; sin CUPS, el evento no trae esas dos claves y sí `state`.
- [ ] **Step 3: Correr y ver fallar**: `go test ./internal/session/ -run 'InactivityCups|Inactiv' -v`.
- [ ] **Step 4: Implementar.** `FindInactiveSessions` añade dos `LEFT JOIN session_context` (`ctx_key='cups_code'` y `'ocr_cups_json'`, `COALESCE(...,'')`). `inactivityCupsCodes` parsea con un struct local `{Code string `json:"cups_code"`}` (no importar `services`: ciclo). `checkInactiveSession` arma el mapa del evento; ninguna falla de parseo impide el cierre.
- [ ] **Step 5: Verde**: `go build ./... && go test ./internal/session/ ./internal/repository/...`.
- [ ] **Step 6: CLAUDE.md** (ROBUSTEZ, bullet de reducción de escalaciones o uno nuevo): «`session_closed_inactivity` lleva `state`, `cups_code` y `cups_codes` (≤20, de `ocr_cups_json`) para la vista Fricción del dashboard».
- [ ] **Step 7: Commit** `feat(fricción): el cierre por inactividad registra paso y CUPS` (incluye el spec y este plan si aún no están commiteados).

### Task 2: Dashboard — repositorio y endpoint `/api/friction`

**Files:**
- Create: `internal/kpi/friction.go`, `internal/kpi/friction_test.go`, `internal/kpi/friction_integration_test.go` (`//go:build integration`, patrón de `openIPSTestDB`)
- Modify: `internal/kpi/handlers.go` (handler), `cmd/server/main.go` (ruta `GET /api/friction`)

**Interfaces:**
- Produces (JSON):
```go
type FrictionStep struct { State string `json:"state"`; Escalated, Abandoned, EscalatedExpired int; Reasons map[string]int `json:"reasons,omitempty"` } // tags snake_case
type FrictionSpecialty struct { Specialty string `json:"specialty"`; NoSlots, Abandoned, WaitingList int; Cups []FrictionCups `json:"cups"` }
type FrictionCups struct { Code string `json:"code"`; NoSlots, Abandoned, WaitingList int }
type FrictionMonth struct { Month string `json:"month"`; Steps []FrictionStep `json:"steps"`; Specialties []FrictionSpecialty `json:"specialties"`; HasReason bool `json:"has_reason"` }
// respuesta: {"current": ByLine[FrictionMonth], "previous": ByLine[FrictionMonth]}
func monthWindow(month string, now time.Time) (from, to, prevFrom, prevTo string, err error) // "YYYY-MM-DD" inclusivo/exclusivo; "" = mes de now
func specialtyForAsunto(id int) string
func (r *Repository) GetFriction(ctx context.Context, from, to string, line Line) (FrictionMonth, error)
func (r *Repository) FrictionByLine(ctx context.Context, from, to string) (ByLine[FrictionMonth], error) // byLineOrAll
```

- [ ] **Step 1: Tests unitarios** (`friction_test.go`): `monthWindow("2026-11", …)` → `2026-11-01, 2026-12-01, 2026-10-01, 2026-11-01`; `"2026-01"` → previo `2025-12-01..2026-01-01`; `""` con now=2026-11-29 → noviembre; `"2026-13"`, `"nov"` → error. `specialtyForAsunto` para los 17 asuntos del mapa de Global Constraints y `99` → «Otra».
- [ ] **Step 2: Tests de integración** con datos sembrados en una ventana:
  - Sesión A escala en `VALIDATE_OCR` y luego en `SHOW_SLOTS` → solo `VALIDATE_OCR.escalated=1`.
  - Sesión B con `session_closed_inactivity` `state=SHOW_SLOTS`, `cups_codes=["883101"]` → `SHOW_SLOTS.abandoned=1`; RM (asunto 4 en `cups_procedimientos`) `abandoned=1`.
  - Sesión C escalada con `outcome='expired'` y también con cierre por inactividad → `escalated=1`, `escalated_expired=1`, no cuenta en abandoned.
  - Sesión D cierre sin `state` y `sessions.current_state='ASK_MEDICAL_ORDER'`, sin CUPS → `ASK_MEDICAL_ORDER.abandoned=1` y «Antes de la orden» `abandoned=1`.
  - `no_slots_found` dos veces misma sesión+CUPS `891901-72` (base 891901 asunto 13) → Polisomnografía `no_slots=1`.
  - CUPS fuera del catálogo → «Otra».
  - Entrada de `waiting_list` en el mes con estado `scheduled` → cuenta.
  - Sesión `nectar:x` → aparece en `Nectar`, no en `Bird`.
  - Ventana vacía → ceros, sin error.
- [ ] **Step 3: Ver fallar**: `go test ./internal/kpi/ -run 'MonthWindow|SpecialtyForAsunto' -v` (unitarios); integración con `make test-integration` si hay DSN, si no, compilarla: `go vet -tags integration ./internal/kpi/`.
- [ ] **Step 4: Implementar.** Consultas sobre la BD del bot, rango `created_at/escalated_at >= from AND < to`:
  - Escaladas: primera escalación del mes por `session_id` (subconsulta `MIN(id)`), agrupar por `COALESCE(NULLIF(from_state,''),'unknown')`; `escalated_expired` = las de esas con `outcome='expired'`; `reasons` por `escalation_reason` solo si `hasReasonColumn`.
  - Abandonos: `chat_events` `event_type='session_closed_inactivity'` en el mes, `LEFT JOIN sessions`, estado `COALESCE(NULLIF(JSON_UNQUOTE(event_data->'$.state'),''), NULLIF(s.current_state,''), 'unknown')`, excluyendo sesiones con escalación en el mes; una por sesión.
  - CUPS de abandono: `JSON_TABLE(event_data, '$.cups_codes[*]' …)` más `$.cups_code`; especialidad por `cups_procedimientos` con `codigo_cups = code` o `= SUBSTRING_INDEX(code,'-',1)` (prefiere exacto); deduplicar sesión+especialidad.
  - Sin agenda: `event_type IN ('no_slots_found','no_slots_available','no_slots_from_waiting_list')`, `$.cups_code`, dedupe sesión+CUPS y sesión+especialidad.
  - Lista de espera: `waiting_list.created_at` en el mes, por `cups_code`.
  - Línea con `lineFilter(line, "<tabla>.phone_number")`. Caché con clave `friction:<from>:<line>`.
  - Ordenar pasos por total desc; especialidades por suma desc con «Antes de la orden» al final.
- [ ] **Step 5: Handler** `Friction`: `month` inválido → 400 `{"error":"month must be YYYY-MM"}`; responde `{"current":…, "previous":…}`. Ruta en `main.go` junto a `/api/escalation/by-state`.
- [ ] **Step 6: Verde**: `go build ./... && go test ./internal/kpi/` (+ integración si hay DSN; si no, `go vet -tags integration ./...` y decirlo en el reporte).
- [ ] **Step 7: Commit** `feat(fricción): endpoint mensual de fricción por paso y por especialidad`.

### Task 3: Dashboard — página «Fricción»

**Files:**
- Create: `frontend/src/pages/Friccion.tsx`, `frontend/src/lib/friction.ts` (tipos + `deltaPct(cur, prev): number | null`)
- Modify: `frontend/src/nav.ts` (`{ path: "/friccion", label: "Fricción", icon: <lucide TrendingDown> }` después de «Escalación»), `frontend/src/App.tsx` (ruta → componente, como las demás)

**Interfaces:**
- Consumes: respuesta de Task 2.

- [ ] **Step 1: `deltaPct`**: `(10, 8)` → `25`; `(0, 0)` → `null`; `(5, 0)` → `null` (se muestra «nuevo»). Si el frontend tiene runner de tests, test; si no, la función queda pura y se verifica con `npm run build`.
- [ ] **Step 2: Página.** `PageHeader` «Fricción» / subtítulo «Dónde se traba el paciente · mes vs mes anterior»; selector de mes ◀ ▶ (no pasa del mes en curso), `LineSplit`/selector de línea si el componente existente lo permite; tabla «Por paso» (Paso legible con el mapa de nombres que ya usa Escalación, Escaló, Abandonó, Total, Δ con ▲ rojo / ▼ verde); fila expandible con motivos y «escaló y no volvió». Tabla «No agendado por especialidad» (Sin agenda, Abandonó, Lista de espera, Δ del total) expandible por CUPS; «Antes de la orden» al final. Aviso de datos parciales según `FRICTION_BOT_DATA_SINCE` (constante en `friction.ts`, `""` por ahora). Estados de carga/vacío con `ChartCard`/`EmptyState`.
- [ ] **Step 3: Verificar**: `cd frontend && npm run build` sin errores de tipos.
- [ ] **Step 4: Commit** (sin `web/`): `feat(fricción): página mensual de fricción`.
