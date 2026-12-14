# Fricción mensual y no agendado por especialidad — diseño

Fecha: 2026-11-29. Repos: Neurobotv2 (bot) y neuro-dashboard. Rama `feat/friccion-mensual` en ambos, desde
`feat/migracion-nectar`.

## Por qué

El dueño quiere ver cada mes **dónde se traba el paciente** (escala, abandona) y **qué no se agendó por especialidad**,
para encontrar la causa, corregirla y medir el mes siguiente si bajó. La rama `feat/reduccion-escalaciones` ya ataca las
causas actuales; esta vista es la que dirá si funcionó.

## Lo que existe hoy

- Dashboard «Escalación»: «Detalle por paso del chat» (`GET /api/escalation/by-state`, `escalations.from_state`, últimos
  N días, top 12) y «Por causa / responsabilidad». «Conversión»: «Dónde se pierden» (`session-breakdown`). Nada por mes,
  nada comparado, nada por especialidad salvo citas creadas y lista de espera.
- Bot: `no_slots_found`, `no_slots_available`, `no_slots_from_waiting_list` guardan `cups_code`; la lista de espera y
  las citas también. El cierre por inactividad (`session_closed_inactivity`, `internal/session/manager.go`
  `checkInactiveSession`) solo guarda `idle_minutes`: por eso el abandono casi nunca tiene CUPS (14 %).
- Especialidad: `cups_procedimientos.asunto_id` (catálogo del bot) → asunto de SIESA (`sis_asunto`, ya expuesto en
  `/api/catalog/ref/asuntos`).

## Decisiones del dueño

1. Dos partes: cambio pequeño en el bot + vista en el dashboard.
2. Página nueva «Fricción» con selector de mes y comparación con el mes anterior; cálculo al vuelo desde los eventos,
   sin tablas de resumen.

## Enfoques considerados

1. **Página nueva «Fricción»** (elegido): todo en un lugar, no toca las páginas que funcionan.
2. Selector de mes en Escalación y Conversión: menos menú, pero la fricción queda partida y la especialidad no cabe.
3. Tabla de resumen mensual que llena el bot: más rápida, pero migración + tarea programada que el volumen (miles de
   sesiones/mes) no justifica.

## Parte 1 — Bot

- `session_closed_inactivity` gana, sin PII: `state` (el paso donde quedó, `CurrentState`), `cups_code` (el de la
  sesión, si hay; solo dígitos/guion, como ya viaja en `no_slots_*`) y `asunto_id` (el del catálogo para ese CUPS, si
  se resuelve; si no, se omite). Leer el contexto de la sesión no debe impedir el cierre: si falla, se cierra igual y el
  evento sale sin esos campos.
- Ajuste del plan: el bot NO resuelve `asunto_id` (lo hace el dashboard con `cups_procedimientos`, ver decisión 3) y el
  cierre de una escalación por silencio no cambia (por la decisión 1 esa sesión cuenta como escalada, desde
  `escalations`).
- Sin migración. Los datos completos empiezan desde el despliegue.

## Parte 2 — Dashboard

### Endpoint
`GET /api/friction?month=YYYY-MM` (por defecto el mes en curso; meses en hora de Colombia, como el resto). Devuelve el
mes pedido y el anterior con la misma forma:

- **Por paso**: por cada estado del chat, `escalated` (filas de `escalations` por `from_state` con `escalated_at` en el
  mes) y `abandoned` (cierres por inactividad, por el `state` del evento; para los anteriores al despliegue, el
  `current_state` de la sesión abandonada si es fiable; si no, «sin dato»). Total y variación contra el mes anterior.
  Con motivo de escalación (`escalation_reason`, migración 051) cuando existe, para el detalle.
- **Por especialidad**: por especialidad (agrupación del asunto), `no_slots` (eventos `no_slots_*` deduplicados por
  sesión+CUPS), `abandoned` (cierres con CUPS) y `waiting_list` (entradas creadas en el mes). Fila aparte «antes de la
  orden» para los abandonos sin CUPS. Detalle por CUPS al expandir.
- Respeta la división por línea que ya usa el dashboard (viejo = Bird/legacy, nuevo = Néctar main) si es barato; si no,
  total.
- Caché como las demás consultas del repositorio.

### Página
`frontend/src/pages/Friccion.tsx` + entrada en `nav.ts`. Selector de mes (◀ ▶), dos tablas (por paso, por especialidad)
con la variación (▲ rojo si sube, ▼ verde si baja); al tocar una fila, motivos o CUPS. Nombres de pasos legibles (reusar
el mapa que ya usa Escalación). Aviso visible: «Abandono por especialidad completo desde el <fecha de despliegue>».

### Decisiones del diseñador (tras la revisión; el dueño puede corregirlas)
1. **Sin doble conteo.** Una sesión cuenta UNA vez por mes en la tabla por paso: si escaló, en `escalated` del paso de
   la escalación (aunque luego callara: `escalation_expired`, que se ve aparte en el detalle como «escaló y no
   volvió»); si no escaló y se cerró por inactividad, en `abandoned` del paso donde quedó.
2. **Varios CUPS.** El evento lleva todos los CUPS de la orden leída que haya en la sesión (`cups_codes`, lista),
   además del `cups_code` en curso; si el contexto no tiene la lista, solo el en curso. En la tabla por especialidad una
   sesión cuenta una vez por cada especialidad distinta de sus CUPS. «Antes de la orden» = abandono sin ningún CUPS en el
   contexto (el plan comprueba en qué paso aparece la primera clave de CUPS y ajusta el nombre si hace falta).
3. **Especialidad sin depender de SIESA.** Mapa fijo en el código del dashboard, asunto → especialidad, a partir de la
   tabla de asuntos de `CLAUDE.md` (1,7,15 Fisiatría; 8,9,16 Neurología; 10,11 Neuropediatría; 2 RX; 3 TAC; 4 RM;
   5 Mamografía; 6 Ecografía; 12 PET/CT; 13 Polisomnografía; 14 EEG/Videotelemetría; 17 Sedación; otro = «Otra»). El
   asunto sale de `cups_procedimientos` (BD del bot), no de SIESA: la vista funciona con SIESA caído.
4. **Por línea.** `escalations` y `sessions` traen `nectar_line`; el abandono toma la línea por join con `sessions`.
   La respuesta trae total y `by_line` como las demás vistas del dashboard; la página muestra el total con el selector de
   línea si ya existe un componente para eso.
5. **Mes anterior incompleto.** La variación se muestra siempre; si alguno de los dos meses empieza antes del despliegue
   del cambio del bot, la columna de especialidad lleva el aviso de datos parciales.
6. **Lista de espera.** Todas las entradas creadas en el mes, cualquiera que sea su estado, por el CUPS de la entrada.

## Fuera de alcance
- Exportación a Excel de esta vista (después, si la piden).
- Alertas automáticas por subidas.
- Cambiar Escalación o Conversión.

## Restricciones
- Nada de PII nueva en `chat_events` ni en la respuesta del endpoint (conteos, estados, CUPS, especialidades).
- No tocar la lógica del flujo del bot; solo el evento.
- Tests: unitario del evento en el bot; integración build-tagged del endpoint en el dashboard (como `ips_integration_test`).
- El `web/` del dashboard no se commitea.

## Lo que queda al constructor
- Comprobar el mapa asunto → especialidad contra los `asunto_id` reales de `cups_procedimientos` (copia local).
- Si `current_state` sirve para el abandono histórico (comprobar en la copia local de producción).
- Detalle visual de la página, siguiendo los componentes existentes (`ChartCard`, `PageHeader`).
