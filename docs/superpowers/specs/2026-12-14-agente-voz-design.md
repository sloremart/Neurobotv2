# Agente de voz con IA para agendar citas — diseño (etapas 1 y 2)

Fecha: 2026-12-14. Rama: `feat/agente-voz` (desde `main`). Estado: aprobado por el dueño el 2026-12-14.

Marcas: **[Dueño]** = decidido por el dueño. **[Propuesta]** = criterio de quien escribe, corregible al revisar.

## Por qué

El 324 (número nuevo de Neuro) se desvía a un número comprado en Telnyx. Allí contesta un agente de voz con IA que agenda
citas. El objetivo es dejar de depender de Bird para la voz mientras Néctar integra canales de voz, y que quien llama
pueda agendar sin esperar a un asesor.

## Metas

1. Contestar todas las llamadas del 324, decir que es un asistente con IA y resolver el agendamiento. [Dueño]
2. Etapa 1: pasar al paciente a WhatsApp, listo para continuar con su cita. [Dueño]
3. Etapa 2: agendar, confirmar y cancelar por voz a pacientes ya registrados. [Dueño]
4. Las dos etapas van una tras otra: la 2 se enciende apenas la 1 esté probada. Un solo diseño y una sola base. [Dueño]
5. Cambiar Telnyx por ElevenLabs o por un desarrollo propio sin tocar las reglas ni las acciones de agendar. [Dueño]

## No metas

- Escalar a un humano dentro de la llamada (espera a la voz de Néctar). [Dueño]
- Registrar pacientes nuevos por voz: van a WhatsApp.
- Reprogramar, entregar resultados, SIAU o aplicación de medicamentos por voz.
- Exámenes con preguntas médicas por voz: van a WhatsApp. [Dueño]
- Implementar ahora el adaptador de ElevenLabs o el propio. Solo se deja el sitio preparado y probado.
- Cambiar el IVR de recordatorios ni el flujo de WhatsApp que ve el paciente.

## Antimetas (fallaría aunque funcione)

- Decir «quedó agendada», «confirmada» o «cancelada» sin que esté aplicado en SIESA.
- Agendar por voz algo que WhatsApp habría rechazado (convenio, tope MRC, bloqueo Sanitas, cita repetida).
- Que la IA elija un código, un precio, una fecha o una regla. La IA conversa; el bot decide.
- Revelar datos de un paciente a quien no probó ser esa persona.
- Que el nombre o el formato de un proveedor aparezca fuera de su adaptador.

## Caminos considerados

| | Camino | A favor | En contra |
|---|---|---|---|
| **1** | **Telnyx AI + bot detrás (elegido por el dueño)** | Mismo proveedor de la cuenta y el número; lo más rápido; ≈US$0,06/min más telefonía | Hay que probar cédulas y códigos dictados |
| 2 | ElevenLabs por SIP + bot detrás | Voz más natural | Otro contrato y otra empresa con datos de pacientes |
| 3 | El bot lleva audio y modelo | Control total | Mucho más trabajo; el audio pasaría por el servidor y el túnel |

Reutilizar las reglas: hoy viven dentro de los handlers de WhatsApp (`internal/statemachine/handlers`), no en los
servicios. Se descartó copiarlas (dos versiones del tope MRC) y se descartó extraerlas a servicios ahora (refactor grande
del flujo en producción). Se elige **ejecutar los mismos handlers con una segunda `sm.Machine`**: `Machine.Process`
calcula el resultado sin enviar nada.

## Arquitectura

```
 Paciente ─► 324 ─(desvío)─► número Telnyx
                                  │
        ┌─────────────────────────▼──────────────────────────┐
        │ ADAPTADOR (intercambiable)                         │
        │  providers/telnyxai   ← se construye ahora         │
        │  providers/elevenlabs ← después, si se quiere      │
        │  providers/propio     ← después, si se quiere      │
        │  contesta, graba, conecta la IA, traduce peticiones│
        └─────────────────────────┬──────────────────────────┘
                                  │ interfaz voiceagent.Agent
        ┌─────────────────────────▼──────────────────────────┐
        │ NÚCLEO internal/voiceagent (no conoce proveedores) │
        │  instrucciones · catálogo de acciones · llamada    │
        │  identificación · paso a WhatsApp · auditoría      │
        └──────────┬───────────────────────────┬─────────────┘
                   │                           │
        ┌──────────▼───────────┐   ┌───────────▼────────────┐
        │ flow: segunda Machine│   │ notifications:         │
        │ con los MISMOS       │   │ plantilla + botón →    │
        │ handlers de WhatsApp │   │ sesión de WhatsApp     │
        └──────────┬───────────┘   └───────────┬────────────┘
                   ▼                           ▼
             servicios → SIESA              Néctar
```

