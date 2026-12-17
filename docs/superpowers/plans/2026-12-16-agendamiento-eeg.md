# Agendamiento de EEG (fase 1) — plan de implementación

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** El bot agenda EEG (`891402`, `891401`) solo cuando el cliente marca la casilla «El bot agenda este estudio» en el catálogo, y ningún estudio especial (sueño, EEG, video) se pierde en silencio ni se ofrece fuera de su franja.

**Architecture:** Un archivo nuevo `internal/services/special_studies.go` es el único sitio que sabe qué es un especial, su código base y si el bot lo puede agendar. Lo consultan la validación de la orden, la agrupación, CHECK_SPECIAL_CUPS, una guarda a la entrada de SEARCH_SLOTS (cubre las cuatro reprogramaciones y la lista de espera), la grabación y la búsqueda de cupos (`SlotService`: casilla, franja y festivos). El dashboard gana la casilla en su catálogo.

**Tech Stack:** Go 1.26 (bot), MySQL 8.4 (`neuro_bot`, migraciones golang-migrate), SQL Server (SIESA, solo lectura en el paso 0); dashboard Go + React/TypeScript (`frontend/src`).

**Spec:** `docs/superpowers/specs/2026-12-16-agendamiento-eeg-design.md` (aprobado 2026-12-16). Refutación con rutas: la tabla de la spec y `docs/sueno-eeg/`.

## Global Constraints

- Identificadores en inglés; comentarios y textos al paciente en español.
- TDD: cada prueba se ve fallar antes del código. `go test -p 2` (poca memoria). Nunca `--no-verify` ni `LEFTHOOK=0`.
- No tocar `applyFisiatriaRules`. No cambiar el tope MRC (`appointment_service.go:173` ya incluye las variantes `PED`).
- Especiales por código base: `891402`, `891401` (EEG), `891704`, `891703` (sueño), `891901` (video). Código base = sin sufijo `-<número>` y sin letras finales (`891402PED` → `891402`).
- El bot agenda un especial SOLO si es EEG y su fila BASE del catálogo tiene `activo = 1` y `agenda_bot = 1`. Video y sueño: siempre asesor en esta fase.
- Migración `057_cups_agenda_bot`: `agenda_bot TINYINT(1) NOT NULL DEFAULT 0`, sin UPDATE de datos.
- Franja EEG: `[8, 17)` por minuto de inicio.
- Motivo de escalación de especiales: `estudio_sueno` (`sm.EscalationReasonSleepStudy`). Motivos nuevos: `estudios_especiales_varios`, `eeg_cantidad`; ninguno suma al tope de 3 escalaciones.
- `891804` solo con nombre leído que contenga `PRESION POSITIVA`, `CPAP` o `BPAP` (sin tildes ni mayúsculas). Texto: «El monitoreo de presión positiva durante el sueño no lo realizamos en Neuro.»
- Nada de PII en eventos ni en el endpoint del paso 0. Repo público: sin teléfonos, nombres ni secretos.
- Nada de push, merge ni despliegue sin OK del dueño.

## Review Focus

1. EEG + otro CUPS agendable en la misma orden, con el EEG inactivo: el otro se agenda y el EEG llega al asesor (no desaparece). → prueba en Task 4.
2. Reprogramar desde el aviso del día antes («Reprogramar») una cita `891704` cuando el cliente ya llenó médico para sueño: va al asesor, no a horarios. → prueba en Task 6.
3. Casilla encendida pero Néctar sin festivos cargados (clave global o recién arrancado): cero cupos de especial y un Warn, nunca una cita en festivo. → prueba en Task 3.
4. Orden con `891804` «monitoreo polisomnográfico» (sin presión positiva): NO se avisa como no prestado; sigue el camino de hoy. → prueba en Task 5.
5. Fila `891402-1` activa con médico propio y la base apagada: el bot no agenda (manda la base). → prueba en Task 2.

---

### Task 1: Casilla `agenda_bot` en el catálogo del bot

**Files:**
- Create: `migrations/057_cups_agenda_bot.up.sql`, `migrations/057_cups_agenda_bot.down.sql`
- Modify: `internal/domain/procedure.go` (campo nuevo), `internal/repository/local/procedure_repo.go:33-60` (`procedureColumns` y `scanOne`/scan de filas)
- Test: `internal/repository/local/procedure_repo_integration_test.go` (crear si no existe, tag `integration`)

