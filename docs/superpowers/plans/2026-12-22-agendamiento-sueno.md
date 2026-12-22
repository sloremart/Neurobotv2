# Polisomnografía y CPAP (fase 3) — plan de implementación

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** El bot agenda `891704` y `891703` en la noche, sin pasar de 8 camas ni de 2 CPAP, y maneja su lista de espera.

**Architecture:** Se apoya en la fase 2: `special_studies.go` decide qué es agendable, `SlotService` filtra por capacidad, CREATE_APPOINTMENT repite la comprobación con candado. La fase 3 añade una segunda fuente de ocupación (camas) y una función única de lugares libres por noche.

**Tech Stack:** Go 1.26, MySQL 8.4 (sin migraciones), SQL Server (SIESA).

**Spec:** `docs/superpowers/specs/2026-12-22-agendamiento-sueno-design.md`. **Requiere** la rama de la fase 2 terminada (`feat/agendamiento-video`, Tasks 4-11): sus nombres mandan sobre los de aquí si difieren.

## Global Constraints

- Identificadores en inglés; comentarios y textos en español. TDD: ver fallar cada prueba, salvo las «Regresión». `go test -p 2`. Nunca `--no-verify` ni `LEFTHOOK=0`.
- No tocar `applyFisiatriaRules` ni los topes MRC. EEG y video no cambian.
- Refutado el 22-dic contra el código: 2 críticos y 9 importantes, incorporados.
- Códigos `891704`, `891703`; médico 25; asunto 13; franja `[18, 22)`; 8 camas; 2 CPAP; espera de 90 días.
- Agendable solo con la fila base activa y su casilla. Sin fuente, sin festivos o con error: cero cupos.
- Sin SIESA local: las pruebas `integration` se escriben y compilan, no se corren.
- Sin push ni despliegue. Sin datos de pacientes.

## Review Focus

1. Solo `891703` marcado y se libera una cama: se avisa a quien espera CPAP. → Task 5.
2. Orden con código `891704` y nombre «…TITULACIÓN CPAP»: asesor, no polisomnografía. → Task 1.
3. 7 pacientes y un video de 48 h en curso: noche llena. → Task 2.
4. 6 pacientes, 2 de ellos CPAP: hay polisomnografía, no CPAP. → Task 2.
5. Lista vista el día anterior y confirmada pasada la medianoche: no se graba. → Task 4.

---

### Task 1: Código base, casilla y mala lectura entre los dos

**Files:** Modify `internal/services/special_studies.go` (`CatalogCode`, `SpecialStudyBookable`), `internal/services/slot_service.go` (sin fuente de camas, cero cupos), `internal/statemachine/handlers/medical_order.go` (código base, cantidad > 1, guarda de nombre), `internal/statemachine/handlers/not_provided.go` (compartir las palabras), `slots.go` (grabar la base con `Quantity` 1 y `espacios` 1, `:2010`, `:2033`, `:2129`; cobertura en `:798` y `:2049`), `procedure_grouper.go` (1 espacio), `internal/statemachine/escalation_reasons.go` y `agent_labels.go` (rótulos que dicen «EEG»); Tests junto a cada uno

**Interfaces — Produces:** `func IsSleepStudy(code string) bool`; `func IsCPAP(code string) bool` (base `891703`); `func SleepNameConflict(code, readName, observations string) bool`.

- [ ] **Step 1: Pruebas**
  - `TestSleepNameConflict`: (`891704`, «POLISOMNOGRAFIA») no; (`891704`, «POLISOMNOGRAMA EN TITULACIÓN CPAP») sí; (`891704`, «ESTUDIO CON PRESIÓN POSITIVA») sí; (`891703`, «TITULACION DE DISPOSITIVO») no; (`891703`, «POLISOMNOGRAFIA») sí; (`891704`, «POLISOMNOGRAFIA», observación «titulación CPAP») sí; (`891704`, «… BIPAP») sí; nombre vacío no. Regresión: `891402` no.
  - `TestSlots_SleepWithoutCapacitySource`: casilla marcada, festivos cargados y cupos libres de 18 a 22 h → 0 cupos. **Es lo que hace seguros los commits hasta la Task 4.**
  - VALIDATE_OCR con casilla y conflicto → asesor, `cups_posible_mala_lectura`, y la nota dice los dos estudios; también para lo asignado por nombre. Con la casilla apagada, una RM + sueño en conflicto → la RM sigue (como hoy). Revalidar con el nombre del catálogo, aunque no traiga las palabras → sigue.
  - `TestSpecialStudyBookable_Sleep`: solo el código cuya casilla está marcada; `891704-1` y `891704PED` siguen a la base; inactiva no.
  - Con casilla, cantidad 2 → asesor; la nota nombra el estudio, no «EEG». Sedación → asesor (Regresión).
  - Grabar una reprogramación de `891704-1` guarda `891704`. El grupo sale con 1 espacio aunque la fila diga más.
  - Contrato sin tarifa para un estudio de sueño → asesor (`EscalationReasonNoCoverage`), al buscar **y** al grabar, una prueba por punto; para una RM, la oferta de particular de siempre (Regresión).
