# Asistente virtual con IA antes del asesor humano — diseño

Fecha: 2026-12-15. Rama: `docs/agente-ia-escalacion` (desde `main` 6a1a86a). Estado: borrador para el dueño, con sus
respuestas del 2026-12-15 a las preguntas del revisor.
Diseñado con la sesión de Néctar (nectar-4e), que opinó y aportó los datos de Néctar.

Marcas: **[Dueño]** = decidido por el dueño en la conversación. **[Néctar]** = acordado con la sesión de Néctar.
**[Propuesta]** = criterio de quien escribe, corregible al revisar.

## Por qué

Cuando el bot no puede seguir, escala a un asesor humano en Néctar. Hoy muchas de esas escalaciones se pierden:

- 15-dic (bot, hasta ~15:30): 85 escalaciones entregadas y **121 sin ningún asesor disponible** (74 entre las 7 y las 9).
  36 quedaron sin atender porque el asesor asignado nunca respondió.
- 15-dic (Néctar): de 31 escalaciones, un humano respondió a 13; primera respuesta en una mediana de 63 min (máx. 6 h);
  13 de las 18 sin respuesta estaban asignadas a alguien que no escribió; después del mediodía no se atendió ninguna.
- 14-dic: 72 escalaciones, 5 atendidas; 55 eran una ráfaga de recordatorios sin respuesta, ya corregida (PR #51).

El dueño quiere que esa primera escalación la tome un **asistente virtual con IA** que converse de forma natural con el
contexto real del paciente, resuelva lo que pueda y pase a un humano solo lo que se le escape. [Dueño]

Lo que motiva las escalaciones (15-dic, entregadas): 32 dudas al leer la orden (`cups_no_validos`,
`cups_posible_mala_lectura`, `ocr_sin_codigo`), 22 SIAU, 11 estudio de sueño, 5 Sanitas, 4 sin convenio, 6 «pidió asesor» y
solo 2 por agotar intentos. Las sin asesor salen sobre todo de VALIDATE_OCR (51), MAIN_MENU (37) y CHECK_SPECIAL_CUPS (12).
Es decir: el valor está en resolver dudas de la orden y atender a quien pide ayuda, no en explicar cómo contestar
(eso ya lo hace la recuperación IA, `internal/recovery`).

## Metas

1. Cuando el bot se traba en un paso, las dos primeras veces en ese paso (misma sesión) van al asistente virtual; la
   tercera va a una persona. Cada paso tiene sus dos oportunidades: si el asistente resuelve el tipo de documento y luego
   el bot se traba en el número, el asistente vuelve a entrar. [Dueño] Seguros [Propuesta]: la cuenta es por
   (sesión, paso) y una sesión nueva empieza de cero; tope total de 6 entradas al asistente por sesión (al pasarlo, a
   persona); hablar con el asistente no suma al tope de 3 escalaciones (`EscalationCountsTowardCap`), pasar a persona sí.
2. El asistente habla natural, sin menús ni textos cuadriculados, y se nota que es un asistente con IA, no el bot de menús. [Dueño]
3. Cuando el paciente pide «asesor», se le ofrece el asistente virtual; dentro del asistente siempre puede pedir una persona. [Dueño]
4. Si el paciente pidió asesor, el asistente puede **crear la cita** él mismo, salvo que el caso requiera un humano. [Dueño]
5. En los demás casos el asistente **devuelve el chat al bot** en el paso exacto con los datos que recogió. [Dueño]
6. Si se le escapa, lo pasa a un asesor humano con un resumen de lo intentado. [Dueño]
7. En dudas de la orden, el asistente puede decidir el código cuando está seguro; si duda, humano. [Dueño] Cómo se mide
   «seguro»: ver «Dudas de la orden».
8. Todo lo que dice el asistente queda en el hilo de Néctar y se ve como suyo. [Dueño][Néctar]

## No metas

- Que el asistente sea un «agente» de Néctar con sesión, turno o cola: vive en el bot. [Néctar]
- Reemplazar la recuperación IA actual (`internal/recovery`): sigue antes, para «no sé cómo contestar». [Propuesta]
- Registrar pacientes nuevos, resultados, medicamentos o reprogramar por el asistente (vuelven al bot o a un humano). [Propuesta]
- Arreglar la cola y los turnos de Néctar (asignados que no responden): es el Plan 62 de Néctar, complementario. [Néctar]
- El agente de voz (`internal/voiceagent`): tiene su diseño; este comparte piezas con su etapa 2, ver «Arquitectura».

## Antimetas (fallaría aunque funcione)

- Decir «quedó agendada» sin que la cita exista en SIESA, o inventar horarios, precios, médicos, preparaciones o
  indicaciones clínicas. Solo dice lo que devuelven las funciones del bot. [Néctar]
- Agendar algo que el flujo de WhatsApp habría rechazado (convenio, tope MRC, bloqueo Sanitas, edad, embarazo,
  creatinina, cita repetida, consulta previa).
- Retener a quien pidió una persona cuando hay un asesor disponible. [Néctar]
- Hacerse pasar por una persona.
- Que el asistente y un asesor escriban a la vez en el mismo chat. [Néctar]
- Gastar sin tope: cada conversación y cada mes tienen límite.

## Caminos considerados

| | Camino | A favor | En contra |
|---|---|---|---|
| **A** | **Asistente en el bot que termina con el menú de retorno del asesor (elegido)** [Dueño] | Reutiliza lo probado: el bot valida y decide; Néctar no cambia para funcionar | Hay que exponer el menú de retorno a la IA y armar la segunda Machine para agendar |
| B | Asistente que agenda en todos los casos | Más libre | Contradice la regla del dueño (solo agenda si pidió asesor) y salta validaciones |
| C | Ampliar la recuperación IA actual (un mensaje y escalar) | Barato | No conversa ni resuelve; las cifras dicen que el problema no es «no sé contestar» |
| — | Asistente como «asesor virtual» de Néctar | — | Entra al reparto y a las métricas de personas, cambia la consola [Néctar] |

## Arquitectura

```
 paciente ─► Néctar ─► bot ── paso del flujo ──► ¿escalar?
                                          │
                     motivo elegible y asistente activo
                                          ▼
                        ┌──────────── ASISTENTE IA (estado AI_AGENT) ────────────┐
                        │ conversa con el modelo; cada turno puede pedir acciones │
                        │  • ver_contexto      • ver_menu_retorno                 │
                        │  • devolver_al_bot(opción, dato) ─► mismo validador     │
                        │  • pasar_a_persona(motivo, resumen) ─► escalación hoy   │
                        │  • (si pidió asesor) acciones de agendar ─► 2.ª Machine │
                        └─────────────────────────────────────────────────────────┘
```

- **Estado nuevo `AI_AGENT`** en la máquina de WhatsApp. Mientras está ahí, los mensajes del paciente van al asistente,
  no a los handlers. La sesión sigue en estado `bot` para Néctar. [Néctar]
- **Entrada**: dentro de `escalateHandler` (`handlers/escalation.go`), después del corte por `__resume__`, del tope y de
  la recuperación IA, y ANTES del filtro de «no hay asesores» (si fuera después, las escalaciones sin asesor —121 el
  15-dic— nunca llegarían al asistente). Si el asistente está activo y el motivo es elegible, se entra a `AI_AGENT` con
  el motivo y el paso de origen en el contexto, en lugar de llamar a Néctar. (`escalationExit` es el envoltorio de
  salida, no el punto de decisión.) [Propuesta]
- **Salidas**, todas por acciones que valida el bot (el modelo nunca cambia estado por su cuenta):
  1. `devolver_al_bot`: usa el **mismo menú de retorno que ve el asesor humano** (`sm.ReturnMenu` del paso:
     opciones con destino y dato, y `ReturnInput` con formato para CUPS, orden, fecha, lista). Pasa por el mismo
     validador (`InputRejection`) y por el mismo despacho del worker (`internal/worker/agent_return.go`: comandos de CUPS
     y de orden, reinicio, borrado del tope), no por un camino propio; si se rechaza, el asistente recibe el motivo y puede corregir o pasar a persona.
  2. `pasar_a_persona`: llama a la escalación de hoy con el motivo original y un resumen; el asesor ve lo intentado.
  3. `terminar`: el paciente ya no necesita nada (cierra como hoy).
  Las dos (`pasar_a_persona` y `terminar`) aceptan un `mensaje` opcional, la única frase que le llega al paciente (firmada y con el guard); el texto libre que el modelo escribe junto a una acción nunca se envía (en el banco era narración para sí mismo, en inglés o en tercera persona).
- **Agendar** (solo con «pidió asesor», fase 2) tendrá **su propio diseño** antes de construirse [Propuesta]: la segunda
  Machine de la voz aún no existe en el código y sus sustituciones (sesión fuera de `sessions`, orden dictada, pasos
  «hablables») son de la voz; en el chat hay que decidir si corre sobre la sesión real. Idea de partida: usa la **segunda Machine** del diseño de voz
  (`docs/superpowers/specs/2026-12-14-agente-voz-design.md`, «La segunda Machine»): ejecuta los MISMOS handlers sin
  enviar nada y devuelve la pregunta del paso y sus opciones válidas; el asistente la convierte en conversación y
  responde con `responder_paso(step_id, opción)`. Se construye una vez y la usan el chat y la voz. [Propuesta]
  En chat sí hay foto: la orden se lee con la lectura de siempre (no se dicta).
- **Paquete** `internal/aiagent` (núcleo: instrucciones, catálogo de acciones, bucle de turnos, topes, auditoría) con un
  cliente de modelo detrás de una interfaz (proveedor intercambiable, como `voiceagent`). [Propuesta]

### Módulos y fronteras [Propuesta]

Módulo propio, no mezclado con el flujo. Se separa la parte de arriba (cada canal) y se comparte la de abajo:

```
 canal ──►  internal/aiagent (chat)        internal/voiceagent (voz, ya existe)
            instrucciones, acciones,       instrucciones, acciones,
            ciclo de turnos, topes         llamada en vivo
                 │  puertos (interfaces)          │
                 ▼                                ▼
 abajo ──►  internal/llm: cliente de modelo intercambiable (Anthropic, OpenAI)
            internal/agentflow (fase 2): acciones de negocio sobre los MISMOS handlers
            (buscar horarios, crear cita), compartidas por chat y voz
```

- `internal/aiagent` no importa Néctar, el worker ni el SDK de ningún proveedor: habla por puertos (enviar mensaje y
  leer el estado de la conversación, devolver al bot = encolar un `AgentCommand`, pasar a persona, disponibilidad,
  segunda lectura de la orden). Los adaptadores se conectan en un solo archivo, `cmd/server/ai_agent_wiring.go`.
- En el flujo solo entra un handler delgado del estado `AI_AGENT` y el punto de entrada en `escalateHandler`.
- `internal/llm` con `Client` (mensajes + herramientas) y adaptadores `llm/anthropic` y `llm/openai`. La recuperación IA
  actual (`internal/recovery/llm.go`) puede pasar a usarlo después; no es parte de este trabajo.
- Chat y voz NO se funden en un paquete: la voz tiene audio en tiempo real y el modelo lo pone el proveedor de telefonía;
  el chat lleva su propio ciclo. Comparten lo de abajo cuando exista (agendar, fase 2).
- Un test de imports (como `voiceagent/imports_test.go`) impide que `aiagent` dependa de `nectar`, `worker`, `bird` o
  `llm/*` concretos.

### Mensajes y Néctar

- Todo sale por el puente de siempre (`POST …/messages`), así queda en el hilo de Néctar sin cambios. [Néctar]
- Antes de cada envío se consulta `GET …/state`: si un humano tomó el chat, el asistente deja de escribir. [Néctar]
- `GET …/availability` y `GET /api/bot/schedule` dicen si hay asesores: con asesor disponible y el paciente pidiendo
  persona, se escala ya; sin asesor, el asistente lo dice con honestidad y sigue ayudando. [Néctar] (Revisar el documento
  de Néctar para lo que devuelve cada una antes de apoyarse en ellas.)
- Plan aparte de Néctar (candidato, sin aprobar), al que el bot se adapta después: interruptor por workspace «Asistente
  IA», etiqueta de autor «Asistente IA» en los mensajes, insignia o filtro para el supervisor, botón «Tomar» y métricas
  de resueltos por IA. Hasta entonces: interruptor por variable del bot y métricas propias. [Néctar]

### Canal [Propuesta]

Solo sesiones de Néctar (`nectar:*`). En Bird no hay `GET …/state` ni disponibilidad, y la línea de Bird se apaga el día
+7: allí la escalación sigue como hoy.

## La conversación

- **Presentación** [Dueño]: «Soy el asistente virtual de Neuro…». El menú principal no tiene opción «Asesor»; los puntos
  donde hoy el paciente pide persona son las palabras de escalación (`EscalationKeywordsInterceptor`) y el botón «Hablar
  con agente» al subir la orden (`medical_order.go`), que pasan a llevar al asistente. Dentro del asistente hay siempre una salida visible a «Hablar con una persona» (botón + palabras
  asesor/persona/humano). [Propuesta: el texto exacto]
- **Contexto que recibe el modelo** [Propuesta]: el motivo de la escalación y el paso; los últimos mensajes del chat
  (texto del paciente y del bot, recortados); lo leído de la orden (códigos y nombres); los datos del flujo que hagan
  falta para el paso (entidad, procedimientos). Nunca el documento completo ni datos de otros pacientes.
  Solo en los motivos de orden, además, la nota interna de la duda (la `escalation_note` que ve el asesor: nombre leído,
  candidatos), copiada UNA vez al entrar (`ai_agent_note`, ≤600 caracteres, plegada a una línea, se borra al salir) y puesta
  como primera línea del mensaje de cada turno, nunca en el prompt de sistema (que se mantiene estable para el caché). La
  instrucción de orden le pide explicar con palabras simples qué procedimiento no quedó claro, sin leer códigos ni prometer.
  Nunca se registra en logs.
- **Tono**: natural, breve, en español de Colombia, sin listas largas ni asteriscos de menú; sin emojis en exceso.
- **Topes** [Propuesta]: máx. 12 turnos del paciente o 30 min por conversación; tope mensual de conversaciones (como
  `AI_RECOVERY_MONTHLY_LIMIT`); al tope → pasar a persona.
- **El paciente calla**: el cierre por inactividad de siempre.

### Qué motivos toma el asistente [Propuesta]

| Grupo | Motivos | Qué hace |
|---|---|---|
| Pidió ayuda | `paciente_pidio_asesor` | Conversa; puede agendar (meta 4); persona si lo pide y hay asesor |
| Dudas de la orden | `cups_no_validos`, `cups_posible_mala_lectura`, `ocr_sin_codigo`, `ocr_lecturas_fallidas`, `ocr_pidio_agente`, `emg_pidio_agente` | Aclara con el paciente (otra foto, qué dice el papel), decide el código según «Dudas de la orden» y devuelve al bot |
| Dudas de la orden (más) | `ocr_json_invalido`, `cantidad_fuera_de_rango`, `agrupacion_vacia`, `particular_sin_orden` | Igual que arriba (aclara y devuelve o pasa a persona) |
| No sabe contestar | `max_reintentos`, `ia_recuperacion_agotada` | Entiende qué quiere y devuelve al bot en el paso |
| SIAU | `siau` | Escucha y recoge el caso; pasa a persona con el resumen (no resuelve quejas) |
| Siempre humano | `bloqueo_sanitas`, `sin_convenio`, `poliza`, `entidad_soat`, `particular_liga`, `medicamentos_error`, `medicamento_endovenoso`, `sin_entidades`, `entidad_no_resuelta`, `consolidacion_emg_fallida`, `estudio_sueno`, `resultados_nombre_distinto`, `dato_agente_rechazado`, `bot_desactivado`, las de notificaciones y las de reprogramar | Escalación de hoy, sin asistente |

## Pasar a una persona [Dueño + Propuesta]

Antes de pasar a persona (a la tercera vez, al pedirlo el paciente o cuando el asistente no puede) se validan horario y
asesores disponibles (`availability` y el horario vigente). [Dueño]
- Hay asesor: se escala como hoy, con el resumen del asistente.
- No hay asesor y la próxima apertura cae dentro de ~20 h desde el último mensaje del paciente: se le ofrecen seguir con el
  asistente, volver al bot o quedar en cola para la apertura. [Dueño: las dos primeras; la cola es propuesta]
- No hay asesor y la apertura queda más lejos (fin de semana, festivo): solo asistente o bot. Néctar solo deja escribir
  dentro de las 24 h desde el último mensaje del paciente; una cola más larga dejaría al paciente sin respuesta posible.
- Si eligió esperar y la cola vence o el asesor no responde (hoy: pregunta de retoma «Intentar de nuevo» / «Menú
  principal»), la retoma ofrece también el asistente. Nadie queda esperando sin salida.

Qué dice `availability` (Néctar, verificado por nectar-4e): `{"available", "reason"}` con `escalation_disabled`,
`no_team`, `available`, `out_of_hours`, `none_connected`. `available` = alguien conectado y en franja que «puede recibir»,
SIN mirar su carga: un asesor al tope cuenta como disponible. Por eso «hay asesor» no promete respuesta pronta (el 15-dic,
13 de 18 sin respuesta estaban asignados a alguien conectado), y la pieza que más pesa es la retoma al vencer la cola o
no responder el asesor. Señal «hay alguien libre ahora» (`has_free_capacity`): campo nuevo opcional que Néctar consulta
con el dueño para su plan; no se da por existente.

Paciente que pide «asesor» con asesor disponible: dos botones, «Asistente virtual (ahora mismo)» y «Esperar a una persona»;
sin asesor, entra directo al asistente. [Propuesta, pendiente de que el dueño lo confirme]

## Dudas de la orden

El dueño autoriza que el asistente decida el código cuando está seguro. [Dueño] «Seguro» no es lo que el modelo dice de sí
mismo, sino que se cumplan TODAS: [Propuesta]

1. **La segunda lectura elige un candidato de la duda** (cambiado por el dueño el 2026-12-15): solo en
   `cups_posible_mala_lectura` con un solo procedimiento en la orden, la segunda lectura con un modelo superior de otro
   proveedor (Claude, `AI_AGENT_ORDER_MODEL`) es segura y su código es uno de los candidatos que VALIDATE_OCR halló para
   esa duda (los códigos de la nota del agente; `ai_agent_order_candidates`). Puede ser distinto del de OpenAI. Antes se exigía el MISMO código de OpenAI: casi nunca decidía, porque la duda existe justo porque ese
   código falló las reglas del catálogo. Sin candidatos (p. ej. la guarda de contradicción), o si Claude repite el
   código de OpenAI que falló, va a persona. La foto (`ocr_order_url`) y los candidatos se conservan solo mientras el
   asistente atiende ese caso y se borran al salir (excepción acotada al invariante de VALIDATE_OCR).
2. **Ese código pasa las reglas del catálogo de hoy**: activo; sin contradicción explícita con el nombre leído
   (`CupsNamesConflict`: contraste, lado, región, nivel, primera vez/control…); misma especialidad; y el nombre leído es
   el MISMO procedimiento que el del catálogo de ese código (`CompareCupsNames` = igual, el criterio con que VALIDATE_OCR
   corrige): si solo se parecen por prefijo (singular/plural, bilateral/unilateral) es duda y va a persona.
3. **No es un caso que el dueño reservó para personas**: la lectura con diagnóstico escrito junto al nombre «NUNCA se
   asigna» (CLAUDE.md, ronda 8). Sigue igual salvo que el dueño lo cambie. [Dueño: pendiente de confirmar]

Si se cumple, el asistente devuelve al bot con el código por el campo de CUPS del menú de retorno (el mismo que usa el
asesor; `services.AgentCupsQuantityProblem` sigue aplicando). Si no, pasa a persona con los candidatos.

Nota: el diseño del agente de voz dice «la IA conversa; el bot decide» y no elige códigos. Este diseño lo cambia SOLO en
el chat y SOLO con las tres condiciones; la voz no cambia.

## Refutación final contra el código (2026-12-15)

Revisado contra `main` 6a1a86a; cada punto corrige o precisa el diseño:

1. **Orden en `escalateHandler`** (`handlers/escalation.go`): corte `__resume__` → tope de 3 → recuperación IA →
   disponibilidad (`HasAvailableAgentsFor`) → escalar. El asistente entra después del tope y ANTES de la recuperación IA y
   de la disponibilidad. Con el asistente activo para ese motivo, la recuperación IA NO corre (sería dos IA seguidas
   ante el mismo tropiezo); sin asistente (apagado, motivo no elegible, tercera vez) sigue como hoy. [Propuesta]
2. **Devolver al bot = el mismo camino que el asesor.** El retorno no vive en la máquina sino en el worker
   (`worker.AgentCommand` → `applyAgentReturn`, `internal/worker/agent_return.go`: validación, comandos de CUPS y
   orden, rechazo con re-escalación). La acción `devolver_al_bot` construye un `AgentCommand` (valor del menú y
   valores v1) y lo encola como un aviso de devolución más; no hay un segundo validador. Un rechazo
   (`reescalateRejectedAgentInput`) vuelve al asistente con el motivo en vez de re-escalar, contando como un intento.
3. **Interceptores en `AI_AGENT`** (`statemachine/interceptors.go`): las palabras de escalación, «ayuda», «menú», el
   título de botón escrito (`typed_reply`) y la recuperación IA NO deben actuar como en un paso del flujo. En `AI_AGENT`:
   «asesor/persona/humano» = la acción pasar a persona (con su validación de disponibilidad, no una escalación nueva);
   «menú» = salir al menú (válvula del paciente, se mantiene); lo demás va al asistente. El tope de 3
   (`EscalationCapInterceptor`) sigue primero.
4. **Plazo del turno**: cada mensaje del paciente se procesa bajo el candado por teléfono y con el plazo del turno; una
   respuesta del modelo con acciones puede tardar. Tope por turno del asistente (p. ej. 25 s y 4 acciones); al pasarlo,
   el asistente responde con lo que tenga o pasa a persona. El valor exacto se mide en
   fase 0. [Propuesta]
5. **`availability` no mide carga** (ver «Pasar a una persona»): la protección real es la retoma al vencer la cola o no
   responder el asesor (`worker/escalation_retake.go`, `ESCALATION_RETAKE`), que gana la opción del asistente.
   `has_free_capacity` llegará en el plan de Néctar (aprobado por el dueño, sin fecha).
6. **Contador por paso**: se guarda en el contexto de la sesión (`ai_agent_entries`, JSON paso→veces, y el total); el
   paso es el estado previo a la escalación (`preState`), el mismo que el menú de retorno.
7. **Foto de la orden**: el invariante de VALIDATE_OCR (`cups_resolve.go`) se conserva; la URL se copia a una clave
   propia del asistente (`ai_agent_order_url`) solo cuando el motivo es de orden, y se borra al salir de `AI_AGENT`.

## Datos

Migración nueva (siguiente libre al crear):

- `ai_agent_conversations`: id, sesión, contacto (enmascarado a los 30 días), inicio, fin, motivo de entrada, paso de
  origen, desenlace (`devuelto_al_bot`, `persona`, `cita_creada`, `terminado`, `tope`, `humano_tomo`), turnos, tokens y
  costo estimado.
- `ai_agent_actions`: una fila por acción con nombre, resultado y milisegundos. Sin argumentos con datos del paciente.
- Eventos en `flow_events` (flujo `asistente`): `entered`, `returned_to_bot`, `handed_to_person`, `booking_success`,
  `cap_reached`, `human_took_over`, `code_decided` (sin el código si es de diagnóstico).
- Consulta interna `GET /api/internal/ai-agent/summary?from&to` para medir: entradas por motivo, desenlaces, tiempos.

Privacidad: el contexto del modelo se arma por turno y no se guarda; los logs siguen la redacción de siempre. El dueño
autoriza enviar el chat y la foto de la orden a Anthropic además de OpenAI (2026-12-15). [Dueño]

## Configuración

| Variable | Por defecto | |
|---|---|---|
| `AI_AGENT_ENABLED` | `false` | Interruptor general (hasta que exista el de Néctar) |
| `AI_AGENT_REASONS` | los de la tabla | Motivos que toma; vacía = ninguno |
| `AI_AGENT_BOOKING_ENABLED` | `false` | Fase 2: agendar con «pidió asesor» |
| `ANTHROPIC_API_KEY` | — | Clave de Anthropic (solo en el `.env`, nunca en el repo) [Dueño] |
| `AI_AGENT_MODEL` | — | Modelo de la conversación (candidato: Claude Sonnet 5.5) [Dueño: en variable] |
| `AI_AGENT_ORDER_MODEL` | — | Modelo de la segunda lectura de la orden [Dueño: en variable] |
| `AI_AGENT_ORDER_CHAT_MODEL` | vacía = `AI_AGENT_MODEL` | Modelo de la CONVERSACIÓN cuando el motivo es una duda de la orden (`orderReasons`); los demás motivos siguen con `AI_AGENT_MODEL`. Fijo por conversación (sale del motivo). No es `AI_AGENT_ORDER_MODEL` (la lectura de la imagen) [Dueño, 2026-12-16] |
| `AI_AGENT_MAX_ENTRIES` | 6 | Entradas al asistente por sesión |
| `AI_AGENT_MAX_TURNS` / `AI_AGENT_MAX_MINUTES` / `AI_AGENT_MONTHLY_LIMIT` | 12 / 30 / — | Topes |

Configuración a medias = apagado con un error al arrancar (como el IVR). `/health` publica `ai_agent` (`off`/`on`).

## Horario [Propuesta]

El asistente contesta a cualquier hora; fuera del horario de atención **no agenda** (misma regla que WhatsApp y que la
voz) pero sí aclara dudas, recoge el caso y devuelve al bot o deja el caso listo para la mañana.

## Modelo de IA [Propuesta]

Conversación: Claude Sonnet 5.5 de partida. Segunda lectura de la orden: un modelo superior de Claude, de otro proveedor
que la primera (OpenAI), para que las dos lecturas sean independientes. [Dueño] La fase 0 mide calidad y costo real por
conversación antes de encender; los modelos se cambian por variable. Interfaz de proveedor intercambiable; el ciclo de
turnos se programa en el bot (sin plataformas de agentes de terceros).

## Puesta en marcha

- **Fase 0 — medición**: banco de 30–50 conversaciones de referencia por motivo (inventadas a partir de los casos
  reales, sin datos de pacientes); el asistente corre contra la máquina en local (harness e2e) y se mide: devoluciones
  correctas, pases a persona, nada inventado.
- **Fase 1 — retomar**: dudas de la orden, «no sabe contestar» y SIAU (recoger). Se enciende con pocos motivos y se
  amplía. Sin agendar.
- **Fase 2 — pidió asesor**: segunda Machine y agendar (`AI_AGENT_BOOKING_ENABLED`). Comparte la segunda Machine con la
  etapa 2 de la voz.
- **Néctar**, en paralelo: su plan (interruptor, etiqueta, «Tomar», métricas) y el Plan 62.

## Pruebas

- El validador del menú de retorno con lo que pide el modelo (opción inexistente, dato rechazado, paso que cambió).
- Carrera con el humano: `/state` dice «tomado» entre dos envíos → el asistente calla.
- «Persona» con asesor disponible → escala en ese turno.
- Topes por conversación y mensual.
- Dudas de la orden: las tres condiciones, una por una, deciden o pasan a persona.
- Ninguna frase de cita creada sin `BOOKING_SUCCESS`.

## A criterio de quien construye

Textos exactos, formato de las instrucciones del modelo, cómo se recortan los mensajes del contexto, y el detalle del
bucle de turnos, respetando las antimetas y los topes.