**Interfaces:**
- Produces: `domain.Procedure.BotSchedules bool` (lee `COALESCE(agenda_bot, 0)`).

- [ ] **Step 1: Prueba de integración**

```go
func TestProcedureRepo_ReadsBotSchedules(t *testing.T) {
	db := openLocalTestDB(t)
	// insertar una fila 'T99901' con agenda_bot=1 y otra 'T99902' sin tocar la columna; borrarlas al final
	p1, _ := NewProcedureRepo(db).FindByCode(ctx, "T99901") // p1.BotSchedules == true
	p2, _ := NewProcedureRepo(db).FindByCode(ctx, "T99902") // p2.BotSchedules == false
}
```

- [ ] **Step 2:** `LOCAL_TEST_DSN=... go test -tags integration -run TestProcedureRepo_ReadsBotSchedules ./internal/repository/local/` → FAIL (columna desconocida / campo inexistente). Base desechable: contenedor `mysql:8.4.13` en `127.0.0.1:13399`, migraciones aplicadas con `database.RunMigrations`; pararlo al terminar.
- [ ] **Step 3:** up: `ALTER TABLE cups_procedimientos ADD COLUMN agenda_bot TINYINT(1) NOT NULL DEFAULT 0 AFTER activo;` down: `ALTER TABLE cups_procedimientos DROP COLUMN agenda_bot;`. Añadir `COALESCE(agenda_bot, 0)` al final de `procedureColumns` y el `Scan` a `BotSchedules`.
- [ ] **Step 4:** la prueba pasa; `go test -p 2 ./internal/repository/... ./internal/domain/...` verde.
- [ ] **Step 5:** commit `feat(eeg): casilla agenda_bot en el catálogo (migración 057)`.

### Task 2: Un solo sitio para los estudios especiales

**Files:**
- Create: `internal/services/special_studies.go`, `internal/services/special_studies_test.go`

**Interfaces:**
- Produces:
  - `func SpecialBase(code string) string` — quita `-<número>` final (como `utils.BaseCupCode`) y luego letras finales; `"891402PED"`→`"891402"`, `"891901-12"`→`"891901"`, `"890274"`→`"890274"`.
  - `func IsSpecialStudy(code string) bool`
  - `func IsEEG(code string) bool`
  - `func SpecialStudyBookable(ctx context.Context, repo repository.ProcedureRepository, code string) bool` — true solo si `IsEEG(code)` y `repo.FindByCode(SpecialBase(code))` devuelve fila con `IsActive && BotSchedules`. Error o fila nil → false. Nunca lee la fila con sufijo.
  - `func SpecialStudyBlocked(ctx context.Context, repo repository.ProcedureRepository, codes []string) (code string, blocked bool)` — el primer código especial no agendable.

- [ ] **Step 1: Pruebas de tabla** con un repo falso: `SpecialBase` (los tres casos de arriba más `"891401-1"`→`"891401"`); `IsSpecialStudy("891704")==true`, `("891804")==false`, `("891402PED")==true`; `IsEEG("891901-12")==false`; `SpecialStudyBookable` = true solo con base activa+casilla; false con base activa sin casilla; false si solo `891402-1` tiene casilla y médico (**Review Focus 5**); false para `891704` con casilla; `SpecialStudyBlocked([]string{"883101","891704"})` → `("891704", true)`; `([]string{"883101"})` → `("", false)`.
- [ ] **Step 2:** `go test ./internal/services/ -run 'Special'` → FAIL (no definidas).
- [ ] **Step 3:** implementar.
- [ ] **Step 4:** pasa.
- [ ] **Step 5:** commit `feat(eeg): un solo sitio para los estudios especiales`.

### Task 3: Búsqueda de cupos: casilla, franja y festivos

**Files:**
- Modify: `internal/services/slot_service.go` (struct, `GetAvailableSlots` ~73-120, `cupTimeRestriction` ~390), `internal/config/business_hours.go` (método nuevo), `cmd/server/main.go:~337` (cablear)
- Test: `internal/services/slot_service_test.go`, `internal/config/business_hours_test.go`

**Interfaces:**
- Consumes: Task 2.
- Produces: `func (b BusinessHours) HasHolidays() bool` (`len(b.holidays) > 0`); `func (s *SlotService) SetHolidaySource(src func() config.BusinessHours)`.

