# Caída de la base local: que haga menos daño (diseño)

Fecha: 2026-12-21. Rama: `fix/caida-base-local`. Estado: diseño refutado contra el código (v2).

## Por qué

El 2026-12-21, de 09:14 a 09:41, la base local del bot (MySQL) dejó de responder por una causa ajena
al bot. El bot siguió vivo. Lo que se vio:

- El webhook de Néctar devolvió 500 a cada aviso: sus dos escrituras (registro de línea y WAL) usan
  el contexto de la petición, sin plazo propio, y esperaban hasta que Néctar cortaba a los 10 s. Cada
  petición cortada dejó un hilo vivo en MySQL: se agotaron las 50 conexiones.
- 13 avisos quedaron guardados en el WAL (`message_inbox`) aunque su petición dio 500: el INSERT
  terminó tarde en el servidor. Sus reintentos recibieron «duplicado, ya procesado» con 200 y NO se
  despacharon; esperaron al barredor (filas de más de 10 min, cada 5 min) y se procesaron después de
  mensajes más nuevos del mismo paciente.
- Más de la mitad de los avisos eran estados de entrega. También dieron 500 y produjeron casi todo
  el ruido.
- Telegram recibió unos 60 mensajes en 33 minutos por una sola causa: el agrupado solo junta alertas
  idénticas y cada error lleva un identificador distinto.
- El log en archivo perdió las líneas de esos 27 minutos sin dejar rastro.

Informe del incidente (no versionado): `auditoria/incidente-2026-12-21-caida-base.md`.

## Metas

1. Las escrituras del webhook de Néctar fallan rápido (3 s), no a los 10 s de Néctar.
2. Con la base local caída, el webhook responde «reintente» sin tocar MySQL.
3. Los estados de entrega nunca devuelven error ni pasan por el WAL.
4. Un aviso guardado sin procesar se despacha en cuanto llega su reintento, sin doble proceso.
5. Una caída de la base produce pocos avisos de Telegram: uno al empezar, uno al terminar.
6. El log en archivo cuenta lo que no pudo escribir y lo dice al recuperarse.
7. La base tiene más margen de conexiones.

## Fuera de alcance

- Mensajes atrasados interpretados en serie (un solo «tuvimos una falla técnica»): lo decide el dueño.
- El webhook de Bird (WhatsApp y voz) y el de Telnyx.
- Ordenar los avisos por `occurred_at`. La lógica del flujo de agendamiento.
- Matar en el servidor los hilos huérfanos (exigiría `KILL`; los plazos del DSN no lo hacen).

## Anti-metas

- Ningún mensaje del paciente se pierde ni se procesa dos veces por estos cambios.
- Ningún envío nuevo al paciente.
- El disyuntor no puede dejar al bot rechazando avisos con la base sana.

## Decisiones que salieron de la refutación

- **Sin vigía por ping.** El ping de MySQL no toca disco: con las escrituras colgadas (el fallo de
  hoy) pasaría y diría «sana». Además compartiría el pool y podría abrir el disyuntor por carga. El
  disyuntor se alimenta de los fallos REALES de las escrituras del webhook.
- **Néctar ignora `Retry-After`** y trata igual 500 y 503 (reintenta con su propia espera, alerta a
  su supervisor a los 10 min). Se responde 503 sin `Retry-After`.
- **Néctar SÍ reintenta el cuarto aviso** ante un no-2xx; con la base caída se le contesta «agent»
  con 200, que no depende de la base.
- **Sin memoria de «despachado hace < 2 min».** Los despachos de una misma conversación ya van en
  fila (`nectarOrder`); basta volver a comprobar dentro de la fila.

## Componentes

### 1. Disyuntor de la base local (`internal/dbbreaker`, nuevo)

`Breaker` con tres estados, sin E/S propia, seguro para uso concurrente:

- **Cerrado** (normal). `Failure()` cuenta fallos seguidos; `Success()` pone el contador en 0. Con
  3 fallos seguidos pasa a abierto.
- **Abierto.** `Allow()` devuelve false. Pasados 15 s desde que abrió (o desde la última prueba
  fallida), `Allow()` deja pasar UNA petición de prueba (medio abierto) y sigue negando las demás.
- **Medio abierto.** `Success()` de la prueba → cerrado. `Failure()` → abierto otros 15 s. Si la
  prueba no informa en 10 s, se concede otra.
- `Open() bool`: lectura atómica. `OnChange(func(open bool, at time.Time))`: avisos de apertura y
  cierre, llamados fuera del candado y en orden. Reloj inyectable para las pruebas.