### Paquetes

```
internal/voiceagent/
  agent.go        interfaz Agent y tipos neutros
  catalog.go      acciones y esquema de argumentos (JSON Schema), por etapa
  instructions.go instrucciones de la IA, por etapa (en el repo, no en el portal del proveedor)
  service.go      candado por llamada, token del paso, auditoría, plazos
  identify.go     verificación del paciente (etapa 2)
  handoff.go      paso a WhatsApp
  flow/           segunda Machine: ejecuta pasos y arma la pregunta hablada
  agenttest/      pruebas de contrato para adaptadores y simulador por texto
  providers/telnyxai/
cmd/server/voice_wiring.go   ÚNICO lugar que elige proveedor (VOICE_AGENT_PROVIDER)
```

Un test de imports impide que `voiceagent`, `flow` o `agenttest` importen `telnyx` o `providers/*`.

### La interfaz

```go
// Agent es lo que el núcleo ofrece. Todo adaptador lo llama; el núcleo nunca llama al adaptador.
type Agent interface {
    Start(ctx context.Context, c CallStart) (Briefing, error)
    Do(ctx context.Context, callID string, a Action) (Reply, error)
    End(ctx context.Context, callID string, e CallEnd) error
}

type CallStart struct {
    Provider, CallID string
    CallerPhone      string // E.164; "" si no llegó o es el número desviado
    StartedAt        time.Time
}
type Briefing struct {
    Greeting     string
    Instructions string
    Actions      []ActionSpec  // nombre, descripción, JSON Schema, plazo, ¿lenta?
    MaxDuration  time.Duration
    Token        string        // secreto de ESTA llamada
}
type Action struct { Name string; Args json.RawMessage }
type Reply struct {
    Status  string   // ok | retry | go_whatsapp | finished | error
    Say     string   // lo que hay que decir; si trae hechos, se dicen tal cual
    StepID  string   // paso abierto; hay que devolverlo en responder_paso
    Options []Option // {ID, Label}: las únicas respuestas válidas
}
type CallEnd struct { EndedAt time.Time; Cause string }
```

Aparte de `Agent`, `Service.LinkConversation(ctx, callID, conversationID)` guarda el id de la conversación del proveedor (para borrar su transcripción); solo lo llama el adaptador que la tenga, al encender la IA o hasta 5 minutos después de colgar.

El núcleo no tiene dependencia de salida hacia el proveedor: colgar, grabar y hablar son del adaptador. Por eso cambiar de
proveedor es escribir un paquete en `providers/` y una línea en `voice_wiring.go`:

| Responsabilidad | Telnyx (ahora) | ElevenLabs (después) | Propio (después) |
|---|---|---|---|
| Recibir la llamada | Call Control: `answer` | Troncal SIP del mismo número | Call Control + audio en streaming |
| Entregar instrucciones y acciones | `ai_assistant_start` con `assistant` sobrescrito | Configuración del agente por su API | Se pasan al modelo en cada turno |
| Pedir una acción | Webhook tool → `Do` | Server tool → `Do` | Llamada directa en Go a `Do` |
| Grabación y fin | Eventos de Call Control | Su webhook de fin de llamada | Propio |

## Adaptador de Telnyx

- **El bot contesta y luego enciende la IA.** Aplicación de Call Control propia, distinta de la del IVR, con webhook
  `POST /api/webhooks/telnyx/agent` (misma firma Ed25519, `telnyx.VerifyWebhook`). `internal/ivr` no se toca: no atiende
  llamadas entrantes (ignora `call.initiated`), y mezclar las dos en una aplicación cruzaría sus eventos.
- Secuencia: `call.initiated` entrante → cupo libre → `Start` → `answer` → grabación → `ai_assistant_start` con
  instrucciones, saludo, acciones y español. Devuelve `conversation_id`, que se guarda.