- [ ] **Step 1: Pruebas**
  - `TestCupTimeRestriction_EEG`: `cupTimeRestriction("891402")`, `("891401-1")`, `("891402PED")` → `(8, 17, true)`.
  - `TestGetAvailableSlots_SpecialNotBookable_NoSlots`: `891704` con agenda disponible → 0 cupos y sin error; `891402` con casilla apagada → 0.
  - `TestGetAvailableSlots_EEG_ExcludesOutsideWindowAndHolidays`: cupos 05:30, 07:40, 08:00, 16:50, 17:00 un lunes y 08:00 de un festivo → quedan 08:00 y 16:50 del lunes.
  - `TestGetAvailableSlots_EEG_NoHolidayList_NoSlots` (**Review Focus 3**): fuente sin festivos (`HasHolidays()==false`) o sin fuente → 0 cupos; un procedimiento normal no cambia.
  - `TestBusinessHours_HasHolidays`.
- [ ] **Step 2:** FAIL.
- [ ] **Step 3:** en `cupTimeRestriction` usar `SpecialBase` y añadir el caso EEG; al inicio de `GetAvailableSlots`, si algún CUPS del grupo (`query.GroupCups` o `query.CupsCode`) es especial: si `SpecialStudyBlocked` → `nil, nil`; si no hay fuente o `!src().HasHolidays()` → `nil, nil` y `slog.Warn("special_study_no_holidays", ...)` como máximo una vez por hora (marca con `sync.Mutex` + hora); si hay festivos, saltar cupos con `src().IsHoliday(dt)`. Leer `src()` en cada llamada. En `main.go`: `slotSvc.SetHolidaySource(cfg.Hours)`.
- [ ] **Step 4:** pasa; `go test -p 2 ./internal/services/... ./internal/config/...` verde.
- [ ] **Step 5:** commit `feat(eeg): la búsqueda respeta la casilla, la franja de EEG y los festivos`.

### Task 4: Un especial sobrevive a la validación y a la agrupación

**Files:**
- Modify: `internal/statemachine/handlers/medical_order.go:~1014-1125` (bucle de VALIDATE_OCR y tope B-10), `internal/services/procedure_grouper.go:~273`, `internal/statemachine/escalation_reasons.go`, `internal/statemachine/agent_labels.go`, `internal/aiagent/agent.go:97`
- Test: `internal/statemachine/handlers/medical_order_test.go`, `internal/services/procedure_grouper_test.go`, `internal/statemachine/escalation_reasons_test.go`

**Interfaces:**
- Consumes: Task 2.
- Produces: `sm.EscalationReasonSpecialStudiesMultiple = "estudios_especiales_varios"`, `sm.EscalationReasonEEGQuantity = "eeg_cantidad"`.

- [ ] **Step 1: Pruebas**
  - `TestGroupByServiceFromDB_KeepsInactiveSpecialInOwnGroup`: `891401` inactivo + `883101` activo → dos grupos; el del EEG lleva solo `891401`.
  - `TestValidateOCR_InactiveSpecialIsKeptNotSkipped` (**Review Focus 1**): orden `891401` (inactivo) + `883101` → nada en `skipped`, ninguna segunda lectura, ambos siguen.
  - `TestValidateOCR_UnknownSpecialSkipsResolver`: `891402PED` fuera del catálogo → se conserva sin llamar al modelo.
  - `TestValidateOCR_TwoSpecials_Escalates`: `891402` + `891704` → `StateEscalateToAgent`, motivo `estudios_especiales_varios`, nota con los dos códigos.
  - `TestValidateOCR_EEGQuantityOver1_Escalates`: `891402` cantidad 2 → motivo `eeg_cantidad`.
  - En `escalation_reasons_test.go`: los dos motivos están en `EscalationReasons()`, no suman al tope, tienen etiqueta en `agent_labels.go` y están en `alwaysHumanReasons`.
