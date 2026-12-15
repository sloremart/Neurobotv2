# Revisión de chats sin cita — plan de implementación

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Una consulta interna del bot que entrega, por día, las conversaciones que intentaron agendar y quedaron sin cita (con los hechos de su final), y dos skills locales que las clasifican e investigan.

**Architecture:** Un repositorio de solo lectura (`local.NoBookingRepo`) junta en pocas consultas por rango lo de `chat_events`, `sessions`, `session_context`, `flow_events` y `escalations`; el handler `GET /api/internal/sessions/sin-cita` lo filtra (privacidad) y lo serializa. La regla «posible bug / abandono» vive en un clasificador Python dentro de la skill, con pruebas propias, para ajustarla sin desplegar.

**Tech Stack:** Go 1.26, MySQL 8.4 (`neuro_bot`), `net/http`; Python 3 (stdlib) para el clasificador de la skill.

**Spec:** `docs/superpowers/specs/2026-12-15-revision-chats-sin-cita-design.md`

## Global Constraints

- Solo lectura: ninguna escritura en BD en esta consulta; la skill solo hace GET.
- Ruta `GET /api/internal/sessions/sin-cita?from=AAAA-MM-DD&to=AAAA-MM-DD`, `to` exclusivo, por defecto hoy (zona del bot, `time.Local`), máximo 7 días (más = 400), tope 500 conversaciones con `truncated`.
- Nunca en la respuesta: teléfono en claro (Bird → `utils.MaskPhoneAlways`; `nectar:<id>` tal cual), nombre, documento, texto del paciente, `attrs` de flow_events, nombre del asesor.
- `last_bot_msg` con `utils.MaskDigitRuns`, y omitido (`last_bot_msg_omitted: true`) si el paso final empieza por `REG_` o es uno de: `REGISTRATION_START`, `CONFIRM_REGISTRATION`, `CREATE_PATIENT`, `ASK_DOCUMENT_TYPE`, `ASK_DOCUMENT`, `PATIENT_LOOKUP`, `CONFIRM_IDENTITY`, `CONFIRM_OCR_RESULT`.
- Identificadores en inglés, comentarios en español. TDD: ver fallar cada prueba antes del código.
- `.claude/`, `auditoria/` y las skills NO se commitean (las tareas 3 y 4 no tienen commit). Las skills viven en `C:\Users\ENERTEC\.claude\skills\`; la lista del día en `C:\laragon\www\CHATBOT\Neurobotv2\auditoria\sin-cita\` (carpeta sin seguimiento que ya usa `auditor-neurobot`).
- Nada sube, ni PR ni merge, sin el OK del dueño. Nunca `--no-verify`.

## Review Focus

1. Sesión con DOS entradas (menú y luego foto) → aparece una sola vez, con la primera entrada del rango.
2. Orden de varios procedimientos con `booking_success` `next_procedure:true` como último → entra; con `false` al final → no entra.
3. `event_data` con claves de PII (`skipped` con nombres leídos, `text`, `name`, `document`) → nunca salen en `last_events`.
4. Rango con `from` > `to`, fechas inválidas u 8 días → 400 sin consultar la BD.
5. Más de 500 sesiones o lista IN grande → consultas por lotes, `truncated: true`, sin error del driver por demasiados parámetros.

---

### Task 1: Repositorio de lectura `NoBookingRepo`

**Files:**
- Create: `internal/repository/local/no_booking_repo.go`
- Create: `internal/repository/local/no_booking_repo_test.go` (unitarias de los helpers puros)
- Create: `internal/repository/local/no_booking_repo_integration_test.go` (`//go:build integration`, patrón de `event_repo_reminders_integration_test.go`, `openLocalTestDB`)

**Interfaces:**
- Produces:
```go
type NoBookingSession struct {
    SessionID          string
    Phone              string    // crudo; el handler lo enmascara
    Status             string    // sessions.status
    FinalState         string    // sessions.current_state
    Entry              string    // menu | foto | voz | lista_espera | reprogramar
    RetryCount         int       // sessions.retry_count: reintentos en el paso final (chat_events NO guarda las transiciones)
    StartedAt          time.Time // sessions.created_at
    LastActivityAt     time.Time
    PendingAfterBooking bool     // su último booking_success trae next_procedure=true
    BookedCups         []string  // cups_code de cada booking_success, en orden
    BookedLaterSameDay bool      // otra sesión del mismo phone_number con booking el mismo día, después de StartedAt
    LastBotMsg         string    // session_context.last_bot_msg, crudo
    OrderCups          []string  // códigos de ocr_cups_json (máx. 20), sin nombres
    LastEvents         []ChatEvent         // últimos 10 de la sesión, más reciente al final
    FlowEvents         []domain.FlowEvent  // trace sess:<id>, flows agendar|identificacion|entidad|escalacion|recuperacion, máx. 30 (los más recientes)
    Escalations        []EscalationRecord
}
func NewNoBookingRepo(db *sql.DB) *NoBookingRepo
func (r *NoBookingRepo) FindNoBooking(ctx context.Context, from, to time.Time, limit int) ([]NoBookingSession, bool, error)
func entryFromEvent(eventType string, data map[string]interface{}) string
func orderCupsCodes(ocrCupsJSON string) []string
```

