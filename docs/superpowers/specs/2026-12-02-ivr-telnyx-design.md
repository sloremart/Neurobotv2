# IVR de recordatorios por Telnyx — diseño (parte 1: IVR clásico con grabación)

Fecha: 2026-12-02. Rama: `feat/ivr-telnyx` (desde `feat/migracion-nectar`). Estado: aprobado por el dueño el 2026-12-02 (incluida la confirmación de la cancelación).

## Por qué

Hoy la llamada IVR de las 13:00 (recordatorio del día antes sin respuesta por WhatsApp) sale por Bird Voice, que cobra el
minuto y además cada ejecución de su flujo. El dueño quiere sacarla de Bird: que la lógica de la llamada la lleve el bot y
pagar solo minutos. Telnyx (Voice API v2 / Call Control) cumple: el bot crea la llamada y la conduce por webhooks.

Volumen medido (réplica local, recordatorios del día antes sin respuesta, un paciente por día): ~1.100 llamadas/mes,
~40 por día hábil, pico 89. Costo esperado con Telnyx: ~US$0,02 por llamada contestada (minuto a celular CO US$0,01 en
bloques de 60 s + US$0,002 Call Control + US$0,002 grabación + voz neural ~US$0,01) → ~US$22/mes.

## Metas

1. Un segundo proveedor de IVR, Telnyx, elegido por configuración; Bird sigue siendo el valor por defecto y no cambia.
2. El mismo momento y los mismos destinatarios que hoy (tarea de las 13:00, `GetPendingForIVR`, una llamada por teléfono,
   candado, kill switch `IVR_NOTIFICATIONS_ENABLED`, lista blanca de pruebas, límite de envíos).
3. Llamada mejorada (decisiones del dueño 2026-12-01/02):
   - aviso de grabación al inicio («Esta llamada puede ser grabada.»);
   - 1 confirma, 2 cancela, cualquier otra tecla o el silencio repite el menú (máx. 2 veces);
   - el bot dice el resultado REAL después de aplicarlo en SIESA (nunca «confirmada» si falló).
4. Grabación de toda llamada contestada, guardada en los DOS lados: Telnyx como respaldo 30 días y el servidor de Neuro
   1 año (plazos aprobados por el dueño), para verificar que se notifica a diario y como respaldo frente a reclamos.
5. Constancia consultable: por día y por paciente o cita, qué llamada salió, si contestó, qué tecla, qué resultado y si
   hay grabación; y escuchar la grabación desde la API interna.
6. Base reutilizable para la parte 2 (agente de voz con IA como extra) sin rehacer nada.

## No metas

- Agente de voz con IA (parte 2, diseño propio; el dueño lo quiere como extra, no por defecto).
- Llamadas entrantes, voz en Néctar, troncal SIP propia, portabilidad.
- Cambiar el flujo de Bird Voice (sigue igual mientras `IVR_PROVIDER=bird`).
- Detección de contestadora (AMD): apagada como hoy. Queda como opción futura (Telnyx la cobra US$0,002/llamada).

## Antimetas (fallaría aunque funcione)

- Cancelar una cita que el paciente no quiso cancelar (tecla accidental, eco, timeout leído como «otra tecla»).
- Decirle al paciente un resultado que no quedó en SIESA.
- Una llamada que suena con el aviso en inglés de Telnyx en producción (cuenta sin KYC): el arranque avisa con un WARN
  mientras `TELNYX_ACCOUNT_VERIFIED` no sea `true` (Telnyx no publica una API que diga el nivel de la cuenta).
- Grabaciones que se pierden porque el enlace de Telnyx venció (10 min) o se borran de Telnyx antes de estar en Neuro.
- Llamar dos veces al mismo paciente por un webhook repetido o un reinicio.

## Restricciones

- Telnyx en producción exige cuenta «Verified» (KYC). Sin ella antepone un aviso en inglés a toda voz y limita a 100
  llamadas/día, 10/hora y 5 simultáneas; Colombia debe estar permitida en el Outbound Voice Profile.
- Cuenta de prueba (Trial, US$5): un solo número verificado como destino, 2 simultáneas, con el aviso en inglés. Sirve para
  probar el flujo completo contra un celular. Falta confirmar que deje marcar a Colombia.
- Webhooks de Telnyx: sin orden garantizado, con duplicados; firma Ed25519 sobre `"{telnyx-timestamp}|{cuerpo crudo}"` con
  la llave pública de la cuenta; tolerancia ±5 min. Reintenta ante 408/429/5xx, no ante otros 4xx.
- `recording_urls` del aviso `call.recording.saved` vencen a los 10 min; después se pide un enlace nuevo con
  `GET /v2/recordings/{id}`.
