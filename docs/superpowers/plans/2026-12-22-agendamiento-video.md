# Agendamiento de videotelemetría (fase 2) — plan de implementación

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Medir si las órdenes de video traen la duración y, si lo justifica, que el bot agende los de 4, 6 y 12 h sin pasar de 6 equipos.

**Architecture:** `internal/services/special_studies.go` sigue siendo el único sitio que sabe qué es un especial; gana la duración del video. El código `891901-N` lleva las horas de punta a punta y la fila base del catálogo manda. La capacidad es una función pura por día alimentada por una lectura de SIESA que se inyecta en `SlotService` y se repite con candado antes de grabar.

**Tech Stack:** Go 1.26, MySQL 8.4 (`neuro_bot`, sin migraciones), SQL Server (SIESA).

**Spec:** `docs/superpowers/specs/2026-12-22-agendamiento-video-design.md`

## Global Constraints

- Identificadores en inglés; comentarios y textos al paciente en español. TDD: cada prueba se ve fallar antes. `go test -p 2`. Nunca `--no-verify` ni `LEFTHOOK=0`.
- No tocar `applyFisiatriaRules`, los topes MRC ni la conducta del EEG: sus pruebas quedan verdes sin editarlas.
- Duraciones válidas: 4, 6, 12, 24, 48, 72. Agendables: 4, 6, 12. Franja de video `[5, 7)`. Equipos: 6. Médico 24.
- `891901-1` y `891901PED` = sin duración. Sin duración clara → asesor, nunca se supone.
- Un video es agendable solo con la fila base `891901` activa y `agenda_bot = 1`. Sin fuente de capacidad, sin festivos o con error: cero cupos.
- Eventos sin PII. Repo público: sin teléfonos, nombres ni secretos.
- Sin push, merge ni despliegue sin OK del dueño. **La entrega 2 no empieza sin su OK después de ver la medición.**

## Review Focus

1. Segunda foto de la misma orden (`891901-12` ya resuelto + `891901` cantidad 12): una sola línea, no asesor. → Task 4.
2. Video de 24 h del lunes con 5 más el martes: el martes está lleno aunque «termine» a las 5:30. → Task 6.
3. Cupo de EEG liberado con `891901` en el catálogo del médico 24: el EEG en espera se avisa igual. → Task 10.
4. Reprogramar un video de un día lleno a otra hora del mismo día: se puede, porque se descuenta a sí mismo. → Tasks 7 y 8.
5. Variante `891901-12` ausente en SIESA: el paciente llega a un asesor, no a «intenta más tarde». → Task 9.

---

# Entrega 1 — Medir

### Task 1: Leer la duración

**Files:** Modify `internal/services/special_studies.go`; Test `internal/services/special_studies_test.go`

**Interfaces — Produces:**
- `func IsVideo(code string) bool`
- `func VideoHours(c CUPSEntry) (hours int, source string)`; `source` ∈ `codigo|cantidad|nombre|observaciones|conflicto|ninguna`. `hours = 0` con `conflicto` o `ninguna`.

- [ ] **Step 1: Prueba** `TestVideoHours`, tabla con `Code, Quantity, Name, Observations → hours, source`:

```go
{"891901-12", 1, "VIDEOTELEMETRIA", "", 12, "codigo"},
{"891901", 12, "VIDEOTELEMETRIA", "", 12, "cantidad"},
{"891901", 1, "VIDEOTELEMETRIA DE 6 HORAS", "", 6, "nombre"},
{"891901", 1, "MONITOREO EEG 24H", "", 24, "nombre"},
{"891901", 1, "VIDEOTELEMETRIA", "POR 12 HRS", 12, "observaciones"},
{"891901", 12, "VIDEOTELEMETRIA 12 HORAS", "", 12, "cantidad"},
{"891901", 12, "VIDEOTELEMETRIA 6 HORAS", "", 0, "conflicto"},
{"891901", 12, "VIDEOTELEMETRIA", "AYUNO 8 HORAS", 0, "conflicto"},
{"891901", 1, "VIDEOTELEMETRIA", "", 0, "ninguna"},
{"891901-1", 1, "VIDEOTELEMETRIA", "", 0, "ninguna"},
{"891901PED", 1, "VIDEOTELEMETRIA", "", 0, "ninguna"},
{"891901-8", 1, "VIDEOTELEMETRIA", "", 0, "conflicto"},
{"891901", 2, "VIDEOTELEMETRIA", "", 0, "conflicto"},
```