Solo cuentan como `Failure` los errores de las escrituras del webhook que indican base que no
responde: plazo vencido (`context.DeadlineExceeded` del plazo PROPIO, no la cancelación del
cliente), `driver.ErrBadConn`, `mysql.ErrInvalidConn`, errores de red y los códigos 1040, 1205 y
1213. Otro error (p. ej. dato inválido) no cuenta. Una función `dbbreaker.IsDown(err) bool` lo decide.

Coste de un falso positivo: 15 s de 503 que Néctar reintenta solo.

### 2. Webhook de Néctar (`internal/api/nectar_handler.go`)

Tras la firma, el puente apagado, el aviso inutilizable y el aviso de versión (sin cambios):

**a) Estado de entrega (`KindDeliveryStatus`)**, antes del registro de línea y del WAL:
- `nectarSeenIDs.claim`; repetido → 200.
- Responde 200 con `Content-Length: 0` y termina el handler (Néctar suelta su carril al instante).
- Si el disyuntor está abierto, se descarta. Si no, `recordNectarDelivery` corre en segundo plano
  con contexto propio de 8 s (el GET del contacto tiene tope de 5 s; un padre más corto haría que
  su vencimiento se tomara por «Néctar inalcanzable» y cortara los contactos de toda la línea 1 min)
  y con un cupo de 8 a la vez; sin cupo, se descarta. Es una goroutine suelta, como los demás
  trabajos de fondo del handler (no hay registro de apagado en él): un apagado la corta, y lo que
  se pierde es un estado de entrega.
- Nunca responde distinto de 200. No pasa por `dispatchNectar`, la fila por conversación ni `MarkDone`.
- Las filas de estado de entrega que ya estén en el WAL siguen saliendo por el replay como hoy.
- Aceptado: tras un reinicio un estado repetido se cuenta otra vez (la memoria de vistos es del proceso).

**b) Disyuntor**, para los demás kinds, antes de `registerNoticeLine`:
- `!Allow()` y el aviso es el cuarto (`conversacion_abierta_por_agente`): 200 con la respuesta de
  siempre («agent»), sin registro de línea ni WAL.
- `!Allow()` y otro kind: 503, cuerpo `{"status":"retry","reason":"local_db_down"}`, sin tocar MySQL
  ni el pool. Un `slog.Warn` como mucho por minuto con el número de rechazados.

**c) Plazo propio de las escrituras.** `registerNoticeLine` e `InsertIfNotExists` corren con
`context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)`: el corte de Néctar ya no
las cancela y fallan a los 3 s. Su resultado alimenta el disyuntor (`Success`/`Failure` según
`IsDown`). La respuesta ante fallo sigue siendo 500.

**d) Reintento de un aviso guardado**, rama `!inserted`:
- `InboxRepo.IsPending(ctx, id)` (nuevo; `SELECT status = 'pending'`, contexto de 2 s).
- Pendiente, `!nectarNoticeInFlight(id)` y `nectarSeenIDs.claim` concedido → 200, flush y
  `dispatchNectar`, como el camino normal.
- Si no, o si `IsPending` falla → 200 sin despachar (lo recoge el barredor, como hoy).
- El log deja de afirmar «ya procesado»: «nectar: aviso duplicado (reintento)» con
  `pending` y `dispatched`.

**e) Despacho idempotente** (`dispatchNectar`, que comparten HTTP, barredor y replay de arranque).
Justo después de `nectarOrder.enter()`:
- si `nectarNoticeInFlight(id)` → no hace nada (el pool lo tiene; él cierra la fila);
- si el id está en `nectarHandled` → solo reintenta `MarkDone` y sale.

`nectarHandled` (memoria nueva, 24 h, misma limpieza que `nectarSeen`) se llena ÚNICAMENTE en los
caminos que terminan en el propio `dispatchNectar`: lista blanca que descarta, mensaje consumido por
el `NotificationManager` y kinds que se cierran en el acto. Nunca lo encolado al pool: si el pool lo
suelta, el barredor debe poder retomarlo (el pool ya deduplica 5 min y `IsInFlight` cubre la espera
del candado).

Esto cubre el hueco real: un mensaje que el `NotificationManager` ya atendió y cuyo `MarkDone` falló
(lo probable con la base lenta) ya no se vuelve a despachar en el mismo proceso.

### 3. Alertas de Telegram (`internal/telegram/alert_handler.go`)

**a) Agrupar por clase.** La clave del agrupado se calcula con el mensaje y los atributos, salvo:
- los que identifican una instancia o cuentan: `event_id`, `conversation_id`, `session_id`,
  `session`, `id`, `call_id`, `message_id`, `appointment_id`, `trace_id`, `phone`, `duration_ms`,
  `waited`, `attempts`, `count`;
- en los valores restantes se sustituyen por `#` los UUID, las cadenas hexadecimales de 16+ y las
  corridas de 5+ dígitos (los códigos cortos —`Error 1040`, `status 404`— se conservan y separan clases).