- Repo público: nada de llaves ni números en el código; todo por `.env`.
- Ley 1581: la grabación lleva aviso al inicio; datos de salud → acceso a grabaciones solo por la API interna con su llave.

## Enfoques considerados

1. **IVR clásico en Telnyx dirigido por el bot (elegido como base).** Lo más barato y predecible; todo el control y la
   evidencia quedan en el bot.
2. **Solo agente de IA.** Más natural pero sin red de seguridad y 3–5× el costo.
3. **IVR primero y la IA encima como modo extra (elegido por el dueño, 2026-12-02).** Esta spec es la parte 1; la parte 2
   arranca sobre la misma llamada de Telnyx (`ai_assistant_start`) y cae al IVR si la IA falla.

## Diseño

### Configuración (`.env`, todas opcionales)

| Variable | Por defecto | Qué hace |
|---|---|---|
| `IVR_PROVIDER` | `bird` | `bird` o `telnyx`; otro valor tumba el arranque |
| `TELNYX_API_KEY` | — | Llave de API v2 (Bearer) |
| `TELNYX_PUBLIC_KEY` | — | Llave pública Ed25519 (base64) para verificar webhooks |
| `TELNYX_CONNECTION_ID` | — | Id de la Call Control Application |
| `TELNYX_FROM_NUMBER` | — | Número de origen (E.164): número verificado de Neuro o número de Telnyx |
| `TELNYX_VOICE` | `AWS.Polly.Mia-Neural` | Voz de `speak`/`gather_using_speak` (probar también `Azure.es-CO-SalomeNeural`) |
| `TELNYX_BASE_URL` | `https://api.telnyx.com` | Solo para pruebas con un stub local |
| `TELNYX_MAX_CONCURRENT` | `2` | Llamadas abiertas a la vez (cuenta nueva: 2; Verified: 10). Subirlo cuando Telnyx suba el límite |
| `TELNYX_ACCOUNT_VERIFIED` | `false` | El operador la pone en `true` cuando la cuenta pasa el KYC; con `false` el arranque da un WARN (no fatal: la cuenta de prueba la necesita) |
| `IVR_RECORDINGS_DIR` | `/data/ivr-recordings` | Carpeta de las grabaciones en el servidor (volumen propio) |
| `IVR_RECORDING_TELNYX_DAYS` | `30` | Días que la copia queda en Telnyx antes de borrarla |
| `IVR_RECORDING_LOCAL_DAYS` | `365` | Días que la copia queda en el servidor de Neuro |

`IVR_PROVIDER=telnyx` con alguna de las cuatro primeras vacía = IVR apagado + error en el arranque (mismo patrón que el
puente de Néctar). El webhook se arma con la URL pública que ya usa el bot (`voiceNotificationURL` / base pública) +
`/api/webhooks/telnyx/voice`. `/health` publica `ivr_provider`.

### Punto único de llamada

La tarea de las 13:00 (`scheduler/tasks.go`) y la llamada de prueba interna (`internal_handler.go`) llaman hoy a
`bird.Client.PlaceCall(to, params) (callID, error)`. Se introduce una interfaz `notifications.VoiceCaller` con ese mismo
método; `bird.Client` la cumple sin cambios y el nuevo `telnyx.Caller` también. `main` elige según `IVR_PROVIDER`.
Las guardas que hoy están dentro de `bird.Client.PlaceCall` (kill switch, lista blanca de salientes, límite de envíos)
deben aplicar igual con Telnyx: se exponen como un método de `bird.Client` (p. ej. `GuardOutboundCall(to) error`) que el
caller de Telnyx invoca antes de marcar. El `callID` del resto del sistema pasa a ser el `call_control_id` de Telnyx (lo
guardan `RegisterCallID`, el pending persistido y `communication_calls.bird_call_id`).

### Ritmo de marcado

La tarea de las 13:00 hoy marca cada 3 s sin más límite; con llamadas de hasta ~60 s se solaparían ~20 y Telnyx rechaza
lo que pase su límite (403 `D1`). Con Telnyx el caller usa un semáforo de `TELNYX_MAX_CONCURRENT`: marca solo con un cupo
libre y lo libera con `call.hangup` (o a los 100 s si el aviso no llega). Un 403 por límite o un 5xx deja al paciente en
una cola de reintento de la misma pasada (máx. 2 reintentos, tras liberarse un cupo); la pasada termina cuando se vacía la
cola o a las 14:30. Con 89 llamadas en el día pico y 2 cupos (~50 s cada una) la pasada dura ~40 min: aceptable.

### Paquete `internal/telnyx`

Cliente HTTP mínimo (sin SDK; 6 endpoints):
- `Dial` → `POST /v2/calls` con `connection_id`, `to`, `from`, `timeout_secs: 30`, `time_limit_secs: 57`,
  `record: "record-from-answer"`, `record_format: "mp3"`, `record_channels: "single"`, `client_state` (base64 del JSON
  `{"v":1,"n":<clave del pending>,"a":<appointment_id>}`), `command_id` determinista por pending+día (un reintento no
  duplica la llamada).
