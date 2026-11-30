# KPIs parte 3 — Vistas de detalle

Fecha: 2026-11-29. Repos: Neurobotv2 (bot) y neuro-dashboard, base `feat/migracion-nectar`.
Antecedentes: parte 1 (`2026-11-29-kpi-periodo-oportunidad-design.md`: período común, metas, oportunidad,
`internal/specialty`) y parte 2 (`2026-11-29-panel-direccion-design.md`: panel de dirección).

## Intención

Indicadores para **decisiones de mejora interna** (palabras del dueño): que el equipo vea dónde se
concentran los problemas —qué entidad, qué especialidad, quién agenda, si el recordatorio sirve, a qué hora
llega la demanda y cuándo faltan asesores—. No es para mostrar hacia afuera.

## Metas, no metas y anti-metas

- **Metas:** tres vistas dentro de páginas existentes, con el período común (selector Día/Mes y
  comparación) de la parte 1.
- **No metas:** páginas nuevas; metas `TARGET_*` nuevas; exportaciones; el canal IVR (ver decisión 2);
  cambiar la retención del historial de avisos.
- **Anti-metas:** un número de inasistencia distinto del que ya muestra Operación SIESA para lo mismo;
  datos de pacientes fuera del bot (solo agregados).

## Decisiones del dueño

1. Propósito: decisiones de mejora interna.
2. «Canal» de la inasistencia = **las dos lecturas**: quién agendó (bot o asesor) y recordatorio. El
   recordatorio **solo por WhatsApp; el IVR se omite por ahora** (no está funcionando y afectaría las
   cifras mientras lo arreglan).
3. El diseño propuesto (ubicaciones, columnas, definiciones) está aprobado tal cual («Así está ok»).
4. Arquitectura: **un endpoint nuevo de detalle en el bot** (lo de SIESA y el cruce con los avisos) y el
   dashboard arma las vistas; el mapa de calor y la espera de asesor salen de la BD del dashboard.

## Enfoques considerados

1. **Endpoint nuevo de detalle en el bot (elegido):** una sola lectura de SIESA para todos los cortes, el
   mismo número en las dos páginas, patrón de las partes 1 y 2. Costo: bot antes que dashboard.
2. Ampliar los endpoints existentes (no-show, oportunidad): cada uno recorre SIESA por su cuenta y el
   mismo número puede salir distinto. Descartado.
3. Dashboard directo a SIESA: segunda puerta a SIESA. Descartado.

## Definiciones (lo que construir)

Período: el de la parte 1, [from, to) por **fecha de la cita**, máx. 92 días. Inasistencia con la
definición que ya usa `NoShowByDay` (Operación SIESA): sobre citas **pasadas** (fecha < hoy), no
canceladas; atendida = estado `A`; «sin cerrar» = confirmada (`AsistenciaConfirmada=1` o estado `CC`) pero
no finalizada; inasistencia = el resto. % inasistencia = inasistencias / (atendidas + sin cerrar +
inasistencias), igual que hoy. Canceladas = estado `C` (se cuentan aparte, no entran a la base del %).
«Cita del bot» = `cod_user_asigna_cita` = cédula del bot (como en partes 1 y 2; sin cédula configurada,
el corte bot/asesor sale vacío y la página lo avisa).

### Vista 1 — Por entidad (sección nueva en Agendamiento)

Tabla, una fila por entidad (contrato de SIESA; nombre = alias, si no nombre, si no «Contrato <código>»,
igual que la oportunidad), ordenada por citas. Columnas: citas del período (no canceladas), % que agendó el
bot, oportunidad mediana (días; de `/api/opportunity`, que ya tiene `by_entity`), % inasistencia, %
canceladas (canceladas / todas las citas del período, incluidas las canceladas). Fila de total.
*Decisión del diseñador:* la oportunidad se toma tal cual de la vista Oportunidad (por **fecha de
solicitud**), para que el número sea el mismo en las dos vistas; el encabezado de esa columna lo dice
(«oportunidad · por fecha de solicitud»). Las demás columnas van por fecha de la cita. Se une por nombre de
entidad (la oportunidad agrupa por nombre).

### Vista 2 — Inasistencia detallada (Operación SIESA, junto al histórico)

Tres tablas con las mismas columnas (citas pasadas, atendidas, sin cerrar, inasistencias, % inasistencia):