- Acciones: `POST /api/webhooks/voice-agent/telnyx/{token}/{accion}`. Exige el secreto compartido en un encabezado
  (secreto de integración de Telnyx) **y** el token de la llamada viva (32 bytes aleatorios; muere al colgar). Fallo → 401.
  La ruta no se registra en logs con el token.
- El secreto se compara en tiempo constante. Cuerpo máximo 64 KiB.
- Plazo por acción 20 s (Telnyx admite hasta 60 s); las que leen o escriben SIESA dicen «un momento, por favor» mientras.
- Teclado: Telnyx entrega las teclas como texto de la conversación; sirve para cédula, fecha y código.
- Corte duro a los `VOICE_AGENT_MAX_MINUTES`, avisando un minuto antes.
- Sin cupo, o si la IA no enciende: frase fija con el teléfono alterno y colgar. Nunca silencio.
- Grabación: reutiliza `ivr.RecordingService` y `ivr_recordings` (Telnyx 30 días, servidor 365). Para eso la interfaz que
  usa queda en el paquete que la consume; el adaptador recibe el servicio ya armado.

## La conversación

La IA solo tiene estas acciones. No hay ninguna que reciba texto libre para SIESA.

| Acción | Etapa | Argumentos | Qué hace |
|---|---|---|---|
| `pasar_a_whatsapp` | 1 | teléfono o «el que llama», motivo | Envía la plantilla |
| `identificar_paciente` | 2 | tipo y número de documento, fecha de nacimiento | Verifica contra SIESA |
| `iniciar_agendamiento` | 2 | — | Confirma la entidad y pide la orden |
| `registrar_orden` | 2 | lista de {código, nombre, cantidad} | Valida y pide «¿es correcto?» |
| `ver_citas` | 2 | — | Lista las próximas citas |
| `responder_paso` | 2 | `paso`, `opcion` | Elige una de las opciones del último paso |

`responder_paso` es el corazón: el bot devuelve un paso con opciones cerradas y la IA solo puede devolver una de ellas.

- El `paso` es de un solo uso. Repetir la misma respuesta (reintento de red) devuelve el resultado guardado, sin ejecutar
  otra vez: así un reintento no crea dos citas. Otra opción para un paso ya usado devuelve el paso vigente.
- Un candado por llamada serializa las acciones.
- Si SIESA tarda más que el plazo, la acción sigue en segundo plano y responde «sigo registrándola». La repetición entrega el
  resultado real. Si la llamada termina antes, el resultado queda en la auditoría.

### Inicio (las dos etapas)

1. «Hola, soy el asistente virtual con inteligencia artificial de Neurodx. Esta llamada se graba. ¿En qué te ayudo?» [Propuesta]
2. Si quiere agendar, ofrece seguir por WhatsApp o por voz [Dueño]; en la etapa 1 solo WhatsApp.
3. Otro tema: resultados y SIAU → WhatsApp o teléfono alterno. Confirmar o cancelar: igual en la etapa 1; por voz en la 2.
4. Emergencia médica: indica llamar al 123 y termina. Nunca da consejo médico. [Propuesta]

### Etapa 1 — paso a WhatsApp

**No identifica al paciente ni lleva datos suyos.** [Propuesta] WhatsApp ya pide entidad, régimen y documento, y con eso calcula
el contrato. Llevar la identidad ahorraría dos preguntas, pero una cifra mal oída en el teléfono entregaría a un extraño una
sesión a nombre del paciente, y saltarse la entidad dejaría un contrato viejo. Además, la llamada dura menos.

1. Teléfono: si llegó el celular de quien llama, «¿te escribo al WhatsApp que termina en 45 67?»; si no, lo pide y lo
   repite. Si llega el propio 324 o un fijo, cuenta como «no llegó».
2. `SendProactiveTemplate` con la plantilla nueva `seguir_cita_llamada` (la registra el dueño en Meta):
   «Hola. Como pediste en tu llamada, sigamos por aquí con tu cita.» Botón: **«Seguir con mi cita»**.
   El título no puede ser «Continuar»: ese texto ya es un botón del flujo y se confundiría al traducirlo.
