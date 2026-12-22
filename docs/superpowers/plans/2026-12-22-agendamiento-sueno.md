# Polisomnografía y CPAP (fase 3) — plan de implementación

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** El bot agenda `891704` y `891703` en la noche, sin pasar de 8 camas ni de 2 CPAP, y maneja su lista de espera.

**Architecture:** Se apoya en la fase 2: `special_studies.go` decide qué es agendable, `SlotService` filtra por capacidad, CREATE_APPOINTMENT repite la comprobación con candado. La fase 3 añade una segunda fuente de ocupación (camas) y una función única de lugares libres por noche.

**Tech Stack:** Go 1.26, MySQL 8.4 (sin migraciones), SQL Server (SIESA).

**Spec:** `docs/superpowers/specs/2026-12-22-agendamiento-sueno-design.md`. **Requiere** la rama de la fase 2 terminada (`feat/agendamiento-video`, Tasks 4-11): sus nombres mandan sobre los de aquí si difieren.

## Global Constraints

- Identificadores en inglés; comentarios y textos en español. TDD: ver fallar cada prueba, salvo las «Regresión». `go test -p 2`. Nunca `--no-verify` ni `LEFTHOOK=0`.
- No tocar `applyFisiatriaRules` ni los topes MRC. EEG y video no cambian, salvo «una opción por día» en video.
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

**Files:** Modify `internal/services/special_studies.go` (`CatalogCode`, `SpecialStudyBookable`), `internal/statemachine/handlers/medical_order.go` (código base, cantidad > 1, guarda de nombre), `internal/statemachine/handlers/not_provided.go` (compartir las palabras), `slots.go` (grabar la base; cobertura), `procedure_grouper.go` (1 espacio), `internal/statemachine/escalation_reasons.go` y `agent_labels.go` (rótulos que dicen «EEG»); Tests junto a cada uno

**Interfaces — Produces:** `func IsSleepStudy(code string) bool`; `func IsCPAP(code string) bool` (base `891703`); `func SleepNameConflict(code, readName string) bool`.

- [ ] **Step 1: Pruebas**
  - `TestSleepNameConflict`: (`891704`, «POLISOMNOGRAFIA») no; (`891704`, «POLISOMNOGRAMA EN TITULACIÓN CPAP») sí; (`891704`, «ESTUDIO CON PRESIÓN POSITIVA») sí; (`891703`, «TITULACION DE DISPOSITIVO») no; (`891703`, «POLISOMNOGRAFIA») sí; nombre vacío no; `891402` no.
  - VALIDATE_OCR con conflicto → asesor, `cups_posible_mala_lectura`, y la nota dice los dos estudios. Sin conflicto → sigue.
  - `TestSpecialStudyBookable_Sleep`: solo el código cuya casilla está marcada; `891704-1` y `891704PED` siguen a la base; inactiva no.
  - Cantidad 2 → asesor; la nota nombra el estudio, no «EEG». Sedación → asesor (Regresión).
  - Grabar una reprogramación de `891704-1` guarda `891704`. El grupo sale con 1 espacio aunque la fila diga más.
  - Contrato sin tarifa para un estudio de sueño → asesor; para una RM, la oferta de particular de siempre (Regresión).
- [ ] **Step 2:** FAIL. **Step 3:** implementar. La casilla ya no puede mandar solo a cero cupos: con ella marcada, CHECK_SPECIAL_CUPS deja pasar. Hasta la Task 3, la búsqueda sin fuente de camas da cero cupos. **Step 4:** PASS. **Step 5:** commit `feat(sueño): polisomnografía y CPAP con casilla propia`.

### Task 2: Lugares libres por noche

**Files:** Create `internal/services/sleep_capacity.go` y su prueba; Modify `internal/domain/video.go`, `internal/repository/siesa/schedule_repo.go`; Test `sleep_bookings_integration_test.go` (tag `integration`)

**Interfaces — Produces:**
- `domain.SleepBooking{AppointmentID string; Date time.Time; CPAP bool}`
- `func (r *ScheduleRepo) FindSleepBookings(ctx context.Context, from, to time.Time) ([]domain.SleepBooking, error)` — médico 25, `ISNULL(estado,'') <> 'C'`, `LEFT JOIN citas_procedimientos`; una fila por cita, CPAP si alguna de sus filas es `891703%`.
- `const SleepBeds = 8`, `const SleepCPAP = 2`; `func SleepPlacesFree(sleep []domain.SleepBooking, videos []domain.VideoBooking, night time.Time, cpap bool, excludeApptID string) int` (nunca negativo).

