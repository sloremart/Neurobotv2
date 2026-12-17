# Guía: IVR de recordatorios por Telnyx

Cómo poner en marcha la llamada IVR del recordatorio (13:00) por Telnyx en vez de Bird Voice. Diseño:
`docs/superpowers/specs/2026-12-02-ivr-telnyx-design.md`. Nunca escribir aquí llaves ni números reales.

## Qué cambia

- El bot conduce la llamada: la marca, habla, recoge la tecla, la aplica en SIESA y dice el resultado real. Telnyx solo
  transporta la llamada; se paga por minuto (sin flujos).
- Mismos destinatarios y mismo horario que hoy (tarea de las 13:00, una llamada por paciente).
- La llamada: 1,5 s de silencio, «Esta llamada es importante. Te hablamos de {centro}. Esta llamada puede ser
  grabada.» (desde 2026-12-16) + recordatorio + «Para confirmar tu cita, oprime 1. Para cancelarla,
  oprime 2.» Con 2 pide confirmar la cancelación (2 otra vez cancela, 1 confirma). Otra tecla o silencio repite una
  vez (si quedan más de ~20 s antes del corte); después «No recibimos tu respuesta…» y la cita queda como estaba.
- La llamada dura como máximo 57 s desde que contesta (Telnyx la corta): se factura un solo minuto.
- Grabación de cada llamada contestada: copia en Telnyx (respaldo, 30 días) y en el servidor (1 año).
- Volver a Bird: `IVR_PROVIDER=bird` y `docker compose up -d bot`.

## 1. Cuenta de Telnyx (dueño / Neuro)

1. Crear la cuenta en https://telnyx.com y cargar saldo.
2. Pedir la verificación de la empresa (KYC, nivel «Verified»). **Sin ella Telnyx antepone un aviso en inglés a cada
   llamada** y la limita a 100 llamadas al día, 10 por hora y 5 a la vez. Mientras tanto sirve solo para pruebas.
3. La cuenta de prueba (Trial) llama a un solo número verificado: sirve para probar con un celular.

## 2. Configuración en el portal de Telnyx

1. **Outbound Voice Profile**: agregar **Colombia** a los destinos permitidos (por defecto solo EE. UU./Canadá).
2. **Call Control Application** (Voice → Programmable Voice):
   - Webhook URL: `https://app.colibrixa.com/api/webhooks/telnyx/voice`
   - Asociarla al Outbound Voice Profile anterior.
   - Su id es `TELNYX_CONNECTION_ID`.
3. **Número de origen**: verificar el número de Neuro (Verified Numbers, por SMS o llamada) o comprar un número
   colombiano de Telnyx. Va en `TELNYX_FROM_NUMBER` (E.164). Un número verificado no garantiza que el paciente lo vea:
   comprobarlo con llamadas de prueba a Claro, Movistar y Tigo.
4. **Llaves**: API key v2 → `TELNYX_API_KEY`; llave pública (Account → Public Key) → `TELNYX_PUBLIC_KEY`.

## 3. Variables del `.env` de producción (Colibrixa)

| Variable | Valor |
|---|---|
| `IVR_PROVIDER` | `telnyx` |
| `TELNYX_API_KEY`, `TELNYX_PUBLIC_KEY`, `TELNYX_CONNECTION_ID`, `TELNYX_FROM_NUMBER` | Las del paso 2 (las cuatro; si falta una, el IVR queda apagado y el arranque da un error) |
| `TELNYX_VOICE` | Vacía (`AWS.Polly.Mia-Neural`) o la voz elegida en las pruebas (p. ej. `Azure.es-CO-SalomeNeural`) |
| `TELNYX_MAX_CONCURRENT` | `2` con la cuenta nueva; `10` cuando Telnyx la verifique |
| `TELNYX_VOICEMAIL_DETECTION` | `true` (por defecto): detecta el buzón y deja un mensaje corto sin nombre, hora ni dirección. Telnyx cobra 0,0065 USD por llamada (tarifa publicada en 2026). `false` = sin detección |
| `CONFIRMATION_FOLLOWUP_2_HOURS` | Con `CONFIRMATION_FOLLOWUP_ENABLED=true` debe ser `2`: con `3` los pacientes quedan listos para la llamada DESPUÉS de las 13:00 (7:00 + 3 h + 3 h) y la tarea no llama casi a nadie |
| `TELNYX_ACCOUNT_VERIFIED` | `true` solo cuando Telnyx confirme el KYC (si no, el arranque avisa) |
| `IVR_RECORDINGS_DIR`, `IVR_RECORDING_TELNYX_DAYS`, `IVR_RECORDING_LOCAL_DAYS` | Por defecto `/data/ivr-recordings`, 30 y 365 |