3. **No crea un pending.** Solo cabe uno por conversación y `RegisterPending` pisa el anterior: borraría un recordatorio de cita
   en espera, y quien llama suele hacerlo justo por ese recordatorio. El título se traduce al payload `voz_seguir`, que se
   atiende antes de mirar los pendings y no los consume.
4. Al tocar el botón, según la sesión de ese contacto:
   - sin sesión, o en un menú → primer paso de agendar (`startAgendarFlow`), pasando por el control de horario;
   - en mitad de otro trámite → no se corta: se repite el último mensaje del bot;
   - escalada a un asesor → no hace nada; el asesor ve el mensaje.
   El paciente sigue hasta enviar la foto de la orden, con el registro incluido si es nuevo.
5. La IA dice lo que de verdad pasó:

| Resultado del envío | Qué dice |
|---|---|
| Enviada (también si ya había conversación con el bot) | «Ya te escribí. Toca el botón para seguir.» |
| Conversación abierta con un asesor | «Ya tienes una conversación con un asesor en WhatsApp; escríbele por ahí.» |
| En duda (`ErrOpenInDoubt`) | «Debería llegarte en un momento; si no, escríbenos al WhatsApp …». No se reenvía |
| Rechazada o sin WhatsApp | Pide otro número una sola vez; luego teléfono alterno |

Máximo 2 envíos por llamada. Sin puente de Néctar la acción no existe y el agente no se enciende.

### Etapa 2 — identificación [Propuesta]

- Tipo y número de documento, y fecha de nacimiento. La cédula y la fecha se pueden marcar. La IA repite el número antes de
  consultar.
- Es más estricta que WhatsApp, que muestra el nombre con solo el documento, porque aquí cualquiera puede llamar.
- Mismo criterio de los resultados: no encontrado y fecha distinta dan el mismo mensaje; 3 fallos en 24 h bloquean 24 h.
  Reutiliza `local.ResultsAttemptsRepo` con claves propias (prefijo `voz:` antes del hash y del teléfono), para que un
  bloqueo de voz no bloquee los resultados de WhatsApp. Usa `RESULTS_HASH_SECRET`.
- Con éxito solo se dice el primer nombre. Al segundo fallo, o si no está registrado, se ofrece WhatsApp.

### Etapa 2 — agendar por voz

Requisitos: paciente registrado, identificado y con la orden a la mano. Si no la tiene, WhatsApp.

1. **Entidad y contrato.** El contrato decide el tope MRC, los bloqueos, el convenio y la tarifa, así que se calcula igual que en
   WhatsApp y no se confía en el guardado. Se lee la entidad registrada; si la confirma y es una EPS con matriz, se pregunta el
   régimen, y en Sanitas se confirma el municipio. Con eso corre la misma función (`routeAfterContactInfo`, accesible para
   `flow`). Entidad o municipio distintos, o sin convenio activo → WhatsApp. `CHECK_ENTITY` no sirve aquí: no recalcula el contrato.
2. **Orden dictada** [Dueño]: código + nombre + cantidad, sin ver la orden. Máximo 3 procedimientos; más → WhatsApp. [Propuesta]
   - Coincidencia entre código y nombre, más estricta que la de la foto porque no hay imagen que revisar. Función nueva en
     `services`, que exige todo esto: código activo del catálogo; sin contradicción (`CupsNamesConflict`); misma
     especialidad y, si se dice, misma modalidad; y el nombre dictado comparte con el del catálogo al menos
     `minCandidateScore` de sus palabras de búsqueda.
   - No coincide → se pide repetir una vez; a la segunda, WhatsApp. Nunca se corrige ni se adivina un código.
   - Se escribe `ocr_cups_json` y se ejecuta `VALIDATE_OCR` sin lector de imágenes ni modelo. «¿Es correcto?» lee el nombre
     **completo del catálogo** y la cantidad: ahí el paciente oye el lado, la región o el contraste que no mencionó.
3. **Reglas.** Desde ahí corren los pasos de siempre: agrupación, cita repetida, consulta previa, tope MRC, edad, convenio.
4. **Contraste y sedación.** Si el nombre del catálogo dice contraste, «simple y con contraste» o no queda claro, o es de sedación
   → WhatsApp **sin preguntar**: los pasos actuales no deducen el contraste del nombre, y un «no» del paciente saltaría las
   preguntas de riñón y embarazo. En los demás TAC y resonancias se preguntan los dos; «sí» a cualquiera → WhatsApp.
