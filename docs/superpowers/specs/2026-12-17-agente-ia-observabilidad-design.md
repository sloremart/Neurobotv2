# Observabilidad del asistente virtual con IA

**Fecha:** 2026-12-17. **Rama:** `feat/agente-ia-observabilidad` (desde main 67891af).
**Spec del asistente:** `2026-12-15-agente-ia-escalacion-design.md`.

## Por qué

El dueño quiere analizar después, desde esta máquina, lo que hizo el asistente: qué le dijeron, qué respondió, por qué
devolvió al bot o pasó a persona, cuánto costó y cuánto esperó el paciente. Hoy queda el desenlace, los tokens y las
acciones sin argumentos (`ai_agent_conversations`, `ai_agent_actions`, migraciones 055-056), la traza «asistente» y un
resumen por motivo y desenlace (`GET /api/internal/ai-agent/summary`). La transcripción vive solo en la sesión
(`CtxAIAgentTranscript`, tope de 20 mensajes) y se borra al salir: el análisis de las 33 conversaciones del 16-dic tuvo que
hacerse a mano con el texto de Néctar.

**Decisión del dueño (2026-12-17):** guardar la transcripción ENMASCARADA en la base del bot 30 días.

## Objetivos

- Ver cualquier conversación del asistente (mensajes, acciones, causa, costo, esperas) por la API interna, de solo lectura.
- Listar y filtrar las del día o de un rango para revisarlas en lote.
- Una skill que las baje y las clasifique, como `revisar-dia-sin-cita`.

**No objetivos:** tablero en el dashboard (después, si sirve); cambiar el comportamiento del asistente; leer el texto
cifrado de Néctar.

**Antiobjetivos:** un documento, celular o correo en claro en la base o en la API; que un fallo al guardar el registro
cambie lo que el paciente recibe; texto pasados los 30 días.

## Enfoques

1. **Guardar cada mensaje al momento (elegido).** Una fila por mensaje cuando entra o sale. Sobrevive a un reinicio y no
   tiene el tope de 20 de la sesión.
2. Volcar la transcripción de la sesión al terminar. Más simple, pero pierde lo que pasa de 20 mensajes y lo que había si el
   bot se cae a mitad.
3. Pedir el texto a Néctar cuando haga falta. Está cifrado (`content_sealed`) y depende de otra decisión; descartado.

## Diseño

**Migración 057** (MySQL local):
- `ai_agent_messages`: `id`, `conversation_id` (FK a `ai_agent_conversations`, borrado en cascada), `seq`, `role`
  (`paciente` | `asistente` | `bot` | `sistema`), `text` (enmascarado, ≤1.000 caracteres como hoy), `wait_ms` (solo en
  los del asistente: desde el mensaje del paciente hasta la respuesta; NULL en los demás), `created_at` (índice).
- `ai_agent_conversations` gana: `cause` (la causa fija que ya se calcula al pasar a persona o al terminar:
  `assistant`, `patient_asked`, `cap_reached`, `return_rejected`, `return_failed`, `disabled`, `month_full`…; NULL
  abierta), `model` (el modelo de la conversación) y `handoff_summary` (el «resumen» de `pasar_a_persona`, enmascarado).
- `ai_agent_actions` gana `detail`: solo valores de listas cerradas (la opción con que se devolvió al bot, el código CUPS
  decidido), nunca texto libre.

**Enmascarado** (`utils`, una función para todo el texto que se guarda): `MaskLongDigitRuns` (tapa 7+ dígitos y deja a la
vista un CUPS de 6, que es lo que más se analiza) + correos tapados. Los nombres escritos en texto libre no se pueden quitar
con seguridad; quedan, y por eso el plazo de 30 días.

**Dónde se escribe:** el núcleo (`internal/aiagent`) ya pasa por `Store`; se añade `Store.AddMessage` y se amplían
`LogAction` y `Finish`. Cada fallo al guardar es un `slog.Warn` y la conversación sigue igual (como hoy).

**Costo:** se calcula al leer, con los tokens que ya se guardan y una tabla de precios por modelo (una sola, la que hoy
usa el banco, movida a un paquete compartido). Modelo sin precio = costo vacío, no cero.

**Retención:** tarea diaria (02:40, con catch-up solo de noche, como `chat_events_pii_retention`) que borra los mensajes
y vacía `handoff_summary` de las conversaciones con más de `AI_AGENT_TRANSCRIPT_DAYS` días (por defecto 30). Las filas de
conversación y acciones quedan para las cifras.

**API interna** (con `INTERNAL_API_KEY`, solo GET):
- `GET /api/internal/ai-agent/conversations?from&to[&reason][&outcome][&cause]` (máx. 92 días): lista sin texto
  (id, sesión, motivo, paso, inicio, fin, desenlace, causa, turnos, modelo, costo, espera máxima).
- `GET /api/internal/ai-agent/conversations/{id}`: lo anterior + mensajes + acciones + `session_id` para cruzar con la
  traza. Cada acceso queda en el log (sin contenido).
- Sin teléfono en ninguna de las dos.

**Skill `revisar-asistente-ia`** (en `.claude/skills/`): baja las conversaciones de un día por la API de producción, lee
cada una y las clasifica (bien resuelta, pasó a persona con razón, pasó a persona sin necesidad, error del modelo, orden
perdida, sin clasificar), y deja el informe del día fuera del repo, como las listas de `auditoria/`.

## Para el constructor

Nombres internos, forma exacta del JSON, orden de las pruebas y el reparto en tareas. Pruebas de integración del repositorio
con la etiqueta de siempre (`make test-integration`).