- **Por especialidad** (`internal/specialty` sobre el asunto).
- **Por quién agendó:** bot / asesor.
- **Por recordatorio (solo WhatsApp):** cada cita pasada se clasifica por los avisos de **tipo
  `confirmation`** de `notification_history`. *Decisiones del diseñador tras la revisión* (marcadas):
  - **Qué citas cubre un aviso** *(decisión del diseñador)*: el aviso guarda solo la primera cita del
    paciente (`firstAppt.ID`), pero el paciente lo recibe por todas sus citas de ese día. El aviso cubre
    todas las citas del **mismo paciente (autoid) en la misma fecha** que la cita guardada: el bot resuelve
    el autoid y la fecha de cada `appointment_id` del historial contra SIESA.
  - **Varios avisos para la misma cita** (recordatorio del día antes y del mismo día, ambos `confirmation`)
    *(decisión del diseñador)*: no se toma el más reciente sino el de mejor resultado, en este orden:
    «Confirmó» > «Respondió de otra forma» > «Se le envió y no respondió» > «No consta envío».
  - Estados → categoría *(decisión del diseñador; el código escribe más estados de los que la primera
    versión listaba)*:
    - «Confirmó»: `confirmed`;
    - «Respondió de otra forma»: `reschedule_requested`, `cancel_requested`, `cancelled`, `escalated_agent`,
      `acknowledged`, `responded` (contestó con otra acción);
    - «Se le envió y no respondió»: `expired`, `timeout`, `no_response` y **`escalated_to_ivr`** con
      `unsent = 0`. `escalated_to_ivr` lo escribe el bot cuando el WhatsApp no tuvo respuesta, aunque el IVR
      esté apagado: es un «no respondió» del WhatsApp, no una respuesta por IVR (coherente con la
      decisión 2);
    - cualquier otro estado (p. ej. un desenlace del IVR) → «Respondió de otra forma»; con el IVR detenido
      es despreciable.
  - «No consta envío» *(decisión del diseñador: antes «No se le envió»)*: sin aviso que la cubra, o con
    `unsent = 1`. Incluye los avisos que quedaron en duda en Néctar (502/504, `attempt_in_doubt`) o con
    409 `mine=false`, que no dejan fila: por eso el rótulo dice «no consta» y no «no se envió».
  - «Sin dato de recordatorio»: citas con fecha anterior a **hoy − 44 días** *(decisión del diseñador:
    un día de margen)*: el historial se borra a los 45 días contados desde que se resolvió el aviso
    (`CleanupHistory(ctx, 45)` por `resolved_at`), así que para ellas no se sabe. Fila aparte; la página
    lo explica.
  - IVR: una confirmación por IVR que el bot guarde como `confirmed` no se puede separar —con el IVR
    detenido es despreciable—. La ayuda dice «solo WhatsApp».

### Vista 3 — Demanda por hora y espera de asesor

- **Mapa de calor (Sesiones):** día de la semana (lun–dom) × hora (0–23), conversaciones que **inicia el
  paciente** en el período (`session_started` sin `proactive`, por `created_at` local). *Decisión del
  diseñador:* marcar las celdas fuera del horario de atención si el bot puede publicar sus ventanas en la
  respuesta de detalle (campo `horario`, desde `cfg.Hours()`); si `BusinessHours` no expone las ventanas
  sin cambios de fondo, el mapa sale sin marca y la ayuda lo dice.
- **Espera de asesor por hora (Escalación):** por hora del día de `escalated_at` (local), de la tabla
  `escalations` (las dos líneas, con la historia de Bird): escalaciones que entran, **mediana de minutos
  hasta la primera respuesta** (`first_agent_msg_at − escalated_at`, solo las atendidas) y **% nunca
  atendidas** (sin `first_agent_msg_at` y con desenlace cerrado: `agent_no_show` o `expired`; las abiertas
  no cuentan). Tabla o barras con 24 filas.

## Contrato entre repos

- **Bot:** `GET /api/internal/siesa/detalle?from&to` (`to` exclusivo, máx. 92 días, 400 si no; caché 5 min;
  NOLOCK, MAXDOP 1, agregado en SQL). Solo agregados, sin PII ni IDs de cita:
  - `by_asunto`: asunto × bot (bool) → citas_pasadas, atendidas, sin_cerrar, inasistencias, canceladas,
    citas (no canceladas, todo el período);
  - `by_contrato`: contrato, nombre, bot → mismas columnas;
  - `by_recordatorio`: categoría (confirmo, otra_respuesta, sin_respuesta, no_consta, sin_dato) →
    citas_pasadas, atendidas, sin_cerrar, inasistencias;
  - `horario` (opcional, ver Vista 3), `bot_user_configured`, `from`, `to`.
  El cruce con `notification_history` lo hace el bot (tiene SIESA y su BD local): citas pasadas del
  período con su autoid y fecha leídas de SIESA; avisos `confirmation` de la BD local en una lectura
  acotada por fecha; autoid y fecha de las citas de esos avisos resueltos contra SIESA; clasificación en
  Go por (autoid, fecha). La forma exacta del JSON la decide el constructor.
- **Dashboard:** `GET /api/detail?from&to` (period.FromQuery) que agrupa `by_asunto` por especialidad y
  arma la tabla por entidad juntando `by_contrato` con `by_entity` de la oportunidad; y dos consultas
  locales nuevas: `GET /api/sessions/heatmap?from&to` y `GET /api/escalation/by-hour?from&to` (o campos
  nuevos en los endpoints existentes de esas páginas; decisión del constructor). Si el bot falla, las
  vistas de SIESA dicen «No se pudo leer SIESA» y las locales se muestran igual.
- Despliegue: bot antes que dashboard.

## Lo que queda al constructor

- Forma exacta de los JSON, nombres de tipos y si las vistas locales son endpoints nuevos o campos nuevos.
- Cómo publicar el horario (Vista 3) sin tocar la lógica del horario; si no es limpio, omitir la marca.
- Lectura de los avisos: por lotes de IDs o acotada por fecha (citas pasadas del período ± 45 días),
  midiendo en la réplica como en la parte 2.
- Presentación: tablas con la fila de total, mapa de calor con escala de un solo color (sin metas), textos
  de ayuda con cada definición.
