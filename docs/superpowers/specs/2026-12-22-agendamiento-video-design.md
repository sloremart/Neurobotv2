# Agendamiento de videotelemetría por el bot (fase 2 de sueño/EEG): diseño

**Fecha:** 2026-12-22 · **Rama:** `docs/agendamiento-video` (desde `origin/main` 50b7bf9) · **Estado:** borrador, por aprobar.
**Base:** `docs/sueno-eeg/` (análisis, plan §5 con las respuestas del área) y la fase 1
(`2026-12-16-agendamiento-eeg-design.md`, ya en producción).

## Por qué

- Todo `891901` va hoy a un asesor (`special_studies.go:56`: solo un EEG es agendable). La ocupación de la franja de
  video es media (53–65 %): el bot sí tendría cupos que ofrecer.
- Producción, 23-sep a 22-dic (291 citas de video, `GET /api/internal/siesa/estudios-sueno`): 194 de 12 h, 68 de 6 h,
  7 de 4 h, 15 de 24 h, ninguna de 48 o 72 h y 7 sin duración. Las de 4, 6 y 12 h son el 92 %.
- La orden casi siempre se lee `891901` a secas: el prompt del OCR quita el sufijo y lo pasa a la cantidad
  (`ocr_service.go:265`). **No se sabe cuántas órdenes traen las horas**: ningún evento guarda la cantidad.

## Objetivos

1. Con la casilla «El bot agenda este estudio» marcada en `891901`, el bot agenda videos de **4, 6 y 12 h** en la franja de
   la madrugada, un cupo por cita, grabados como `891901-N` con `Cantidad = 1`.
2. Nunca más de 6 videos conectados a la vez, contando los de varios días que siguen en curso.
3. Sin duración clara, el caso va al asesor como hoy. El bot nunca la supone.
4. Desplegar no cambia nada mientras la casilla esté apagada.

## No objetivos

- **Videos de 24, 48 y 72 h: siguen con el asesor.** Son el 5 % y traen casi toda la complejidad: ocupan equipo varios días,
  días permitidos, festivos en medio y le quitan una cama a sueño, que está lleno. Sí **cuentan** para la capacidad.
- Sueño y CPAP (fase 3). Cambiar el tope MRC. Llenar el catálogo (lo hace el cliente).

## Decisiones del área ya dadas (16-dic)

Máximo 6 videos y 1 EEG a la vez · sin duración → asesor · el cupo de las 17:00 no se toca · nada en festivo · un solo cupo
sea cual sea la duración · varios especiales en una orden → asesor · sin requisitos previos.

## Enfoques

1. **Resolver la duración en VALIDATE_OCR y llevar `891901-N` como código (elegido).** Es el código con que SIESA lo graba, y
   precio, asunto y médicos ya caen a la fila base cuando no existe la del sufijo.
2. Llevar `891901` y la duración en una clave aparte de la sesión. Hay que propagarla a lista de espera, reprogramación y
   grabación; donde se olvide, se graba un video sin horas.
3. Preguntarle las horas al paciente. Descartado: es un dato médico y el área ya dijo que sin duración va al asesor.

## Diseño

### A. Duración
- `VideoHours(code, quantity, readName)` en `special_studies.go`. Fuentes: sufijo del código, cantidad (>1) y «N HORAS / N H /
  N HRS» en el nombre leído. Todas las que existan deben coincidir; si no, o si no hay ninguna, no hay duración. Solo valen
  4, 6, 12, 24, 48 y 72. El `-1` es la forma pediátrica, no una hora.
- Se resuelve en VALIDATE_OCR **antes** de cambiar el nombre leído por el del catálogo (`medical_order.go:1140`) y de que
  `findActiveProcedure` baje `891901-12` a la base. Con duración: código `891901-N`, cantidad 1.
- Dos líneas de video en la misma orden → asesor (hoy cuentan como un solo especial, `medical_order.go:1192`).
- `ocr_cups_json` queda con el código y la cantidad ya resueltos: `slots.go:2008` toma de ahí la cantidad al grabar.

### B. Qué puede agendar el bot
- `SpecialStudyBookable`: un video solo si trae 4, 6 o 12 h **y** la fila base `891901` está activa con `agenda_bot`. Una fila
  `891901-N` propia no enciende nada.
