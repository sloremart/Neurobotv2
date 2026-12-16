# Agendamiento de EEG por el bot (fase 1 de sueño/EEG): diseño

**Fecha:** 2026-12-16 · **Rama:** `feat/agendamiento-eeg` (desde `origin/main` 67891af) · **Estado:** para aprobar.
**Base:** `docs/sueno-eeg/ESPEC-AGENDAMIENTO-SUENO-EEG.md` (análisis del historial de SIESA) y
`docs/sueno-eeg/PLAN-AGENDAMIENTO-SUENO-EEG.md` (verificación en producción, plan y §5 con las respuestas del área).
**Refutado contra el código** el 16-dic (revisión independiente; las rutas `archivo:línea` de abajo salen de ahí).

## Por qué

- El bot escala a un asesor TODOS los estudios del sueño y EEG (`sleepStudyCups`, motivo `estudio_sueno`): unas 520
  conversaciones al mes (nov–dic 2026). El EEG tiene la regla más simple, la agenda menos llena (52–64 %) y espera
  corta: es la primera fase.
- El `891401` (EEG convencional, que sí se hace) no está activo en el catálogo: si va solo escala como «no
  reconocimos los procedimientos» (`cups_none`); si va con otro CUPS se omite (el paciente solo ve «N procedimiento(s)
  omitidos», sin saber cuál ni ir al asesor). Fue el código descartado más frecuente en 3 semanas (40 veces).
- Ningún camino de reprogramación pasa por CHECK_SPECIAL_CUPS. Con un especial que tenga médico en `cups_medico`
  ofrecería cualquier cupo del médico 24, incluidos los de video (5:30) y el de 17:00.

## Objetivos

1. El cliente decide desde el dashboard, CUPS por CUPS, cuándo el bot agenda un estudio especial. Desplegar no cambia
   nada: hasta que el cliente encienda la casilla, el bot hace lo de hoy (asesor).
2. Con la casilla encendida, el bot agenda EEG (`891402`, `891401`) como lo graba SIESA, siempre con el código de
   adulto, solo en la franja de EEG y nunca en festivo.
3. Un especial nunca se pierde en silencio: si el bot no lo agenda, va al asesor con el mensaje de estudios especiales.
4. Ninguna reprogramación ni aviso de lista de espera ofrece un especial fuera de lo que permite su casilla y su franja.
5. El `891804` (monitoreo de presión positiva, que Neuro no realiza) se le dice al paciente sin escalar.

## No objetivos

- Videotelemetría (`891901-*`) y sueño (`891704`, `891703`): fases 2 y 3, con sus reglas de capacidad (§5 del plan).
- Cambiar el tope MRC del grupo EEG (ver «Riesgos»).
- Llenar el catálogo: lo hace el cliente desde el dashboard después del despliegue (decisión del dueño 2026-12-16).

## Anti-objetivos

- Que el despliegue, o crear una fila nueva en el dashboard, encienda el agendamiento de un especial sin que el cliente
  marque la casilla.
- Ofrecer a un EEG un cupo de las 5:30 (video) o el de las 17:00 del médico 24.
- Ofrecer un especial en festivo.
- Un aviso general de «no lo realizamos»: solo la lista cerrada aprobada (hoy, `891804`).

## Decisiones del dueño

- 2026-12-16: el catálogo (médico, asunto, preparación, activación) lo llena el cliente desde el dashboard tras el
  despliegue; el interruptor vive en ese catálogo, por CUPS.
- 2026-12-16: casilla nueva «El bot agenda este estudio», apagada para los especiales (no se usa `activo`: el `891402`
  ya está activo en producción).
- 2026-12-16: aprobado el resto del enfoque (franja, festivos, grabar como SIESA, asesor para cantidad >1 y para varios
  especiales, `891804` sin escalar con guarda de nombre).
- Área (plan §5 y segunda tanda): `891401` sí se hace; pediátricos no se usan (código de adulto, sin preguntar edad);
  varios especiales en una orden → asesor; el cupo de las 17:00 no lo toca el bot; `891804` no se hace; la agenda se
  abre según la disponibilidad del médico; video = un solo cupo con la duración en el código, y una duración que no
  existe en SIESA no se agenda.
- 2026-11-28 (vigente con una excepción aprobada hoy): ningún caso de «orden sin CUPS agendable» se cierra sin asesor;
  la excepción es la lista cerrada de servicios no prestados (hoy solo `891804`).

## Enfoques considerados

1. **Casilla nueva por CUPS (elegido).** Columna en `cups_procedimientos`, editable en el dashboard. Desplegar no
   cambia nada; el cliente enciende cuando el catálogo está listo. Cuesta un cambio pequeño en el dashboard.
2. **Usar `activo` + médico asignado.** Sin tocar el dashboard, pero el `891402` ya está activo: si ya tiene médico, el
   bot agendaría EEG el día del despliegue; y desactivarlo hoy lo descarta en silencio.