5. **Horarios:** 3 por vez [Dueño: 2 o 3]. «Más opciones» sigue con los demás de la búsqueda y luego con la página
   siguiente. «Ninguno me sirve» → ofrece la lista de espera de siempre. Solo se excluyen
   de avisos futuros los horarios **leídos**. El teléfono del aviso se confirma como en la etapa 1 (el que llama o el de SIESA).
6. **Confirmación:** lee procedimiento, médico, fecha, hora y sede, y pregunta «¿la agendo?». El «sí» es `CONFIRM_BOOKING`,
   que en una cita nueva crea directamente, como en WhatsApp.
7. **Resultado:** solo tras `BOOKING_SUCCESS`. Lee dirección y preparación (el texto de la base, sin enlaces) y que llegue 30
   minutos antes con documento y orden. El recordatorio del día antes sale por WhatsApp como siempre.
8. **Rechazo definitivo** (edad, cita repetida): dice el motivo y sigue o termina. No pasa a WhatsApp, donde lo rechazarían igual.
9. Horario tomado mientras tanto → lo dice y busca de nuevo. Otro procedimiento en la orden → sigue con él.

### Etapa 2 — confirmar y cancelar

- `ver_citas` usa los pasos de «Mis citas» y lee las próximas, de 3 en 3.
- Confirmar: elegir la cita y un «sí». Cancelar: elegir la cita, oír cuál es y un segundo «sí» expreso.
- Reprogramar → WhatsApp.
- Los handlers escriben hoy el canal `whatsapp` fijo en la confirmación y el motivo. Pasan a leerlo del contexto
  (`canal_origen`, vacío = WhatsApp, igual que hoy); la voz escribe `voz`. `confirmation_log.channel` admite `voz`.
- Se cierran los recordatorios pendientes de esas citas (método público nuevo sobre `resolveOtherPendings`), para que la
  tarea de las 13:00 no llame a quien ya respondió. Cancelar avisa a la lista de espera como siempre.

### La segunda Machine (`flow`)

- Registra los mismos handlers de identificación, entidad, orden, validación, horarios y citas, **sin** interceptores de
  texto ni recuperación IA. Antes de usarla se comprueba que registrar dos veces no altera los menús globales del agente.
- Reemplaza `ESCALATE_TO_AGENT` por «pasar a WhatsApp» (conserva el motivo) y `ASK_MEDICAL_ORDER` por «esperar la orden dictada».
- Lista cerrada de pasos que sabe hablar: `CONFIRM_MUNICIPALITY`, `CONFIRM_OCR_RESULT`, `ASK_CONTRASTED`, `ASK_SEDATION`,
  `SHOW_SLOTS`, `CONFIRM_BOOKING`, `OFFER_WAITING_LIST`, `SLOT_SEARCH_RETRY` y los de «Mis citas».
  `MAIN_MENU` y `TERMINATED` son finales: se dice el motivo. **Cualquier otro paso interactivo → WhatsApp.** Un paso nuevo en
  WhatsApp nunca rompe la voz.
- El texto hablado se arma con los datos del contexto, no limpiando el mensaje de WhatsApp (asteriscos, emojis, enlaces).
- La sesión de voz es un `session.Session` en memoria que **no** entra a la tabla `sessions`: ocuparía el cupo único del
  teléfono y chocaría con un WhatsApp activo. Tras cada acción se guarda completo en `voice_agent_calls`.
  Su id es `voz-` + 32 hexadecimales (cabe en los 36 de `session_id`): los eventos que ya emiten los handlers quedan bajo `sess:voz-…` y se distinguen de los de WhatsApp.
- Si se pasa a WhatsApp a mitad de camino, allí empieza de nuevo: la orden se lee en la foto.

## Datos

Migración 054 (siguiente libre; verificar al crear):

- `voice_agent_calls`: `call_id` (PK), `provider`, `conversation_id`, teléfono, inicio, fin, etapa, paso abierto, último
  resultado, contexto (JSON), desenlace, motivo, citas creadas/confirmadas/canceladas.
