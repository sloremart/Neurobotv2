# Observabilidad del asistente virtual con IA

**Fecha:** 2026-12-17. **Rama:** `feat/agente-ia-observabilidad` (desde main 67891af).
**Spec del asistente:** `2026-12-15-agente-ia-escalacion-design.md`.

## Por qué

El dueño quiere analizar después, desde esta máquina, lo que hizo el asistente: qué le dijeron, qué respondió, por qué
devolvió al bot o pasó a persona, cuánto costó y cuánto tardó. Hoy queda el desenlace, los tokens de la conversación y las
acciones sin argumentos (`ai_agent_conversations`, `ai_agent_actions`, migraciones 055-056), la traza «asistente» (con la
causa en `Reason`, pero solo por sesión) y un resumen por motivo y desenlace (`GET /api/internal/ai-agent/summary`). La
transcripción vive en la sesión (`CtxAIAgentTranscript`) y se borra al salir: el análisis de las 33 conversaciones del
16-dic tuvo que hacerse a mano con el texto de Néctar.

**Decisión del dueño (2026-12-17):** guardar la transcripción ENMASCARADA en la base del bot 30 días.

**Contexto:** el asistente está APAGADO en producción (`AI_AGENT_ENABLED=false`). Esto solo da datos cuando se encienda;
debe desplegarse junto con el encendido o antes, nunca después.

## Objetivos

- Ver cualquier conversación del asistente (mensajes, respuestas bloqueadas, acciones, causa, costo, tiempos) por la API
  interna, de solo lectura.
- Listar y filtrar las de un día o un rango para revisarlas en lote.
- Una skill que las baje y las clasifique, como `revisar-dia-sin-cita`.

**No objetivos:** tablero en el dashboard (después, si sirve); cambiar el comportamiento del asistente; leer el texto
cifrado de Néctar.

**Antiobjetivos:** un documento, celular o correo en claro en la base o en la API; que un fallo al guardar el registro
cambie lo que recibe el paciente; texto pasados los 30 días.

## Enfoques

1. **Guardar cada mensaje al momento (elegido).** Una fila por mensaje cuando el núcleo lo decide.
2. Volcar la transcripción de la sesión al salir. Descartado: la de la sesión tiene tope de 20 mensajes (`maxTranscriptEntries`)
   y una estancia de 12 turnos con la siembra del bot y las notas pasa de 20; y el cierre de la sesión por inactividad
   borra las claves (`AIAgentFlowKeys`) sin pasar por el núcleo, así que ese volcado no ocurriría. (Un reinicio del bot no
   la pierde: vive en la sesión persistida.)
3. Pedir el texto a Néctar. Está cifrado (`content_sealed`) y depende de otra decisión; descartado.

## Diseño

**Qué se registra como mensaje** (todo lo que el núcleo ya pone en la transcripción, más lo que hoy no entra):
- `bot`: el último mensaje del bot con que se siembra (`CtxLastBotMsg`), la presentación fija (`PresentationText`).
- `paciente`: cada mensaje (una imagen queda como hoy, «[envió una imagen]»).
- `asistente`: cada respuesta enviada y el «mensaje» de `pasar_a_persona`/`terminar` cuando sale.
- `bloqueado`: la respuesta que el guard no dejó salir, con su porqué (`guardReply`), también el «mensaje» de
  `pasar_a_persona`/`terminar` que se descarta en silencio. Hoy no queda en ningún lado y es lo más útil para analizar.
- `sistema`: las notas del bot al asistente (devolución rechazada).

El núcleo registra lo que DECIDE enviar; si Néctar lo rechaza después (404/409 en el worker, `ai_agent_send.go`), eso ya
queda como evento propio y la lista lo cruza por sesión. No se intenta registrar la entrega.

**Migración** (MySQL local). Número: la 057 ya la usa `feat/agendamiento-eeg` (`057_cups_agenda_bot`), sin fusionar. Esta
rama toma la 058; si se fusiona antes que la de EEG, se renumera al fusionar (como en el merge del 2026-11-26).
- `ai_agent_messages`: `id`, FK a `ai_agent_conversations.id` (borrado en cascada; nombre de columna como en
  `ai_agent_actions`), `seq`, `role`, `text` (enmascarado, ≤1.000 caracteres como hoy), `created_at` (índice para la
  limpieza).
