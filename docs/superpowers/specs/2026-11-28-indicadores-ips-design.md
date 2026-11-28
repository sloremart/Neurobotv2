# Indicadores de desempeño del bot y de los asesores en el reporte descargable

Fecha: 2026-11-28. Ramas: `feat/indicadores-ips` en Neurobotv2 y en neuro-dashboard, ambas desde `feat/migracion-nectar`.

## Intención

La IPS organiza sus indicadores y pide que el reporte que se descarga del dashboard de Colibrixa incluya:

- **llamadas:** entrantes, contestadas y no contestadas;
- **chats:** entrantes, resueltos, sin respuesta, abandonados por el usuario, resueltos por un agente y resueltos por el bot.

El dueño reorientó la medición a cómo funciona el bot, para medir el desempeño de los asesores y del bot. El bot escala cuando no puede seguir o cuando el paciente pide un asesor. Lo esperado es que el asesor **responda y devuelva la conversación al bot**, salvo en los casos en que lo correcto es que el asesor cierre.

## Decisiones del dueño

- **Reparto por motivo de escalación:**
  - **Lo esperado es CERRAR:** SIAU (`siau`), póliza (`poliza`), entidad SOAT (`entidad_soat`), medicamento endovenoso (`medicamento_endovenoso`) y Particular Liga (`particular_liga`).
  - **Lo esperado es DEVOLVER al bot:** todos los demás motivos.
- **Enfoque A:** el bot graba el motivo de cada escalación y entrega las llamadas contadas por llamada. El dashboard calcula los indicadores, como hace con el resto de sus cifras, y los agrega al reporte descargable.

## Datos que ya existen (copia de producción, 2026-11-28)

- **`escalations.outcome`:** `returned` (888), `expired` (6.677; en 6.395 el asesor escribió), `agent_no_show` (5.884; el bot retomó) y `completed` (1). Además `first_agent_msg_at`, `resumed_at` y `agent_id`.
- **El motivo (`escalation_reason`)** vive en el contexto de la sesión y NO se guarda en la escalación ni en `chat_events`. Solo se guarda `from_state`.
- **`sessions.status`:** `completed` o `abandoned` (cierre por inactividad).
- **Llamadas:** las da `GET /api/internal/agents/bird-calls`, que lee el listado de Bird Voice (`CallRecord{id, from, to, direction, status, duration, createdAt, endedAt, ringingAt, answeredAt, parentId}`). Hasta ahora agregaba solo por asesor y por tramo: una llamada que suena en dos asesores cuenta dos veces.

## Metas

### 1. Bloque «Bot», por período

| Indicador | Definición |
|---|---|
| Chats entrantes | sesiones creadas en el período, en las dos líneas |
| Resueltos por el bot | sesiones del período con estado `completed` y sin ninguna escalación |
| Escalados | sesiones del período con al menos una escalación; separadas en «el paciente pidió asesor» (motivo `paciente_pidio_asesor`, `siau`, `ocr_pidio_agente`, `emg_pidio_agente` y `sin_convenio`) y «el bot no pudo seguir» (los demás) |
| Abandonados por el usuario | sesiones del período con estado `abandoned` y sin ninguna escalación (el paciente dejó de responder al bot) |

Las cuatro cifras parten las entrantes (más las que siguen abiertas, que se informan como «en curso»).

### 2. Bloque «Asesores», en total y por asesor, por las escalaciones del período

| Indicador | Definición | Lectura |
|---|---|---|
| Escalaciones recibidas | filas de `escalations` del período | volumen |
| Respondidas y devueltas al bot | `outcome = returned` | ✅ esperado |
| Respondidas y cerradas por el asesor | `outcome IN (expired, completed)` y `first_agent_msg_at` no nulo | ✅ si el motivo es de «cerrar»; ⚠️ si es de «devolver» |
| Sin respuesta | `outcome = agent_no_show`, o `expired` sin `first_agent_msg_at` | ❌ ni al paciente ni al bot |
| Abiertas | `outcome` nulo | en curso |

Cada fila del bloque se muestra en cantidad y en % de las recibidas. El indicador de desempeño del asesor es **% esperado = (devueltas + cerradas de motivo «cerrar») / (recibidas − abiertas − sin desenlace − cerradas sin motivo registrado)**. Las escalaciones sin motivo registrado nunca entran al ✅/⚠️.

### 3. Bloque «Llamadas» (Bird Voice), por período

Bird NO une por `parentId` la timbrada al asesor con la llamada del paciente (verificado con datos reales, 2026-11-28): el tramo del asesor es una llamada de primer nivel (`direction = outgoing`, `to` empieza por `client:`). Cuando el asesor contesta, su tramo y la llamada del paciente terminan al mismo segundo (63 de 65 casan con una sola llamada a ±3 s). Por eso se unen por la hora de fin (`endedAt`).

