# Métricas de voz: entrantes al 300 y recordatorios

Fecha: 2026-12-14. Estado: pendiente de la aprobación del dueño.

## Intención

Desde hoy el bot atiende las llamadas que entran al 300 (`internal/birdvoice`), pero solo deja líneas en el log. El
dueño necesita saber cuántas se contestan, cuánto espera la gente, por qué se pierden y qué rinde cada canal, sin
entrar a Bird. Los recordatorios por Telnyx ya se registran y se ven; les faltan tendencias, costo, efecto y alertas.

**Fuera de alcance:** transcribir o calificar llamadas con IA, cambiar el reparto de llamadas, rehacer «Informes»
(sigue leyendo Bird y conserva el histórico) y el número 608.

**No debe pasar:** que medir afecte la atención. Si la base falla, la llamada se atiende igual.

## Comprobado hoy en Bird

- El canal del 300 graba. Las cuatro llamadas contestadas de las pruebas de esta mañana tienen audio, en mp3.
- Graba **desde que contesta el asesor**: la espera y los mensajes no quedan. Una llamada sin contestar no tiene audio.
- `GET recordings` lista `id`, `sourceId` (la llamada del paciente), `duration` y `status` (`available`, `failed`);
  `GET recordings/{id}` da además un enlace temporal al audio.
- Lo más antiguo que se pudo listar es del 17 de noviembre. La documentación pública (de la API nueva, no de la que
  usamos) habla de 30 días. Se asume ese plazo: pasado un mes, el audio puede perderse.
- El saludo del bot **no avisa que la llamada se graba**. El de los recordatorios sí.

## Enfoques

1. **El bot guarda cada llamada en su base (elegido por el dueño).** Conoce el motivo exacto y puede unir la llamada
   con el WhatsApp y la cita. Exige una migración y reiniciar el bot.
2. El dashboard lee todo de Bird. Menos cambios, pero lento, y Bird no sabe el motivo ni si hubo cita.

Para las grabaciones, la misma regla de los recordatorios: copia en el servidor, porque Bird no las conserva.

## Bot

### Datos (migración 055)

- `voice_inbound_calls`, una fila por llamada: `call_id`, `channel_id`, `phone`, `created_at`, `bot_answered_at`,
  `agent_answered_at`, `agent_id`, `ended_at`, `outcome`, `hangup_by`, `offers` (veces que se ofreció WhatsApp),
  `whatsapp_status`, `resumed` (la retomó tras un reinicio), `source` (`bot`, `bird`).
- `voice_inbound_rings`, una fila por timbre: `call_id`, `leg_id`, `agent_id`, `ringing_at`, `answered_at`, `ended_at`,
  `status`.
- `voice_inbound_recordings`: `recording_id`, `call_id`, `local_path`, `bytes`, `duration_sec`, `downloaded_at`,
  `local_deleted_at`, `attempts`, `last_error`.

`outcome` es uno solo, y la suma de todos es el total de recibidas:

| Valor | En pantalla |
|---|---|
| `answered` | Contestada por un asesor |
| `whatsapp` | Prefirió seguir por WhatsApp (tecla 1) |
| `abandoned` | Colgó esperando |
| `short` | Colgó en menos de 10 segundos |
| `closed` | Fuera de horario |
| `no_agents` | Ningún asesor conectado |
| `max_wait` | Esperó el máximo |
| `queue_full` | Fila llena |
| `system` | El bot no la atendió |

La tecla 1 manda sobre el motivo del mensaje en que se ofreció. `whatsapp_status`: `sent`, `open_chat` (ya hablaba con
un asesor), `recent` (se le escribió hace menos de 10 min), `failed`, `no_mobile`.

### Registro

- El motor avisa cada hito a una interfaz nueva, `birdvoice.Recorder`. Se escribe en segundo plano, con plazo corto y
  cola acotada: si se llena o falla la base, se descarta con un `Warn` y la llamada sigue.
- Cada 10 minutos un repaso lee las llamadas y grabaciones de Bird y completa lo que falte: llamadas que el bot no vio
  (caído o reiniciando), horas, timbres y grabaciones. Con `source = bird`, y sin pisar un motivo ya registrado.
- El primer repaso lee desde el 2026-12-14 05:45, así se recuperan las llamadas de hoy. En ellas, el motivo que Bird no
  permita deducir queda como `abandoned`.

### Grabaciones

- Se descarga el mp3 al volumen `ivr-recordings`, en `entrantes/AAAA/MM/`, con los mismos reintentos del servicio de
  Telnyx. Se guarda un año (`VOICE_RECORDING_LOCAL_DAYS`, 365). En Bird no se borra nada.
