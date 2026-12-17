# Presencia de los asesores junto a su desempeño

Fecha: 2026-12-17. Repos: bot (Neurobotv2, captura) y dashboard (neuro-bot-dashboard, reporte).

## Por qué

Los reportes por asesor muestran lo que llegó y lo que se atendió: chats y llamadas recibidos, contestados, sin
contestar y terminados. No muestran **cuánta gente había para atender**. Una semana con vacaciones o con asesores
ausentes parece un mal desempeño del equipo, cuando faltaba gente. El dueño quiere leer cada cifra junto a la
disponibilidad real del equipo en cada franja del turno, para distinguir «atendimos mal» de «no había quién
atendiera».

## Objetivos

- Registrar desde el despliegue la presencia real de cada asesor: cuándo estuvo disponible, ausente o desconectado.
- Mostrar, por hora del turno, cuántos asesores estuvieron disponibles frente a lo que llegó y lo que quedó sin
  atender. Se ve por equipo y por asesor.
- Un mismo asesor aparece en una sola fila con sus chats (Néctar) y sus llamadas (Bird), unidos por su correo.

## Fuera de alcance

- Plan de turnos, vacaciones e incapacidades registrados a mano (opción B). Queda para después, si hace falta.
- El WhatsApp de Bird: se elimina el fin de semana del 20-dic. En Bird solo cuentan las **llamadas** y en Néctar
  solo los **chats** (decisión del dueño, 2026-12-17).
- Reconstruir semanas pasadas: no hay historial de presencia antes del despliegue.
- Cambiar cómo se asignan chats o llamadas.

## Lo que no puede pasar

- Que un rato sin datos (el bot caído, Néctar o Bird sin responder) se cuente como «asesor ausente». Debe verse como
  «sin dato».
- Que se guarden o se muestren datos de pacientes. Lo de los asesores (correo y nombre) solo vive en la BD del bot y
  en el dashboard, que ya tiene acceso restringido.
- Que la consulta de presencia moleste a la atención: debe ir aparte, con su propio plazo, y no puede tocar el estado
  de nadie.

## Datos de entrada (comprobado el 2026-12-17)

- **Néctar, `GET /api/bot/agents`** (clave de CUENTA): por asesor `id`, `name`, `active`, `presence` (`available`,
  `away`, `offline`…), `teams` y `open_conversations`. El bot ya lo lee cada `NECTAR_REPORTS_SYNC_MIN` (5 min) y
  **sobrescribe** `nectar_agents` (migración 047): no queda historial. Néctar aprobó y construyó el campo `email`
  (obligatorio y único), todavía sin desplegar. Hasta entonces el campo no viene y el bot debe tolerarlo.
- **Bird, `GET /workspaces/{ws}/agents`** (`BIRD_ACCESS_KEY_ID`): 5 asesores. Cada uno trae `userEmails` (una lista
  con un correo), `availability.status` (`active`, `away`…), `availability.activity` (`available`, `busy`,
  `not-available`, `in-call`…) y las horas `lastStatusSet`, `lastActivitySet` y `updatedAt`. `weeklySchedule` viene
  vacío y `holidays` en null en todos: no sirven como plan.
- **`internal/birdvoice/agents.go`** ya lee los asesores de Bird para timbrar (caché de 3 s, solo mientras hay
  llamadas) y corrige dos trampas: el que figura «en llamada» sin tenerla y el «disponible» cuyo navegador no está
  conectado a la voz («fantasma»).

## Enfoques considerados

1. **Registrar cada cambio de estado, consultando cada minuto (ELEGIDO).** Pocas filas y minutos exactos. Las
   consultas no cobran mensajes.
2. Una foto del estado cada 5 minutos. Más simple, pero unas 100.000 filas al mes y precisión de 5 minutos: una
   ausencia de 4 minutos no aparece.
3. Pedir a Néctar el historial de presencia. Más fiel en chats, pero no existe y Bird tampoco lo da para llamadas.

El dueño eligió la presencia medida sin plan de turnos (opción A) y el enfoque 1.

## Diseño

### Captura (bot)

- Un proceso de fondo propio consulta cada 60 s las dos fuentes: Néctar si el puente está armado y Bird si hay
  credenciales de Bird. Cada consulta tiene su plazo corto y un fallo de una fuente no detiene la otra.
- Por cada asesor compara el estado leído con el último guardado y **solo escribe al cambiar**. Guarda la plataforma,
  el id en la plataforma, el estado normalizado, el estado crudo, la hora en que el bot lo vio y, en Bird, la hora
  que Bird da del cambio.
- Estados normalizados: `available`, `busy` (en llamada u ocupado), `away` y `offline`. Néctar `available` →
  `available`. Bird `status=active` + `activity=available` → `available`; `activity=in-call`/`busy` → `busy`;
  `status=away` o `activity=not-available` → `away`. El resto, según su significado; un valor desconocido se guarda
  crudo como `unknown`.
- **Cortes:** una pasada que falla o no llega en 3 minutos abre un tramo «sin dato» para esa plataforma, que se
  cierra con la siguiente lectura buena. El reporte nunca convierte un hueco en ausencia.
- **Directorio de asesores:** una tabla con plataforma, id, nombre, correo normalizado (minúsculas y sin espacios) y
  si está activo. La unión Bird↔Néctar es por correo. Un vínculo manual (dashboard) manda sobre el correo, para quien
  lo tenga distinto o mientras Néctar no lo envíe.
