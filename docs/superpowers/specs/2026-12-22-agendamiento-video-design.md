# Agendamiento de videotelemetría por el bot (fase 2 de sueño/EEG): diseño

**Fecha:** 2026-12-22 · **Rama:** `docs/agendamiento-video` (desde `origin/main` 50b7bf9) · **Estado:** por aprobar.
**Base:** `docs/sueno-eeg/` (análisis y plan §5, respuestas del área) y la fase 1 (`2026-12-16-agendamiento-eeg-design.md`).
**Refutado contra el código** el 22-dic (revisión independiente del diseño y otra del plan); hallazgos incorporados.

## Por qué

- Todo `891901` va hoy a un asesor (`special_studies.go:56`). La franja de video está al 53–65 %: hay cupos que ofrecer.
- Producción, 23-sep a 22-dic, 291 citas de video: 194 de 12 h, 68 de 6 h, 7 de 4 h, 15 de 24 h, ninguna de 48 o 72 h y 7 sin
  duración. Las de 4, 6 y 12 h son el 92 %.
- La orden casi siempre se lee `891901` a secas: el prompt del OCR quita el sufijo (`ocr_service.go:265`). **No se sabe cuántas
  órdenes traen las horas**, porque ningún evento lo guarda. De ese dato depende que la fase valga la pena.

## Dos entregas

1. **Medir.** Leer la duración y registrar de dónde salió. No agenda nada, aunque la casilla esté marcada. Una semana en producción.
2. **Agendar**, solo si la medición lo justifica y el dueño lo aprueba.

## Objetivos

1. Con la casilla marcada en `891901`, el bot agenda videos de **4, 6 y 12 h** en la franja de madrugada, un cupo por cita, grabados
   `891901-N` con `Cantidad = 1`.
2. Nunca más de 6 videos conectados, contando los de varios días.
3. Sin duración clara → asesor. El bot nunca la supone ni la pregunta.
4. Con la casilla apagada, todo sigue como hoy. El EEG no cambia.

## No objetivos

- **Videos de 24, 48 y 72 h: siguen con el asesor.** Son el 5 % y traen casi toda la complejidad (días permitidos, festivos en medio,
  cama de sueño). Sí cuentan para la capacidad.
- Sueño y CPAP (fase 3), el valor del tope MRC, llenar el catálogo (lo hace el cliente).

## Decisiones del área ya dadas (16-dic)

6 videos y 1 EEG a la vez · sin duración → asesor · el cupo de las 17:00 no se toca · nada en festivo · un solo cupo sea cual sea la
duración · varios especiales en una orden → asesor · un video de varios días ocupa el equipo todos esos días; el de 24 h del viernes
termina el sábado a las 6:00.

## Enfoques

1. **Resolver la duración en VALIDATE_OCR y llevar `891901-N` como código (elegido).** Es como SIESA lo graba, y sobrevive a lista de
   espera, reprogramación y grabación sin claves nuevas.
2. Llevar la duración en una clave aparte: donde se olvide propagarla, se graba un video sin horas.
3. Preguntarle las horas al paciente: es un dato médico; el área ya dijo asesor.

## Diseño

### A. Duración (entrega 1)
- Fuentes: sufijo del código, cantidad mayor que 1 y «N HORAS / N H / N HRS» en el nombre **y en las observaciones** leídas. Todas las
  que existan deben coincidir; dos distintas = conflicto = sin duración. Valen 4, 6, 12, 24, 48 y 72. El `-1` es la forma pediátrica,
  no una hora.
- En el nombre solo cuentan las horas escritas solas («12 HORAS») o en el mismo trozo que nombra el estudio, y nunca si se habla de ayuno,
  sueño, medicamentos, síntomas, plazos o límites. Las observaciones **nunca bastan solas**: solo contradicen. Una duración inventada es el peor fallo; una perdida va al asesor. Un rango
  («12 A 24 HORAS») es conflicto.