El cuerpo enviado es el del primer caso, completo como hoy, con el conteo «se repitió N veces más»
que ya existe. Ventana de 5 min, como hoy. `task` y demás atributos de clase siguen separando.

**b) Modo «base local caída».** El handler se suscribe al disyuntor. El estado (abierto, desde
cuándo, contadores) vive en un puntero compartido por los clones de `WithAttrs`/`WithGroup`.
- Al abrir: «🔴 Base local del bot no responde desde HH:MM:SS. El bot no puede atender; Néctar
  reintenta solo. Revisar el servidor (disco, MySQL).»
- Mientras esté abierto NO se envían, solo se cuentan por mensaje, los errores de base local:
  - cualquiera cuyo atributo `error` tenga una marca propia de MySQL (`Error 1040`, `Error 1205`,
    `Error 1213`, `invalid connection`, `bad connection`);
  - los de plazo o cancelación (`context deadline exceeded`, `context canceled`) SOLO si el mensaje
    está en la lista cerrada de operaciones de la base local (`localDBMessages`: inbox persist, mark
    done, registrar la línea, inactivity close, presencia, check expired notifications, ai agent
    summary, pasada de bucle de fondo vencida…; la lista exacta la fija el plan con grep sobre los
    errores del incidente). Un plazo vencido de SIESA, Néctar, Telnyx u OpenAI sale como siempre.
- Lo silenciado no entra al mapa del agrupado (no hay ráfaga al limpiarlo).
- Al cerrar: «🟢 Base local de vuelta tras N min. Errores silenciados: X» y los 5 mensajes más
  frecuentes con su conteo.
- Recordatorio cada 15 min mientras siga abierto.
- Estos tres avisos no se descartan con el canal lleno: se envían con espera (hasta 5 s) desde una
  goroutine propia.

No es el «🚨 URGENTE — volver a Bird»: volver a Bird no arregla la base local.

Sin tráfico de Néctar el disyuntor no abre: los errores de los bucles de fondo llegan agrupados por
clase (a), que ya es poco.

### 4. Log en archivo (`internal/logging/file_writer.go`)

`DailyFileWriter.Write`:
- Fallo de escritura O de rotación: cuenta la línea perdida, guarda la hora de la primera y el primer
  error, y devuelve `len(p), nil`. La primera vez de la racha escribe una línea a `os.Stderr`.
- Con una racha abierta, antes de escribir reabre el archivo (`rotateLocked(curDate)`).
- Si la última escritura fue parcial, antepone `\n` a la siguiente (no se pegan dos renglones).
- Primera escritura buena tras una racha: escribe antes un renglón JSON propio con `time` en
  RFC3339Nano, `level` ERROR, `msg` «logging: líneas perdidas en el archivo», `lost`, `from`, `to`, `error`.
- `Lost() (int64, time.Time)` expone la racha abierta; `/health` añade `"log_file":"error"` mientras
  dure (no cambia `status`).
- `OnRecovered(func(lost int64, from, to time.Time, firstErr string))`: se llama en una goroutine
  aparte (nunca dentro de `Write`: el handler de slog tiene su candado tomado). `main` lo usa para
  emitir un `slog.Error` que llega a Telegram.

### 5. Conexiones de MySQL (`docker-compose.yml`)

`--max-connections` de 50 a 150 (el contenedor tiene 1 GB y 256M de buffer pool; un hilo parado
gasta poco). Da margen; lo que evita los hilos huérfanos son los puntos 1 y 2. Exige recrear `db`.

### 6. Documentación

`CLAUDE.md` (secciones NÉCTAR y ROBUSTEZ): el estado de entrega ya no cierra fila del WAL ni
registra línea; disyuntor; reintento de fila pendiente; agrupado de alertas; log.

## Casos de borde

- **Cliente corta antes de 3 s**: la escritura sigue hasta su plazo y el resultado alimenta el
  disyuntor; la respuesta ya no llega, Néctar reintenta y cae en la rama (d).
- **Reintento mientras la primera petición sigue despachando**: lo impide el `claim`.
- **Barredor y reintento HTTP a la vez**: van en fila por conversación; el segundo ve el aviso en
  vuelo, en `nectarHandled` o ya deduplicado por el pool.
- **Reinicio**: las memorias empiezan vacías; el replay de arranque corre antes de abrir el puerto.
  Un comando (resuelta/devuelta) despachado dos veces es inocuo (ya lo es hoy).
- **Prueba de medio abierto que es un estado de entrega**: no ocurre, los estados de entrega no
  consultan `Allow()` (solo `Open()`).

## Pruebas (el plan las detalla)

- `dbbreaker`: 3 fallos abren; éxito intermedio reinicia; abierto niega; a los 15 s una sola prueba;
  prueba buena cierra, mala reabre; avisos en orden; `-race`.