- [ ] **Step 2:** FAIL.
- [ ] **Step 3:** en el bucle, ANTES de `findActiveProcedure`: si `services.IsSpecialStudy(cup.Code)` y el código no está activo o no está en el catálogo, conservarlo (`valid = append(...)`, sin `skipped` ni `resolver.resolve`). Junto al tope B-10: más de un especial distinto por código base → escalar `estudios_especiales_varios`; EEG con `Quantity > 1` → `eeg_cantidad`. Texto al paciente de los dos: «Tu orden necesita que un asesor coordine la cita de estos estudios.» En el agrupador: un especial inactivo o desconocido entra con `ServiceName "General"`, `RequiredSpaces 1`, nombre leído. Registrar los motivos.
- [ ] **Step 4:** pasa; `go test -p 2 ./internal/statemachine/... ./internal/services/... ./internal/aiagent/...` verde.
- [ ] **Step 5:** commit `feat(eeg): ningún estudio especial se pierde al validar o agrupar la orden`.

### Task 5: `891804`, servicio no prestado

**Files:**
- Create: `internal/statemachine/handlers/not_provided.go`, `..._test.go`
- Modify: `internal/statemachine/handlers/medical_order.go` (al inicio del bucle de VALIDATE_OCR, antes de la cascada)

**Interfaces:**
- Produces: `func notProvidedService(cup services.CUPSEntry) (message string, ok bool)`.

- [ ] **Step 1: Pruebas**
  - `TestNotProvidedService`: `891804` + «MONITOREO DE PRESIÓN POSITIVA CONTINUA» → ok; + «titulación CPAP» → ok; + «MONITOREO POLISOMNOGRAFICO» → no (**Review Focus 4**); `891704` + «presión positiva» → no.
  - `TestValidateOCR_891804Only_ClosesWithoutAgent`: solo `891804` válido → mensaje fijo + `buildAutoCloseResult`, evento `servicio_no_prestado` con solo el código.
  - `TestValidateOCR_891804WithOthers_Continues`: `891804` + `883101` → aviso y sigue con `883101`.
  - `TestValidateOCR_891804WithSkipped_GoesToAgent`: `891804` + un código omitido → asesor como hoy (con el aviso).
- [ ] **Step 2:** FAIL. **Step 3:** implementar (nombre normalizado sin tildes; lista cerrada `notProvidedCups = map[string]...{"891804": ...}`). **Step 4:** verde. **Step 5:** commit `feat(eeg): 891804 se avisa como servicio no prestado`.

### Task 6: CHECK_SPECIAL_CUPS y guarda única antes de buscar y de grabar

**Files:**
- Modify: `internal/statemachine/handlers/medical_validation.go:823-865` (quitar `sleepStudyCups`/`isSleepStudy`), `internal/statemachine/handlers/escalation.go:1094` (usar `services.IsSpecialStudy` y rama de reprogramación), `internal/statemachine/handlers/slots.go:705` (entrada de SEARCH_SLOTS) y `:~2104` (antes de `CreateWithConsecutive`)
- Test: `medical_validation_test.go`, `slots_test.go`, `escalation_test.go`

**Interfaces:**
- Consumes: Task 2 (`SpecialStudyBookable`, `SpecialStudyBlocked`), CUPS del grupo con `currentGroupCups(sess, sess.GetContext("cups_code"))`.

- [ ] **Step 1: Pruebas**
  - `TestCheckSpecialCups_BookableEEG_Proceeds`: EEG con casilla → `StateAskContrasted`.
  - `TestCheckSpecialCups_SpecialNotBookable_Escalates`: `891402-1`, `891402PED`, `891704`, `891901-12` sin casilla → asesor, motivo `estudio_sueno`, texto de hoy.
  - `TestSearchSlots_RescheduleOfBlockedSpecial_Escalates` (**Review Focus 2**): sesión con `reschedule_appt_id` y `cups_code=891704` (médico en catálogo) → asesor `estudio_sueno` con texto «Para cambiar la cita de este estudio te comunicamos con un asesor.»; ninguna búsqueda de cupos.
  - `TestSearchSlots_FromWaitingListBlockedSpecial_Escalates`: igual con `from_waiting_list=1`.
  - `TestCreateAppointment_BlockedSpecial_NotSaved`: llega a CREATE_APPOINTMENT con `891704` → no llama a `CreateWithConsecutive`, va al asesor.
  - `TestEscalationSummary_RescheduleSpecial`: el resumen al asesor dice «Reprogramación de estudio especial» con código y cita.
