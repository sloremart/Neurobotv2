# Métricas de voz: entrantes, salientes y recordatorios

Fecha: 2026-12-14. Segunda versión, contrastada con el código del bot (a3df291) y del dashboard (d46045b). Pendiente
de la aprobación del dueño.

## Intención

Desde hoy el bot atiende las llamadas que entran al 300 (`internal/birdvoice`), pero solo deja líneas en el log. El
dueño quiere saber cuántas se contestan, cuánto espera la gente, por qué se pierden, qué hace cada asesor (entrantes y
salientes) y qué rinden los recordatorios, sin entrar a Bird.

**Fuera de alcance:** transcribir o calificar llamadas, cambiar el reparto, rehacer «Informes» (sigue leyendo Bird y
conserva el histórico) y el 608.

**No debe pasar:** que medir afecte la atención, ni que la pantalla muestre una cifra que no se puede sostener.

## Comprobado en Bird (3.900 tramos, 4 al 14 de diciembre, y las pruebas de hoy)

- Estados finales vistos: `completed`, `no-answer`, `cancelled`, `failed`, `busy`. En curso: `starting`, `ringing`,
  `ongoing`. La documentación vigente es de otra versión de la API y no los enumera: uno desconocido se guarda tal cual
  y se registra en el log.
- **Saliente:** dos tramos. El del asesor (`webrtc`, `incoming`, desde `client:<asesor>`) es el padre; el del paciente
  (`pstn`, `outgoing`) lo trae en `parentId`. En las 114 salientes desde el viernes se pudo leer el padre.
- `completed` en una saliente solo dice que alguien o algo contestó: Bird no distingue persona de buzón.
- **Grabaciones:** del tramo del paciente y solo desde que hay conversación. Tienen audio las 4 entrantes contestadas
  hoy y 51 de las últimas 53 salientes. Lo más antiguo listado es del 17 de noviembre: se asume que duran 30 días.
- El reloj del servidor va unos 65 s atrasado respecto a Bird.

## Enfoque

El dueño eligió que el bot guarde cada llamada en su base. Cada fuente aporta lo que sabe:

- **Bird aporta los hechos:** horas, duración, asesor, estado y audio. Todas las horas guardadas son de Bird, así el
  reloj del servidor no altera ninguna medida.
- **El bot aporta el motivo:** por qué se despidió, la tecla 1 y qué pasó con el WhatsApp.

Los hechos se leen con un **repaso cada 5 minutos** del listado de llamadas del canal, que trae entrantes y salientes.
No hace falta el aviso `voice.outbound`: daría los mismos datos, y si el bot está reiniciando ese aviso se puede perder,
mientras que el repaso recupera todo. Queda como opción si algún día se quiere ver las llamadas en vivo.

## Bot

### Datos (migración 059, horas en DATETIME como la 054)

- `voice_calls`, una fila por llamada con un paciente: `call_id`, `channel_id`, `direction`, `phone`, `phone_hash`,
  `created_at`, `answered_at`, `ended_at`, `status`, `hangup_source`, `agent_id`, `agent_name`, `agent_answered_at`,
  `conference_id`, `bot_reason`, `key_one`, `whatsapp_status`, `outcome`, `final`.
- `voice_rings`, un timbre a un asesor: `leg_id`, `call_id` (nulo si no se pudo unir), `agent_id`, `agent_name`,
  `created_at`, `ringing_at`, `answered_at`, `ended_at`, `status`.
- `voice_recordings`: `recording_id`, `call_id`, `local_path`, `bytes`, `duration_sec`, `downloaded_at`,
  `local_deleted_at`, `attempts`, `last_error`. Una llamada puede tener varias.
- `communication_calls.voicemail`: hoy el buzón solo consta en `flow_events`, que dura 45 días.

`phone_hash` es un HMAC con clave propia (`VOICE_HASH_SECRET`): permite contar a quien volvió a llamar cuando el
teléfono ya está enmascarado. Vacía, ese indicador no aparece.

### Resultado de una entrante

Uno solo por llamada. Gana el primero que se cumpla:

| Orden | Valor | En pantalla |
|---|---|---|
| 1 | `answered` | Contestada por un asesor, aunque fuera durante la despedida |
| 2 | `whatsapp` | Marcó 1 |
| 3 | `closed` | Fuera de horario |
| 4 | `queue_full` | Fila llena |
| 5 | `no_agents` | Ningún asesor conectado |
| 6 | `max_wait` | Esperó el máximo |
| 7 | `short` | Colgó antes de 10 segundos |
| 8 | `abandoned` | Colgó esperando |
| 9 | `not_taken` | Nunca se contestó (bot caído o falla de Bird) |
| 10 | `unknown` | Sin motivo comprobable, o la atendió el flujo de Bird |

