# KPIs parte 2 — Panel de dirección

Fecha: 2026-11-29. Repos: Neurobotv2 (bot) y neuro-dashboard, base `feat/migracion-nectar`.
Antecedente: parte 1 (`2026-11-29-kpi-periodo-oportunidad-design.md`): período común [from, to), metas
configurables (`internal/targets`), oportunidad de cita, `internal/specialty`.

## Intención

Demostrar a la gerencia de Neuro **la importancia y la influencia del bot** (palabras del dueño), en
pantalla. No es un informe ni una exportación. Tres cifras grandes: pesos, horas de asesor y cuánta
agenda llena el bot; debajo, el detalle por especialidad.

## Metas, no metas y anti-metas

- **Metas:** una página «Dirección», primera del menú, con el selector de período de la parte 1 y la
  variación contra el período anterior; cifras defendibles ante un gerente que duda.
- **No metas:** Excel/PDF o sumarlo a Informes (el dueño: «en pantalla»); costo por cita (descartado);
  metas `TARGET_*` nuevas para estas cifras; vistas de detalle por entidad/no-show (parte 3).
- **Anti-metas:** inflar cifras. Una cifra que un gerente pueda tumbar con una objeción obvia («esa cita
  la habría dado un asesor», «esa cita no se atendió») daña la demostración más que una cifra menor. Cada
  cifra dice en su ayuda cómo se mide. Ningún dato de paciente sale del bot (solo agregados).

## Decisiones del dueño

1. Propósito: demostrar la importancia e influencia del bot.
2. Ingresos en **dos capas** en la misma tarjeta: «$X movidos por el bot, de los cuales $Y no habrían
   ocurrido sin él».
3. Horas: minutos por tarea configurables; el dueño no conoce los tiempos reales → valores iniciales
   propuestos 8 agendar / 2 confirmar / 5 reprogramar / 3 cancelar; se calibran luego con Néctar.
4. Solo en pantalla.
5. Arquitectura: el bot calcula lo de SIESA (y lo que cruza SIESA con su propia BD); el dashboard arma el
   panel y suma lo que vive en su BD. Un solo `GET /api/direction` en el dashboard.
6. Una cita que el bot creó en SIESA (usuario del bot) **cuenta como del bot aunque un asesor haya
   intervenido** en la conversación (con «/bot orden», «/bot cups» o los campos de Néctar) y la haya
   devuelto: «es justo lo que el bot hace, se apoya en los agentes cuando el paciente se atora». Vale
   para los pesos, «sin el bot» y la agenda que llena. Solo la tarjeta de horas excluye esas tareas
   (el asesor sí gastó tiempo); su ayuda lo dice.

## Enfoques considerados

1. **Bot calcula lo de SIESA, el dashboard arma (elegido).** Igual que la oportunidad de cita. Respeta
   que solo el bot toca SIESA; reutiliza período, caché y patrón de pruebas. Costo: desplegar el bot antes.
2. Dashboard directo a SIESA: segunda puerta a SIESA con credenciales y consultas duplicadas. Descartado.
3. Tabla nocturna de totales: un proceso más que vigilar y el día en curso desactualizado; la caché de
   5 min basta para un panel que se abre pocas veces al día. Descartado por ahora.

## Definiciones (lo que construir)

Período: el de la parte 1, [from, to) en hora local, máx. 92 días. «Cita del bot» = `citas.cod_user_asigna_cita`
= cédula del bot (`SIESA_ASSIGN_USER_CEDULA`, igual que oportunidad; sin cédula configurada o "000000",
las cifras del bot salen vacías con `bot_user_configured=false` y la página lo avisa).

### Tarjeta 1 — Pesos (dos capas)

- **Movido por el bot ($X):** suma del valor de las citas del bot **atendidas** (estado `A`) cuya
  **fecha de cita** cae en el período. Junto: «de $T atendidos en total en SIESA» (todas las citas
  atendidas del período, bot y asesores, mismo cálculo de valor) y «por atender: $Z» (citas del bot no
  canceladas con fecha de cita en el período y ≥ hoy; solo si el período incluye hoy o el futuro).