- `GatherUsingSpeak`, `Speak`, `Hangup` → `POST /v2/calls/{id}/actions/...`, siempre con `command_id`.
- `GetRecording`, `DeleteRecording`, y la descarga del audio (HTTPS, tope de tamaño, sin seguir redirecciones a otro
  host).
- Reintento: ante 5xx o transporte, una vez de inmediato con el MISMO `command_id`. 4xx no se reintenta.
- `VerifyWebhook(body, headers, now)` con `crypto/ed25519` de la stdlib.

### Conversación de la llamada (la conduce el bot)

Una tabla en memoria por `call_control_id` (estado, intentos, resultado) protegida por un mutex por llamada; los eventos se
deduplican por `data.id` (caché con TTL de 1 h). Para no depender de comportamientos no confirmados de Telnyx, el menú
acepta cualquier tecla (`valid_digits` = todas, `maximum_digits: 1`, `maximum_tries: 1`, `timeout_millis: 8000`,
`terminating_digit: ""`) y el bot decide.

1. `call.answered` → `gather_using_speak` con: «Esta llamada puede ser grabada. Hola {nombre}, te hablamos desde {clínica}
   para recordarte tu cita el {fecha} a las {hora}[ en {dirección}]. Para confirmar tu cita, oprime 1. Para cancelarla,
   oprime 2.»
2. `call.gather.ended`:
   - `1` → aplicar confirmación (paso 3).
   - `2` → aplicar cancelación (paso 3). (Ver «Decisiones mías»: confirmación de la cancelación.)
   - otra tecla o `timeout` → si es el 1.er intento, `gather_using_speak` solo con el menú («Para confirmar tu cita, oprime
     1. Para cancelarla, oprime 2.»); si ya fue el 2.º, `speak` «No recibimos tu respuesta. Te escribiremos por WhatsApp.
     Hasta pronto.» y resultado `no_key` (el pending sigue su curso de hoy: gracia post-IVR y cierre).
   - `call_hangup` → nada (lo cierra `call.hangup`).
3. Aplicar: se separa de `NotificationManager.HandleVoiceGatherResult` una función que devuelve el resultado
   (`confirmed` | `cancelled` | `error` | `unknown_call`) en vez de solo registrar; Bird la sigue usando a través del
   envoltorio de hoy (su comportamiento no cambia: con Bird, otra tecla sigue cancelando). Con el resultado, `speak`:
   - `confirmed`: «¡Gracias! Tu cita quedó confirmada. Hasta pronto.»
   - `cancelled`: «Listo, tu cita fue cancelada. Para agendar de nuevo, escríbenos por WhatsApp.»
   (acortados el 2026-12-02 para caber en el minuto)
   - `error` o `unknown_call`: «No pudimos registrar tu respuesta en este momento. Te contactaremos por WhatsApp. Hasta
     pronto.» (la nota interna al asesor y la traza de error siguen como hoy).
   La aplicación en SIESA puede tardar (hasta 30 s): el webhook responde 200 de inmediato y el trabajo corre aparte,
   registrado en el apagado ordenado. Mientras tanto no hay silencio largo: si pasan >3 s, `speak` «Un momento, por
   favor.» antes del resultado.
4. `call.speak.ended` del mensaje final → `hangup`.
5. `call.hangup` → `HandleVoiceCallCompleted(callID)` de hoy + `communication_calls` con `hangup_cause` y la duración;
   se libera la entrada en memoria.
6. Un evento de una llamada desconocida (reinicio a mitad de llamada): si es `gather.ended` con 1 o 2 se aplica igual
   por `callIDMap` (que ya sobrevive reinicios vía el pending persistido) y se dice el resultado; cualquier otro, `hangup`.

### Grabaciones

- Migración 053: columnas en `communication_calls` (`provider`, `keys`, `hangup_cause`, `answered_at`) y tabla `ivr_recordings` (`call_id` PK, `telnyx_recording_id`, `appointment_id`, `phone` enmascarable,
  `local_path`, `bytes`, `duration_ms`, `recorded_at`, `downloaded_at`, `telnyx_deleted_at`, `local_deleted_at`,
  `attempts`, `last_error`).
- `call.recording.saved` → fila + descarga inmediata del mp3 a `IVR_RECORDINGS_DIR/AAAA/MM/<call_id>.mp3` (escritura a
  temporal + rename). Si falla, un proceso de fondo cada 10 min reintenta pidiendo un enlace nuevo con `GET /v2/recordings/{id}`
  (máx. 20 intentos; después ERROR a Telegram).