Cada llamada entrante (sin `parentId`, `direction` ≠ `outgoing`, `from` no empieza por `client:`, por su `createdAt`) cae en UNA clase, en este orden:

| Clase | Definición |
|---|---|
| No contestadas por el flujo | `status` ≠ `completed` |
| Contestadas por un asesor | existe un tramo de asesor `completed` con `endedAt` a ≤ 3 s del de la llamada y ese tramo casa con una sola llamada (entre todas las leídas) |
| Sonaron a asesores y nadie contestó | existe un tramo de asesor (cualquier estado) creado dentro de la llamada (aproximada: puede ser de otra llamada simultánea) |
| Terminaron sin llegar a un asesor | el resto, por `duration`: < 30 s, 30 s a < 2 min, ≥ 2 min |

Invariante: entrantes = suma de las seis clases. Timbradas a asesores (tramos con `createdAt` en la ventana): ofrecidas, contestadas (`completed`), no contestadas y mediana de `answeredAt − ringingAt` de las contestadas. Una llamada que suena en dos asesores cuenta dos timbradas.

El detalle por asesor que ya trae el reporte se mantiene.

### 4. Presentación

- **Excel:** el reporte descargable (diario, semanal o mensual) gana la hoja **«Indicadores IPS»**, con los tres bloques y la comparación con el período anterior, como el resto del reporte.
- **PDF:** la misma sección.
- **Pantalla:** la página de reportes muestra los bloques.

## No-metas

- Cambiar cómo atienden los asesores o cómo escala el bot.
- Medir el contenido de las conversaciones.
- Indicadores por línea vieja/nueva (ya existe otra rama para eso; aquí se suman las dos).
- Llamadas de Néctar (Néctar no maneja voz todavía).
- Un envío automático del reporte por correo.

## Anti-metas

- Castigar a un asesor por cerrar una escalación cuyo motivo es de «cerrar».
- Contar dos veces una llamada que sonó en dos asesores.
- Que el histórico sin motivo se clasifique como si lo tuviera.

## Enfoques

1. **El dashboard calcula (ELEGIDO).** El bot graba el motivo y suma llamadas por llamada; el dashboard calcula desde la base del bot y exporta. Sigue la arquitectura actual de los informes.
2. **El bot calcula y el dashboard muestra.** Descartado: rompe el patrón de informes y carga al bot con consultas pesadas.
3. **Archivo mensual automático.** Descartado: no se pidió y el reporte descargable ya existe.

## Diseño

### Bot (Neurobotv2)

- **Migración 051:** `ALTER TABLE escalations ADD COLUMN escalation_reason VARCHAR(64) NULL;`. NULL = escalación anterior al despliegue, «sin motivo».
- **`EscalationRepo.Create`** recibe y graba el motivo. Todos los llamadores pasan `sess.GetContext(sm.CtxEscalationReason)`: escalación de Bird, de Néctar y la de notificaciones (`notification_escalated_agent`). Motivo vacío = NULL.
- **Una lista cerrada en un solo sitio, junto a la tabla de motivos** (`internal/statemachine/escalation_reasons.go`): `func EscalationExpectsAgentClose(reason string) bool`, verdadero para `siau`, `poliza`, `entidad_soat`, `medicamento_endovenoso` y `particular_liga`. El dashboard replica esta lista (abajo), con una prueba de que coinciden.
- **Llamadas:** el endpoint `/api/internal/agents/bird-calls` agrega al JSON un bloque `totals` con `inbound, answered_by_agent, rang_no_answer, no_agent_short, no_agent_medium, no_agent_long, not_answered_by_flow, rings_offered, rings_answered, rings_unanswered, ring_answer_median_sec, partial`, contado según las definiciones de arriba, para la misma ventana. El bloque por asesor no cambia.

### Dashboard (neuro-dashboard)

- **Consultas nuevas en `internal/kpi` o `internal/reports`,** con el patrón del repositorio de KPI y su caché:
  - bloque bot desde `sessions` y `escalations`;
  - bloque asesores desde `escalations` (columna `escalation_reason` si existe, detectada como `hasNectarSchema`; sin ella, todo «sin motivo»);
  - llamadas desde el bloque `totals` del bot (vía `botproxy`).
- **Escalaciones sin motivo** (anteriores a la 051): se cuentan en las cifras de desenlace (devueltas, respondidas y no devueltas, sin respuesta), pero NO entran al ✅/⚠️ por motivo. Se informan como «sin motivo (anteriores al despliegue)». **Decisión mía:** aproximar el motivo por `from_state` mezclaría casos (`ASK_CLIENT_TYPE` es tanto póliza como reintentos) y daría cifras falsas.
- **La lista «esperado cerrar»** se replica como constante en el dashboard, con un test que falla si difiere de la del bot. Ese test lee el archivo del bot si está disponible o una copia fija en testdata; queda a criterio de quien implemente.
- **Exportes:**
  - hoja «Indicadores IPS» en `internal/reports/excel.go`;
  - sección en el PDF (`frontend/src/lib/reportPdf.tsx`);
  - bloque en `Reports.tsx`.
  - Cada cifra con su valor del período anterior y la variación, como los semáforos actuales.