- **Valor de una cita:**
  - Consulta (asuntos 1, 7, 8, 9, 10, 11): `citas_procedimientos_asuntos.Valor` guardado al agendar; si
    falta la fila o el valor es 0 (pasa en reservas de asesores), la tarifa del contrato por
    `AsuntoPctos` → `sis_proc_precios` (como «TARIFAS POR CONTRATO» del CLAUDE.md). *Decisión del
    diseñador:* así el total $T no queda subvalorado y la participación del bot no se infla.
  - Procedimiento/imagen: Σ `citas_procedimientos.Cantidad` × tarifa del contrato de la cita
    (`contratos.manual` → `sis_proc_precios`, `Tipo_proc='256'`, código exacto y si no, el código base
    antes del guion, como `price_repo.go`). Es un estimado: la pantalla dice «valor estimado a tarifa del
    contrato».
  - Cita sin tarifa encontrada: valor 0, y se cuenta en `sin_tarifa` (la ayuda dice «N citas sin tarifa
    no suman»).
- **Sin el bot no habría ocurrido ($Y ⊆ $X):** de las citas del bot atendidas del período, las que
  cumplen al menos uno de estos criterios (cada cita suma una vez a $Y aunque cumpla varios):
  1. **Fuera de horario:** `citas.fecha_solicitud` cae fuera del horario de atención del bot
     (`config.BusinessHours` vigente, con los festivos que el bot tenga cargados). Limitación aceptada:
     se usa el horario de hoy también para fechas pasadas; la ayuda lo dice.
  2. **Cupo recuperado por lista de espera:** la cita ocupó un cupo cancelado (`RefillCitaIDs` de
     `SlotRecovery`) **y** vino de la lista de espera (la misma regla local de `CountWLBookings`:
     `waiting_list.appointment_id` ∪ `flow_events` `lista_espera/booked`). Un relleno cualquiera no
     cuenta. El criterio se evalúa sobre las citas de $X, con la ventana que `SlotRecovery` necesite
     para reconocerlas. *Decisión del diseñador.*
  3. **Salvada por el recordatorio:** la cita la creó una reprogramación que empezó en un recordatorio:
     su `appointment_created` lleva `reschedule_from` = una cita que tuvo
     `notification_reschedule_self_service` (lleva `appointment_id`), o el `appointment_created` está
     en una sesión con `notification_reschedule_confirmed` (no lleva id: se cruza por sesión) (BD local
     del bot).
  El desglose muestra $ y citas por criterio; como pueden solaparse, la ayuda dice que no se suman.

### Tarjeta 2 — Horas de asesor

- **Tareas resueltas por el bot sin asesor en el período** (BD local, por fecha del evento):
  - agendar: `appointment_created` sin `reschedule_from`;
  - reprogramar: `appointment_created` con `reschedule_from`;
  - confirmar: `notification_confirmed` (incluye las del IVR si emiten ese evento; si el IVR usa otro
    evento, se suma también — lo verifica el constructor);
  - cancelar: `notification_cancel_confirmed` y la cancelación hecha en el flujo por el paciente
    (el constructor identifica su evento).
  - Una tarea no cuenta si en su misma sesión un asesor respondió **antes** de la tarea
    (`escalations.first_agent_msg_at`, o `first_response_at` del tramo de Néctar), aunque luego haya
    devuelto la conversación al bot. Una escalación posterior a la tarea no la quita. *Decisión del
    diseñador*, conforme a la decisión 6 del dueño.
- **Horas** = Σ tareas × minutos de su tipo / 60. **Personas a tiempo completo** = horas /
  (`HORAS_ASESOR_MES` × días del período / 30).
