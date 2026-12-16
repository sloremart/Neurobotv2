# Agendamiento de EEG por el bot (fase 1 de sueño/EEG): diseño

**Fecha:** 2026-12-16 · **Rama:** `feat/agendamiento-eeg` (desde `origin/main` 6a1a86a) · **Estado:** para aprobar.
**Base:** `docs/sueno-eeg/ESPEC-AGENDAMIENTO-SUENO-EEG.md` (análisis del historial de SIESA) y
`docs/sueno-eeg/PLAN-AGENDAMIENTO-SUENO-EEG.md` (verificación en producción, plan y §5 con las respuestas del área).

## Por qué

- El bot escala a un asesor TODOS los estudios del sueño y EEG (`sleepStudyCups`): unas 520 conversaciones al mes
  (nov–dic 2026). El EEG tiene la regla más simple, la agenda menos llena (52–64 %) y espera corta: es la primera fase.
- El `891401` (EEG convencional) no está activo en el catálogo: si va solo escala como «no reconocimos los
  procedimientos» (`cups_none`); si va con otro CUPS se omite sin decírselo al paciente. Fue el código descartado más
  frecuente en 3 semanas (40 veces).
- La reprogramación (`appointments.go` ~382-470) entra directo a SEARCH_SLOTS sin pasar por CHECK_SPECIAL_CUPS. En
  diciembre pasó 2 veces con citas `891401` de asesores (sin cupos: no se ofreció nada malo), pero con un código que
  tenga médico en `cups_medico` ofrecería cualquier cupo del médico 24, incluidos los de video (5:30) y el de 17:00.

## Objetivos

1. El cliente decide desde el dashboard, CUPS por CUPS, cuándo el bot empieza a agendar un estudio especial. Desplegar
   no cambia nada: hasta que el cliente encienda la casilla, el bot hace lo de hoy.
2. Con la casilla encendida, el bot agenda EEG (`891402`, `891401`; los pediátricos `-1` con el código de adulto) como
   lo graba SIESA, solo en la franja de EEG y nunca en festivo.
3. El EEG nunca se pierde en silencio: si el bot no lo agenda, va al asesor con el mensaje de estudios especiales.
4. La reprogramación de una cita de EEG nunca ofrece un cupo fuera de la franja de EEG.
5. El `891804` (monitoreo de presión positiva, que Neuro no realiza) se le dice al paciente sin escalar.

## No objetivos

- Videotelemetría (`891901-*`) y sueño (`891704`, `891703`): fases 2 y 3, con sus reglas de capacidad (§5 del plan).
- Topes de equipos/camas, reglas cruzadas video↔sueño, duración en el código.
- Cambiar el tope MRC del grupo EEG (ver «Riesgos»: el consumo puede estar inflado por los videos con sufijo).
- Llenar el catálogo: lo hace el cliente desde el dashboard después del despliegue (decisión del dueño 2026-12-16).

## Anti-objetivos

- Que el despliegue encienda el agendamiento de un estudio especial sin que el cliente lo haya activado.
- Ofrecer un cupo de las 5:30 (video) o el de las 17:00 del médico 24 a un EEG.
- Ofrecer un EEG en festivo.
- Un aviso general de «no lo realizamos»: solo la lista cerrada aprobada (hoy, `891804`).

## Decisiones del dueño

- 2026-12-16: el catálogo (médico, asunto, preparación, activación) lo llena el cliente desde el dashboard tras el
  despliegue. El interruptor vive en ese mismo catálogo, por CUPS.
- 2026-12-16: casilla nueva «El bot agenda este estudio», apagada por defecto, en el catálogo del bot y del dashboard
  (no se usa `activo`: el `891402` ya está activo en producción, comprobado por sus escalaciones `sleep_study`).
- 2026-12-16: aprobado el resto del diseño de la fase EEG (franja por hora, festivos, grabar como SIESA, asesor para
  cantidad >1 y para varios estudios especiales, `891804` sin escalar con guarda de nombre).
- Respuestas del área (plan §5): pediátricos con el código de adulto; sin festivos; varios estudios en la misma
  orden → asesor; el cupo de las 17:00 no lo toca el bot; `891804` no se hace; `891401` se agenda como los demás.
- 2026-11-28 (vigente con una excepción aprobada hoy): ningún caso de «orden sin CUPS agendable» se cierra sin asesor;
  la excepción es la lista cerrada de servicios no prestados, que hoy solo trae `891804`.

## Enfoques considerados

1. **Casilla nueva por CUPS (elegido).** Columna en `cups_procedimientos`, apagada por defecto, editable en el
   dashboard. Desplegar no cambia nada; el cliente enciende cuando el catálogo está listo. Cuesta un cambio pequeño
   en el dashboard.