## Pruebas

- **Bot:**
  - migración 051;
  - `Create` graba el motivo (integración);
  - los llamadores pasan el motivo;
  - `EscalationExpectsAgentClose`;
  - agregación de llamadas por hora de fin: el tramo del asesor que termina a ≤ 3 s de la llamada del paciente (y casa con una sola) da 1 entrante y 1 contestada; a 4 s no; ambiguo no cuenta; sin `endedAt` se usa `createdAt + duration`; una llamada en curso (`ongoing`, `ringing`) no se cuenta; la mediana de timbrada con cantidad par promedia las dos centrales; las llamadas iniciadas por un asesor no cuentan.
- **Dashboard:**
  - cada definición de los bloques sobre filas de prueba;
  - escalaciones sin motivo fuera del ✅/⚠️;
  - % esperado;
  - base sin la columna 051;
  - hoja «Indicadores IPS» en el Excel;
  - test de paridad de la lista «esperado cerrar».

## Decisiones mías tras la revisión (el dueño puede cambiarlas)

1. **Estructura de las llamadas de Bird.** Verificada con datos reales: no hay hijos por `parentId` hacia el asesor; la unión es por hora de fin (ver la tabla del bloque «Llamadas»). Una llamada ambigua (su tramo casa con varias) no se da por contestada por un asesor.
2. **Ventana de las llamadas.**
   - Un padre cuenta en el período de su propio `createdAt`.
   - Los tramos de asesor se buscan en todo lo leído, aunque caigan fuera de la ventana (el listado va del más
     nuevo al más viejo, los posteriores ya están leídos).
   - Si se toca el tope de páginas, `totals` lleva `"partial": true` y el reporte muestra «parcial».
3. **Chats entrantes.**
   - Cada sesión es un chat, aunque el mismo paciente escriba dos veces en el período.
   - Las sesiones que nacen de responder a un recordatorio o aviso del bot se informan aparte, como «respuestas a
     notificaciones», y no entran en «entrantes».
   - Los números de prueba de `TESTING_WHITELIST_PHONES` no se excluyen: en producción esa lista está vacía.
4. **Clasificación del bloque bot.**
   - **«Escalados»:** sesiones con al menos una fila en `escalations`, entregada al asesor (Bird, Néctar o
     notificaciones). Una escalación desviada por «no hay asesores» no crea fila: esa sesión cuenta como atendida
     por el bot o abandonada, según su estado.
   - **«En curso»:** sesiones sin estado final.
5. **Quién la pidió.**
   - La partición «el paciente pidió asesor» o «el bot no pudo seguir» se toma del motivo de la PRIMERA escalación
     de la sesión.
   - **El paciente pidió:** `paciente_pidio_asesor`, `siau`, `ocr_pidio_agente`, `emg_pidio_agente` y `sin_convenio`, una lista corta y explícita en los dos repos, con su
     test de paridad.
   - **Sin motivo** (anteriores a la 051): se informan como «sin motivo».
6. **Motivo en cada llamador de `Create`.**
   - Se graba el motivo vigente en ese momento: el de la sesión (`CtxEscalationReason`) o, en las escalaciones de
     notificación, el motivo de notificación que ese camino ya fija (`notificacion_sin_respuesta`, etc.).
   - Quien implemente verifica en cada sitio que el motivo se lee ANTES de que algún paso lo borre, con un test por
     camino: Bird, Néctar y notificación.
7. **Desenlaces.**
   - `completed` sin `first_agent_msg_at` (el asesor pulsó «Resolver») cuenta como «cerrada por el asesor».
   - `outcome` nulo con más de 48 h es «sin desenlace» y queda fuera del denominador del % esperado.
   - Denominador del % esperado: recibidas − abiertas − sin desenlace − cerradas sin motivo registrado.
   - Las categorías parten las recibidas: devueltas, cerradas, sin respuesta, abiertas (< 48 h) y sin desenlace.
8. **Por asesor:** por el `agent_id` asignado, como el informe de asesores actual, con sus mismos nombres y roster.
   Filas sin `agent_id`: «sin asignar».
9. **Períodos:** se reutiliza la ventana del reporte actual (`internal/reports`), en hora local.
10. **Compatibilidad.** Un bot sin `totals` muestra las llamadas como «N/D». `totals` viaja en el mismo JSON
    cacheado que el detalle por asesor.
11. **Paridad de listas:** copia fija en testdata del dashboard, con el test del bot que la regenera o compara.

## A criterio de quien implemente

- Nombres internos y el paquete exacto de las consultas del dashboard.
- El diseño visual de la hoja y de la sección del PDF, siguiendo el estilo del reporte actual.