- [ ] **Step 2:** FAIL. **Step 3:** implementar. La guarda de nombre va en `medical_order.go` después del `continue` del especial inactivo y antes de que el nombre pase a ser el del catálogo, fuera del `else if cup.OrderName == ""`. Pruebas viejas que fijan «sueño nunca es agendable» y hay que cambiar a propósito: `special_studies_test.go:54` y `:190`, `special_studies_guard_test.go:60` y `:110`, `slot_service_test.go:949` (revisar `:166` y `:217` de la segunda). **Step 4:** PASS. **Step 5:** commit `feat(sueño): polisomnografía y CPAP con casilla propia`.

### Task 2: Lugares libres por noche

**Files:** Create `internal/services/sleep_capacity.go` y su prueba; Modify `internal/domain/video.go` y `FindVideoBookings` en `internal/repository/siesa/schedule_repo.go` (hora de inicio); Test `sleep_bookings_integration_test.go` (tag `integration`)

**Interfaces — Produces:**
- `domain.VideoBooking.Start time.Time`: fecha y hora de inicio, del primer cupo de la cita y, si no hay, de `citas.hora` con su meridiano (misma regla que `sleepStudyCountsQuery`). Sin hora legible, 17:00 (cuenta como noche). `Date` y la cuenta de equipos no cambian.
- `domain.SleepBooking{AppointmentID string; Date time.Time; CPAP bool}`
- `func (r *ScheduleRepo) FindSleepBookings(ctx context.Context, from, to time.Time) ([]domain.SleepBooking, error)` — médico 25, `ISNULL(estado,'') <> 'C'`, `LEFT JOIN citas_procedimientos`; una fila por cita, CPAP si alguna de sus filas es `891703%`.
- `const SleepBeds = 8`, `const SleepCPAP = 2`; `func SleepPlacesFree(sleep []domain.SleepBooking, videos []domain.VideoBooking, night time.Time, cpap bool, excludeApptID string) int` (nunca negativo).

- [ ] **Step 1: Prueba** `TestSleepPlacesFree`: vacía → 8 y CPAP 2; 6 con 2 CPAP → 2 y CPAP 0; 7 y un video de 48 h de ayer a las 5:30 → 0; video de 24 h de esa mañana resta 1, el de ayer a las 5:30 no; **12 h a las 17:00 resta 1**, 12 h a las 5:30 no; 12 h a las 17:00 de ayer no; 24 h de ayer a las 17:00 no resta hoy; 72 h resta sus tres noches; sin hora legible resta; 9 citas → 0; 7 con 0 CPAP → CPAP 1; excluir la propia suma 1.
- [ ] **Step 2:** FAIL. **Step 3:** implementar: un video ocupa la noche D si `[inicio, inicio + horas)` se cruza con `[D 18:00, D+1 06:00)`; lectura desde D−3. `go vet -tags integration ./internal/repository/siesa/`. **Step 4:** PASS. **Step 5:** commit `feat(sueño): contar camas y CPAP por noche`.

### Task 3: Buscar noches

**Files:** Modify `internal/services/slot_service.go`, `internal/services/sleep_capacity.go`, `internal/notifications/waiting_list_check.go` (`:54`, `:161`: pedir todos los cupos); Tests junto a cada uno

**Interfaces — Consumes:** Task 2 y `VideoBookingSource`. **Produces:** `SetSleepBookingSource(SleepBookingSource)`; `func (s *SlotService) SleepNightFull(ctx context.Context, code string, night time.Time, excludeApptID string) (bool, error)` (también llena si la noche es hoy o ya pasó); `SlotQuery.AllSlots bool`: sin reducir a una por noche. `VideoDayFull` no se toca.