2. **Usar `activo` + médico asignado.** Sin tocar el dashboard, pero el `891402` ya está activo en producción: si
   ya tiene médico, el bot agendaría EEG el día del despliegue; y desactivarlo hoy lo descarta en silencio.
3. **Bandera de entorno por grupo** (`SLEEP_EEG_BOOKING`, del plan original). Descartado por el dueño: el interruptor
   va en el catálogo, por CUPS, y lo maneja el cliente.

## Diseño

### A. La casilla (bot + dashboard)
- Migración nueva en el bot: columna `agenda_bot TINYINT(1) NOT NULL DEFAULT 1` en `cups_procedimientos` y, en la
  misma migración, `agenda_bot = 0` para los códigos especiales de sueño/EEG/video existentes (`891402`, `891401`,
  `891704`, `891703`, `891901` y los que empiecen por esos códigos con sufijo). Así los procedimientos normales siguen
  agendándose y los especiales quedan apagados. Idempotente. Número: el siguiente libre al fusionar (hoy `055` ya lo
  está en `main` el asistente con 055-056 (PR #58); esta rama toma `057`. `feat/metricas-voz`, sin fusionar, usa
  055 y tendrá que renumerarse).
- `domain.Procedure` y el repo local leen la columna (`COALESCE(agenda_bot, 1)`).
- **Qué fila manda (llamada mía):** la del **código base** (`891402`, no `891402-1`): los pediátricos no se usan
  (área, 16-dic) y la cita siempre se graba con el código base. Para que el bot agende un EEG hacen falta las dos
  cosas en la fila base: `activo = 1` y `agenda_bot = 1` (más médico y asunto). La nota del dashboard lo explica.
- **Apagar la casilla = el bot deja de agendar ese estudio por cualquier camino** (llamada mía; es la vuelta atrás
  sin desplegar): flujo normal (→ asesor), reprogramación (→ asesor, ver D) y lista de espera (sus avisos no ofrecen
  cupos de un especial apagado; la entrada sigue en espera).
- Dashboard (`neuro-dashboard/internal/catalog`): la casilla en el listado y en el editor (crear/editar), con una
  nota de que solo aplica a estudios especiales. Un CUPS nuevo creado desde el dashboard nace con 1 (la columna
  manda); para un especial, el cliente lo apaga o lo deja encendido a propósito.

### B. Estudios especiales: agendar o ir al asesor
- `sleepStudyCups` pasa a ser «estudios especiales»: la lista de códigos base (`891402`, `891401`, `891704`,
  `891703`, `891901`) se compara por **código base** (así `891402-1`, `891901-12` y `891401` caen en la regla).
- En CHECK_SPECIAL_CUPS: un especial va al asesor como hoy (mismo motivo `sleep_study`, mismo texto) SALVO que su
  fila del catálogo tenga `agenda_bot = 1` Y sea EEG (`891402`/`891401` base). En esta fase la casilla solo tiene
  efecto en EEG; para video y sueño se ignora (siguen al asesor) hasta sus fases.
- VALIDATE_OCR: un código especial **nunca se descarta en silencio**. Si no está activo o no está en el catálogo, se
  conserva para que CHECK_SPECIAL_CUPS lo mande al asesor con el mensaje de estudios especiales (no `cups_none`).
- El resumen del asesor (`escalation.go` ~1037) sigue reconociendo los especiales con la misma regla de código base.

### C. Reglas de la orden (antes de agrupar, en CONFIRM_OCR_RESULT)
- Más de un estudio especial en la orden (p. ej. `891402` + `891704`, o `891401` + `891402`) → asesor, motivo propio
  (`estudios_especiales_varios`), con nota de los códigos. Decisión del área: no se combinan.
- EEG con cantidad > 1 → asesor (`cantidad_fuera_de_rango` existente no aplica: es >100; motivo nuevo
  `eeg_cantidad`). Llamada mía: no se adivina si son dos estudios o un error de lectura.
- EEG junto a procedimientos normales: el EEG va en su propio grupo (cita aparte), como hoy cualquier otro asunto.

### D. Búsqueda de cupos (`SlotService`) y reprogramación
- Reprogramación (`appointments.go` ~382-470): una cita cuyo CUPS (base) es especial va al asesor con el motivo de
  estudios especiales, salvo que sea EEG con su casilla encendida. Así video y sueño no se reprograman por el bot
  aunque el cliente llene su médico antes de sus fases (llamada mía).
- `cupTimeRestriction`: `891402` y `891401` (código base) → ventana [8, 17): deja fuera la franja de video (5:30–6:00)
  y el cupo de las 17:00. Como vive en `SlotService`, aplica también a la reprogramación y a la lista de espera,
  aunque la casilla esté apagada (arregla el riesgo de la reprogramación).
- Festivos: `NewSlotService` recibe una función `isHoliday(date) bool`; para los especiales se descartan los cupos en
  festivo. Fuente: el calendario de Néctar (`cfg.Hours().IsHoliday`). Sin puente no hay calendario: no se filtra (como
  hoy) y la búsqueda de un especial deja un Warn (una vez por hora), no solo al arrancar, porque la casilla se
  enciende en caliente. Llamada mía: el calendario de Néctar es el que ya usa la atención de la entidad.

### E. Grabar la cita como SIESA
- Flujo B de procedimiento, 1 cupo, `Cantidad = 1`, `id_sede` de la agenda (2), `tipo_servicio` y
  `citas_procedimientos.Servicio` desde `servicios` de SIESA, como cualquier procedimiento (debe dar 15; el paso 0 lo
  comprueba). Sin respaldo fijo: si un contrato no trae fila, queda como hoy en los demás procedimientos.
- `primera_vez_control = 1` para el asunto 14 (`appointment_repo.go` ~573-576). Llamada mía: copiar lo que graba SIESA
  (>90 %); el área dice que ya no se maneja.
- Pediátrico `-1`: se graba con el código de adulto (ya ocurre: `findActiveProcedure` cae a la base).

### F. `891804`
- Lista cerrada `notProvidedCups` en VALIDATE_OCR: si el código leído (base) es `891804` **y** el nombre leído dice
  «PRESION POSITIVA» o «MONITOREO» (sin tildes; distingue de `891704` polisomnografía, a un dígito), se quita de la
  orden y el paciente recibe «El monitoreo de presión positiva durante el sueño no lo realizamos en Neuro». Si la orden
  queda vacía, cierra (`buildAutoCloseResult`) sin escalar; si quedan otros, sigue con ellos. Sin el nombre que lo
  confirme, sigue el camino de hoy (duda → asesor). Evento `servicio_no_prestado` (solo el código).

### G. Paso 0: lectura de control en producción (solo lectura, sin PII)
- `GET /api/internal/siesa/estudios-sueno?from&to` (máx. 92 días): conteos de citas de los médicos 24/25 por CUPS ×
  día de la semana × hora × `tipo_servicio` × `primera_vez_control` × `Cantidad` × creador (bot / no bot).
- Va en el mismo despliegue (no condiciona el resto: la casilla está apagada). Sirve para: confirmar servicio 15 y `primera_vez_control`, explicar las 6 citas de EEG con el usuario del bot de
  diciembre, y vigilar las citas que agende el bot al encender.

## Riesgos

| Riesgo | Mitigación |
|---|---|
| El cliente enciende EEG sin médico ni asunto en el catálogo | La búsqueda estricta da 0 cupos → lista de espera; el dashboard ya avisa CUPS activos sin médico |
| `891402` ↔ `891401` a un dígito, nombres parecidos | Los dos se agendan igual (mismo médico, asunto, servicio, franja): una confusión no cambia la cita |
| Tope MRC del grupo EEG inflado (el conteo suma el sufijo de horas de los videos: un video de 12 h cuenta 12) | Fuera de alcance; anotar para la fase de video. Pacientes MRC podrían quedar bloqueados antes de tiempo |
| Recordatorios: buscan la preparación por el código guardado sin caer al base | Los `-1` se guardan con el código de adulto; las citas de asesores con `-1` no reciben preparación (como hoy) |
| Sin puente de Néctar no hay festivos | Warn al arrancar; producción tiene el puente |

## Lo que queda al constructor

- Nombres exactos de la columna, motivos y evento; dónde va la lista de especiales (un solo sitio para validación,
  agrupación, escalación y resumen del asesor).
- Pruebas: cada rama de B, C, D, F con TDD; integración del INSERT contra la SIESA local si está disponible.

## Respuestas del área (16-dic, segunda tanda)

- `891401` (EEG convencional) sí se hace.
- La agenda se abre según la disponibilidad del médico: sin regla de fechas en el bot.
- Los códigos pediátricos no se usan: se agenda con el código de adulto, sin preguntar la edad.
- Videotelemetría (fase 2): las horas van en el código alterno (`-12`, `-24`… según la orden) y ocupa **un solo cupo**
  sea cual sea la duración. Una duración que no existe en SIESA (p. ej. `891901-8`) no se agenda: va al asesor.
- La preparación de cada estudio: el área la pidió en un documento; el cliente la pone en el catálogo antes de encender.