- Prompt del OCR: en `891901` el número tras el guion va a la cantidad, porque son horas (el área, 22-dic); `-1` es pediátrica.
- Se lee en VALIDATE_OCR antes de que el nombre leído se cambie por el del catálogo (`medical_order.go:1141`).
- Evento `agendar/video_hours_read` con motivo `video_codigo`, `video_cantidad`, `video_nombre`, `video_observaciones`, `video_conflicto` o
  `video_ninguna` y las horas. Sin PII. Lo que escribe un asesor (sin nombre) no lo emite. Al analizar vale el **primero** de cada
  sesión: al revalidar, el nombre ya es el del catálogo.

### B. Código (entrega 2)
- Con duración, la línea pasa a `891901-N` con cantidad 1. Repetir la validación da lo mismo.
- Dos líneas de video se normalizan antes de contarlas: misma duración = una; distinta, o una sin duración → asesor. Así una segunda
  foto de la misma orden no manda al asesor.
- **La fila base del catálogo manda siempre** para asunto, médicos, nombre, preparación, dirección y casilla; una fila `891901-N`
  propia se ignora. La duración solo cuenta para capacidad, precio, nombre mostrado y grabación.
- Agendable = 4, 6 o 12 h, fila base activa con `agenda_bot`, y sin sedación.
- El paciente ve «… de 12 horas» en «¿Es correcto?».
- Búsqueda manual: no ofrece filas `891901-N`; el `891901` a secas va al asesor, como hoy.
- Asesor que devuelve la orden con `/bot cups` o el campo de Néctar: `891901-12` o `891901:12`. Con la casilla
  encendida, sin horas o con una duración que el bot no agenda se le rechaza con el motivo; apagada, como hoy.

### C. Cupos
- Franja `[5, 7)`: cubre 5:30–5:55 y deja fuera el EEG y el cupo de las 17:00. Nunca el mismo día: a la 1:00 a. m. la agenda ofrecería
  el video de ese amanecer.
- Festivos: el filtro de la fase 1. `Espacios = 1` siempre, también al reprogramar una cita que ocupaba varios.

### D. Capacidad: 6 equipos, contados por día
- **Ocupados el día D** = videos que empiezan D + videos de 24 h o más de días previos que siguen conectados D, incluida la mañana en
  que terminan (inicio + horas/24 ≥ D). Con 3 días hacia atrás basta. Ninguna duración agendable libera un equipo dentro de la
  misma franja, así que contar por día no pierde nada frente a contar por hora.
- Lectura nueva de SIESA: citas del médico 24 con `891901*` y estado distinto de `C`, por día y horas. Sin duración legible → 24 h.
- El día sale si ya hay 6. Fuente inyectada con un setter, como los festivos; sin fuente o con error, cero cupos de video. Sin caché: al
  liberarse un cupo o al chocar con un día lleno, un dato de hace un minuto haría perder el aviso o repetir el choque.
- **Al grabar:** candado del proceso → lectura sin caché, **fuera de la transacción** → `Create` → soltar. Si está lleno, cupo tomado
  (`ErrSlotTaken`), que ya vuelve a buscar. Dentro de la transacción podría interbloquear con SIESA.
- Al reprogramar se descuenta la cita que se mueve, en la búsqueda y al grabar.
- Riesgos aceptados: un asesor que grabe en SIESA en ese mismo segundo, y mover un día completo de agenda desde el dashboard, que no
  mira equipos.
- «1 EEG a la vez» ya lo garantiza la agenda (cupos de 60 min, un médico).

### E. Grabación
- `891901-N` con cantidad 1 se graba así solo si la variante existe en `sis_proc_precios`. Si no existe, o la consulta falla, un
  error propio que manda **al asesor**: hoy ese error cerraría la conversación (`slots.go:2346`).

### F. Lista de espera
- La tarea diaria y el aviso por cupo liberado, los dos. En el segundo, la capacidad se mide con un CUPS «representante» por asunto (`waiting_list_check.go:120`), y EEG y video
  comparten médico y asunto. Si toca `891901` a secas da 0 y **ni el EEG avisa**. Pasa a tres familias (EEG,
  video y todo lo demás junto, como hoy), cada una con su capacidad.