- **Configuración** (env del dashboard, mismo comportamiento que `TARGET_*`: vacío = por defecto;
  inválido o negativo = por defecto + warn que nombra solo la variable): `MINUTOS_ASESOR_AGENDAR=8`,
  `MINUTOS_ASESOR_REPROGRAMAR=5`, `MINUTOS_ASESOR_CONFIRMAR=2`, `MINUTOS_ASESOR_CANCELAR=3`,
  `HORAS_ASESOR_MES=182` (jornada de 42 h/semana). Se publican en la respuesta para que la ayuda diga
  «8 min por cita agendada…».
- **Referencia Néctar:** mediana de minutos de atención (`closed_at − first_response_at`) de los tramos
  de `nectar_waiting_cycles` cerrados en el período; sin tramos → «sin datos de Néctar en el período».
  Solo se muestra; no cambia el cálculo.

### Tarjeta 3 — Agenda que llena el bot

- **% de la agenda ocupada que llenó el bot** = cupos ocupados del período cuya cita es del bot /
  cupos ocupados del período. Cupos = `programacion_medico_detalle` con fecha en el período, agenda
  activa; ocupado = `IdCita` no nulo; libre = sin cita, no bloqueado, con programación (misma regla que
  `Occupancy`).

### Tabla por especialidad

Columnas: Especialidad · Ocupación (ocupados / (ocupados + libres)) · Llenó el bot (%) · Demanda sin cupo
· $ bot atendido · $ sin el bot.

- **Especialidad** con `internal/specialty` (parte 1). Un cupo ocupado va a la especialidad del asunto
  de su cita. Un cupo libre va a la especialidad de su agenda (`programacion_medico_relacion_asunto`); si
  los asuntos de la agenda son de más de una especialidad, a la fila «Agendas mixtas».
- **Demanda sin cupo:** sesiones distintas con `waiting_list_joined`, `slots_none_fit` o
  `no_slots_found` en el período (una sesión cuenta una vez por especialidad), por la especialidad de su
  CUPS con el mismo mapeo CUPS→especialidad que usa Fricción. Sin especialidad conocida → «Sin
  especialidad».
- Fila de total al pie.

### Variación

Las tres tarjetas muestran la variación contra el período anterior (`previousRange` de la parte 1), con
`DeltaBadge`. Sin color de meta (no hay metas de estas cifras).

## Contrato entre repos

- **Bot:** `GET /api/internal/siesa/direccion?from&to` (`to` exclusivo, máx. 92 días, 400 si no; caché
  5 min como el resto). Devuelve solo agregados por asunto, sin PII ni IDs de cita:
  - `value_by_asunto`: asunto × bot (bool) → citas atendidas, valor, sin_tarifa; y para bot, por
    criterio de $Y (fuera_horario, lista_espera, recordatorio) y el total deduplicado.
  - `pending_bot`: citas y valor por atender.
  - `occupancy`: por asuntos-de-agenda (lista ordenada) → ocupados, ocupados_bot, libres; y los
    ocupados por asunto de la cita.
  - `bot_user_configured`, `from`, `to`.
  La forma exacta del JSON la decide el constructor con estas piezas.
- **Dashboard:** `GET /api/direction?from&to` (y `period.FromQuery`): agrupa por especialidad, suma
  demanda, tareas, horas y referencia Néctar, calcula los totales. Si el bot falla: las cifras de SIESA
  dicen «No se pudo leer SIESA» (no «$0»), y las que salen de la BD local se muestran igual.
- Despliegue: bot antes que dashboard.

## Lo que queda al constructor

- La forma exacta del JSON de los dos endpoints y los nombres de tipos.
- Identificar los eventos de cancelación en flujo y de confirmación por IVR (y anotarlo como ruling).
- El formato de pesos (es-CO, abreviado «$48,2 M» en tarjetas y completo en la ayuda).
- Si la consulta de valor necesita dividirse para no pesar en SIESA (`NOLOCK`, `MAXDOP 1`, agregado en
  SQL como `Occupancy`); probarla en la réplica local.
- Textos de ayuda de cada cifra, en el tono de la parte 1.