- [ ] **Step 1: Pruebas:** 18:15, 19:10 y 21:00 sí, 17:55 y 22:00 no; hoy no; festivo no; noche llena no; noche con camas y sin CPAP: `891704` sí, `891703` no; 7 noches de 6 cupos → 5 opciones en 5 noches distintas **y** «Ver más», cuya página trae las otras 2; `AllSlots` → todos; cupos de otro médico no; una entrada con una hora excluida de una noche no recibe esa noche a otra hora; sin fuente → cero cupos; `Espacios` 3 → 1. Regresión: la lista de video no cambia.
- [ ] **Step 2:** FAIL. **Step 3:** implementar. `[18,22)` en `cupTimeRestriction`; la reducción a una por noche va **dentro del bucle**, justo antes de añadir el cupo (el bucle corta al llegar a `MaxSlots`), y las claves excluidas de sueño se comparan por fecha. **Step 4:** PASS; EEG igual. **Step 5:** commit `feat(sueño): una opción por noche con cama libre`.

### Task 4: Grabar

**Files:** Modify `slots.go` (la función de grabar con candado de la fase 2), `internal/repository/siesa/appointment_repo.go` (`primeraVezControlFor`), `cmd/server/main.go`; Tests junto a cada uno

- [ ] **Step 1: Pruebas:** noche llena → `slot_taken`, sin crear; sin CPAP → igual para `891703`, y `891704` sí se crea; error de lectura → asesor; dos sesiones y una cama → una cita; fecha de hoy → `slot_taken`; `espacios` 3 y cantidad 2 en la sesión → se graba con 1 y 1; reprogramar en una noche llena propia → se crea; `primeraVezControlFor(13)` = 1 y `(15)` = 2.
- [ ] **Step 2:** FAIL. **Step 3:** implementar con el mismo candado; conectar la fuente en `main.go`. **Step 4:** PASS. **Step 5:** commit `feat(sueño): grabar sin pasar de ocho camas ni dos CPAP`.

### Task 5: Lista de espera

**Files:** Modify `internal/notifications/waiting_list_check.go`, `internal/notifications/manager.go` (`SlotSearcher`) y sus mocks, `internal/scheduler/tasks.go` (la corrida diaria; los 30 días de `:1093` y `:1258` pasan a 90), `internal/api/internal_handler.go` (la corrida a mano), `slots.go` (los dos `ExpiresAt`, `:1437` y `:1580`; textos `:1460` y `:1629`; guardar `CatalogCode`), `appointment_repo.go` (`HasFutureForCup`); Tests junto a cada uno

**Interfaces — Produces:** `func WaitingListDays(code string) int` → 90 en sueño, 30 en el resto; `func (s *SlotService) SleepFreeUnits(ctx context.Context) (beds, cpap int, err error)`: camas = Σ por noche de `min(cupos, camas libres)`; CPAP = Σ de `min(cupos, camas libres, CPAP libres)`; un código sin casilla aporta 0. `WaitingRuns` junta `891703` y `891704`; sueño sale de la familia «el resto».

- [ ] **Step 1: Pruebas**
  - Solo `891703` marcado, catálogo en los dos órdenes, se libera una cama → avisa al de CPAP. Solo `891704` → al de polisomnografía.
  - Una cama libre y en espera, en este orden, CPAP, poli, CPAP → un aviso, al primero. Dos camas y un CPAP libre → al primero (CPAP) y a la poli; el segundo CPAP no, y la fila sigue. En los dos caminos. Un envío en duda descuenta igual.
  - Tres noches con una cama cada una → tres avisos.
  - Una espera de sueño de 45 días sigue viva y una de RM no; a los 91 días vence. El texto dice «90 días» y el de una RM «30 días».
  - La espera de una cita `891704-1` se guarda como `891704`. `HasFutureForCup(…, "891704")` ve una cita `891704-1`.
- [ ] **Step 2:** FAIL. **Step 3:** implementar. Con CPAP agotado, `continue`, no `break`. Vigencia sin tocar SQL: el resto de las esperas ya vence por su `expires_at`. **Step 4:** PASS. **Step 5:** commit `feat(sueño): lista de espera por camas, con noventa días de vigencia`.

### Task 6: Cierre

- [ ] `CLAUDE.md`: estudios especiales (las tres fases, casillas, capacidades). `docs/sueno-eeg/`: fases 2 y 3 hechas.
- [ ] `go build ./... && go test -p 2 -count=1 ./internal/... ./cmd/...`; `golangci-lint run --new-from-rev=<fin de la fase 2>`.
- [ ] Commit. Sin push.