- Retención diaria (tarea nocturna): borra en Telnyx (`DELETE /v2/recordings/{id}`) lo que pasó `IVR_RECORDING_TELNYX_DAYS`
  SOLO si la copia local existe; borra del disco lo que pasó `IVR_RECORDING_LOCAL_DAYS`. Nunca borra en Telnyx algo sin
  copia local (antimeta).
- Volumen Docker propio `ivr-recordings` (UID 10001, como `bot-logs`). 1.100 llamadas × ~45 s × mp3 mono ≈ 0,4 GB/año.

### Constancia y consulta (API interna, con `INTERNAL_API_KEY`)

- `GET /api/internal/ivr/calls?from&to[&phone|&appointment_id]`: por llamada, fecha, cita, teléfono enmascarado, contestó
  o no (`hangup_cause`), tecla, resultado, duración y si hay grabación local/Telnyx.
- `GET /api/internal/ivr/calls/summary?from&to`: por día, llamadas, contestadas, confirmadas, canceladas, sin tecla,
  errores, grabaciones guardadas.
- `GET /api/internal/ivr/recordings/{call_id}`: entrega el mp3 local (o, si aún no está, redirige a un enlace fresco de
  Telnyx). Cada acceso queda en el log con quién/cuándo.
- Traza: `notif_recordatorio` ya tiene `ivr_placed`/`confirmed`; se agregan pasos `ivr_answered`, `ivr_no_key`,
  `ivr_recording_saved`, `ivr_recording_failed` en el catálogo.

## Decisiones mías (para que las revise el dueño)

1. **Confirmar la cancelación**: con `2`, antes de cancelar, «Para confirmar la cancelación oprime 2 otra vez; para
   conservar tu cita oprime 1.» Evita cancelaciones por toque accidental (antimeta) a cambio de ~5 s. APROBADO por el dueño
   (2026-12-02); con `1` en esa pregunta la cita se confirma.
2. Máximo un minuto (decisión del dueño 2026-12-02, por ahorro; reemplaza la red de seguridad de 120 s):
   `time_limit_secs: 57` (Telnyx cuenta desde que contesta y factura 60/60), espera de tecla 8 s, y pasados 36 s desde
   que contestó no se repite el menú ni la pregunta de cancelación (se aplica «sin tecla»). Si aun así llega el corte
   (SIESA muy lenta, recordatorio muy largo), la respuesta ya aplicada queda aplicada y solo se pierde el final del
   mensaje; una cancelación sin el segundo 2 nunca se aplica.
3. Voz por defecto `AWS.Polly.Mia-Neural` (es-MX, confirmada en Telnyx); `Azure.es-CO-SalomeNeural` (acento colombiano)
   se prueba en la cuenta de prueba y, si Telnyx la acepta, se cambia por `.env`.
4. Sin AMD (como hoy). Un buzón escucha el recordatorio (nombre, fecha, hora): mismo riesgo que hoy con Bird.
5. Bird Voice queda intacto; volver a Bird es poner `IVR_PROVIDER=bird`.

## Pruebas

- Unitarias con un Telnyx falso (`httptest`): marcar, cada transición del flujo, duplicados y desorden de webhooks,
  reintento con el mismo `command_id`, firma válida/inválida/vencida (llave Ed25519 generada en la prueba), llamada
  desconocida, error de SIESA → texto de error, grabación: descarga, enlace vencido → enlace nuevo, retención que nunca
  borra sin copia local.
- Integración (build tag) de `ivr_recordings` contra MySQL local.
- En vivo con la cuenta de prueba de Telnyx: un celular verificado (lista blanca de pruebas activa), recordatorio de prueba
  con la llamada interna existente; comprobar voz, teclas, grabación en los dos lados y qué número de origen ve el celular.

## Lo que hace el dueño / Neuro (fuera del código)

1. Abrir la cuenta de Telnyx, cargar saldo y arrancar el KYC de la empresa («Verified»).
2. Crear la Call Control Application (webhook `https://app.colibrixa.com/api/webhooks/telnyx/voice`) y el Outbound Voice
   Profile con Colombia permitida.
3. Verificar el número de Neuro como origen (o comprar un número colombiano de Telnyx si no se puede verificar).
4. Poner las variables en el `.env` de producción.

## Lo que queda al implementador

Nombres internos, forma exacta de las tablas en memoria, y el texto final de los mensajes (los de arriba son la base).

## Preguntas abiertas a confirmar en la cuenta de prueba

1. ¿La cuenta de prueba deja marcar a un celular colombiano?
2. ¿Telnyx acepta como `from` un número colombiano verificado (fijo o celular) y qué ve el paciente?
3. ¿`Azure.es-CO-*` funciona en `speak`?
4. Retención por defecto de Telnyx (1 año o 30 días): no afecta, el bot borra a los 30.