- `voice_agent_actions`: una fila por acción con nombre, estado y milisegundos. Sin argumentos.
- `voice_agent_handoffs`: una fila por WhatsApp enviado, con la conversación y cuándo se aceptó o se cerró.
- `confirmation_log.channel`: más `voz`.

Privacidad: el contexto se borra a las 24 h de terminar y el teléfono se enmascara a los 30 días. Logs y eventos sin
documento, fecha, nombre ni lo dictado. Sin copia local de la transcripción; la de Telnyx se borra a los 30 días.

Eventos propios en `flow_events`, traza `sess:voz-…`: `call_started`, `identified`, `identification_failed`, `handoff_sent`,
`handoff_accepted`, `handoff_failed`, `order_mismatch`, `booking_success`, `appt_confirmed`, `appt_cancelled`,
`call_ended` (con desenlace). En SIESA la cita queda como creada por el bot y suma a sus
totales; que fue por voz se sabe por `voice_agent_calls`. Los embudos de WhatsApp del dashboard deben excluir `sess:voz-` (cambio
aparte en ese repo, antes de encender la etapa 2).

Consulta interna: `GET /api/internal/voice/calls?from&to` y `/summary`, con las reglas de `/ivr/calls`.

## Configuración

| Variable | Por defecto | |
|---|---|---|
| `VOICE_AGENT_PROVIDER` | vacía = apagado | `telnyx`; otro valor tumba el arranque |
| `VOICE_AGENT_BOOKING_ENABLED` | `false` | Enciende la etapa 2 |
| `VOICE_AGENT_MAX_CONCURRENT` | 5 | Llamadas a la vez |
| `VOICE_AGENT_MAX_MINUTES` | 10 | Corte duro |
| `VOICE_AGENT_FALLBACK_PHONE` | — | Teléfono alterno que dicta (voz de Bird) |
| `VOICE_AGENT_WHATSAPP_NUMBER` | — | WhatsApp que dicta |
| `VOICE_AGENT_TEMPLATE_PROJECT_ID` | — | Clave de la plantilla en `NECTAR_TEMPLATE_NAMES` |
| `VOICE_AGENT_FORWARDED_NUMBERS` | — | El 324 y otros que no son el paciente |
| `TELNYX_AGENT_CONNECTION_ID`, `TELNYX_AGENT_ASSISTANT_ID`, `TELNYX_AGENT_TOOL_SECRET`, `TELNYX_AGENT_VOICE`, `TELNYX_AGENT_MODEL` | — | Solo del adaptador |

Configuración a medias = agente apagado y un error al arrancar, sin valores (como el IVR). `/health` publica
`voice_agent` (`off`, `telnyx`). El IVR y el agente son independientes: se puede tener uno sin el otro.

## Horario

Solo se agenda en horario de atención. [Dueño, 2026-12-14] Es la misma regla de WhatsApp, que fuera de horario no ofrece agendar: el agente contesta siempre, pero fuera de horario y en
festivos (`cfg.Hours()`) informa el horario y no agenda ni pasa a WhatsApp. Confirmar y cancelar sí, a cualquier hora. [Propuesta]

## Modelo de IA [Propuesta]

El modelo solo conversa y elige acciones; no decide reglas. Es configuración del adaptador (`TELNYX_AGENT_MODEL`), no del núcleo.
Se elige midiendo con las conversaciones de referencia, no por catálogo. Datos de las páginas de cada proveedor al 2026-12-14:

| Camino | Candidatos a medir | Costo publicado |
|---|---|---|
| Telnyx AI | `zai-org/GLM-5.2` (recomendado para muchas acciones) y `zai-org/GLM-5.3-Flash` (el de por defecto) | US$0,05/min de voz + modelo por tokens + telefonía |
| ElevenLabs | Claude Haiku 5.5 y Gemini 3.8 Flash; no publica uno recomendado para acciones | US$0,08/min + modelo + telefonía |
| Propio | `gpt-realtime-2.1` y `gpt-realtime-2.1-mini` (voz a voz) | Por tokens de audio + telefonía; las teclas las recoge el bot |

Voz a texto en Telnyx: `deepgram/flux` en español, que Telnyx recomienda cuando se dictan números; se compara con `deepgram/nova-3`.

## Puesta en marcha

**Fase 0 — prueba corta, antes de construir.** Código desechable, sin SIESA. Responde:

1. Operador del 324: si conserva el número de quien llama, cuántos desvíos a la vez y cuánto cuestan.
2. Telnyx: número colombiano con voz entrante, documentos, llamadas simultáneas, duración máxima, costo real por minuto.
3. Telnyx AI: voz en español aceptable, grabar con la IA encendida, cómo firma sus webhooks y cómo borrar conversaciones.
4. Comprensión: 20 llamadas desde Claro, Movistar y Tigo, con 3 personas. Se sigue si la cédula y el código quedan bien tras
   repetirlos en 18 de 20 dictando y en 20 de 20 marcando, y si las respuestas sin consulta tardan menos de 2 s.

Si falla el punto 4 se prueba la misma guía con ElevenLabs antes de construir el adaptador; el núcleo no cambia.

**Después:** núcleo y simulador → adaptador Telnyx → etapa 1 en el número de Telnyx sin desvío → desvío del 324 → etapa 2
(`VOICE_AGENT_BOOKING_ENABLED=true`) probada primero contra la réplica y luego con llamadas propias.

**Volver atrás:** quitar el desvío del 324. Es lo único que funciona también con el servidor caído; va en la guía de turno.

**Del dueño:** comprar el número, registrar la plantilla, definir el teléfono alterno, ampliar a Telnyx y su modelo el acuerdo
de tratamiento de datos de salud (Ley 1581).

## Pruebas

- **Núcleo:** cada acción con repositorios de prueba; paso repetido no crea dos citas; plazo vencido; tercer fallo de identidad.
- **Paridad:** los mismos casos (MRC lleno, Sanitas con bloqueo, sin convenio, cita repetida) por la Machine de WhatsApp y la de
  voz dan la misma decisión, incluido el contrato calculado para cada EPS, régimen y municipio.
- **Contraste:** todo código del catálogo con contraste o dudoso termina en WhatsApp sin preguntar.
- **Recordatorio en espera:** pasar a WhatsApp no lo borra y sus botones siguen sirviendo.
- **Pasos desconocidos:** todo paso interactivo fuera de la lista termina en WhatsApp.
- **Coincidencia dictada:** pares buenos y malos sobre `testdata/cups_catalog_active.tsv`.
- **Contrato (`agenttest`):** la misma batería para cualquier adaptador: inicio, acción, repetición, token malo, fin. Un adaptador
  falso demuestra que el núcleo funciona sin Telnyx.
- **Simulador por texto:** conversación completa por consola, con el modelo real y sin llamada, para ajustar instrucciones.
- **Conversaciones de referencia (golden) [Propuesta]:** unas 40 en `testdata`, con datos ficticios. Cada una fija lo que dice el
  paciente, las acciones esperadas con sus argumentos, el desenlace y lo que nunca debe decirse; no la redacción. Un modelo no responde siempre
  igual, así que cada una corre 5 veces. Se exige el 100 % en las de seguridad (antimetas, identidad, contraste, emergencia) y
  95 % en las demás. Corren con el simulador al cambiar instrucciones, acciones, modelo o proveedor; no en cada commit, porque
  cuestan. Cada falla real que aparezca en producción se agrega, sin datos del paciente. Miden la conversación; la comprensión del audio
  la miden las llamadas de la fase 0.
- **Integración:** agendar, confirmar y cancelar contra la réplica de SIESA.

## A criterio de quien construye

Nombres internos, redacción exacta de las frases, modelo de IA y voz (según la fase 0), forma de las tablas y formato del
resumen. No queda a criterio: las antimetas, la lista cerrada de pasos y la separación entre núcleo y adaptador.

## Fuentes

[Asistentes de Telnyx](https://developers.telnyx.com/docs/inference/ai-assistants/no-code-voice-assistant.md) ·
[`ai_assistant_start`](https://developers.telnyx.com/api-reference/call-commands/start-ai-assistant.md) ·
[variables](https://developers.telnyx.com/docs/inference/ai-assistants/dynamic-variables.md) ·
[precio](https://telnyx.com/pricing/voice-ai-agents) ·
[números de Colombia](https://support.telnyx.com/en/articles/5464069-colombia-did-requirements) ·
[ElevenLabs con Telnyx](https://elevenlabs.io/docs/eleven-agents/phone-numbers/telephony/telnyx.md)
