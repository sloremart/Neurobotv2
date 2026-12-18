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

## Datos de entrada (comprobado contra el código y una lectura real el 2026-12-17)

- **Néctar, `GET /api/bot/agents`** (clave de CUENTA, `nectar/reports.go:119`): por asesor `id`, `name`, `active`,
  `presence`, `teams` y `open_conversations`. El bot guarda `presence` crudo; el dashboard ya conoce `available`,
  `online`, `busy`, `away` y `offline` (`frontend/src/lib/byLine.ts:67-73`). El sincronizador lee el roster cada
  `NECTAR_REPORTS_SYNC_MIN` (5 min), solo si antes leyó bien los tramos, y **sobrescribe** `nectar_agents`
  (migración 047): no queda historial. Con la clave global (403) el sincronizador se detiene para siempre. Néctar
  aprobó y construyó el campo `email` (obligatorio y único), todavía sin desplegar: el bot debe tolerar que falte.
- **Bird, `GET /workspaces/{ws}/agents`**, con la clave de VOZ (`BIRD_API_KEY_VOICE`, la que usa `birdvoice`; la de
  WhatsApp, `BIRD_ACCESS_KEY_ID`, puede desaparecer con el canal de WhatsApp de Bird). Lectura real (5 asesores):
  `userEmails` (lista con un correo), `availability.status`, `availability.activity` y las horas `lastStatusSet`,
  `lastActivitySet` y `updatedAt`; `weeklySchedule` vacío y `holidays` null. **El código se contradice sobre los
  valores**: `bird/types.go:164-167` dice status `active|inactive` y activity `available|busy|away`; `birdvoice`
  dice activity `available|in-call|not-available` y `lastStatusSet` `active|away|out-of-office`, y decide solo por
  `activity` (`birdvoice/agents.go:224-232`). La lectura real dio `status=away` y `activity=not-available`. El
  mapeo exacto se fija en la primera tarea con lecturas reales en distintos estados (ver «Estados»).
- **Llamadas por llamada:** las tablas `voice_calls` (con `agent_id`, resultado y hora), `voice_rings` (cada timbre
  a un asesor) y `voice_recordings` las crea la rama del bot `feat/metricas-voz` (migración 059), que **es requisito
  previo** de este diseño. Los totales de `/api/internal/agents/bird-calls` (`rang_no_answer`, `no_agent_*`) se
  calculan en vivo contra Bird y no se pueden repartir por hora: no se usan.
- **`internal/birdvoice/agents.go`** lee los asesores cada minuto mientras el canal está abierto y, al leer, puede
  **cambiar** el estado de un asesor trabado (`repair()`, PATCH). Su detección de «fantasmas» es privada y solo
  ocurre tras un timbre. La captura nueva NO reutiliza `agentBoard.state()`.

## Enfoques considerados

1. **Registrar cada cambio de estado, consultando cada minuto (ELEGIDO).** Pocas filas y minutos exactos. Las
   consultas no cobran mensajes.
2. Una foto del estado cada 5 minutos. Más simple, pero unas 100.000 filas al mes y precisión de 5 minutos: una
   ausencia de 4 minutos no aparece.
3. Pedir a Néctar el historial de presencia. Más fiel en chats, pero no existe y Bird tampoco lo da para llamadas.

El dueño eligió la presencia medida sin plan de turnos (opción A) y el enfoque 1.

## Diseño

### Captura (bot)

- Un proceso de fondo propio consulta cada 60 s: Néctar (si el puente está armado y hay clave de cuenta) y Bird (si
  hay `BIRD_API_KEY_VOICE`). Cada pasada usa `utils.RunPass` (plazo por pasada) y un ctx por fila
  (`utils.MarkContext`), como pide CLAUDE.md para los bucles con MySQL. Un fallo de una fuente no detiene la otra.
- **Néctar sin falsas alarmas:** las lecturas de presencia NO cuentan para el aviso URGENTE `nectar_down`
  (`nectar/urgent.go:119-127`): una lectura lenta cada minuto lo dispararía. Se marcan como excluidas del conteo o
  van por un cliente sin ese reporte.
- Por cada asesor compara el estado leído con el último guardado y **solo escribe al cambiar**: plataforma, id en la
  plataforma, estado normalizado, estado crudo, hora en que el bot lo vio y, en Bird, la hora que Bird da del cambio.
- **Estados normalizados:** `available`, `busy`, `away`, `offline`, `unknown`. Néctar: `available`/`online` →
  available; `busy` → busy; `away` → away; `offline` → offline; otro → unknown. Bird: el mapeo de `status` +
  `activity` se fija con lecturas reales (al menos: disponible, en llamada, ausente, fuera de oficina, desconectado);
  `in-call` es busy; `out-of-office` es away; si `status` resulta ser el estado de la cuenta y no la presencia,
  manda `activity`.
- **Latido y cortes:** cada pasada buena actualiza un latido por plataforma (una fila que se sobrescribe). Una
  plataforma sin pasada buena en 3 minutos, o un arranque cuyo último latido es más viejo, deja ese tramo como «sin
  dato». El reporte nunca convierte un hueco en ausencia.
- **Directorio:** Néctar ya tiene `nectar_agents`; se le agregan `email` e `inactive_since` (nunca se borra a quien
  se fue). Bird no tiene roster guardado: tabla nueva con id, nombre, correo y activo. La unión es por correo
  normalizado (minúsculas, sin espacios); un vínculo manual manda sobre el correo. Un solo escritor por tabla: el
  sincronizador de informes deja de escribir `presence` en `nectar_agents` o la captura deja de hacerlo (decisión
  del constructor, pero solo uno), para que «Reportes» no muestre dos presencias distintas.