- Capacidad de video = por día, el menor entre cupos y equipos libres: con un equipo libre no se avisa a seis personas.
- Las esperas `891901-N` entran en los elegibles; una por paciente: misma duración =
  duplicada, distinta = la nueva reemplaza a la vieja; un video futuro de cualquier duración
  cuenta como cita ya existente.

### G. Tope MRC
- SIESA cuenta un `891901-12` como 12. En los dos candados el bot pediría 1 y en la lista de espera ya pide 12. Se iguala a 12 en
  `MRCGroupDemands`, solo para video (confirmado por el área).

### H. Textos
- Sin cambios: «30 minutos antes» vale también para video (confirmado por el área). La duración ya va en el nombre del estudio.

## Encendido y vuelta atrás

1. **Antes de desplegar la entrega 2**, comprobar en el dashboard que la casilla de `891901` está **desmarcada**: hoy no hace nada y el
   rótulo invita a marcarla.
2. Verificar por contrato el servicio 16, que existan `891901-4/-6/-12` en `sis_proc_precios` y su precio.
3. El cliente llena médico 24, asunto 14 y preparación en la fila base, y marca la casilla.
4. Apagar la casilla: las sesiones en curso van al asesor, la lista de espera queda en pausa y las citas ya creadas siguen.

## Riesgos

| Riesgo | Mitigación |
|---|---|
| Pocas órdenes traen horas | La entrega 1 lo mide antes de construir el resto |
| Una cantidad que no son horas se toma como duración | El área confirmó que siempre son horas; el paciente la ve antes de seguir |
| Sin SIESA local no se prueba la grabación | Restaurar la réplica antes de esa tarea; sin ella no se despliega la entrega 2 |

## Respuestas del área (22-dic)

1. En un `891901` la cantidad son siempre las horas: cantidad 12 = `891901-12`, en un solo espacio.
2. Tope MRC: un video de 12 h cuenta 12.
3. Llegada: 30 minutos antes, como los demás estudios; ya está así en la preparación. El texto del bot no cambia.

## Adenda: videos de 24 horas (22-dic)

El bot agenda también `891901-24`, con la misma casilla, franja y grabación. 48 y 72 h siguen con el asesor.
- **Un día D sirve** si es de lunes a viernes, ni D ni D+1 son festivos, hay equipo libre D **y** D+1 (el paciente sale esa mañana,
  cuando llegan los de D+1) y queda una cama la noche de D (`SleepPlacesFree`).
- **Una sola regla** (`occupancy.videoFits`) para buscar, grabar y repartir la espera. 4, 6 y 12 h solo miran el equipo de D, como hoy.
- **Lectura** hasta D+1, sin caché. Si falla, o no hay festivos: cero cupos y, al grabar, asesor. No afecta a los de 4, 6 y 12 h.
- **Lista de espera:** la fila de video reparte los lugares día a día (`VideoPlaces`): cada aviso toma un cupo y un equipo; el de 24 h, también
  el equipo de D+1 y la cama. Si no cabe, sigue en la fila y se mira al siguiente.

| Escenario refutado | Resultado |
|---|---|
| Seis de 12 h el martes y uno de 24 h el lunes | No cabe: el martes serían 7 |
| Uno de 12 h el martes con seis de 24 h del lunes | No cabe: `VideosConnected` ya cuenta la mañana de salida |
| Víspera de festivo, o viernes con sábado festivo | No se ofrece |
| Ocho en sueño, o siete y otro video esa noche | No se ofrece ni se graba |
| Mover una cita de 24 h, también al día vecino | Se descuentan su equipo de los dos días y su cama (la cama faltaba) |
| Dos sesiones a la vez, video y video o video y sueño | El candado ya es uno solo |
| Lista vista antes de medianoche, confirmada después | Al grabar, hoy ya no vale (faltaba en todos los videos) |
| Una cama libre y esperas de sueño y de 24 h | **Aceptado:** la tarea diaria corre cada familia aparte y puede avisar a las dos; graba solo una |
| Un paciente de sueño cancela | **Aceptado:** la espera de 24 h la recoge la tarea diaria, no el aviso inmediato |