Tabla de entradas (`entryFromEvent`, por `chat_events.event_type`): `menu_selected` con `option=="agendar"` → `menu`; `photo_intent_scheduling` → `foto` (`photo_first_message` NO: solo guarda la foto y muestra el menú de siempre; si luego elige agendar, entra por `menu_selected`); `voice_handoff_resumed` → `voz`; `waiting_list_schedule_accepted`, `waiting_list_selected` → `lista_espera`; `appointment_reschedule_started`, `notification_reschedule_confirmed`, `notif_pending_reschedule`, `notif_reschedule_select` → `reprogramar`; cualquier otro → `""`.

Regla de inclusión: la sesión tiene una entrada con `created_at` en `[from,to)` y (no tiene `booking_success` ni `waiting_list_booking_success`, o su último `booking_success` trae `next_procedure:true`). Orden por `LastActivityAt` ascendente; si quedan más de `limit`, devuelve los primeros `limit` y `true`.

Consultas (por lotes de 500 ids con `placeholders` de `nectar_reports_repo.go`): entradas del rango; filas de `sessions`; bookings de esas sesiones; bookings del día por `phone_number` (para `BookedLaterSameDay`); últimos 10 `chat_events` por sesión con `ROW_NUMBER() OVER (PARTITION BY session_id ORDER BY id DESC)`; `flow_events` por `trace_id IN ('sess:…')` y esos cinco flows; `session_context` con `ctx_key IN ('last_bot_msg','ocr_cups_json')`; `escalations` por `session_id` (mismas columnas que `SessionTimelineRepo`). No una consulta por sesión.

- [ ] **Step 1: Pruebas unitarias que fallan** (`no_booking_repo_test.go`)
  - `TestEntryFromEvent`: tabla con cada tipo de la lista → su entrada; `menu_selected` con `option:"resultados"` → `""`; `booking_success` → `""`.
  - `TestOrderCupsCodes`: `[{"cups_code":"883230","cups_name":"RM"},{"cups_code":"","cups_name":"X"}]` → `["883230"]`; JSON roto → `nil`; 25 códigos → 20.
- [ ] **Step 2:** `go test ./internal/repository/local/ -run 'TestEntryFromEvent|TestOrderCupsCodes'` → FAIL (no compila: funciones no definidas).
- [ ] **Step 3:** Implementar los dos helpers. → **Step 4:** la misma orden → PASS.
- [ ] **Step 5: Prueba de integración que falla** `TestFindNoBooking_SQL`, con sesiones `itest-nb-<n>-*` y limpieza en `t.Cleanup` (borrar de `chat_events`, `flow_events`, `escalations`, `session_context`, `sessions`). Casos y aserciones:
  - `sinCita`: `menu_selected{option:agendar}` hoy, `cups_none` después, `last_bot_msg` y `ocr_cups_json` en contexto, un flow_event `agendar/cups_none`, una escalación → aparece con `Entry=="menu"`, `LastBotMsg` y `OrderCups` llenos, `len(FlowEvents)==1`, `len(Escalations)==1`.
  - `conCita`: entrada + `booking_success{next_procedure:false}` → no aparece.
  - `parcial`: entrada + `booking_success{next_procedure:true, cups_code:"890274"}` → aparece con `PendingAfterBooking` y `BookedCups==["890274"]`.
  - `dosEntradas`: `menu_selected` y luego `photo_intent_scheduling` → aparece una vez, `Entry=="menu"`.
  - `soloFoto`: solo `photo_first_message` → no aparece.
  - `otraOpcion`: `menu_selected{option:resultados}` → no aparece.
  - `fueraDeRango`: entrada de ayer → no aparece.
  - `agendoDespues`: igual que `sinCita` pero el mismo teléfono tiene otra sesión con `booking_success` más tarde ese día → `BookedLaterSameDay`.
  - `muchosEventos`: 15 chat_events → `len(LastEvents)==10` y el último es el más reciente.
  - Con `limit=2` sobre esos datos → 2 sesiones y `truncated==true`.