Una llamada en curso no tiene resultado ni entra en los totales. La suma de los diez es el total de terminadas.

### Resultado de una saliente

`answered` (`completed`; en pantalla, «Contestada, puede ser buzón»), `no_answer` (`cancelled` por tiempo, `no-answer`),
`busy`, `failed`. `agent_hung_up` si el asesor colgó antes de que contestaran.

### Registro

- El motor anota motivo, tecla 1 y conferencia por una interfaz nueva (`birdvoice.Recorder`), en segundo plano y con
  cola acotada. Base caída o lenta: se descarta con `Warn` y la llamada sigue. Al apagar, la cola se vacía hasta 3 s,
  dentro del plazo de apagado que ya existe.
- El repaso solo cierra (`final`) llamadas terminadas hace más de 2 minutos, porque la tecla 1 se confirma después de
  colgar. Puede repetirse sin duplicar y nunca pisa el motivo del bot.
- Una fila sin cerrar se relee por su id, aunque sea larga o el repaso se haya saltado varias vueltas.
- Timbre y llamada se unen por los participantes de la conferencia. Si no alcanza, por la regla de «Informes» (terminan
  a la vez, ±3 s); si hay duda, el timbre queda sin llamada y cuenta solo para el asesor.
- `WhatsApp` pasa a devolver su resultado: `sent`, `open_chat` (ya habla con un asesor), `recent`, `not_sent`,
  `in_doubt`.
- **Recuperación:** el primer repaso lee los últimos 30 días, para salientes, timbres y grabaciones. Las entrantes
  anteriores a hoy 05:45 las atendió el flujo: conservan sus hechos, con resultado `answered` o `unknown`. Se lee por
  páginas, con pausa, para no competir con la atención.

### Grabaciones

- Entrantes y salientes, en mp3, al volumen `ivr-recordings`, carpeta `bird/AAAA/MM/`, con nombre por `recording_id`.
- Se separa del servicio de Telnyx lo común (descarga a archivo temporal, reintentos, tope de 20, retención) para no
  duplicarlo. Funciona aunque Telnyx esté apagado.
- Un año en el servidor (`VOICE_RECORDING_LOCAL_DAYS`, 365). En Bird no se borra nada. Antes de instalar se mide el
  tamaño de un mes y el espacio libre del disco.
- `GET /api/internal/voice/recordings/{recording_id}`. Cada escucha queda en el log, con quién la hizo.

### Mensajes al paciente

- **Aviso de grabación**, tras la bienvenida (primero quién llama, como el IVR por Telnyx; decisión del dueño
  2026-12-17): «Bienvenido a Neuro de equis. Esta llamada será grabada.» No se timbra a un asesor hasta que
  termine el saludo, también desde fijos, donde hoy puede empezar antes. Una llamada retomada que no oyó el saludo lo
  oye antes de timbrar.
- En las **salientes** Bird no reproduce nada: el asesor debe decirlo al comenzar.
- **Fuera de horario** (decisión del dueño): sin tecla 1 y sin WhatsApp, que a esa hora tampoco agenda. «Gracias por
  llamar a Neuro de equis. En este momento estamos fuera del horario de atención. Atendemos de lunes a viernes, de 7 de
  la mañana a 6 de la tarde, y los sábados, de 7 de la mañana a 12 del día, excepto festivos. Por favor, llámanos en
  ese horario. Hasta pronto.» Las horas se arman con el horario de Bird vigente, uniendo los días iguales. Si aún no se
  ha leído, el mensaje las omite.
- La tecla 1 sigue en los demás mensajes.

### Trazas y alertas

- Flujo `voz`, traza `call:<call_id>`: `inbound_received`, `inbound_answered`, `inbound_ended` (motivo). Nombres propios:
  `call_ended` ya es del agente de IA. Van al catálogo y a `docs/OBSERVABILIDAD.md`.
- Alertas por Telegram, cada una como máximo cada 30 min:
  - **Nadie conectado:** 3 llamadas seguidas despedidas en horario por falta de asesores.
  - **Espera larga:** alguien lleva 5 min en la fila, contados desde que el bot vio la llamada.
  - **Recordatorios sin arrancar:** a las 13:15, con el IVR encendido y citas por llamar, no ha salido ninguna llamada.
- Los fallos repetidos al contestar y los rechazos de Telnyx ya llegan a Telegram como error: no se duplican.

### Privacidad

