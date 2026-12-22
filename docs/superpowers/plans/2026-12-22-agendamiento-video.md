# Agendamiento de videotelemetría (fase 2) — plan de implementación

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Medir si las órdenes de video traen la duración y, si lo justifica, que el bot agende los de 4, 6 y 12 h sin pasar de 6 equipos.

**Architecture:** `internal/services/special_studies.go` sigue siendo el único sitio que sabe qué es un especial; gana la duración del video. El código `891901-N` lleva las horas de punta a punta y la fila base del catálogo manda. La capacidad es una función pura por día alimentada por una lectura de SIESA que se inyecta en `SlotService` y se repite con candado antes de grabar.

**Tech Stack:** Go 1.26, MySQL 8.4 (`neuro_bot`, sin migraciones), SQL Server (SIESA).

**Spec:** `docs/superpowers/specs/2026-12-22-agendamiento-video-design.md`. Refutado contra el código el 22-dic (3 críticos y 14 importantes, incorporados).

## Global Constraints

- Identificadores en inglés; comentarios y textos al paciente en español. TDD: cada prueba se ve fallar antes, salvo las marcadas «Regresión», que ya pasan y deben seguir pasando. `go test -p 2`. Nunca `--no-verify` ni `LEFTHOOK=0`.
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
5. «Ayuno 6 horas» en la orden: no es un video de 6 horas. → Task 1.
6. Variante `891901-12` ausente en SIESA: el paciente llega a un asesor, no a «intenta más tarde». → Task 9.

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
{"891901-12", 12, "VIDEOTELEMETRIA", "", 12, "codigo"},
{"891901", 12, "VIDEOTELEMETRIA", "", 12, "cantidad"},
{"891901", 1, "VIDEOTELEMETRIA DE 6 HORAS", "", 6, "nombre"},
{"891901", 1, "Monitoreo EEG 24h", "", 24, "nombre"},
{"891901", 1, "VIDEOTELEMETRIA 12 (DOCE) HORAS", "", 12, "nombre"},
{"891901", 1, "VIDEOTELEMETRIA", "POR 12 HRS", 12, "observaciones"},
{"891901", 12, "VIDEOTELEMETRIA 12 HORAS", "", 12, "cantidad"},
{"891901", 12, "VIDEOTELEMETRIA", "AYUNO 8 HORAS", 12, "cantidad"},
{"891901", 1, "VIDEOTELEMETRIA", "AYUNO 6 HORAS", 0, "ninguna"},
{"891901", 1, "VIDEOTELEMETRIA", "DORMIR MAXIMO 4 HORAS", 0, "ninguna"},
{"891901", 1, "VIDEOTELEMETRIA", "MEDICAMENTO CADA 12 HORAS", 0, "ninguna"},
{"891901", 1, "VIDEOTELEMETRIA 12 HORAS", "AYUNO 6 HORAS", 12, "nombre"},
{"891901", 1, "VIDEOTELEMETRIA DE 12 A 24 HORAS", "", 0, "conflicto"},
{"891901", 1, "VIDEOTELEMETRIA 6-12 HORAS", "", 0, "conflicto"},
{"891901", 12, "VIDEOTELEMETRIA 6 HORAS", "", 0, "conflicto"},
{"891901", 1, "VIDEOTELEMETRIA DOCE HORAS", "", 0, "ninguna"},
{"891901", 1, "VIDEOTELEMETRIA", "", 0, "ninguna"},
{"891901-1", 1, "VIDEOTELEMETRIA", "", 0, "ninguna"},
{"891901PED", 1, "VIDEOTELEMETRIA", "", 0, "ninguna"},
{"891901-8", 1, "VIDEOTELEMETRIA", "", 0, "conflicto"},
{"891901", 2, "VIDEOTELEMETRIA", "", 0, "conflicto"},
```

- [ ] **Step 2:** `go test ./internal/services/ -run TestVideoHours` → FAIL (undefined).
- [ ] **Step 3:** Implementar, sobre el texto en mayúsculas y sin tildes. Horas: `\d{1,2}` con un paréntesis opcional en medio y `H|HS|HR|HRS|HORA|HORAS`. Se ignora el número si en las tres palabras anteriores hay `AYUNO, SUENO, DORMIR, PRIVACION, TRASNOCHO, VIGILIA, CADA, ANTES, PREVIO, PREVIAS` o si le sigue `ANTES|DE AYUNO|DE SUENO`. Un rango `N A|-|/|O M` aporta los dos números. Sin números → `ninguna`; todos iguales y en la lista válida → ese, con la primera fuente en el orden código, cantidad, nombre, observaciones; lo demás → `conflicto`.
- [ ] **Step 4:** PASS. **Step 5:** commit `feat(video): leer la duración de la videotelemetría`.

### Task 2: Que el OCR conserve las horas

**Files:** Modify `internal/services/ocr_service.go` (prompt, regla del sufijo `:265`); Test `internal/services/ocr_improvements_test.go` (junto a `TestSystemPrompt_…`)

- [ ] **Step 1: Prueba** `TestSystemPrompt_VideoHoursGoToObservations`: el prompt trae la excepción de `891901` con «observations» y «12 HORAS», y conserva intacta la regla de `891509-16`.
- [ ] **Step 2:** FAIL. **Step 3:** añadir: «Excepción 891901 (videotelemetría): el número tras el guion es la DURACIÓN en horas, no una cantidad. Escríbela en observations como "12 HORAS" y deja quantity como lo diga la orden (1 si no lo dice)».
- [ ] **Step 4:** `go test ./internal/services/` completo verde. **Step 5:** commit `feat(video): el OCR conserva las horas del 891901`.

### Task 3: Evento de medición

**Files:** Modify `internal/statemachine/handlers/medical_order.go` (bucle de `valid`, tras `services.IsEEG`, antes de `findActiveProcedure`), `internal/observability/tracer.go` (paso `video_hours_read`; clave `hours`); Tests `special_studies_guard_test.go`, `internal/observability/tracer_test.go`

- [ ] **Step 1: Pruebas**
  - `TestValidateOCR_VideoHoursEvent`: `891901` cantidad 12 → motivo `video_cantidad`, `hours=12`; sin horas → `video_ninguna`; sin código, asignado por nombre → también emite; `891402` → nada; `891901:12` de un asesor (nombre vacío) → nada.
  - `TestAllowedAttrKeys_Hours`.
  - Regresión (ya pasa): con `agenda_bot=1` en `891901` y 12 horas, CHECK_SPECIAL_CUPS escala; «¿Es correcto?» no cambia.
- [ ] **Step 2:** FAIL. **Step 3:** implementar. No añadir `source` a los atributos: cambiaría otros eventos. **Step 4:** `go build ./... && go test -p 2 ./internal/... ./cmd/...` verde. **Step 5:** commit `feat(video): medir de dónde sale la duración`.

**Fin de la entrega 1.** Tras una semana: `flow-events?flow=agendar&reason=video_…` día por día y motivo por motivo (el endpoint corta en 1.000), quedándose con el primer evento de cada sesión. Informe al dueño: cuántas traen horas, de dónde y cuáles; y que las órdenes sin código que quedan en duda no se cuentan. **Parar aquí hasta su OK.**

---

# Entrega 2 — Agendar

### Task 4: Código con horas y fila base

**Files:** Modify `special_studies.go`, `medical_order.go` (tras la asignación por nombre, `cups = withCode`, `:1028`; validación `:1043-1141`; conteo de especiales `:1186-1215`), `procedure_grouper.go:278-306`, `slot_service.go:120-121`; Tests junto a cada uno

**Interfaces — Produces:**
- `func CatalogCode(code string) string` — base para EEG y video, igual para el resto. Reemplaza a `eegBaseCode`/`eegBaseCodes`.
- `func VideoCode(hours int) string` → `"891901-12"`; `func NormalizeVideoEntries(cups []CUPSEntry) []CUPSEntry` — con duración: código con horas y cantidad 1; iguales → una; lo demás intacto y en orden.

- [ ] **Step 1: Pruebas**
  - `TestNormalizeVideoEntries`: {`891901-12`×1, `891901`×12} → una; aplicarla dos veces da lo mismo; {12 h, 6 h} → dos; {12 h, sin horas} → dos; un EEG y una RM no cambian.
  - `TestValidateOCR_VideoKeepsHours`: con la base activa y sin fila `-12`, `ocr_cups_json` sale con `891901-12`×1. Igual para una línea sin código asignada por nombre.
  - `TestValidateOCR_TwoVideoDurations` → asesor, `estudios_especiales_varios`. `TestValidateOCR_SecondPhotoSameVideo` → una línea, sin asesor.
  - `TestGroup_VideoIgnoresOwnRow`: con fila `891901-12` activa y `RequiredSpaces` 12, sale 1 espacio.
- [ ] **Step 2:** FAIL. **Step 3:** normalizar justo después de la asignación por nombre. En la validación, buscar con `CatalogCode` y **conservar** `891901-N` (hoy `cup.Code = code` lo baja a la base). El conteo de especiales usa, solo para video, el código completo. **Step 4:** PASS. **Step 5:** commit `feat(video): un video viaja como 891901-N y manda la fila base`.

### Task 5: Cuándo es agendable, nombre y entradas del asesor

**Files:** Modify `special_studies.go:52-64`, `slot_service.go` (tras `:135`), `special_study_guard.go:78-85`, `agent_cups.go`, `medical_order.go` (nombre mostrado; búsqueda manual, justo tras `SearchByName`), `procedure_grouper.go:290`; Tests junto a cada uno

**Interfaces — Produces:** `func BookableVideoHours() []int` → `[4 6 12]`; `func AgentVideoHoursProblem(cups []CUPSEntry) string`.

- [ ] **Step 1: Pruebas**
  - `TestSpecialStudyBookable_Video`: base activa y marcada: `-4/-6/-12` sí; `-24/-48/-72`, `891901`, `-1`, `-8` no; base sin marcar o inactiva: ninguno, aunque exista `891901-12` marcada.
  - `TestSlots_VideoWithoutCapacitySource`: casilla marcada y sin fuente de capacidad → 0 cupos. **Es lo que hace seguros los commits hasta la Task 8.**
  - `TestVideoNameShowsHours`: «… (12 horas)» en «¿Es correcto?» y tras agrupar; validar dos veces no lo repite.
  - `TestAgentVideoHoursProblem`, solo con la casilla encendida: `891901` → pide `891901-12`; `891901-24` → «coordínala tú: el bot solo agenda 4, 6 y 12 h»; `891901-12` y `891901:12` → vacío. Apagada → siempre vacío.
  - `TestManualSearch_HidesVideoDurations`: si solo había filas con duración, sale el texto de «no encontramos», no una lista vacía.
  - Apagar la casilla con la sesión en SHOW_SLOTS → asesor al grabar.
  - Regresión: video con sedación → asesor.
- [ ] **Step 2:** FAIL. **Step 3:** implementar. `TestCheckSpecialCups_SpecialNotBookable_Escalates` incluye `891901-12` con casilla: sacarlo de esa tabla y poner `891901-24`; es el cambio buscado. **Step 4:** PASS. **Step 5:** commit `feat(video): agendable con 4, 6 o 12 horas y la casilla marcada`.

### Task 6: Capacidad por día

**Files:** Create `internal/services/video_capacity.go` y su prueba, `internal/domain/video.go`; Modify `internal/repository/siesa/schedule_repo.go`; Test `internal/repository/siesa/video_bookings_integration_test.go` (tag `integration`)

**Interfaces — Produces:**
- `domain.VideoBooking{AppointmentID string; Date time.Time; Hours int}`
- `func (r *ScheduleRepo) FindVideoBookings(ctx context.Context, from, to time.Time) ([]domain.VideoBooking, error)` — fechas civiles, las dos incluidas; médico 24, `id_procedimiento LIKE '891901%'`, `ISNULL(estado,'') <> 'C'`; **una fila por cita** (la mayor duración); horas = sufijo válido, si no `Cantidad` válida, si no 24.
- `const VideoEquipment = 6`; `const videoLookbackDays = 3`; `func VideosConnected(bookings []domain.VideoBooking, day time.Time, excludeApptID string) int`

- [ ] **Step 1: Pruebas** `TestVideosConnected`: 24 h el lunes cuenta lunes y martes, no miércoles; 72 h el lunes cuenta lunes a jueves; 12 h solo su día; excluir la propia resta uno; la hora de `day` no cambia el resultado.
- [ ] **Step 2:** FAIL. **Step 3:** cuenta si `Date <= day && day <= Date + Hours/24 días` (división entera). **Step 4:** PASS; integración contra la réplica de SIESA (**si no está restaurada, parar y avisar**). **Step 5:** commit `feat(video): contar equipos ocupados por día`.

### Task 7: Buscar cupos de video

**Files:** Modify `internal/services/slot_service.go`, `internal/statemachine/handlers/slots.go:762-905`; Test `slot_service_test.go`

**Interfaces — Consumes:** Task 6. **Produces:**
- `type VideoBookingSource interface { FindVideoBookings(ctx context.Context, from, to time.Time) ([]domain.VideoBooking, error) }`; `func (s *SlotService) SetVideoBookingSource(VideoBookingSource)`
- `SlotQuery.ExcludeApptID string`
- `func (s *SlotService) VideoDayFull(ctx context.Context, day time.Time, excludeApptID string) (bool, error)`

- [ ] **Step 1: Pruebas:** 5:30 sí; 7:00, 8:00 y 17:00 no; hoy no, mañana sí; festivo no; día con 6 no y con 5 sí; con `ExcludeApptID` de uno de los 6, sí; error de la fuente → cero cupos sin error al paciente; `Espacios = 3` → se busca con 1; la búsqueda pide `[hoy−3, hoy+90]` y `VideoDayFull` `[día−3, día]` (la prueba mira los argumentos); una búsqueda de EEG no lee videos.
- [ ] **Step 2:** FAIL. **Step 3:** implementar sin caché; `[5,7)` en `cupTimeRestriction`; `slots.go` pasa `ExcludeApptID = reschedule_appt_id` en las dos búsquedas. **No conectar la fuente en `main.go` todavía.** **Step 4:** PASS y pruebas de EEG sin cambios. **Step 5:** commit `feat(video): cupos de madrugada con equipos libres`.

### Task 8: Segunda comprobación al grabar, y conectar

**Files:** Modify `slots.go` (`createAppointmentHandler`, `:1788` y `:2125`), quien lo registra y sus 8 llamadas en pruebas, `cmd/server/main.go:338`; Test `slots_test.go`

**Interfaces — Consumes:** `VideoDayFull`. **Produces:** `createAppointmentHandler` recibe un `videoCapacity interface{ VideoDayFull(…) }`; `bookVideo(ctx, …)`, función propia que toma el candado, comprueba, crea y suelta con `defer`.

- [ ] **Step 1: Pruebas:** día lleno → `BOOKING_FAILED` con `slot_taken`, sin llamar a `Create`; error de lectura o capacidad nil → asesor, sin crear; dos sesiones con un equipo libre → una sola cita; esperar el candado más que el plazo del turno → `slot_taken`, no se cuelga; reprogramar dentro de un día lleno → se crea; `espacios` de sesión 2 → se crea con 1. Regresión: un EEG no toma el candado.
- [ ] **Step 2:** FAIL. **Step 3:** candado = canal de capacidad 1 con `select` sobre `ctx.Done()`. En `main.go`, guardar el `*siesa.ScheduleRepo` concreto y pasarlo a `SetVideoBookingSource` (`repos.Schedule` es la interfaz y no tiene el método): que falle al compilar, no en silencio. **Step 4:** PASS. **Step 5:** commit `feat(video): no pasar de seis equipos al grabar`.

### Task 9: Grabar `891901-N` o ir al asesor

**Files:** Modify `internal/domain/appointment.go` (junto a `ErrSlotTaken`), `internal/repository/siesa/appointment_repo.go` (`insertProcedureTx`), `slots.go` (manejo del error); Tests `appointment_repo_test.go` (función pura), `slots_test.go`, integración

**Interfaces — Produces:** `var ErrVideoNotStorable = errors.New("video sin variante en SIESA")`; `func videoStorage(code string, variantExists bool, lookupErr error) (string, int, error)`

- [ ] **Step 1: Pruebas:** `videoStorage`: existe → `891901-12`, 1; no existe → `ErrVideoNotStorable`; falló la consulta → también, con la causa envuelta. En CREATE_APPOINTMENT ese error → `ESCALATE_TO_AGENT` con `estudio_sueno`. Regresión: `891509`×8 sin variante, como hoy.
- [ ] **Step 2:** FAIL. **Step 3:** implementar. **Step 4:** PASS + integración: cita en la réplica con asunto 14, servicio 16, `primera_vez_control` 1 y un cupo; borrarla al final. **Step 5:** commit `feat(video): grabar la variante con horas o pasar al asesor`.

### Task 10: Lista de espera

**Files:** Modify `internal/notifications/waiting_list_check.go`, `internal/notifications/manager.go:178` (`SlotSearcher`) y su mock, `internal/scheduler/tasks.go:1286`, `internal/api/internal_handler.go:2563`, `slots.go:340`, `appointment_repo.go:1337`; Tests junto a cada uno

**Interfaces — Consumes:** `BookableVideoHours`, `VideoCode`. **Produces:** `func (s *SlotService) VideoFreeUnits(ctx context.Context, slots []AvailableSlot) (int, error)` — suma por día de `min(cupos, equipos libres)`; `func WaitingRuns(codes []string) [][]string` — los códigos de video juntos en una corrida, cada uno de los demás solo, como hoy.

- [ ] **Step 1: Pruebas**
  - Cupo liberado, catálogo con `891402` y `891901` en los dos órdenes: uno de EEG avisa al EEG; uno de video avisa a `891901-12`; una familia con capacidad 0 no corta a la otra.
  - Un equipo libre, seis cupos y seis en espera (de 6 y 12 h) → **un** aviso, al más antiguo, **en los dos caminos**: cupo liberado y tarea diaria.
  - Error de configuración de Néctar en la primera familia → no corre la segunda. `slot_released` sale una vez con la suma.
  - Imágenes: varios CUPS de un médico siguen en una sola corrida FIFO.
  - Dedupe: vieja `-12` y nueva `-12` → duplicada; vieja `-12` y nueva `-6` → queda la `-6`.
  - `HasFutureForCup(…, "891901-12")` es cierto con un `891901-6` futuro; `890274` sigue exacto.
- [ ] **Step 2:** FAIL. **Step 3:** tres familias: EEG, video y el resto junto. Representante de video `891901-4`; sus elegibles, las tres duraciones. **Step 4:** PASS. **Step 5:** commit `fix(espera): EEG y video avisan cada uno con su capacidad`.

### Task 11: Tope MRC, preparación y textos

**Files:** Modify `appointment_service.go:192-213`, `slots.go:820,885,2306`, `scheduler/tasks.go:738`, `notifications/confirmation.go:189,221`, `appointments.go:969,1056`; Tests junto a cada uno

**Interfaces — Consumes:** `CatalogCode`, `VideoHours`. **Produces:** `func VideoArrivalText(cupsCode string) string` en `internal/services`: vacío si no es video; cada sitio conserva su texto de hoy cuando viene vacío.

- [ ] **Step 1: Pruebas:** `MRCGroupDemands` con `891901-12`×1 → 12 (regresión: `891509`×8 → 8); preparación y dirección de una cita `891901-12` salen de la fila base en los sitios citados; en los cuatro textos, un video no dice «30 minutos antes» y una RM sí, con su frase actual letra por letra; confirmación de un video y una consulta el mismo día → las dos frases.
- [ ] **Step 2:** FAIL. **Step 3:** implementar. Texto provisional: «Para la videotelemetría, preséntate a las 5:30 a. m. con tu documento y orden médica. El estudio dura <N> horas.» **El definitivo lo da el área (pregunta 3).** **Step 4:** PASS. **Step 5:** commit `feat(video): tope MRC, preparación y hora de llegada`.

### Task 12: Cierre

- [ ] `CLAUDE.md`: sección de estudios especiales con lo que hace el video. `docs/sueno-eeg/`: marcar la fase 2.
- [ ] `go build ./... && go test -p 2 -count=1 ./internal/... ./cmd/...` e integración contra la réplica; `golangci-lint run --new-from-rev=origin/main`.
- [ ] Recorrido en local: foto con 12 h → cupos → cita → cancelar → aviso a la espera; orden sin horas → asesor; casilla apagada a mitad → asesor.
- [ ] Revisión independiente de toda la rama; commit final. Sin push.

**Antes de encender en producción:** lista «Encendido y vuelta atrás» de la spec y las tres preguntas abiertas respondidas.