- `ai_agent_conversations` gana: `cause` (la causa fija que ya calculan `handOff`, `leaveToMenu`, `modelError` y la
  devolución: `assistant`, `patient_asked`, `cap_reached`, `return_rejected`, `return_failed`, `guard`,
  `too_many_actions`…; NULL abierta), `model` (el de la conversación, que cambia por motivo: `AI_AGENT_MODEL` u
  `AI_AGENT_ORDER_CHAT_MODEL`), `handoff_summary` (el «resumen» de `pasar_a_persona`, enmascarado), y los tokens de la
  lectura de la orden aparte (`order_model`, `order_input_tokens`, `order_output_tokens`).
- `ai_agent_actions` gana `detail` (solo valores de listas cerradas: la opción de la devolución, el CUPS decidido; nunca
  texto libre) y el tiempo de cada turno va en una fila por turno: `ms` del turno completo (modelo + acciones), medido en
  `converse`. La espera real del paciente incluye la cola del candado por teléfono, que el núcleo no ve: no se promete.

**Hueco que se cierra de paso:** la lectura de la orden (`ReadOrderCode`, con `AI_AGENT_ORDER_MODEL`) hoy NO suma sus
tokens a ninguna parte (`addTurn` solo cuenta la respuesta del modelo de la conversación): el costo guardado sale por
debajo. `OrderReading` devuelve su `llm.Usage` y el núcleo lo guarda en las columnas de la orden. Sin esto el costo por
conversación sería falso.

**Enmascarado** (una función en `utils` para todo lo que se guarda): `MaskLongDigitRuns` (tapa 7+ dígitos y deja a la
vista un CUPS de 6) + correos tapados (no hay función para correos dentro de texto libre: se crea). Es más laxo que
`chat_events` (5+) a propósito: en esta conversación el CUPS escrito es lo que se analiza. Los nombres no se pueden quitar
con seguridad, y no solo los escribe el paciente: los mensajes del bot que se siembran (p. ej. la confirmación de
identidad) y las respuestas del asistente pueden traerlos. Por eso el plazo de 30 días.

**Dónde se escribe:** el núcleo (`internal/aiagent`) ya pasa por `Store`; se añade `Store.AddMessage` y se amplían
`AddTurn`, `LogAction` y `Finish`. Con `convID == 0` (falló `Start`) no se escribe nada, como hoy. Cada fallo es un
`slog.Warn` y la conversación sigue igual.

**Costo:** se calcula al leer, con los tokens guardados (conversación y orden, cada uno con su modelo) y la tabla de
precios que hoy vive en el banco (`internal/aiagent/bench/runner.go`, `modelPrices`), movida a un paquete sin etiqueta de
prueba que usen los dos. Modelo sin precio = costo vacío, no cero.

**Retención:** tarea diaria (02:40, catch-up solo de noche, como `chat_events_pii_retention`) que borra los mensajes y
vacía `handoff_summary` de las conversaciones iniciadas hace más de `AI_AGENT_TRANSCRIPT_DAYS` días (por defecto 30). Las
filas de conversación, acciones y tokens quedan para las cifras.

**API interna** (con `INTERNAL_API_KEY`, solo GET, en el mismo handler y repositorio que `summary`):
- `GET /api/internal/ai-agent/conversations?from&to[&reason][&outcome][&cause]` (máx. 92 días): lista sin texto (id,
  sesión, motivo, paso, inicio, fin, desenlace, causa, turnos, modelos, costo, tiempo máximo de turno, cuántas
  bloqueadas).
- `GET /api/internal/ai-agent/conversations/{id}`: lo anterior + mensajes + acciones + `session_id` para cruzar con la
  traza (`/api/internal/sessions/...`). Cada acceso queda en el log, sin contenido.
- Sin teléfono en ninguna de las dos.

**Skill `revisar-asistente-ia`** (en `.claude/skills/`): baja las conversaciones de un día por la API de producción, lee
cada una con su traza y las clasifica (bien resuelta, pasó a persona con razón, pasó a persona sin necesidad, respuesta
bloqueada, error del modelo, orden perdida, sin clasificar), y deja el informe fuera del repo, como `auditoria/`.

## Para el constructor

Nombres internos, forma exacta del JSON, orden de las pruebas y el reparto en tareas. Pruebas de integración del
repositorio con la etiqueta de siempre (`make test-integration`); el núcleo con su `Store` falso.
