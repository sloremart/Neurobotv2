# Revisión de chats que intentaron agendar y se fueron sin cita — diseño

Fecha: 2026-12-15. Rama: `feat/revision-sin-cita`. Decisiones del dueño en la conversación del 2026-12-15.

## Intención

Encontrar bugs del bot y corregirlos a medida que aparecen, de forma ordenada y repetible, como se hizo a
mano con las conversaciones 1031 (paginación de horarios) y 683 (diagnóstico leído como CUPS). Hoy eso
depende de que alguien note un chat raro; la idea es revisar CADA día los chats que intentaron agendar y se
fueron sin cita, separar los que el bot rechazó o cortó (posible bug) de los abandonos normales, investigar
cada posible bug hasta concluir «bug» o «lógica correcta», y corregir los bugs.

## Metas

1. **Consulta nueva en el bot** (solo lectura, API interna): las conversaciones de un día que intentaron
   agendar y no terminaron en cita, con los hechos de su final.
2. **Skill `revisar-dia-sin-cita`**: llama la consulta, clasifica cada conversación y deja la lista del día
   en `auditoria/sin-cita/AAAA-MM-DD.md`.
3. **Skill `investigar-caso`**: toma un caso de esa lista, cruza historial, logs, Néctar y código, concluye y,
   si es bug, lo corrige (rama local, TDD) y pide permiso antes de subir.

## No metas

- Chats que no intentaron agendar (resultados, SIAU, ubicación, consultar cita): fuera.
- Correr sola cada día o avisar por Telegram: por ahora la revisión la pide el dueño (decisión 2026-12-15).
- Vista en el dashboard: no ahora (la consulta podría servirle después).
- Corregir sin permiso: la skill 2 nunca sube, abre PR ni fusiona sin el OK explícito del dueño.

## Anti-metas (sería un fracaso aunque funcione)

- Una lista llena de abandonos normales: si el dueño tiene que descartar a mano la mayoría, no sirve.
- Perder los abandonos que provocó el bot (1031 y 683 terminaron como «el paciente dejó de responder»).
- Sacar datos personales: teléfono, nombre, documento o diagnóstico no salen de la consulta ni quedan en
  los archivos de `auditoria/`.
- Que la skill 2 «corrija» algo que es una regla de negocio o la decisión del dueño.

## Definiciones (del dueño)

- **Intentó agendar**: la conversación eligió «agendar» en el menú (`chat_events.menu_selected` con
  `option=agendar`) o entró por foto con intención de agendar (`agendar/photo_intent_scheduling`,
  NO `photo_first_message`: ese solo guarda la foto y muestra el menú), desde una llamada que pasó a WhatsApp (`voice_handoff_resumed`, que abre
  el flujo de agendar sin `menu_selected`), por el aviso de la lista de espera (`lista_espera/response_schedule`)
  o la lista de espera elegida antes de la orden (`waiting_list_selected`), o es una **reprogramación**
  (desde el recordatorio o desde «consultar cita»: `appointment_reschedule_started`, `notif_reschedule_*`;
  decisión del dueño 2026-12-15: entran).
- **Sin cita**: al menos un procedimiento de la orden de esa conversación quedó sin cita (decisión del
  dueño 2026-12-15). Verificado en `slots.go`: cada `booking_success` lleva `next_procedure` (`true` si
  quedan procedimientos por agendar, `advanceToNextProcedure`). La conversación ENTRA si no tiene ningún
  `booking_success` ni `waiting_list_booking_success`, o si su último `booking_success` tiene
  `next_procedure: true`.
- **Abandono normal (se descarta)**: el último mensaje del bot fue una pregunta corriente del flujo y el
  paciente no respondió.
- **Finales previstos (incluidos por ahora, decisión del dueño 2026-12-15)**: terminar inscrito en la lista
  de espera, o escalar porque el paciente pidió un asesor o SIAU (`PatientRequestedReasons`). Se listan en
  su propia sección para revisarlos; si con el tiempo no aportan, se quitan de la skill (sin tocar el bot).
- **Candidato (posible bug)**: el último mensaje del bot fue un rechazo, un «no hay», un error, una
  escalación o una repetición («no hay agenda», «no se pueden agendar», «no pudimos leer», «te comunico con
  un agente», el mismo mensaje dos o tres veces).

## Enfoques considerados

- **A. Solo skills sobre los endpoints actuales**: sin despliegue, pero una llamada por conversación y la
  lista del día armada en el cliente.
- **B. Consulta nueva en el bot + skills (ELEGIDO por el dueño)**: una sola llamada trae el día con los
  hechos de cada conversación; exacta y reutilizable por el dashboard. Costo: código, pruebas y despliegue
  antes de usarla.
- **C. Extender `auditor-neurobot`**: descartado; esa skill mira fallos técnicos casi en vivo con su propio
  cursor, mezclarla con la revisión diaria por caso la confunde.

Decisión mía dentro de B: **la consulta entrega HECHOS, la skill CLASIFICA**. Así un falso positivo se
arregla cambiando la regla en la skill, sin desplegar el bot.