- [ ] **Step 6:** Levantar MySQL temporal (puerto libre, NO 13399) y migrar como en la prueba de recordatorios; el `LOCAL_TEST_DSN` lleva `parseTime=true&loc=America%2FBogota` como `internal/database/mysql.go`; `LOCAL_TEST_DSN=… go test -tags integration ./internal/repository/local/ -run TestFindNoBooking_SQL` → FAIL (no compila). Detener solo el contenedor que se levantó al terminar la tarea.
- [ ] **Step 7:** Implementar `FindNoBooking`. → **Step 8:** la misma orden → PASS; mutación: quitar el filtro de `next_procedure` y ver fallar `parcial`/`conCita`, restaurar.
- [ ] **Step 9: Commit**
```bash
git add internal/repository/local/no_booking_repo*.go
git commit -m "feat(observabilidad): leer las conversaciones que intentaron agendar sin cita"
```

### Task 2: Handler `GET /api/internal/sessions/sin-cita`

**Files:**
- Create: `internal/api/no_booking.go`
- Create: `internal/api/no_booking_test.go`
- Modify: `cmd/server/main.go` (registro de la ruta junto a `GET /api/internal/sessions/timeline`, y `internalHandler.SetNoBookingReader(localrepo.NewNoBookingRepo(localDB))` junto a `SetTimelineReader`)
- Modify: `CLAUDE.md` (una viñeta en ROBUSTEZ, junto a «Llamadas del reporte»)

**Interfaces:**
- Consumes: `local.NoBookingSession`, `(*NoBookingRepo).FindNoBooking` (Task 1).
- Produces:
```go
type NoBookingReader interface {
    FindNoBooking(ctx context.Context, from, to time.Time, limit int) ([]localrepo.NoBookingSession, bool, error)
}
func (h *InternalHandler) SetNoBookingReader(r NoBookingReader)
func (h *InternalHandler) HandleNoBooking(w http.ResponseWriter, r *http.Request)
func parseNoBookingRange(q url.Values, now time.Time) (from, to time.Time, err error)
func publicEventData(data map[string]interface{}) map[string]interface{}
```
Respuesta: `{"from","to","truncated","count","sessions":[…]}`; cada sesión con los campos del spec en snake_case: `session_id, channel, contact, started_at, last_activity_at, status, final_state, retry_count, entry, pending_after_booking, booked_cups, booked_later_same_day, order_cups, last_bot_msg, last_bot_msg_omitted, last_events[{type,created_at,data}], agendar_events[{flow,step,outcome,reason,created_at}], escalations[{escalated_at,from_state,reason,outcome,answered}]`. `answered` = `FirstAgentMsgAt != nil`. Sin lector → 503 `{"error":"no-booking not configured"}`; error del lector → 500 `{"error":"query failed"}` con `slog.Error`.

`publicEventData` deja solo estas claves y solo con valor escalar (string ≤ 64 runas, número o bool), salvo `cups_codes`, que pasa si es lista de strings de dígitos: `option, next_procedure, cups_code, cups_codes, reason, gate, pre_state, from_state, state, idle_minutes, count, unassigned, motivo, cups_count, skipped_count, corrected_count, name_assigned_count, source, attempt, wl_offer_reason, appointment_id`.

- [ ] **Step 1: Pruebas que fallan** (`no_booking_test.go`, con un lector falso):
  - `TestParseNoBookingRange`: vacío → hoy 00:00 a mañana 00:00 (local); `from=2026-12-01&to=2026-12-08` OK; `to=2026-12-09` (8 días) → error; `from` > `to` → error; `from=xx` → error.
  - `TestHandleNoBooking_BadRangeIs400`: 400 y el lector NO fue llamado.
  - `TestHandleNoBooking_MasksBirdPhoneKeepsNectar`: `+573103343616` → `contact` sin esos dígitos salvo los 4 últimos; `nectar:1031` → igual; `channel` bird/nectar.
  - `TestHandleNoBooking_OmitsLastBotMsgOnPIISteps`: `final_state` `CONFIRM_IDENTITY`, `REG_EMAIL`, `CONFIRM_OCR_RESULT` → `last_bot_msg==""` y `last_bot_msg_omitted`; `SHOW_SLOTS` con «Tu cita 1234567» → texto con los dígitos tapados.
  - `TestPublicEventData_DropsPII`: `{"skipped":["DOLOR LUMBAR"],"text":"hola","name":"x","reason":"cups_none","cups_codes":["883230"],"next_procedure":true}` → solo `reason`, `cups_codes`, `next_procedure`; `cups_codes:["883230","DX"]` → se quita.
  - `TestHandleNoBooking_NoReaderIs503`, `TestHandleNoBooking_ReaderErrorIs500`, `TestHandleNoBooking_TruncatedAndCount`.