- [ ] **Step 1: Prueba** `TestSleepPlacesFree`: vacía → 8 y CPAP 2; 6 con 2 CPAP → 2 y CPAP 0; 7 y un video de 48 h de ayer → 0; video de 24 h de esa mañana resta 1, el de ayer no; 12 h no resta; 9 citas → 0; 7 con 0 CPAP → CPAP 1; excluir la propia suma 1.
- [ ] **Step 2:** FAIL. **Step 3:** implementar; `go vet -tags integration ./internal/repository/siesa/`. **Step 4:** PASS. **Step 5:** commit `feat(sueño): contar camas y CPAP por noche`.

### Task 3: Buscar noches

**Files:** Modify `internal/services/slot_service.go`, `slots.go` (exclusiones de «Ver más» y «Ninguno me sirve»), `internal/notifications/waiting_list_check.go` (excluidos de una entrada); Tests junto a cada uno

**Interfaces — Consumes:** Task 2. **Produces:** `SetSleepBookingSource(SleepBookingSource)`; `func (s *SlotService) DayPlacesFree(ctx context.Context, code string, day time.Time, excludeApptID string) (int, error)`, que sirve a video y sueño y reemplaza a `VideoDayFull`; `func OnePerDay(code string) bool` (video y sueño).

- [ ] **Step 1: Pruebas:** 18:15, 19:10 y 21:00 sí, 17:55 y 22:00 no; hoy no; festivo no; noche llena no; noche con camas y sin CPAP: `891704` sí, `891703` no; dos agendas la misma noche → **una** opción, la primera hora libre; «Ver más» no repite noche; una entrada con una hora excluida de una noche no recibe esa noche a otra hora; sin fuente → cero cupos; `Espacios` 3 → 1; el video también da una opción por día.
- [ ] **Step 2:** FAIL. **Step 3:** implementar. `[18,22)` en `cupTimeRestriction`; la reducción a una por día va al final, después de todos los filtros, y las claves excluidas de estos estudios se comparan por fecha. La capacidad de la lista de espera **no** se calcula sobre esa lista reducida. **Step 4:** PASS; EEG igual. **Step 5:** commit `feat(sueño): una opción por noche con cama libre`.

### Task 4: Grabar

**Files:** Modify `slots.go` (la función de grabar con candado de la fase 2), `internal/repository/siesa/appointment_repo.go` (`primeraVezControlFor`), `cmd/server/main.go`; Tests junto a cada uno

- [ ] **Step 1: Pruebas:** noche llena → `slot_taken`, sin crear; sin CPAP → igual para `891703`, y `891704` sí se crea; error de lectura → asesor; dos sesiones y una cama → una cita; fecha de hoy → `slot_taken`; reprogramar en una noche llena propia → se crea; `primeraVezControlFor(13)` = 1 y `(15)` = 2.
- [ ] **Step 2:** FAIL. **Step 3:** implementar con el mismo candado; conectar la fuente en `main.go`. **Step 4:** PASS. **Step 5:** commit `feat(sueño): grabar sin pasar de ocho camas ni dos CPAP`.

### Task 5: Lista de espera

**Files:** Modify `internal/notifications/waiting_list_check.go`, `internal/scheduler/tasks.go` (`:175-186`, `:1262`, `:1287`), `internal/api/internal_handler.go` (la misma corrida a mano), `slots.go` (`:1433`, `:1458`, `:1627`), `appointment_repo.go` (`HasFutureForCup`), repositorio local de `waiting_list` (`ExpireOld` y la limpieza de las 02:00); Tests junto a cada uno

**Interfaces — Produces:** `func WaitingListDays(code string) int` → 90 en sueño, 30 en el resto.

- [ ] **Step 1: Pruebas**
  - Solo `891703` marcado, catálogo en los dos órdenes, se libera una cama → avisa al de CPAP. Solo `891704` → al de polisomnografía.
  - Una cama libre y en espera, en este orden, CPAP, poli, CPAP → un aviso, al primero. Dos camas y un CPAP libre → al primero (CPAP) y a la poli; el segundo CPAP no. En los dos caminos.
  - Tres noches con una cama cada una → tres avisos (la capacidad suma noches aunque la lista muestre una opción por noche).
  - Sábado: la tarea diaria corre solo los códigos de sueño; entre semana, todos.
  - Una espera de sueño de 45 días sigue viva y una de RM no; a los 91 días vence. El texto dice «90 días» y el de una RM «30 días».
  - `HasFutureForCup(…, "891704")` ve una cita `891704-1`.
- [ ] **Step 2:** FAIL. **Step 3:** implementar. **Step 4:** PASS. **Step 5:** commit `feat(sueño): lista de espera por camas, siete días y noventa de vigencia`.

### Task 6: Cierre

- [ ] `CLAUDE.md`: estudios especiales (las tres fases, casillas, capacidades). `docs/sueno-eeg/`: fases 2 y 3 hechas.
- [ ] `go build ./... && go test -p 2 -count=1 ./internal/... ./cmd/...`; `golangci-lint run --new-from-rev=<fin de la fase 2>`.
- [ ] Commit. Sin push.