## Parte 1 — Consulta en el bot

`GET /api/internal/sessions/sin-cita?from=AAAA-MM-DD&to=AAAA-MM-DD` (protegida como el resto de la API
interna, `INTERNAL_API_KEY`). `to` exclusivo; por defecto `from` = hoy y `to` = `from`+1; máximo 7 días
(más = 400). Fechas en la zona del bot.

Fuentes (BD local `neuro_bot`): `sessions`, `session_context`, `chat_events`, `flow_events`.

Una conversación entra si tiene un evento de intento de agendar o de reprogramar (definición arriba) con
`created_at` en el rango y al menos un procedimiento de su orden sin cita en la MISMA sesión.

Por conversación devuelve:

| Campo | Qué es |
|---|---|
| `session_id` | id de la sesión (la skill 2 lo usa con `sessions?id=` y `flow-trace?trace_id=sess:<id>`) |
| `channel` | `nectar` / `bird` |
| `contact` | `nectar:<conversation_id>` tal cual (no es PII); en Bird, el teléfono enmascarado (`utils.MaskPhone`) |
| `started_at`, `last_activity_at` | inicio y última actividad |
| `status` | estado de la sesión (`active`, `abandoned`, `completed`, `escalated`…) |
| `final_state` | paso donde quedó (`sessions.current_state`; el cierre por inactividad solo cambia `status`, no el paso) |
| `entry` | `menu` / `foto` / `voz` / `lista_espera` / `reprogramar` |
| `order_cups`, `booked_cups`, `pending_after_booking` | códigos de la orden (`ocr_cups_json`, máx. 20), el `cups_code` de cada cita creada y si la última cita dejó procedimientos pendientes (`next_procedure`). No se resta uno de otro: `booking_success` trae solo el código que representa a su grupo de procedimientos, así que «pendientes» calculado sería engañoso |
| `booked_later_same_day` | el mismo contacto tuvo `booking_success` en otra sesión del mismo día. Límite: compara por `phone_number`; si el paciente volvió por otra conversación de Néctar (otro `nectar:<id>`) no se reconoce |
| `last_bot_msg` | `session_context.last_bot_msg` con `utils.MaskDigitRuns`; vacío si no existe. NO se devuelve (y `last_bot_msg_omitted: true`) si `final_state` es un paso que puede llevar datos del paciente: ASK_DOCUMENT_TYPE, ASK_DOCUMENT, PATIENT_LOOKUP, CONFIRM_IDENTITY (muestra el nombre, `identification.go`), todo el registro de paciente nuevo (REGISTRATION_START … CONFIRM_REGISTRATION, CREATE_PATIENT: correo, municipio, dirección) y CONFIRM_OCR_RESULT (nombres leídos de la orden, que pueden traer el diagnóstico). La lista de pasos vive en el handler y tiene prueba |
| `retry_count` | `sessions.retry_count`: reintentos en el paso final. `chat_events` NO guarda las transiciones de paso (`LogBatch` deja `state_from`/`state_to` vacíos), así que las repeticiones se miran con este campo y con el flow `recuperacion` |
| `last_events` | los últimos 10 `chat_events` de la sesión: `type`, `created_at` y SOLO las claves de `event_data` de una lista permitida (motivos, códigos de evento, CUPS, conteos; nunca texto del paciente) |
| `agendar_events` | los `flow_events` de la sesión con `flow` en agendar/identificacion/entidad/escalacion: `flow`, `step`, `outcome`, `reason` |
| `escalation` | si hubo: `reason` (`escalations.escalation_reason`), y si se entregó, fue a «no hay asesores» o falló |

Orden: por `last_activity_at`. Tope: 500 conversaciones por llamada (`truncated: true` si hubo más).

El bot NO guarda en otro lugar el último mensaje. Verificado en `worker/pool.go`: tras cada turno de la
máquina el worker guarda en `last_bot_msg` el ÚLTIMO texto de ese turno (recortado a 600 caracteres), y el
cierre por inactividad no lo borra (solo borra las claves del flujo de resultados). Límites que la skill debe
conocer: (1) en un turno de varios mensajes solo queda el último (p. ej. «no hay asesores… menú» tapa el
rechazo anterior); (2) lo que no sale de un turno de la máquina no cuenta: el aviso de inactividad, los
acuses de escalación y lo que escribe un asesor; (3) se borra con el reinicio de un agente
(`ClearAllContext`), tras el cual el bot vuelve a escribir. Por eso la skill clasifica con los EVENTOS y usa
el último mensaje solo como apoyo.

Implementación: un método de lectura en `local.EventRepo` (o un repo propio) con pocas consultas por rango
(no una por sesión) y el handler en `internal_handler.go`, registrado junto a `GET /api/internal/sessions`.
Pruebas: integración con build tag (MySQL temporal, como `event_repo_reminders_integration_test.go`) y
pruebas del handler (rango, 400, enmascarado, lista permitida de claves).

## Parte 2 — Skill `revisar-dia-sin-cita`