3. **Bandera de entorno por grupo** (`SLEEP_EEG_BOOKING`, del plan original). Descartada por el dueño.

## Diseño

### A. Un solo sitio para «especial» y «código base»
- Función única de código base: quita el sufijo numérico (`-1`, `-12`) **y** las letras pegadas (`891402PED` existe en
  SIESA). Lista única de especiales por código base: `891402`, `891401` (EEG), `891704`, `891703` (sueño), `891901`
  (video). La usan validación, agrupación, CHECK_SPECIAL_CUPS, reprogramación, lista de espera, franja, casilla,
  resumen del asesor (`escalation.go:1094`) y MRC. Hoy CHECK_SPECIAL_CUPS compara el código exacto: un `891402-1`
  activo no se escala.
- Todo EEG se trata y se graba con su código base (los pediátricos no se usan). Si existe una fila `-1` activa, el bot
  la ignora para la casilla, el asunto y los médicos: manda la fila base (llamada mía).

### B. La casilla (bot + dashboard)
- Migración `057`: columna `agenda_bot TINYINT(1) NOT NULL DEFAULT 0` en `cups_procedimientos`. Solo se lee para los
  especiales; para el resto no cambia nada, así que el 0 por defecto es inocuo y un especial creado después desde el
  dashboard nace apagado. Sin UPDATE de datos (no hace falta). `057` es el siguiente libre (`main` llega a 056;
  `feat/metricas-voz` usa 055 y tendrá que renumerarse).
- `domain.Procedure` y el repo local la leen; `FindByCode` no tiene caché, así que encenderla en caliente funciona.
- Dashboard (`neuro-dashboard/internal/catalog`): la casilla en el listado y en el editor, con la nota «solo aplica a
  estudios especiales (sueño, EEG, video); para que el bot agende hacen falta además Activo, médico y asunto en la fila
  del código de adulto». Sus INSERT/UPDATE listan columnas explícitas: añadir la nueva.
- El bot agenda un EEG solo si su fila base tiene `activo = 1` y `agenda_bot = 1`. En esta fase la casilla solo tiene
  efecto en EEG; video y sueño siguen al asesor aunque la marquen.
- **Apagar la casilla = el bot deja de agendar ese estudio por cualquier camino** (vuelta atrás sin desplegar; llamada
  mía): flujo normal y reprogramación → asesor; lista de espera → sin cupos para ese especial (la entrada sigue
  esperando).

### C. Validación de la orden (VALIDATE_OCR)
- Un especial **nunca se descarta en silencio**: si no está activo o no está en el catálogo se conserva marcado como
  especial, y **sobrevive a la agrupación en su propio grupo** (hoy `GroupByServiceFromDB` descarta lo inactivo o
  desconocido, `procedure_grouper.go:273-276`; con EEG + otro CUPS el EEG desaparece antes de CHECK_SPECIAL_CUPS).
  Ese grupo llega a CHECK_SPECIAL_CUPS, que lo manda al asesor con el texto de estudios especiales.
- Reglas nuevas, junto al tope de 100 (no en CONFIRM_OCR_RESULT, que no recorren la búsqueda manual ni la
  preselección): más de un especial en la orden → asesor (`estudios_especiales_varios`); EEG con cantidad > 1 → asesor
  (`eeg_cantidad`; llamada mía: no se adivina si son dos estudios o un error de lectura). No tocan
  `applyFisiatriaRules`.
- Los motivos nuevos no suman al tope de 3 escalaciones (los dispara el bot): se registran en
  `escalationReasonFromPatient`/`EscalationReasons()`, en `alwaysHumanReasons` del asistente IA, en `agent_labels.go`
  y en el dashboard.
- `/bot cups`, el campo de CUPS de Néctar, la búsqueda manual y el asistente IA vuelven a VALIDATE_OCR: heredan esto.

### D. Reprogramación y lista de espera
- Las cuatro entradas a reprogramar (Mis citas `appointments.go:461`, los dos «Reprogramar» del aviso `:619` y `:768`,
  y `notifications/self_reschedule.go`) pasan por una guarda común a la entrada de SEARCH_SLOTS: si la cita es de un
  especial y no es EEG con su casilla encendida → asesor, motivo `estudio_sueno`, con texto y resumen propios de
  reprogramación (los de hoy solo sirven desde CHECK_SPECIAL_CUPS).
- La misma guarda corta la preselección de la lista de espera y la aceptación de su aviso, para que digan «un asesor
  te ayuda» en vez de «no hay horarios».
- Red final en CREATE_APPOINTMENT (`slots.go:2104`, el único punto que graba): un especial no permitido no se graba y
  va al asesor.

### E. Búsqueda de cupos (`SlotService`)
- Casilla apagada → cero cupos para ese especial (así la lista de espera no avisa y sus entradas siguen esperando sin
  romper `excluded_slots` ni `pending_agent`).