- [ ] **Step 2:** `go test ./internal/services/ -run TestVideoHours` → FAIL (undefined).
- [ ] **Step 3:** Implementar. Cada fuente aporta los números que encuentre (sufijo distinto de 1; cantidad > 1; `\b(\d{1,2})\s*(H|HR|HRS|HORA|HORAS)\b` en mayúsculas). Ninguno → `ninguna`; todos iguales y en la lista válida → ese, con la primera fuente en el orden de la tabla; lo demás → `conflicto`.
- [ ] **Step 4:** PASS. **Step 5:** commit `feat(video): leer la duración de la videotelemetría`.

### Task 2: Que el OCR conserve las horas

**Files:** Modify `internal/services/ocr_service.go:265` y el bloque de cantidad (`:286-289`); Test `internal/services/ocr_service_test.go`

- [ ] **Step 1: Prueba** `TestOCRPrompt_VideoHoursGoToQuantity`: el prompt de visión y el de texto contienen «891901» junto a «horas» y «quantity».
- [ ] **Step 2:** FAIL. **Step 3:** añadir a la regla del sufijo: «Excepción 891901 (videotelemetría): el número tras el guion, o "N HORAS" en la fila, es la DURACIÓN; ponlo en quantity. No uses horas de ayuno ni de sueño».
- [ ] **Step 4:** PASS y `go test ./internal/services/ -run OCR` verde. **Step 5:** commit `feat(video): el OCR pasa las horas del 891901 a la cantidad`.

### Task 3: Evento y nota al asesor

**Files:** Modify `internal/statemachine/handlers/medical_order.go` (en el bucle de `valid`, junto a la línea 1043, antes de `findActiveProcedure`), `internal/observability/tracer.go` (paso `video_hours_read`; claves `hours`, `source` en `allowedAttrKeys`), `internal/statemachine/handlers/special_study_guard.go`; Tests `special_studies_guard_test.go`, `tracer_test.go`

**Interfaces — Consumes:** `services.VideoHours`. **Produces:** clave de sesión `video_read_note`, borrada donde se borra `ocr_cups_corrections` (al leer una orden nueva).

- [ ] **Step 1: Pruebas**
  - `TestValidateOCR_VideoHoursEvent`: `891901` cantidad 12 → evento `agendar/video_hours_read` con `hours=12`, `source=cantidad`; sin horas → `source=ninguna`; un `891402` no emite nada.
  - `TestValidateOCR_VideoStillGoesToAdvisor`: con `agenda_bot=1` en `891901` y 12 horas, CHECK_SPECIAL_CUPS escala con `estudio_sueno`.
  - `TestVideoAdvisorNote`: la nota contiene «cantidad 12» y el nombre leído; con una orden nueva sin video, la nota ya no está.
  - `TestAllowedAttrKeys_VideoHours`: `hours` y `source` sobreviven al filtro.
- [ ] **Step 2:** FAIL. **Step 3:** implementar. Texto de la nota: «Video leído en la orden: «<nombre, ≤60>», cantidad <n>, horas <N | no claras>».
- [ ] **Step 4:** suite completa `go build ./... && go test -p 2 ./internal/... ./cmd/...` verde. **Step 5:** commit `feat(video): medir de dónde sale la duración y decírselo al asesor`.

**Fin de la entrega 1.** Tras una semana en producción: `flow-events?flow=agendar` por días, contando sesiones distintas de `video_hours_read` por `source` y `hours`. Informe al dueño: qué parte habría podido agendar el bot. **Parar aquí hasta su OK.**