Archivo: `C:\Users\ENERTEC\.claude\skills\revisar-dia-sin-cita\SKILL.md` (skill de usuario: local, no se commitea y no toca el árbol compartido).

1. Pide la consulta del día (por defecto hoy) con su propio script dentro de la carpeta de la skill
   (`prod-get.sh` en la carpeta de la skill), que lee `INTERNAL_API_KEY`
   sin mostrarla. La skill 2 usa el mismo patrón con su script.
2. Clasifica cada conversación con estas reglas, en orden:
   - **Descartada — se agendó después**: `booked_later_same_day`.
   - **Regla de negocio**: termina en `blocked` de embarazo, TFG, MRC, edad o «ya tiene cita». Va en una
     sección aparte, compacta: solo se revisa si parece mal aplicada.
   - **Candidato**: hay `outcome` `escalated`/`error`/`blocked` de agendar/identificacion/entidad
     (`cups_none`, `no_slots`, `cups_duda`, `ocr_failed_reads_cap`, `coverage_escalated`…), escalación
     con «no hay asesores» o fallida, `more_slots_none`, recuperación con IA o `retry_count` ≥ 2, o un `last_bot_msg` con frases de rechazo («no hay», «no se pueden», «no pudimos», «te
     comunico con un agente», «no logramos»).
   - **Final previsto** (sección propia, incluida por ahora): quedó fuera de horario (`OUT_OF_HOURS*`: una
     llamada que pasó a WhatsApp fuera de horario cuenta como entrada `voz` aunque no se pueda agendar),
     terminó en lista de espera
     (`waiting_list_joined`/`waiting_list_auto_joined`) o en una escalación pedida por el paciente
     (`PatientRequestedReasons`, incluido SIAU). Si la pidió justo después de un rechazo del bot, va como
     candidato.
   - **Descartada — abandono normal**: nada de lo anterior y el último mensaje es una pregunta del flujo.
   - **Sin clasificar**: no encaja; se lista para que el dueño o la skill 2 lo mire.
3. Escribe `auditoria/sin-cita/AAAA-MM-DD.md`: resumen con conteos y una tabla de candidatos (id corto,
   hora, paso final, motivo, último mensaje recortado, estado `posible bug`). Si el archivo ya existe,
   añade los nuevos y conserva el estado de los ya revisados.
4. Responde al dueño con los conteos y los candidatos más llamativos agrupados por motivo.

Las frases y listas de motivos viven en la skill y se ajustan cuando aparezca un falso positivo.

## Parte 3 — Skill `investigar-caso`

Archivo: `C:\Users\ENERTEC\.claude\skills\investigar-caso\SKILL.md` (skill de usuario, local).

Entrada: un id de caso (`session_id` o id corto) de un archivo del día.

1. Reúne: `sessions?id=`, `sessions/timeline`, `events?phone=<contact>`, `flow-trace?trace_id=sess:<id>`,
   `logs` del rango de la conversación (formato de hora sin zona) y, si fue por Néctar, lo que el bot
   registró de Néctar. Con `systematic-debugging`: reconstruir el paso a paso, contrastarlo con el código
   de `origin/main` y con CLAUDE.md.
2. Concluye: **bug**, **lógica correcta** (con la regla que lo explica) o **falta información** (qué
   haría falta). Actualiza el estado del caso en el archivo del día.
3. Si es bug: worktree nuevo desde `origin/main`, prueba que falla primero, arreglo, suite completa, vet,
   gofmt, `golangci-lint --new-from-rev=origin/main`, nota en CLAUDE.md, commit local. Informa y pide
   permiso para subir, abrir PR y fusionar; anota el PR en el caso.
4. Si el caso necesita una acción en SIESA o con el paciente (como 1031 o 683), lo dice al dueño; no lo
   hace.

## Restricciones

- Solo lectura en producción; nada de SQL directo ni cambios en el `.env` de producción.
- No imprimir teléfonos, nombres, documentos, diagnósticos ni claves (en la respuesta ni en `auditoria/`).
- `auditoria/`, `.claude/` y los scripts de apoyo no se commitean.
- Reglas del repo de siempre: nada sube sin OK; no `--no-verify`; identificadores en inglés y comentarios
  en español; no tocar `applyFisiatriaRules`.
- Despliegue de la consulta: fuera del horario 07:00–18:00, con el procedimiento de siempre.

## Para el constructor

- Las consultas SQL exactas y si conviene un repo propio o métodos en `EventRepo`.
- La lista permitida exacta de claves de `event_data` (partiendo de `allowedAttrKeys` del tracer y de las
  claves de PII que quita `chat_events_pii_retention`).
- Cómo sacar `entry` y la lista de espera hacia agendar a partir de los eventos que ya existen.

## Decisiones mías (para revisar)

- La consulta entrega hechos y la skill clasifica.
- El último mensaje del bot no se guarda en otro lugar; se omite en pasos con datos del paciente.
- Los archivos de la lista viven en `auditoria/sin-cita/` y las skills en `.claude/skills/` (locales).
- Tope de 7 días por llamada y 500 conversaciones.