Teléfono enmascarado en la base a los 30 días. Nunca en trazas, logs, alertas ni pantalla completa.

## Dashboard: «Llamadas» con cuatro pestañas

```
Llamadas  [Entrantes] [Salientes] [Asesores] [Recordatorios]        [período]
 Entrantes
 Terminadas 182 | Atención 81 % | Espera: mitad ≤ 24 s, 10 % > 95 s | Colgaron 12 %
 Por qué no se contestaron      Llamadas y atención por día y hora
 Marcaron 1: 14 > WhatsApp 11 > siguieron 8 > con cita 5
 Lista: hora, teléfono enmascarado, asesor, espera, duración, resultado, escuchar
```

**Entrantes**
- **Atención** = contestadas / (terminadas − `closed` − `short` − `whatsapp` − `unknown`). Las excluidas se muestran al
  lado: marcar 1 es una elección del paciente, no una llamada perdida.
- **Espera** = de la entrada a que contesta el asesor; mediana y el 10 % que más esperó. Incluye unos 17 a 19 s de
  saludo. La meta se mide aparte, **desde que se puede timbrar**: contestadas en menos de 30 s.
- **Volvieron a llamar**: no contestada y otra el mismo día desde el mismo número. Sin números ocultos.
- **Con cita**: conversaciones, no citas. El paciente escribió en la conversación que abrió la llamada y esta creó una
  cita nueva en las 24 h siguientes al envío; una reprogramación no cuenta.

**Salientes:** hechas, contestadas, sin respuesta, ocupadas y fallidas; duración; por hora; lista con audio. El costo
sale del precio que trae Bird en cada tramo, en su moneda.

**Asesores:** entrantes y salientes en la misma tabla.
- Entrantes: timbres que le llegaron, contestados, **sin contestar** (`no-answer`), contestados por un compañero
  (`cancelled`) y los que no le llegaron al navegador. Solo «sin contestar» es suyo: el timbre suena a todos los libres a
  la vez.
- Salientes: hechas, contestadas y duración media.
- Tiempo total hablado.
- El nombre se guarda con la llamada, así no depende de `AGENTS_SOURCE`.

**Recordatorios** (se agrega a lo que hay)
- Contestó una persona, buzón, confirmó, canceló, sin tecla; contacto y confirmación por hora.
- Asistencia según el canal con que respondió: llamada, WhatsApp o sin respuesta. Hoy `siesa/detalle` **suma** los
  confirmados por llamada a los de WhatsApp; se separan con `confirmation_log.channel`, por paciente y fecha, y se
  corrige la nota que dice que el IVR se omite. Citas de los últimos 43 días, como ahora.
- Costo estimado y por cita confirmada, con las tarifas en el `.env` del dashboard. Vacías, no aparece.

Los días sin registro muestran «sin datos», nunca cero. El límite de audio del reproductor sube de 16 a 64 MiB y, si se
pasa, lo dice: hoy lo cortaría en silencio.

## Metas comprobables

| Meta | Prueba |
|---|---|
| Medir no afecta la atención | Con base caída, lenta y cola llena, el motor da las mismas órdenes que sin registro |
| Ni se pierde ni se duplica | Repaso repetido, desordenado y con reinicio en medio: mismas filas. En vivo, el total del día igual al de Bird |
| Un solo resultado | Los diez suman las terminadas, en el caso de referencia y en vivo |
| Cifras correctas | Un día de ejemplo calculado a mano, con MySQL real |
| Sin datos del paciente | Prueba que busca teléfonos en trazas, logs, alertas y respuestas del dashboard |
| El paciente oye lo correcto | Textos fijos, con horas iguales y distintas por día, sábado, festivo y sin horario |

**Casos de referencia (golden):** llamadas reales sin teléfonos ni nombres (contestada, tres timbres, dos a la vez,
tecla 1, cerrado, saliente contestada, sin respuesta y fallida) con su resultado esperado; el día de indicadores; y los
textos. Si un cambio altera uno, la prueba falla. No se usan para el aspecto de la pantalla.

## Orden e instalación

1. Mensajes: cerrado y aviso de grabación. Pequeño, se puede instalar primero.
2. Registro, repaso y grabaciones en el bot.
3. Pestañas del dashboard.
4. Asistencia y costo de los recordatorios, y alertas.

Cada parte se instala fuera del horario de atención, primero el bot. Volver atrás es volver a la versión anterior; las
tablas nuevas no estorban.

## Corregible por el dueño

10 s para `short`, meta de 30 s, repaso cada 5 min, un año de audio, umbrales de las alertas.