---

# Entrega 2 — Agendar

### Task 4: Código con horas y fila base

**Files:** Modify `special_studies.go`, `medical_order.go` (validación y conteo de especiales, `:1186-1215`), `procedure_grouper.go:278-306`, `slot_service.go:120-121`, `photo_context.go:59-75`; Tests junto a cada uno

**Interfaces — Produces:**
- `func CatalogCode(code string) string` — base para EEG y video, igual para el resto. Sustituye los usos de `eegBaseCode`/`eegBaseCodes` en la búsqueda.
- `func VideoCode(hours int) string` → `"891901-12"`; `func NormalizeVideoEntries(cups []CUPSEntry) []CUPSEntry` — con duración: código con horas y cantidad 1; iguales → una; las demás líneas intactas y en orden.

- [ ] **Step 1: Pruebas**
  - `TestNormalizeVideoEntries`: {`891901-12`×1, `891901`×12} → una línea `891901-12`×1; repetir la función da lo mismo; {12 h, 6 h} → dos líneas; {12 h, sin horas} → dos líneas; un EEG y una RM no cambian.
  - `TestValidateOCR_TwoVideoDurations` → asesor, `estudios_especiales_varios`.
  - `TestValidateOCR_SecondPhotoSameVideo` → sigue con una línea, sin asesor.
  - `TestGroup_VideoIgnoresOwnRow`: con fila `891901-12` activa y `RequiredSpaces` 12, el grupo sale con 1 espacio.
- [ ] **Step 2:** FAIL. **Step 3:** implementar; `NormalizeVideoEntries` corre al empezar VALIDATE_OCR y se reescribe `ocr_cups_json`. **Step 4:** PASS. **Step 5:** commit `feat(video): un video viaja como 891901-N y manda la fila base`.

### Task 5: Cuándo es agendable, nombre y entradas del asesor

**Files:** Modify `special_studies.go:52-64`, `special_study_guard.go:78-85`, `agent_cups.go`, `medical_order.go` (nombre mostrado; filtro de la búsqueda manual antes de `:1630` y de la lista); Tests junto a cada uno

**Interfaces — Produces:** `func BookableVideoHours() []int` → `[4 6 12]`; `func AgentVideoHoursProblem(cups []CUPSEntry) string`.

- [ ] **Step 1: Pruebas**
  - `TestSpecialStudyBookable_Video`: base activa y marcada: `-4/-6/-12` sí; `-24/-48/-72`, `891901`, `-1`, `-8` no; base sin marcar o inactiva: ninguno, aunque exista `891901-12` marcada.
  - `TestGuard_SedatedVideoGoesToAdvisor`.
  - `TestValidateOCR_VideoNameShowsHours`: el nombre termina en «(12 horas)»; validar dos veces no lo repite.
  - `TestAgentVideoHoursProblem`: `891901` → mensaje que pide `891901-12`; `891901-12` y `891901:12` → vacío.
  - `TestManualSearch_HidesVideoDurations`.
- [ ] **Step 2:** FAIL. **Step 3:** implementar; `AgentVideoHoursProblem` se llama donde ya se llama `AgentCupsQuantityProblem`. **Step 4:** PASS. **Step 5:** commit `feat(video): agendable con 4, 6 o 12 horas y la casilla marcada`.

### Task 6: Capacidad por día

**Files:** Create `internal/services/video_capacity.go` y su prueba; Modify `internal/domain/analytics.go`, `internal/repository/siesa/schedule_repo.go`; Test `internal/repository/siesa/video_bookings_integration_test.go` (tag `integration`)