- `cupTimeRestriction` por código base: EEG → [8, 17). Compara el minuto de inicio (`slot_service.go:263`): excluye las
  5:30 y las 17:00, y también de 6:00 a 7:59. **El paso 0 confirma** que no hay EEG antes de las 8 en la historia; si
  los hay, se ajusta la ventana. Aplica a todos los caminos (flujo, lista de espera, reprogramación).
- Festivos: `IsHoliday(time.Time) bool` de `cfg.Hours()`, leído en cada búsqueda con un setter (no cambia la firma de
  `NewSlotService`, que tocaría 42 pruebas). Para los especiales se descartan los cupos en festivo. Si no hay lista de
  festivos cargada (sin puente, clave global de Néctar, Néctar nunca respondió) y se busca un especial encendido: no
  se ofrece ningún cupo de especial y queda un Warn (una vez por hora) — mejor asesor que una cita en festivo (llamada
  mía). El paso 0 comprueba que Néctar publica festivos al menos 90 días adelante.

### F. Grabar la cita como SIESA
- Flujo B, 1 cupo, `Cantidad = 1`, código base (`insertProcedureTx` ya graba base y 1, `appointment_repo.go:879-887`),
  `id_sede` de la agenda (2), servicio desde `servicios` de SIESA como cualquier procedimiento (debe dar 15; el paso 0
  lo comprueba). Sin respaldo fijo.
- `primera_vez_control = 1` para el asunto 14 (`appointment_repo.go:573-576`, único INSERT; nada del bot ni del
  dashboard lee la columna). Contradice el comentario del código («1 = control») y CLAUDE.md («procedimiento siempre
  2»): el paso 0 lo confirma con lo que graba SIESA y se corrigen los dos.

### G. `891804`
- Lista cerrada `notProvidedCups`, cortada en VALIDATE_OCR **antes de la segunda lectura**: código base `891804` **y**
  nombre leído con «PRESION POSITIVA», CPAP o BPAP (sin tildes). «MONITOREO» solo no basta: también describe la
  polisomnografía (`891704`, a un dígito) y la videotelemetría. Se quita de la orden y el paciente lee «El monitoreo de
  presión positiva durante el sueño no lo realizamos en Neuro». Si quedan otros CUPS, sigue con ellos; si no queda
  nada **y** no hay otros códigos omitidos, en duda o sin leer, cierra con `buildAutoCloseResult` (`post_action.go:35`)
  sin escalar; si los hay, asesor como hoy. Sin el nombre que lo confirme, camino de hoy. Evento
  `servicio_no_prestado` (solo el código).

### H. Paso 0: lectura de control (mismo despliegue, solo lectura, sin PII)
- `GET /api/internal/siesa/estudios-sueno?from&to` (máx. 92 días): conteos de citas de los médicos 24/25 por CUPS ×
  día de la semana × hora × `tipo_servicio` × `primera_vez_control` × `Cantidad` × creador (bot / no bot).
- Sirve para confirmar el servicio 15, `primera_vez_control`, que no hay EEG antes de las 8, explicar las 6 citas de
  EEG con el usuario del bot de diciembre y vigilar lo que agende el bot al encender. No condiciona el despliegue: la
  casilla está apagada; el cliente no la enciende hasta revisar el paso 0.

## Riesgos

| Riesgo | Mitigación |
|---|---|
| El cliente enciende EEG sin médico ni asunto | Búsqueda estricta = 0 cupos → lista de espera; el dashboard ya avisa CUPS activos sin médico |
| `891402` ↔ `891401` a un dígito | Se agendan igual (mismo médico, asunto, servicio, franja): la confusión no cambia la cita |
| Tope MRC del grupo EEG inflado: incluye `891901` y suma el sufijo (un video `-12` cuenta 12) | Fuera de alcance; anotado para la fase de video. Pacientes MRC podrían bloquearse antes de tiempo |
| Recordatorios buscan la preparación por el código guardado | El bot graba el código base; las citas de asesores con `-1` no reciben preparación (como hoy) |

## Lo que queda al constructor

- Nombres de la columna, motivos, evento y funciones; textos exactos de los mensajes nuevos.
- Pruebas: cada rama de A–G con TDD; integración del INSERT contra la SIESA local si está disponible.

## Respuestas del área (16-dic, segunda tanda)

- `891401` (EEG convencional) sí se hace.
- La agenda se abre según la disponibilidad del médico: sin regla de fechas en el bot.
- Los códigos pediátricos no se usan: se agenda con el código de adulto, sin preguntar la edad.
- Videotelemetría (fase 2): las horas van en el código alterno (`-12`, `-24`… según la orden) y ocupa **un solo cupo**
  sea cual sea la duración. Una duración que no existe en SIESA (p. ej. `891901-8`) no se agenda: va al asesor.
- La preparación de cada estudio: el área la pidió en un documento; el cliente la pone en el catálogo antes de encender.