- [ ] **Step 2:** FAIL. **Step 3:** implementar la guarda `blockedSpecialResult(ctx, sess, repo, reschedule bool) *sm.StateResult` usada por CHECK_SPECIAL_CUPS, SEARCH_SLOTS y CREATE_APPOINTMENT. **Step 4:** `go test -p 2 ./internal/statemachine/...` verde. **Step 5:** commit `feat(eeg): una guarda para especiales en la validación, la búsqueda y la grabación`.

### Task 7: Grabar EEG como SIESA

**Files:**
- Modify: `internal/repository/siesa/appointment_repo.go:566-576`, `CLAUDE.md` (fila `primera_vez_control` de la tabla de tipos)
- Test: `internal/repository/siesa/appointment_repo_test.go` (función pura)

**Interfaces:**
- Produces: `func primeraVezControlFor(subjectType int) int` (7, 9, 11, 14 → 1; resto → 2).

- [ ] **Step 1:** `TestPrimeraVezControlFor` con 7, 9, 11, 14 → 1 y 1, 8, 13, 15, 2 → 2. **Step 2:** FAIL. **Step 3:** extraer la función, añadir 14 y corregir el comentario: el valor 1 en el asunto 14 copia lo que graba SIESA para EEG (>90 %, `docs/sueno-eeg/`); el significado de 1/2 sigue sin confirmar. En CLAUDE.md: «procedimiento: siempre 2, salvo EEG (asunto 14) = 1». **Step 4:** verde. **Step 5:** commit `feat(eeg): el EEG se graba con primera_vez_control 1, como SIESA`.

### Task 8: Paso 0 — `GET /api/internal/siesa/estudios-sueno`

**Files:**
- Modify: `internal/repository/interfaces.go` (interfaz de analítica, junto a `OpportunityHistogram`), `internal/repository/siesa/analytics_repo.go`, `internal/domain/` (tipo nuevo), `internal/api/internal_handler.go`, `cmd/server/main.go:~759`
- Test: `internal/api/internal_handler_test.go`, integración SIESA si hay `SIESA_DSN`

**Interfaces:**
- Produces: `SleepStudyCounts(ctx context.Context, botCedula, from, to string) ([]domain.SleepStudyCount, error)`; `domain.SleepStudyCount{Cups string; Weekday int; Hour int; TipoServicio int; PrimeraVezControl int; Cantidad int; ByBot bool; Citas int}`.

- [ ] **Step 1:** pruebas del handler: rango por defecto 30 días, `to` exclusivo, >92 días → 400, respuesta sin campos de paciente; consulta filtrada a `cod_medi IN (24, 25)` y citas no canceladas por fecha de cita.
- [ ] **Step 2:** FAIL. **Step 3:** implementar con el mismo patrón que `HandleSiesaOportunidad` (cancelación del cliente, logs). **Step 4:** verde. **Step 5:** commit `feat(eeg): lectura de control de las citas de sueño y EEG`.

### Task 9: La casilla en el dashboard

Repositorio `C:/laragon/www/CHATBOT/neuro-dashboard`, worktree nuevo `.claude/worktrees/catalogo-agenda-bot`, rama `feat/catalogo-agenda-bot` desde su rama por defecto en origin (verificar cuál con `git remote show origin`). `web/` es salida de compilación sin seguimiento: no se añade.

**Files:**
- Modify: `internal/catalog/repository.go` (struct `Cup` y `CupInput` con `AgendaBot bool \`json:"agenda_bot"\``; SELECT de `List`/`All`, INSERT de `Create` y UPDATE de `Update`), `frontend/src/pages/catalog/useCatalog.ts`, `frontend/src/pages/Catalog.tsx` (columna y casilla del editor con la nota de la spec §B)
- Test: `internal/catalog/repository_test.go` o el de handlers existente

- [ ] **Step 1:** prueba: crear con `agenda_bot=true` y leerlo; crear sin el campo → false. **Step 2:** FAIL. **Step 3:** implementar; nota del editor: «Solo para estudios especiales (sueño, EEG, video). Para que el bot agende hacen falta además Activo, médico y asunto en la fila del código de adulto.» **Step 4:** `go test ./...` y `npm run build` en `frontend/` verdes. **Step 5:** commit `feat(catalogo): casilla «El bot agenda este estudio»`. Se despliega DESPUÉS del bot (la columna la crea la migración 057).