**Interfaces — Produces:**
- `domain.VideoBooking{AppointmentID string; Date time.Time; Hours int}`
- `func (r *ScheduleRepo) FindVideoBookings(ctx context.Context, from, to time.Time) ([]domain.VideoBooking, error)` — médico 24, `id_procedimiento LIKE '891901%'`, `ISNULL(estado,'') <> 'C'`; horas = sufijo válido, si no `Cantidad` válida, si no 24.
- `const VideoEquipment = 6`; `func VideosConnected(bookings []domain.VideoBooking, day time.Time, excludeApptID string) int`

- [ ] **Step 1: Pruebas** `TestVideosConnected`: 24 h el lunes cuenta lunes y martes, no miércoles; 72 h el lunes cuenta lunes a jueves; 12 h solo su día; excluir la propia cita resta uno; 6 el mismo día = 6.
- [ ] **Step 2:** FAIL. **Step 3:** implementar: cuenta si `Date <= day && day <= Date + Hours/24 días` (división entera). **Step 4:** PASS; integración contra la réplica de SIESA (**si no está restaurada, parar y avisar**).
- [ ] **Step 5:** commit `feat(video): contar equipos ocupados por día`.

### Task 7: Buscar cupos de video

**Files:** Modify `slot_service.go`, `cmd/server/main.go:338`, `slots.go:762-905`, `reschedule_context.go:30`; Tests `slot_service_test.go`, `reschedule_context_test.go`

**Interfaces — Consumes:** Task 6. **Produces:**
- `type VideoBookingSource interface { FindVideoBookings(ctx context.Context, from, to time.Time) ([]domain.VideoBooking, error) }`; `func (s *SlotService) SetVideoBookingSource(VideoBookingSource)`
- `SlotQuery.ExcludeApptID string`
- `func (s *SlotService) VideoDayFull(ctx context.Context, day time.Time, excludeApptID string) (bool, error)` — sin caché, para grabar.

- [ ] **Step 1: Pruebas:** franja (5:30 sí; 7:00, 8:00 y 17:00 no); hoy no y mañana sí; día con 6 no aparece y con 5 sí; con `ExcludeApptID` de uno de los 6 aparece; sin fuente o con error → cero cupos y ningún error al paciente; `Espacios = 3` en la consulta → se busca con 1; festivo no; diez búsquedas seguidas = una lectura; una búsqueda de EEG no lee videos; reprogramar un video de 2 cupos deja `espacios = 1`.
- [ ] **Step 2:** FAIL. **Step 3:** implementar; `[5,7)` en `cupTimeRestriction`; caché de 1 min; `slots.go` pasa `ExcludeApptID = reschedule_appt_id`. **Step 4:** PASS y pruebas de EEG sin cambios. **Step 5:** commit `feat(video): cupos de madrugada con equipos libres`.

### Task 8: Segunda comprobación al grabar

**Files:** Modify `slots.go` (CREATE_APPOINTMENT, alrededor de `:2125`); Test `slots_test.go`

**Interfaces — Consumes:** `SlotService.VideoDayFull`. **Produces:** `videoBookingMu sync.Mutex` del paquete `handlers`, tomado solo para video desde la comprobación hasta que `CreateWithConsecutive` termina.

- [ ] **Step 1: Pruebas:** día lleno al grabar → `BOOKING_FAILED` con `slot_taken` y sin llamar a `Create`; error de la lectura → igual; dos sesiones a la vez con un equipo libre → una sola cita; reprogramar dentro de un día lleno → se crea; un EEG no toma el candado; `espacios` de sesión 2 → se crea con 1.
- [ ] **Step 2:** FAIL. **Step 3:** implementar. **Step 4:** PASS. **Step 5:** commit `feat(video): no pasar de seis equipos al grabar`.

### Task 9: Grabar `891901-N` o ir al asesor

**Files:** Modify `internal/domain/appointment.go` (junto a `ErrSlotTaken`), `internal/repository/siesa/appointment_repo.go` (`insertProcedureTx`), `slots.go` (manejo del error); Tests `appointment_repo_test.go`, `slots_test.go`, integración

**Interfaces — Produces:** `var ErrVideoVariantMissing = errors.New("variante de video no registrada en SIESA")`