- `GET /api/internal/voice/recordings/{call_id}` entrega el audio. Cada escucha queda en el log.
- **Aviso al paciente:** el saludo pasa a incluir «Esta llamada será grabada».

### Fuera de horario (decisión del dueño, 2026-12-14)

El mensaje de cerrado deja de ofrecer la tecla 1 y de nombrar WhatsApp, que a esa hora tampoco agenda. Dice las horas
que tenga el horario de Bird: «Gracias por llamar a Neuro de equis. En este momento estamos fuera del horario de
atención. Atendemos de lunes a viernes, de 7 de la mañana a 6 de la tarde, y los sábados, de 7 de la mañana a 12 del
día. Por favor, llámanos en ese horario. Hasta pronto.» Si no hay horario leído, el mensaje omite las horas. La
tecla 1 sigue en los demás mensajes.

### Trazas y alertas

- Flujo `voz`, traza `call:<call_id>`: `call_received`, `agent_ring`, `agent_answered`, `call_ended` (con el motivo).
  Sin teléfonos. Catalogados y en `docs/OBSERVABILIDAD.md`.
- Alertas por Telegram, con enfriamiento de 30 min cada una:
  - 3 llamadas seguidas que el bot no pudo atender, o 3 recordatorios seguidos que Telnyx rechazó.
  - Alguien lleva más de 3 minutos esperando y ningún asesor está disponible.
  - A las 13:15, en un día con recordatorios por llamar, no ha salido ninguna llamada.

### Privacidad

El teléfono de la llamada se enmascara en la base a los 30 días, igual que en `voice_agent_calls`. Nunca va en trazas,
logs ni alertas.

## Dashboard: «Llamadas» con dos pestañas

El período y la comparación con el anterior funcionan como en las demás vistas.

```
Llamadas   [ Entrantes ] [ Recordatorios ]                 [período]
 Recibidas 182 | Contestadas 81 % | Espera media 24 s | En menos de 30 s 72 % | Colgaron 12 %
 Por qué no se contestaron          Llamadas y atención por hora (lun a sáb)
 Tecla 1: marcaron 14 > WhatsApp 11 > tocaron 8 > con cita 5
 Asesores: timbres, contestadas, perdidas, duración media
 Lista: hora, teléfono enmascarado, asesor, espera, duración, resultado, escuchar
```

**Entrantes**
- **Atención** = `answered` / (recibidas − `closed` − `short`). Se muestra aparte cuántas se excluyen.
- **Espera** = de `created_at` a `agent_answered_at`; mediana y el 10 % que más esperó, porque el promedio engaña.
- **En menos de 30 segundos**: sobre las mismas llamadas de la atención.
- **Abandono**: cantidad y mediana de cuánto esperaron antes de colgar.
- **Volvieron a llamar**: teléfonos con una llamada no contestada y otra el mismo día.
- **Tecla 1 con cita**: el WhatsApp se aceptó y esa conversación creó una cita en las 24 horas siguientes.

**Recordatorios** (se agrega a lo que ya hay)
- De cada 100 llamados: contestó una persona, buzón, confirmó, canceló, sin tecla.
- Contacto y confirmación por hora de la llamada.
- Asistencia a la cita según respuesta: por llamada, por WhatsApp, sin respuesta. Solo citas ya pasadas. Reutiliza el
  cruce de `siesa/detalle`, que hoy omite la llamada.
- Costo estimado y costo por cita confirmada. Las tarifas por minuto y por detección de buzón van en el `.env` del
  dashboard; vacías, el costo no aparece. Siempre con la palabra «estimado».

Las cifras de Entrantes salen de la base; los nombres de los asesores, de la lista de Bird que el bot ya entrega. Los
días anteriores al registro muestran «sin datos», nunca cero.

## Pruebas

- Unitarias: cada `outcome` desde el motor; la tecla 1 sobre cada mensaje; base caída o lenta sin frenar la llamada; el
  repaso no pisa el motivo del bot y puede repetirse sin duplicar; alertas con su enfriamiento.
- Integración con MySQL: migración y consultas de los indicadores, con un caso calculado a mano.
- El total de la vista contra el de «Informes» en un mismo día; toda diferencia se explica.
- En vivo después de instalar: una llamada contestada con audio, una abandonada y una con tecla 1.

## Instalación

Fuera del horario de atención: primero el bot (migración 055) y luego el dashboard. Para volver atrás basta con la
versión anterior del bot; las tablas nuevas no estorban.

## Decisiones tomadas al escribirlo (corregibles)

Corte de 10 s para `short`; meta de 30 s; repaso cada 10 min; un año de grabaciones; aviso de grabación en el saludo;
umbrales de las alertas.