Aplicar con `docker compose up -d bot` (el volumen `ivr-recordings` se crea solo y `bot-logs-init` le da permisos).
`/health` muestra `ivr_provider` (`bird`, `telnyx` u `off` si falta configuración).

## 4. Prueba

1. Poner el celular de prueba en `TESTING_WHITELIST_PHONES` (la llamada de prueba solo sale a la lista).
2. `POST /api/internal/test-voice-call` con `{"phone":"+57…"}` (cabecera `X-API-Key`). No toca citas reales.
3. Comprobar: voz, teclas (1, 2 y la confirmación, una tecla cualquiera, silencio), el número que ve el celular y la
   grabación en `GET /api/internal/ivr/recordings/{call_id}`.

## 5. Constancia diaria

- `GET /api/internal/ivr/calls/summary?from=AAAA-MM-DD&to=AAAA-MM-DD`: por día, llamadas, contestadas, confirmadas,
  canceladas, sin tecla, errores y grabaciones guardadas.
- `GET /api/internal/ivr/calls?from&to[&phone=+57…|&appointment_id=…]`: cada llamada con su tecla, resultado, causa
  del colgado, duración y si hay grabación (teléfono enmascarado).
- `GET /api/internal/ivr/recordings/{call_id}`: el audio (copia del servidor o, si aún no está, enlace temporal de
  Telnyx). Cada acceso queda en el log.
- Traza de la cita (`/api/internal/flow-trace?trace_id=notif:<appointment_id>`): `ivr_placed`, `ivr_answered`,
  `ivr_no_key`, `ivr_voicemail` (contestó el buzón), `ivr_hangup` (diagnóstico, abajo), `ivr_recording_saved` / `ivr_recording_failed`, y `confirmed` / `cancelled`.

### Una llamada contestada en la que nadie marcó

`ivr_hangup` trae lo que informó Telnyx (también en el log, «telnyx: llamada terminada»); un dato ausente es que no lo informó:

- `hangup_source`: `callee` colgó el paciente (o su operador), `caller` colgamos nosotros.
- `audio_packets`: paquetes de audio que llegaron del paciente. Cero o muy pocos (lo normal son unos 50 por segundo) = la ruta no
  trajo su voz. Muchos NO prueban que alguien hablara: el silencio también viaja.
- `detection`: `silence` = contestó algo que no dijo nada; con los 55 s completos suele ser un buzón sin saludo.
- `keys_heard`: teclas que oyó Telnyx. Mayor que cero sin respuesta aplicada = la falla está en el bot, no en la ruta.
- `sip_code`, `hangup_cause`, `audio_mos`: código del operador, causa y calidad (1 a 5).

## Llamar a una sola cita (flujo real)

`POST /api/internal/ivr/call-appointment` con `{"appointment_id":"…"}`, o `{"document":"…","document_type":"CC"}` para la próxima
cita sin confirmar del paciente. **Es real:** 1 confirma y 2 (dos veces) cancela en SIESA todas las citas de ese paciente en ese día. Se graba y queda
en `GET /api/internal/ivr/calls`. Necesita `IVR_NOTIFICATIONS_ENABLED=true`; con ella encendida la tarea de las 13:00 también llama.