- Webhook: estado de entrega con repo que falla → 200, `Content-Length: 0`, cero escrituras;
  disyuntor abierto → 503 y cero llamadas al repo y al registro; cuarto aviso con disyuntor abierto →
  200 «agent»; escritura que cuelga → 500 a los ~3 s y `Failure`; reintento de fila pendiente → un
  despacho; fila `done` → ninguno; en vuelo → ninguno; mensaje consumido por el NotificationManager
  con `MarkDone` fallido y luego replay → una sola entrega al manager.
- Alertas: 10 «inbox persist failed» con distinto `event_id` → 1 alerta + «se repitió 9 veces»;
  `Error 1040` y `Error 1205` → 2 alertas; otro `task` → otra alerta; modo caída → 1 aviso de inicio,
  0 errores de base, un `deadline exceeded` de SIESA sí sale, 1 resumen con conteo, sin ráfaga posterior.
- Log: falla y luego funciona → cuenta, reabre, renglón de pérdida antes de la línea siguiente,
  `OnRecovered` una vez y fuera del candado; escritura parcial → renglones separados.

## Despliegue

Sin migraciones ni variables nuevas. `docker compose up -d db` (toma `max-connections`) y luego
`docker compose up -d --build bot`, fuera de 7:00–18:00. Vuelta atrás: imagen anterior.

## Riesgos

- El disyuntor puede rechazar tráfico: por eso exige 3 fallos reales seguidos y se prueba solo cada 15 s.
- Agrupar por clase puede esconder un caso distinto dentro de una clase: sale el primero completo y
  el conteo; el detalle está en el log.
- La lista `localDBMessages` hay que mantenerla: un error nuevo de base local que no esté sale a
  Telegram (agrupado), que es el fallo seguro.

---

## Decisiones tomadas durante la ejecución (mandan sobre lo de arriba)

Salieron de refutar cada paso contra el código:

- **Sonda sin tráfico.** El disyuntor solo se probaba con un aviso de Néctar: de noche quedaba abierto
  horas con la base ya sana. `RunProbe` (cada 5 s, solo abierto, usa la misma prueba que tomaría una
  petición) hace una escritura real, `InboxRepo.ProbeWrite`: la fila fija `dbbreaker-probe` de
  `message_inbox`, en estado `done`.
- **Pruebas espaciadas.** Cada prueba que vence deja su consulta viva en el servidor. Tras cada prueba
  fallida la espera se duplica (15 s, 30 s, 60 s, techo 2 min) y vuelve a 15 s al cerrar.
- **Listeners sin bloqueo.** `OnChange` entrega con una bandera, no con un segundo candado: un listener
  puede volver a llamar al disyuntor.
- **`context.Canceled` nunca es «base caída»**, aunque venga envuelto en un error de red.
- **Cuarto aviso.** Su INSERT informa al disyuntor también cuando sale bien (puede ser la prueba).
- **Contacto sin línea.** Si no se puede leer la línea de la conversación, no se pregunta el contacto:
  el GET volvería a leer la misma tabla, vencería su plazo y marcaría a Néctar como inalcanzable. El
  plazo vencido de quien llama tampoco marca la línea.
- **Trabajo de entregas.** Recupera un pánico (fuera del hilo de la petición tumbaría el proceso).
- **Clave de clase.** Números de 7+ dígitos (no 5+: `131026` y `132000` son causas distintas). Además se
  normalizan horas, tramos numéricos de ruta (`/conversations/3124/`), `nectar:N` y «conversación N», y
  la lista de claves de instancia creció a 30 (entre ellas `stack`, `key`, `attempt`, `callId`, `lost`).
- **Avisos del modo.** El 🔴 sale solo si la base sigue caída a los 20 s; un corte más corto se junta en
  un 🟡 «cortes breves» (uno cada 5 min como mucho), para que una base que aletea no repita la ráfaga.
  Los tres avisos salen por una sola cola: con una goroutine por aviso el 🟢 llegaba antes que el 🔴.
  La pasada vencida de un bucle solo se calla si el bucle es de la base local (`localDBLoops`); el
  resumen pasa por la redacción de PII.
- **Errores de base local.** Sin «bad connection» (también lo da SIESA). Lista de mensajes en
  `internal/telegram/down_mode.go`.
- **Log en archivo.** `Write` nunca devuelve error; con líneas perdidas reabre el archivo en cada línea.

Pendiente conocido, sin corregir: un comando de agente (resuelta/devuelta) que el replay de arranque ya
encoló puede encolarse otra vez con el reintento de Néctar; el segundo no hace nada porque la sesión ya
no está escalada. Y un mensaje ya procesado cuyo cierre de fila falló puede volver a despacharse pasada
la memoria del pool (5 min): ya pasaba con el barredor.