- **Retención:** la presencia es dato laboral, no de pacientes. Se conserva 400 días (≥ 1 año para comparar) con una
  tarea nocturna. Valor por variable.
- Una migración nueva (el número que siga en main al construir): presencia, directorio y vínculos.

### Reporte (dashboard)

- **Por equipo, por hora del turno** (horario de atención): asesores disponibles (minutos disponibles / 60, de
  chats en Néctar y de llamadas en Bird por separado) junto a lo que llegó y lo que quedó sin atender en esa hora.
  Las horas con un tramo «sin dato» se marcan como tales.
- **Por asesor, en una sola fila:** horas disponibles en chats, horas disponibles en llamadas, y su desempeño de
  siempre (chats atendidos, llamadas contestadas, timbres sin contestar…). Lo que se mide por hora disponible
  (atendidos por hora disponible) sustituye a la comparación sin contexto.
- **Semana o mes:** un indicador de cobertura (horas-asesor disponibles frente a las horas del turno) al lado de los
  KPIs de atención. Una semana floja con poca cobertura se lee como falta de gente.
- Antes del despliegue no hay presencia: esos días se muestran como «sin dato de presencia», nunca como cero.
- Pantalla de vínculos: lista de asesores de Bird y de Néctar, con el vínculo por correo ya hecho y la opción de
  unir o separar a mano.

### Definiciones (decisiones tras la revisión del constructor)

- **Qué es «llegó» y «sin atender»** (se usan las cifras que el dashboard ya calcula, no una nueva):
  - Chats (Néctar): llegó = escalación a un asesor, por la hora de `escalated_at`; sin atender = escalación que venció
    sin respuesta de un asesor (`agent_no_show`, incluida la cola vencida que marca el worker).
  - Llamadas (Bird): llegó = llamada entrante que pasó al timbre de asesores, por la hora de inicio; sin atender =
    timbró y nadie contestó (`rang_no_answer`) más las que no tuvieron asesor (`no_agent_*`). `not_answered_by_flow`
    (el paciente colgó en el menú o eligió WhatsApp) no cuenta como sin atender.
- **Equipo = plataforma:** chats = asesores de Néctar (todos sus equipos juntos, cada asesor una vez); llamadas =
  asesores de Bird. Un filtro opcional por equipo de Néctar (Callcenter, SIAU) si cuesta poco.
- **Turno:** las horas de atención del bot (`cfg.Hours()`, con los festivos de Néctar cuando el puente está armado),
  las mismas para chats y llamadas. Para que el dashboard tenga el denominador exacto por día, el bot guarda cada día
  sus ventanas abiertas (una fila por día, escrita al empezar el día y corregida si cambia el horario). La presencia
  se guarda las 24 h y se recorta al turno al calcular.
- **Ocupado cuenta como presente:** `busy` (en llamada) suma a los minutos disponibles: es tiempo trabajando. Solo
  `away`, `offline` y `unknown` restan. Néctar: `available` → disponible; cualquier otro valor conocido (`away`,
  `offline`, el que publique Néctar) según su nombre; desconocido → `unknown`.
- **Latido y cortes:** cada pasada buena escribe un latido por plataforma (una fila que se actualiza, no una por
  minuto). Al arrancar, si el último latido tiene más de 3 minutos, el tramo desde ese latido hasta ahora queda
  «sin dato». Las horas con tramos «sin dato» se marcan y salen del denominador de cobertura, nunca cuentan como
  ausencia.
- **Identidad:** la unión es al leer (directorio + vínculos), así un vínculo manual posterior también corrige el
  pasado. El directorio nunca borra a un asesor que se fue: queda inactivo con su historial.
- **Vínculo manual:** lo puede editar cualquier usuario del dashboard (no hay otros permisos); cada cambio queda
  registrado con quién y cuándo.
- **Fantasmas de Bird:** cuando `birdvoice` descarta a un asesor por fantasma, se registra en la presencia como
  `unknown` mientras dura el descarte. La consulta de cada minuto es un camino propio, aparte de la caché de 3 s.
- **Zona horaria:** las franjas por hora son de America/Bogota, la del bot.

## Riesgos y límites

- **«Disponible» en Bird no garantiza que pueda contestar:** un asesor con el navegador desconectado de la voz figura
  disponible (el «fantasma» que ya detecta `birdvoice`). La presencia registra lo que dice Bird. Si se quiere, los
  fantasmas que `birdvoice` detecta pueden marcarse en el registro (decisión del constructor si es barato).
- Bird da hasta ~65 s de diferencia con el reloj del servidor: se guardan las dos horas y el reporte usa la del bot.
- Hasta que Néctar despliegue `email`, los asesores de Néctar no se unen solos con los de Bird: hace falta el vínculo
  manual o esperar.
- El horario del turno sale del horario de atención que el bot ya usa (`cfg.Hours()`), no de un plan por asesor.

## Lo que queda al constructor

- Nombres de tablas, columnas e índices, y el número de la migración.
- Si el registro de presencia vive en el bot y el dashboard lo lee de la BD (como hoy con `nectar_agents`), o se
  expone por la API interna. Lo esperado: el dashboard lee la BD, como el resto de los KPIs.
- El diseño visual de las pantallas, dentro del estilo actual del dashboard («Llamadas → Asesores» y «Escalación →
  Por agente»).