- [ ] **Step 2:** `go test ./internal/api/ -run 'NoBooking|PublicEventData'` → FAIL (no compila).
- [ ] **Step 3:** Implementar `no_booking.go`; registrar ruta y lector en `main.go`; viñeta en CLAUDE.md:
  «Chats sin cita (2026-12-15, spec `docs/superpowers/specs/2026-12-15-revision-chats-sin-cita-design.md`): `GET /api/internal/sessions/sin-cita?from&to` (máx. 7 días, 500 conversaciones) devuelve las conversaciones que intentaron agendar (menú, foto, voz, lista de espera, reprogramar) sin cita, o con procedimientos pendientes tras la última cita, con sus hechos finales y sin PII (contacto de Bird enmascarado, `last_bot_msg` con dígitos tapados y omitido en identificación, registro y CONFIRM_OCR_RESULT, `event_data` por lista permitida). La clasifica la skill local `revisar-dia-sin-cita`.»
- [ ] **Step 4:** la misma orden → PASS. Luego `go build ./... && go vet ./... && gofmt -l internal cmd` (vacío) y `go test ./...` completo → todo `ok`.
- [ ] **Step 5:** `golangci-lint run --new-from-rev=origin/main ./...` → `0 issues.`
- [ ] **Step 6: Commit**
```bash
git add internal/api/no_booking.go internal/api/no_booking_test.go cmd/server/main.go CLAUDE.md
git commit -m "feat(api): consulta de conversaciones que intentaron agendar sin cita"
```

### Task 3: Skill `revisar-dia-sin-cita` (local, sin commit)

**Files (todos bajo `C:\Users\ENERTEC\.claude\skills\revisar-dia-sin-cita\`: skill de usuario, así no se toca el árbol compartido donde trabaja otra sesión y la skill existe en cualquier sesión):**
- Create: `SKILL.md`
- Create: `prod-get.sh` — mismo patrón que el `prod-get.sh` del scratchpad: lee `INTERNAL_API_KEY` de `C:/laragon/www/CHATBOT/Neurobotv2/.env.prod` con `grep` sin imprimirla; `curl -s -m 60 -H "X-API-Key: $KEY" "https://app.colibrixa.com$1"`; rechaza cualquier ruta que no empiece por `/api/internal/` o `/health`.
- Create: `clasificar.py` — `python -I clasificar.py <json> <AAAA-MM-DD> <carpeta auditoria/sin-cita>`; lee la respuesta de la consulta y escribe/actualiza el archivo del día.
- Create: `test_clasificar.py` + `fixtures/` (JSON inventados, sin datos reales).

**Interfaces:**
- Consumes: la respuesta JSON de Task 2.
- Produces: `auditoria/sin-cita/AAAA-MM-DD.md` con secciones `## Posibles bugs`, `## Finales previstos`, `## Reglas de negocio`, `## Sin clasificar`, `## Descartadas` (solo conteos) y, por caso, una fila `| id corto | hora | entrada | paso final | motivo | último mensaje (≤120) | estado |`; `classify(session: dict) -> tuple[str, str]` (categoría, motivo) en `clasificar.py`.

Reglas de `classify`, en este orden (spec, parte 2): `booked_later_same_day` → `descartada/agendó después`; `final_state` que empieza por `OUT_OF_HOURS` → `final previsto/fuera de horario` (una llamada que pasó a WhatsApp fuera de horario registra la entrada `voz` aunque el bot no pueda agendar); evento final `blocked` de embarazo, TFG, MRC, edad o ya tiene cita (`pregnancy_blocked`, `gfr_blocked`, `mrc_limit_blocked`, `age_restriction_blocked`, `already_has_appt`; se buscan como `type` de `last_events` y como `step` de `agendar_events`) → `regla de negocio`; lista de espera (`waiting_list_joined`, `waiting_list_auto_joined`) o escalación con motivo pedido por el paciente (`PatientRequestedReasons` de `internal/statemachine/escalation_reasons.go`, copiada al script: `paciente_pidio_asesor`, `siau`, `ocr_pidio_agente`, `emg_pidio_agente`, `sin_convenio`) SIN un rechazo del bot en los 3 eventos anteriores → `final previsto`; `agendar_events` con outcome `escalated`/`error`/`blocked`, `escalation_no_agents`/`escalation_failed`, `more_slots_none`, un flow `recuperacion` (`ai_recovery_started`, `ai_clarified`, `ai_failed`), `retry_count >= 2`, `pending_after_booking`, o `last_bot_msg` con «no hay», «no se pueden», «no pudimos», «no logramos», «te comunico con un agente» → `posible bug` (motivo = el primer indicio encontrado); si no hay nada de eso y el paso final es una pregunta del flujo → `descartada/abandono normal`; resto → `sin clasificar`.

Al reescribir el archivo del día, conserva el `estado` de los casos ya presentes (lo cambia la skill 2) y agrega los nuevos.

- [ ] **Step 1:** Escribir `test_clasificar.py` (unittest) con un fixture por regla: un caso como el 1031 (`more_slots_none` → posible bug), como el 683 (`cups_none` + `escalation_no_agents` → posible bug), abandono en `ASK_DOCUMENT` sin indicios → descartada, `pregnancy_blocked` → regla de negocio, `waiting_list_joined` → final previsto, asesor pedido tras `no_slots` → posible bug, parcial (`pending_after_booking`) → posible bug, y una prueba de que reescribir conserva un `estado` ya cambiado.
- [ ] **Step 2:** `python -I -m unittest test_clasificar` (desde la carpeta de la skill) → FAIL (módulo no existe).
- [ ] **Step 3:** Implementar `clasificar.py`. → **Step 4:** la misma orden → OK.
- [ ] **Step 5:** Escribir `SKILL.md` (frontmatter `name: revisar-dia-sin-cita`, descripción en español con los disparadores «revisa los chats de hoy», «chats sin cita», «posibles bugs del día»). Pasos: 1) `bash prod-get.sh '/api/internal/sessions/sin-cita?from=…&to=…' > <scratchpad>/sin-cita.json`; 2) `python -I clasificar.py …`; 3) responder con conteos por categoría y los posibles bugs agrupados por motivo, sin teléfonos ni nombres; 4) si la consulta da 404, decir que falta desplegar la versión con la consulta. Reglas: solo GET; no imprimir la clave; los archivos de `auditoria/` no se commitean.
- [ ] **Step 6:** Prueba de humo contra el bot LOCAL si está arriba (`http://localhost:8090`, variable `BASE` en `prod-get.sh` con valor por defecto producción); si no está arriba, anotarlo en el informe. No hay commit en esta tarea.