- **Turno por día:** el bot guarda cada día sus ventanas abiertas por canal, una fila por canal y día: chats según
  `cfg.Hours()` (incluye los festivos de Néctar con el puente armado); llamadas según el horario de Bird que usa
  `birdvoice` («Horario neurodx», con sus festivos; `cmd/server/bird_inbound_wiring.go:23-28`). Se escribe al empezar
  el día y se corrige si el horario cambia. Con `TESTING_ALWAYS_OPEN` no se escribe (falsearía la cobertura).
- **Retención:** la presencia es dato laboral, no de pacientes; ninguna regla de `docs/OBSERVABILIDAD.md` la cubre.
  Se conserva 400 días con una tarea nocturna. Valor por variable.
- Una migración nueva (la que siga en main al construir, después de la 059 de llamadas).

### Reporte (dashboard)

- **Por plataforma, por hora del turno:** asesores disponibles (minutos presentes / 60) junto a lo que llegó y lo que
  quedó sin atender en esa hora. Las horas con tramos «sin dato» se marcan.
- **Por asesor, en una sola fila:** horas presentes en chats, horas presentes en llamadas y su desempeño de siempre.
  Lo que se mide por hora presente (atendidos por hora) acompaña a la comparación sin contexto.
- **Semana o mes:** cobertura (horas-asesor presentes frente a las horas del turno del canal) junto a los KPIs de
  atención. Una semana floja con poca cobertura se lee como falta de gente.
- Antes del despliegue no hay presencia: esos días dicen «sin dato de presencia», nunca cero.
- Pantalla de vínculos: asesores de Bird y de Néctar, unidos por correo, con la opción de unir o separar a mano.

### Definiciones

- **Chats (Néctar):** llegó = escalación, por la hora de `escalated_at`. Sin atender = escalación sin primera
  respuesta de un asesor (`first_agent_msg_at IS NULL` y `outcome IN ('agent_no_show','expired')`), la definición de
  la vista por hora (`kpi/detail_local.go:62-66`, `kpi/ips.go:158`). Así cuenta también la que nadie tomó de la cola.
  Por asesor solo cuentan las que tenía asignadas (`agent_id`), como hoy (`kpi/repository.go:637-642`).
- **Llamadas (Bird):** de `voice_calls`. Llegó = llamada entrante, por su hora de inicio convertida a hora de Bogotá
  (las horas de esas tablas son de Bird, sin zona). Sin atender = los resultados que el dashboard ya marca como
  dentro de la atención y no contestados (`calls/voice.go`: `not_taken`, `no_agents`, `max_wait`, `abandoned`,
  `queue_full`); lo que la vista de llamadas deja fuera de la atención (WhatsApp, cerrada, corta, desconocida) no
  cuenta. Por asesor: sus timbres (`voice_rings`) contestados y sin contestar.
- **Presente:** `available` y `busy`. Restan `away`, `offline` y `unknown`. La presencia se guarda las 24 h y se
  recorta al turno del canal al calcular.
- **Identidad:** la unión es al leer (directorio + vínculos), así un vínculo posterior corrige también el pasado.
  Claves de hoy: chats `escalations.agent_id = nectar:<id>` (sin prefijo en `nectar_agents.id`); llamadas el uuid de
  Bird.
- **Vínculo manual:** lo edita cualquier usuario del dashboard (no hay otros permisos); cada cambio queda registrado.
- **Zona horaria:** las franjas por hora son de America/Bogota.

## Riesgos y límites

- **«Disponible» en Bird no garantiza que pueda contestar:** un asesor con el navegador desconectado de la voz figura
  disponible. Los «fantasmas» que detecta `birdvoice` quedan fuera de la primera versión: solo se conocen tras un
  timbre y su estado es privado.
- **Asesor trabado «en llamada»:** figura busy (presente) hasta que `repair()` lo libera; infla la cobertura justo
  cuando nadie recibe llamadas. Se acepta; el reporte puede marcar tramos busy sin ninguna llamada en `voice_calls`.
- Reloj de Bird desfasado respecto al del servidor: se guardan las dos horas y el reporte usa la del bot.
- Hasta que Néctar despliegue `email`, los asesores de Néctar se unen con los de Bird solo a mano.
- Requisito previo: `feat/metricas-voz` (migración 059) fusionada y desplegada; sin ella no hay llamadas por hora.

## Lo que queda al constructor

- Nombres de tablas, columnas e índices, y el número de la migración.
- Si el registro de presencia vive en el bot y el dashboard lo lee de la BD (como hoy con `nectar_agents`), o se
  expone por la API interna. Lo esperado: el dashboard lee la BD, como el resto de los KPIs.
- El diseño visual de las pantallas, dentro del estilo actual del dashboard («Llamadas → Asesores» y «Escalación →
  Por agente»).

## Estado al 2026-12-18

- Néctar ya entrega `email` en `GET /api/bot/agents` (Plan 64, desplegado el 2026-12-18).
- La migración 059 del bot (llamadas de Bird) ya está desplegada.
- El dueño pidió empezar el 2026-12-18. Hay dos planes: la captura en el bot (`docs/superpowers/plans/2026-12-18-presencia-asesores-captura.md`), que va primero, y después el reporte en el dashboard.
- La tabla de vínculos manuales (`agent_links` y su registro) la crea la migración del bot y la escribe el dashboard.