- [ ] **Step 1: Pruebas:** variante presente → `891901-12`, `Cantidad` 1; ausente → `ErrVideoVariantMissing` y nada grabado; fallo de la consulta → error, no «ausente»; `891509` cantidad 8 sin variante sigue como hoy; en CREATE_APPOINTMENT ese error → `ESCALATE_TO_AGENT` con `estudio_sueno`.
- [ ] **Step 2:** FAIL. **Step 3:** implementar; solo para `891901` el error de la consulta se propaga. **Step 4:** PASS + integración: cita real en la réplica con asunto 14, servicio 16, `primera_vez_control` 1 y un cupo; borrarla al final. **Step 5:** commit `feat(video): grabar la variante con horas o pasar al asesor`.

### Task 10: Lista de espera

**Files:** Modify `internal/notifications/waiting_list_check.go`, `slots.go:340`, `appointment_repo.go:1337`; Tests junto a cada uno

**Interfaces — Consumes:** `BookableVideoHours`, `VideoCode`, `SlotService` con capacidad. **Produces:** `func (s *SlotService) VideoFreeUnits(ctx context.Context, slots []AvailableSlot) (int, error)` — suma por día de `min(cupos, equipos libres)`.

- [ ] **Step 1: Pruebas**
  - Catálogo del médico 24 con `891402` y `891901`, en los dos órdenes: se libera un cupo de EEG → avisa al EEG; uno de video → avisa a la espera `891901-12`.
  - Un equipo libre, seis cupos y seis en espera → un aviso. El cupo de video no gasta la capacidad del EEG ni al revés.
  - Espera `891901-12` y nueva `891901-6` del mismo paciente → queda una.
  - `HasFutureForCup(…, "891901-12")` es cierto con un `891901-6` futuro; para `890274` sigue exacto.
- [ ] **Step 2:** FAIL. **Step 3:** implementar: elegibles y representantes separados por familia; `notifyWaitingEntries` corre una vez por familia con su capacidad. **Step 4:** PASS. **Step 5:** commit `fix(espera): EEG y video avisan cada uno con su capacidad`.

### Task 11: Tope MRC, preparación y textos

**Files:** Modify `appointment_service.go:192-213`, `slots.go:820,885`, `scheduler/tasks.go:738`, `notifications/confirmation.go:189,221`, `slots.go:2306`, `appointments.go:969,1056`; Tests junto a cada uno

**Interfaces — Consumes:** `CatalogCode`, `VideoHours`. **Produces:** `func ArrivalText(cupsCode string) string` en `internal/services`: el texto de hoy para todo, y el de video.

- [ ] **Step 1: Pruebas:** `MRCGroupDemands` con `891901-12`×1 → 12, y `891509`×8 → 8; la preparación y la dirección de una cita `891901-12` salen de la fila base en los cuatro sitios; el texto de video no dice «30 minutos antes» y el de una RM sí.
- [ ] **Step 2:** FAIL. **Step 3:** implementar. Texto provisional: «Preséntate a las 5:30 a. m. con tu documento y orden médica. El estudio dura <N> horas.» **El definitivo lo da el área (pregunta 3).** **Step 4:** PASS. **Step 5:** commit `feat(video): tope MRC, preparación y hora de llegada`.

### Task 12: Cierre

- [ ] `CLAUDE.md`: sección de estudios especiales con lo que hace el video. `docs/sueno-eeg/`: marcar la fase 2.
- [ ] `go build ./... && go test -p 2 -count=1 ./internal/... ./cmd/...` e integración contra la réplica; `golangci-lint run --new-from-rev=origin/main`.
- [ ] Recorrido en local: foto con 12 h → cupos → cita → cancelar → aviso a la espera; orden sin horas → asesor; casilla apagada a mitad → asesor.
- [ ] Revisión independiente de toda la rama; commit final. Sin push.

**Antes de encender en producción:** lista «Encendido y vuelta atrás» de la spec y las tres preguntas abiertas respondidas.