### Task 4: Skill `investigar-caso` (local, sin commit)

**Files:** `C:\Users\ENERTEC\.claude\skills\investigar-caso\SKILL.md` y `prod-get.sh` (copia del de Task 3).

**Interfaces:**
- Consumes: un caso de `auditoria/sin-cita/AAAA-MM-DD.md` (id corto o `session_id`).

- [ ] **Step 1:** Escribir `SKILL.md` (frontmatter `name: investigar-caso`; disparadores «investiga el caso …», «qué pasó con el chat …»), con el procedimiento del spec, parte 3, paso a paso y con las órdenes exactas: `sessions?id=`, `sessions/timeline?id=`, `flow-trace?trace_id=sess:<id>`, `events?phone=<contacto>&limit=200` (el contacto sale de `sessions?id=`; no imprimirlo si es un teléfono), `logs?lines=10000&from=AAAA-MM-DDTHH:MM:SS&to=…` (hora sin zona); cargar `superpowers:systematic-debugging`; contrastar con `origin/main` y CLAUDE.md; concluir `bug` / `lógica correcta` / `falta información` y actualizar la columna `estado` del caso; si es bug: worktree nuevo desde `origin/main`, `superpowers:test-driven-development`, suite, vet, gofmt, `golangci-lint --new-from-rev=origin/main`, nota en CLAUDE.md, commit local, y PEDIR permiso para subir/PR/merge; acciones en SIESA o con el paciente solo se informan. Prohibido: SQL directo, `--no-verify`, imprimir PII o claves, tocar `applyFisiatriaRules`.
- [ ] **Step 2:** Comprobar la skill a mano con un caso ya resuelto (el 683 del 2026-12-14, `session_id` empieza por `235e8fc4`) leyendo producción con los endpoints actuales: debe llegar a «bug, corregido en PR #56». No hay commit en esta tarea.

### Task 5: Cierre

- [ ] **Step 1:** `go test ./...`, `go vet ./...`, `gofmt -l internal cmd` y `golangci-lint run --new-from-rev=origin/main ./...` en la rama → verde.
- [ ] **Step 2:** Revisión final de toda la rama (revisor nuevo) y una sola pasada de arreglos.
- [ ] **Step 3:** Informar al dueño y pedir permiso para subir la rama, abrir PR y fusionar. Recordar que la skill solo funciona en producción tras desplegar (fuera de 07:00–18:00).