- Con sedación → asesor, como el EEG.
- La nota al asesor dice la cantidad y el nombre leídos: hoy no los ve.
- El paciente ve la duración en «¿Es correcto?» («Videotelemetría de 12 horas») y puede corregir.

### C. Cupos
- Franja `[5, 7)` por minuto de inicio: cubre 5:30–5:55 y deja fuera el EEG y el cupo de las 17:00.
- Festivos: el filtro de la fase 1 ya aplica a todo especial.
- Un cupo siempre (`Espacios = 1`).

### D. Capacidad (6 equipos)
- Lectura nueva de SIESA: citas del médico 24 con `891901*`, estado distinto de `C`, que empiezan desde 3 días antes de la
  ventana: inicio y horas. La hora sale del primer cupo, como en `sleepStudyCountsQuery`.
- Función pura: máximo de videos simultáneos en `[inicio, inicio + N h)`. Si con el nuevo pasa de 6, el cupo no se ofrece.
- Cita vieja `891901` sin sufijo: horas = `Cantidad` si es una duración válida; si no, 24 (conservador).
- **Segunda comprobación al grabar**, dentro de la transacción y con un candado del proceso: si pasa de 6, no se graba y se
  vuelve a buscar, como un cupo ya tomado. Un asesor que grabe en SIESA en ese instante no respeta el candado: riesgo
  aceptado.
- Si la lectura falla, no se ofrece ningún cupo de video.

### E. Grabación
- `insertProcedureTx` recibe `891901-N` con cantidad 1 y ya lo graba así **si la variante existe** en `sis_proc_precios`. Si no
  existe, hoy grabaría `891901` con cantidad N: para video eso es un error y no se graba (asesor).
- `primera_vez_control` ya sale 1 para el asunto 14.

### F. Caminos que hoy fallan con un código con sufijo
- **Preparación y dirección:** `slots.go:820`, `scheduler/tasks.go:738` y `notifications/confirmation.go:189` buscan el código
  exacto y no encontrarían nada. Para video, la fila base.
- **Aviso por cupo liberado:** `GetWaitingByCupsIn` compara exacto contra el catálogo, así que una espera `891901-12` no
  casaría con `891901`. Se añaden a los elegibles las duraciones agendables.
- **Cita ya existente:** `HasFutureForCup` compara exacto; para video, cualquier `891901*` futuro cuenta.
- **Reprogramar** una cita de 4, 6 o 12 h conserva su código. Al contar capacidad se excluye la cita que se mueve. Una de 24 h o
  más, o sin duración → asesor.

### G. Paso 0: medir antes de encender
- Evento `video_hours_read` con las horas y su fuente (`codigo`, `cantidad`, `nombre`, `conflicto`, `ninguna`), sin PII.
  Funciona con la casilla apagada: con una semana de datos se sabe cuántas órdenes podría agendar el bot de verdad.

## Tope MRC (sin cambios, a propósito)
SIESA cuenta un `891901-12` como 12 (`appointment_repo.go:1470`) y la demanda del bot lo pediría como 1. Se iguala la demanda a
12 para que el bot no pase el tope. Si el tope de 172 es por estudio o por hora lo decide el dueño con la entidad.

## Riesgos

| Riesgo | Mitigación |
|---|---|
| La mayoría de órdenes no trae horas y el bot agenda pocos videos | El paso 0 lo dice antes de encender; no se supone la duración |
| Una cantidad que no son horas (`891901` «#4») se toma como 4 h | El paciente ve la duración antes de seguir; en conflicto, asesor |
| La casilla de `891901` ya está marcada al desplegar | Revisarla en el dashboard **antes**: en la fase 1 no tenía efecto y en esta sí |
| Sobrecupo de equipos | Filtro al buscar y segunda comprobación al grabar |
| Sin SIESA local no se prueba el INSERT real | Restaurar la réplica antes de la tarea de grabación |

## Preguntas abiertas

1. ¿La cantidad en una orden de `891901` son siempre horas? El área dijo «cantidad 12» para la de 12 h; falta confirmar que
   nunca significa varios estudios.
2. Tope MRC: ¿por estudio o por hora?
3. Preparación del video: la pone el cliente en el catálogo antes de encender.
