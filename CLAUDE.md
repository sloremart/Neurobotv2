# Neuro-Bot — Contexto del proyecto

Chatbot IA para agendamiento de citas médicas vía WhatsApp (Bird API v2).
Lee órdenes médicas (imagen/PDF), identifica CUPS, busca agenda disponible y registra la cita.

---

## MIGRACIÓN DE BASE DE DATOS

| | Sistema anterior | Sistema nuevo (activo) |
|---|---|---|
| **Software clínico** | Antares | **SIESA** |
| **Base de datos** | `datosipsndx` (MySQL) | **`zeussalud_neuro`** (SQL Server) |
| **Estado** | Deprecado — ya no se usa | ✅ Activo desde migración |

> **✅ MIGRACIÓN COMPLETADA.** El paquete `internal/repository/datosipsndx/` (Antares/MySQL) fue
> **eliminado** y reemplazado por `internal/repository/siesa/` (SQL Server). Las interfaces en
> `internal/repository/interfaces.go` no cambiaron; solo la implementación. El driver MySQL
> (`go-sql-driver/mysql`) sigue en uso, pero solo para la **BD local del bot** (`neuro_bot`).

---

## Base de datos: ZeusSalud_Neuro (SIESA)

- **Servidor local (desarrollo):** `LorenaM` (SQL Server, Windows Auth)
- **Base desarrollo:** `ZeusSalud_Neuro`
- **Base de pruebas:** `ZeusSalud_Prueba` (192.168.1.207, Sa/111)
- **Servidor producción:** `192.168.1.207` (SQL Server), base `ZeusSalud_Neuro`, usuario `sa`.
  Credenciales reales en el `.env` de prod (NO aquí — este archivo se commitea).
- **Conexión sqlcmd:** `sqlcmd -S LorenaM -d ZeusSalud_Neuro -E -No`
- **Drivers Go:** `github.com/microsoft/go-mssqldb` (SIESA/SQL Server) + `go-sql-driver/mysql`
  (BD local `neuro_bot`). El bot usa AMBOS.

---

## FLUJO GENERAL DEL CHATBOT

```
1. IA lee imagen/PDF de la orden médica
2. Extrae CUPS(s) de la orden
3. Tabla externa (propia del bot): CUPS → { cod_medi, id_asunto, tipo, id_consultorio }
4. SIESA: buscar slots disponibles filtrando por Medico = cod_medi + id_consultorio
5. Paciente elige fecha/hora
6. INSERT según tipo:
   - Consulta  → citas + citas_procedimientos_asuntos + UPDATE detalle
   - Procedimiento/Imagen → citas + citas_procedimientos (1 fila/CUPS) + UPDATE detalle
```

---

## TRES TIPOS DE CITA

| Campo | CONSULTA | PROCEDIMIENTO | IMAGEN |
|-------|----------|--------------|--------|
| `asunto` | 1,7,8,9,10,11 | 13,14,15,16 | 2,3,4,5,6,12 |
| `id_sede` | **2** | **2** | **3** |
| `primera_vez_control` | 1=1ªvez / 2=ctrl | **siempre 2**, salvo EEG (asunto 14) = 1 | **siempre 2** |
| `tipo_servicio` en citas | NULL | código servicio | código servicio |
| Tabla CUPS | `citas_procedimientos_asuntos` | `citas_procedimientos` | `citas_procedimientos` |
| Precio al agendar | **SÍ** (en cpa.Valor) | NO (se liquida al atender) | NO |
| Slots a bloquear | 1 | 1 por CUPS | 1-N según duración |

---

## MAPA DE ASUNTOS (sis_asunto)

| id | nombre | id_sede | id_consultorio | servicio_codigo |
|----|--------|---------|---------------|-----------------|
| 1 | CONSULTA PRIMERA VEZ FISIATRIA | 2 | 18-21 | 12 |
| 2 | RX | **3** | 2 | 4 |
| 3 | TOMOGRAFÍA | **3** | 3 | 5 |
| 4 | RESONANCIA | **3** | 4 | 6 |
| 5 | MAMOGRAFIA | **3** | 5 | — |
| 6 | ECOGRAFIAS | 2 | 1,6,7,8 | 7 |
| 7 | CONSULTA DE CONTROL FISIATRIA | 2 | 18-21 | 12 |
| 8 | CONSULTA 1ª VEZ NEUROLOGIA | 2 | 9,11,12,13 | 11 |
| 9 | CONSULTA CONTROL NEUROLOGIA | 2 | 9,11,12,13 | 11 |
| 10 | CONSULTA 1ª VEZ NEUROPEDIATRIA | 2 | 29 | 13 |
| 11 | CONSULTA CONTROL NEUROPEDIATRIA | 2 | 29 | 13 |
| 12 | PET/CT | **3** | 28 | 10 |
| 13 | POLISOMNOGRAFIAS | 2 | 26 | 16 |
| 14 | ELECTROENCEFALOGRAMAS-VIDEOTELEMETRIAS | 2 | 27 | 15 |
| 15 | PROCEDIMIENTOS FISIATRIA | 2 | 22-25 | 20 |
| 16 | PROCEDIMIENTOS NEUROLOGIA | 2 | 10,14 | 18 |
| 17 | SOPORTE SEDACION | 2 | 30 | 21 |

> SIESA tiene además (sin flujo del bot): 18 VALORACIÓN PREANESTÉSICA, 19 DOPPLER, 20 APLICACIÓN DE MEDICAMENTOS,
> 21/22 TELECONSULTAS DE NEUROLOGÍA (primera vez / control) y 23 BIOPSIAS. La analítica cuenta 21/22 como consulta
> y los demás con imágenes y procedimientos (`consultAsuntos`, `internal/specialty` del dashboard).

---

## CUPS DE NEUROLOGÍA (AsuntoPctos)

| Asunto | CUPS | Descripción |
|--------|------|-------------|
| 8 | **890274** | CONSULTA 1ª VEZ ESPECIALISTA EN NEUROLOGÍA |
| 9 | **890374** | CONSULTA CONTROL ESPECIALISTA EN NEUROLOGÍA |
| 10 | **890275** | CONSULTA 1ª VEZ NEUROLOGÍA PEDIÁTRICA |
| 11 | **890375** | CONSULTA CONTROL NEUROLOGÍA PEDIÁTRICA |

> Fuente: tabla `AsuntoPctos` (NO la tabla CUPS genérica)

---

## MÉDICOS Y TÉCNICOS CONFIRMADOS

| cod_medi | Nombre | Consultorio habitual | id_consultorio | id_sede | Tipo |
|----------|--------|---------------------|---------------|---------|------|
| 3 | WILLIAM GARCIA ROSSI | RESONANCIA SEDE 02 | 4 | 3 | Imagen |
| 4 | SILVIO LOPERA FERNANDEZ | TAC SEDE 02 | 3 | 3 | Imagen |
| 11 | FABIO PEREZ CABALLERO | RX SEDE 02 | 2 | 3 | Imagen |
| 17 | SEBASTIAN POSADA BUSTOS | NEUROLOGÍA PEDIÁTRICA 01 | 29 | 2 | Consulta |
| 19 | WILLINGTON CHONA SUAREZ | FISIATRÍA (rota) | 18/23/24 | 2 | Consulta/Proced |
| 20 | ROBERTO ORTEGA VILLALBA | NEUROLOGÍA 01 CONSULTA | 9 | 2 | Consulta |
| 22 | MARIO VELASCO MARQUEZ | NEUROLOGÍA 03 CONSULTA | 12 | 2 | Consulta/Proced |
| 23 | LORENA PLAZAS RUIZ | NEUROLOGÍA 02 CONSULTA | 11 | 2 | Consulta/Proced |

> Un médico puede rotar entre consultorios — no hay asignación fija. Siempre consultar la agenda activa.

---

## QUERY: BUSCAR SLOTS DISPONIBLES

```sql
SELECT
    pmd.IdProgramacionMedico,
    pm.id_programacion,
    pm.id_sede,
    pmr.id_consultorio,
    con.nombre                              AS consultorio,
    CAST(pmd.Fecha AS DATE)                 AS fecha,
    CONVERT(VARCHAR(5), pmd.Fecha, 108)     AS hora,
    CASE WHEN DATEPART(HOUR, pmd.Fecha) < 12
         THEN 'am' ELSE 'pm' END            AS meridiano
FROM programacion_medico_detalle pmd
JOIN programacion_medico pm
    ON pm.id = pmd.IdProgramacionMedico AND pm.activo = 1
JOIN programacion_medico_relacion pmr
    ON pmr.id_programacion = pm.id
JOIN consultorios con
    ON con.id = pmr.id_consultorio
WHERE pmd.Medico          = @cod_medi
  AND pmr.id_consultorio  = @id_consultorio
  AND pmd.IdCita          IS NULL
  AND pmd.Bloqueado       = 0
  AND pmd.SinProgramacion = 0
  AND CAST(pmd.Fecha AS DATE) >= CAST(GETDATE() AS DATE)
ORDER BY pmd.Fecha
```

---

## INSERT FLUJO A — CONSULTA MÉDICA

```sql
-- 1. Insertar cita
INSERT INTO citas (
    autoid, cod_medi, fecha, hora, meridiano, estado,
    asunto, empresa, contrato, fecha_solicitud,
    id_programacion, id_sede, cod_user_asigna_cita,
    primera_vez_control, formaSolicitud, tipoUsuario,
    es_terapia, Adicional, CodGrupo, EsCitaMultiple,
    lugarAtencion, fecha_usuario_desea_cita
) VALUES (
    @autoid, @cod_medi, @fecha, @hora, @meridiano, 'P',
    @asunto, @empresa, @contrato, GETDATE(),
    @id_programacion, 2, @cod_usuario,
    @primera_vez_control,   -- 1=primera vez, 2=control
    2, @tipoUsuario,        -- tipoUsuario: '01'=contributivo, '02'=subsidiado
    0, 0, 0, 0, 0, CAST(GETDATE() AS DATE)
);
DECLARE @nueva_cita INT = SCOPE_IDENTITY();

-- 2. Obtener CUPS y tarifa
DECLARE @cups VARCHAR(20), @nom VARCHAR(300), @valor DECIMAL(18,2), @svc INT;
SELECT @cups = ap.CodProcedimiento, @nom = ap.NomProcedimiento,
       @valor = spp.Precio, @svc = ap.Servicio
FROM AsuntoPctos ap
JOIN contratos ct ON ct.codigo = CAST(@contrato AS INT)
JOIN sis_proc_precios spp
    ON spp.Cod_manual = ct.manual AND spp.Codigo_proc = ap.CodProcedimiento AND spp.Tipo_proc = '256'
WHERE ap.Asunto = @asunto;

-- 3. Registrar CUPS y tarifa
INSERT INTO citas_procedimientos_asuntos (
    IdCita, IdSisDeta, Asunto, Servicio, TipoManual,
    CodProcedimiento, NomProcedimiento, Valor, FechaRegistro
) VALUES (@nueva_cita, 0, @asunto, @svc, '256', @cups, @nom, @valor, GETDATE());

-- 4. Marcar slot ocupado
UPDATE programacion_medico_detalle SET IdCita = @nueva_cita
WHERE IdProgramacion = @id_programacion
  AND CAST(Fecha AS DATE) = @fecha
  AND CONVERT(VARCHAR(5), Fecha, 108) = @hora;
```

---

## INSERT FLUJO B — PROCEDIMIENTO O IMAGEN

```sql
-- 1. Insertar cita
INSERT INTO citas (
    autoid, cod_medi, fecha, hora, meridiano, estado,
    asunto, empresa, contrato, fecha_solicitud,
    id_programacion, id_sede, cod_user_asigna_cita,
    primera_vez_control, formaSolicitud, tipoUsuario,
    es_terapia, Adicional, CodGrupo, EsCitaMultiple,
    lugarAtencion, fecha_usuario_desea_cita, tipo_servicio
) VALUES (
    @autoid, @cod_medi, @fecha, @hora, @meridiano, 'P',
    @asunto, @empresa, @contrato, GETDATE(),
    @id_programacion, @id_sede, @cod_usuario,
    2, 2, @tipoUsuario,
    0, 0, 0, 0, 0, CAST(GETDATE() AS DATE), @codigo_servicio
);
DECLARE @nueva_cita INT = SCOPE_IDENTITY();

-- 2. Insertar CUPS (repetir por cada procedimiento)
INSERT INTO citas_procedimientos (id_procedimiento, tipo, id_cita, Servicio, Cantidad)
VALUES (@cups, '256', @nueva_cita, @codigo_servicio, 1);

-- 3. Marcar slots ocupados
UPDATE programacion_medico_detalle SET IdCita = @nueva_cita
WHERE IdProgramacion = @id_programacion
  AND CAST(Fecha AS DATE) = @fecha
  AND Fecha >= CAST(CAST(@fecha AS VARCHAR) + ' ' + @hora + ':00' AS DATETIME)
  AND Fecha < DATEADD(MINUTE, @num_procedimientos * @intervalo,
                      CAST(CAST(@fecha AS VARCHAR) + ' ' + @hora + ':00' AS DATETIME));
```

---

## TARIFAS POR CONTRATO

### Para consultas (via AsuntoPctos)
```sql
SELECT ap.CodProcedimiento, ap.NomProcedimiento, spp.Precio AS tarifa
FROM contratos ct
JOIN AsuntoPctos ap ON ap.Asunto = @asunto
JOIN sis_proc_precios spp
    ON spp.Cod_manual = ct.manual AND spp.Codigo_proc = ap.CodProcedimiento AND spp.Tipo_proc = '256'
WHERE ct.codigo = @cod_contrato
```

### Para procedimientos/imágenes
```sql
DECLARE @cups_base VARCHAR(20) = LEFT(@cups, CHARINDEX('-', @cups + '-') - 1);
SELECT TOP 1 spp.Precio
FROM contratos ct
JOIN sis_proc_precios spp
    ON spp.Cod_manual = ct.manual
    AND spp.Codigo_proc IN (@cups, @cups_base)
    AND spp.Tipo_proc = '256'
WHERE ct.codigo = @cod_contrato
ORDER BY CASE WHEN spp.Codigo_proc = @cups THEN 0 ELSE 1 END;
```

### Validar cobertura de CUPS por contrato
```sql
SELECT s.cod_proc, spp.Precio, s.requiere_autorizacion
FROM contratos ct
JOIN servicios s ON s.contrato = ct.codigo AND s.cod_proc = @cups
JOIN sis_proc_precios spp
    ON spp.Cod_manual = ct.manual AND spp.Codigo_proc = s.cod_proc AND spp.Tipo_proc = '256'
WHERE ct.codigo = @cod_contrato
-- Sin filas = CUPS no cubierto por ese contrato
```

---

## CONTRATOS PRINCIPALES

| codigo | alias | manual | regimen |
|--------|-------|--------|---------|
| 4 | SANITAS EVENTO CONTRIBUTIVO | 11 | 1 |
| 5 | SANITAS MRC SUBSIDIADO | 8 | 2 |
| 7 | SANITAS EVENTO SUBSIDIADO | 11 | 2 |
| 8 | PARTICULAR TARIFA PLENA | 32 | 4 |
| 12 | SALUD TOTAL SUBSIDIADO | 15 | 2 |
| 13 | SALUD TOTAL CONTRIBUTIVO | 15 | 1 |
| 14 | CAPITAL SALUD CONTRIBUTIVO | 34 | 1 |
| 15 | CAPITAL SALUD SUBSIDIADO | 34 | 2 |
| 21 | FOMAG | 10 | 7 |
| 22 | COLSANITAS PLAN MODULAR | 21 | 5 |
| 24 | MEDISANITAS | 29 | 5 |

> `tipoUsuario` en citas: regimen=1 → '01', regimen=2 → '02', otros → '01'

---

## SEDE

- **"SEDE 01"** en SIESA UI = **`id_sede = 2`** en BD (NO es 1)
- **"SEDE 02"** (imágenes) = **`id_sede = 3`**

---

## TABLAS PARA CREAR AGENDA (programacion_medico)

Solo necesario si el bot debe crear agendas nuevas (normalmente las crea el admin de SIESA):

1. **`programacion_medico`** — INSERT sin `id`; luego `UPDATE id_programacion = SCOPE_IDENTITY()`
2. **`programacion_medico_relacion`** — vincula agenda a consultorio (`id_sede=2`, `tipo_empresa='ENTIDADES'`)
3. **`programacion_medico_detalle`** — un slot por cada intervalo; `IdProgramacionMedico = pm.id` (IDENTITY)
   - `Bloqueado=0, SinProgramacion=0, Adicional=0, Reservada=0, IdCita=NULL`
   - `PuntoAtencion=2` (SEDE 01) o `3` (SEDE 02)

---

## REGLAS CRÍTICAS

1. `citas.cod_medi` = `programacion_medico_detalle.Medico` — **siempre deben coincidir**
2. `programacion_medico_detalle.IdProgramacionMedico` = `programacion_medico.id` (el IDENTITY)
3. `id_sede = 2` para consultas y procedimientos; `id_sede = 3` para imágenes
4. `log_citas` se llena automático por SIESA — NO insertar manualmente
5. Los CUPS con sufijo (ej: `891901-72`) se buscan en `sis_proc_precios` por código base
6. `citas_procedimientos_asuntos` → solo consultas médicas
7. `citas_procedimientos` → solo procedimientos/imágenes (puede ser múltiple por cita)

---

## DATOS DE PRUEBA

- **Paciente prueba** (ZeusSalud_Prueba): `autoid=5`, empresa `EPS005`, contrato=4
- **Médico referencia**: `cod_medi=20` → ROBERTO MARIO ORTEGA VILLALBA

---

## MIGRACIÓN A SIESA — COMPLETADA ✅

- [x] Driver SQL Server `github.com/microsoft/go-mssqldb` agregado.
- [x] `internal/repository/siesa/` implementa todas las interfaces.
- [x] `internal/repository/datosipsndx/` (Antares/MySQL) eliminado.
- [x] Servidor SIESA de producción confirmado (`192.168.1.207` / `ZeusSalud_Neuro`).
- [x] Mapeo de paciente (`autoid`) y de entidad/contrato (`empresa` + `contrato`) implementado.

---

## NÉCTAR (mensajería)

- La mensajería migra de Bird a Néctar portando el puente de hdg-bot (`internal/nectar`, `bird.NectarBridge`);
  diseño en `docs/superpowers/specs/2026-10-27-migracion-nectar-design.md`.
- Salida a producción (plan del dueño, 2026-11-30): `docs/PLAN-PASO-A-NECTAR.md`. Día 0 el número de resultados de n8n
  entra como línea principal (por ahí salen las plantillas) y el de citas sigue en Bird con el anuncio; día +7 el de Bird
  pasa a Néctar como línea vieja y los asesores de WhatsApp a Néctar (voz sigue en Bird, a Néctar en ≤4 meses). Equipos
  Neurodx: 8 Callcenter (todo agendamiento), 7 SIAU (`siau:7` solo con asesores y canal asociado).
- `NECTAR_BASE_URL` vacía = puente apagado (todo por Bird). Configuración a medias (faltan clave, secreto de ida o de avisos) = puente apagado + error en
  el arranque (`nectarBridgeFromConfig`); lo mismo con una URL sin https que no sea de un stub local (`nectar.SafeBaseURL`). `/health` publica `nectar_host` (solo host).
- Secretos: `NECTAR_SERVICE_KEY` y `NECTAR_NOTICE_SECRET` por cuenta (`openssl rand -hex 32`);
  `NECTAR_REQUEST_SECRET` = `BOT_WEBHOOK_SECRET_INBOUND` compartido. Nunca valores reales en el repo.
- Apertura con plantilla (`POST /api/bot/conversations/open`, `NECTAR_CHANNEL_ID`): las plantillas se identifican por nombre+idioma
  (`NECTAR_TEMPLATE_NAMES`); el pending se llama `nectar:<conversation_id>` y guarda el teléfono en `ContactPhone` (el IVR de las 13:00
  sigue por Bird Voice). 409 `already_open` con `mine=false` no envía nada; ante duda (502, 504, `attempt_in_doubt`) no hay reintento
  (evento `notification_in_doubt`); en esos casos el recordatorio del día antes deja un pending `Unsent` para el IVR (abajo) y lo
  demás (mismo día incluido) no deja pending; solo el 503 o el 429 con `Retry-After` se reintentan (máx. 2, misma clave).
- Recordatorio del día antes SIN respuesta (ni WhatsApp ni IVR) en Néctar (decisión del dueño 2026-12-14, `notifications/nectar_hold.go`):
  no se escala al asesor (no puede llamar y la ventana de 24 h está cerrada) ni se limpia tras la gracia del IVR; queda abierto hasta
  entre las 19:56 y las 19:59 del mismo día (hora fija por conversación, `holdSpread`, para no cerrar todas a la vez; fin de `config.PatientNoticeWindow`; `RetryCount` = `retryHoldUntilEvening`, 4, persistido) para que un botón tardío
  cuente, y luego se cierra en silencio (`notif_recordatorio/no_response_closed`, historial `expired`). NO hasta la hora de la cita: un
  pending vivo bloquea los demás recordatorios e IVR del paciente (`HasPendingForContact`) y atrapa su texto libre. Con o sin
  `CONFIRMATION_FOLLOWUP_ENABLED`. El que no salió por WhatsApp (`Unsent`, solo IVR) y nadie contestó tampoco se escala ni se le escribe.
  Bird (recordatorio que sí salió), el del mismo día y las demás escalaciones de avisos (SIESA falló o caída, texto libre >3) no cambian.
- Cierres hacia Néctar (2026-12-26, `nectar.CloseRetrier`, en `LineRouter.Close`): un `/close` que falla por corte, 5xx o 429 se reintenta en
  segundo plano a los 5 s, 30 s, 2 min y 5 min (o el `Retry-After` si es mayor; hasta 50 % más al azar), y NUNCA si la conversación volvió a
  usarse (sesión activa o escalada, o aviso pendiente); si no sale, `infra/nectar_close_undelivered`. En memoria: un reinicio los pierde.
  `/escalate` espera el `Retry-After` de hasta 10 s de un 429 o 503 y repite una vez. Néctar no frenará al bot hasta que se le confirme
  por escrito que esto está desplegado y el dueño lo autorice.
- Datos de plantilla (incidente 2026-12-15: un dato de UN paciente detuvo la corrida y 197 se quedaron sin WhatsApp): el puente limpia
  cada valor antes de enviarlo (`nectar.sanitizeTemplateParam`: saltos de línea → «, », tab/control → espacio, invisibles fuera, espacios
  colapsados, tope 1024); vacío → respaldo (`templateParamFallback`: patient_name, clinic_name, procedures, procedure_name) o, sin respaldo
  (fecha, hora), `TemplateParamError` sin llamar a Néctar. El 400 `template_parameters` es de ESE paciente SOLO con expected == received, un
  único `placeholders` que el bot envió y la frase «el dato …» (regla acordada con Néctar); si no, configuración y se detiene como antes. El
  del paciente se salta (pending `Unsent` razón `template_param` para el IVR), la corrida sigue y deja UN ERROR a Telegram con cita, fecha,
  hora, médico, plantilla, dato y motivo, sin valor ni teléfono. Reenvío MANUAL de los que no salieron:
  `POST /api/internal/send-reminders?resend_unsent=true` (`Tasks.ResendUnsentReminders`; reclama el Unsent intacto de la cita de mañana con
  `ClaimUnsentForResend`, que cierra primero en la BD; no reenvía con el IVR llamando; si falla, vuelve el Unsent). El cron nunca reenvía.
  Re-corrida del mismo día: quien YA recibió hoy la plantilla de esa cita (chat_events `notification_sent` type `confirmation` desde las
  00:00, `EventRepo.RemindersSentSince`) no la recibe otra vez aunque su pending se haya cerrado al confirmar (2026-12-15: 4 duplicados);
  si la consulta falla se envía sin ese filtro con UN error. NUNCA filtrar por el estado de SIESA: el recordatorio del día antes va a todos,
  confirmados o no (regla del dueño); el IVR solo a los que no confirmaron.
- Recordatorio del día antes que no salió → pending de confirmación `Unsent` bajo el teléfono (`+57…`, migración 046) para el IVR:
  solo un botón de esa plantilla (Confirmar/Reprogramar/Cancelar) cuenta como respuesta (con Néctar lo adopta por el contacto, `AdoptPhonePending`, no si la sesión está
  escalada); cualquier otro mensaje sigue el flujo normal y el pending queda para el IVR.
- Los botones de las plantillas en Meta deben titularse EXACTAMENTE (sin importar mayúsculas ni tildes; fuente
  `internal/notifications/template_buttons.go`): confirmación/reprogramación «Confirmar», «Reprogramar», «Cancelar»; cancelación admin
  «Entendido», «Reprogramar»; lista de espera «Agendar», «No, gracias». Néctar entrega el título como `interactive_reply_id` y el bot lo traduce a payload.
- Nombres de parámetro de plantilla hacia Néctar: Meta rechaza al enviar (código 100) los de más de 20 caracteres aunque apruebe la plantilla;
  `nectar.metaParamNames` traduce `appointment_{date,time}_{cancel,new}` a `old_date`/`old_time`/`new_date`/`new_time` (plantillas `_v2` de reprogramación).
- Título de botón o de fila de lista ESCRITO = elegirlo (2026-11-30, `statemachine/typed_reply.go`): la máquina guarda las opciones del ÚLTIMO
  mensaje interactivo (botones o lista) y su paso (`_shown_buttons`); en ese paso, un texto igual a un título (sin mayúsculas, tildes, emojis ni
  puntuación final) llega como postback; dos opciones con el mismo título no se traducen. Sirve para números que no reciben interactivos
  (Meta 131026, p. ej. el canal de pruebas de Néctar) y para quien escribe lo que ve.
- Contacto (D2): el bot lee `contact` de `GET state` una vez por conversación (caché 24 h) y lo guarda en `contact_identifier`
  (migración 045); `TESTING_WHITELIST_PHONES` rige para los entrantes de Néctar con ese contacto (contacto vacío pasa).
- Horario: `NECTAR_SCHEDULE_ENABLED` (por defecto false) hace que el horario y festivos de Néctar manden en atención y escalación; encenderlo
  solo cuando los tres equipos tengan horario en Néctar (si no, publica «cerrado toda la semana» y las escalaciones se desvían).
  Apagada y con puente rige la semana de siempre con los festivos de Néctar (`GET /api/bot/schedule`; son de la entidad, no de equipo ni
  canal, y por eso exigen la clave de CUENTA: la global lee los de todas), sin mirar sus ventanas: nunca «cerrado toda la semana». Si Néctar no
  responde, sigue la última lista buena con un Warn. Sin puente, sin festivos. El texto de ayuda con el horario sigue igual (`SameAsDefault`).
  En los dos modos el refresco comprueba una vez la clave con `GET agents`: con la global (403 `account_key_required`) no publica nada (rige la
  semana de siempre sin festivos de Néctar, nunca «cerrado toda la semana») y se detiene con un solo error; si Néctar no responde, como siempre.
- Lo que Neuro pide a Néctar es aditivo: no debe romper a hdg-bot.
- Equipo de medicamentos (dueño, 2026-12-30): `NECTAR_TEAM_BY_GROUP` acepta `medicamentos:<id>` (`NectarGroupMedication`, no es un grupo de
  CUPS). Regla: mientras el paciente se identifica o se registra, el equipo de siempre (Callcenter); ya identificado y con un trámite de
  medicamentos, SIEMPRE ese equipo, también en la pregunta de «no hay asesores» y en la elección «asistente / esperar a un asesor». Si no
  hay nadie, es «no hay asesores» como en SIAU: nunca se pasa a Callcenter. Lo decide la marca `medication_case` (`sm.CtxMedicationCase`):
  la ponen el desvío de ASK_MEDICAL_ORDER (paciente ya identificado), la orden de aplicación desviada a ese flujo o que escala con dudas, y
  SEARCH_SLOTS si el CUPS es del grupo 992 (`config.IsMedicationCups`; cubre lista de espera, reprogramación y CUPS del asesor); la quitan
  el menú (medicamentos, agendar, consultar, resultados), una foto en el menú, pedir o leer una orden corriente y buscar cupo para otro CUPS. Los
  avisos de citas 992 van también a ese equipo. SIAU gana, y sin la clave rige el grupo del CUPS. Poner la clave solo cuando el equipo
  tenga asesores y cubra los dos canales (la línea vieja usa el mismo mapa).
- Disponibilidad por equipo (Plan 64 de Néctar): el gate «no hay asesores» pregunta `GET …/availability?team_id=N` con el mismo equipo que sugiere el sobre (`suggestedTeam`: grupo del CUPS o `siau`), y lo mismo las ofertas previas de asesor (`agentsAvailable`: botón «Hablar con agente» del OCR y «agente» del menú final); sin equipo, por canal como siempre. La lectura del asistente IA (`Availability`) sigue por canal. Antes del Plan 64 Néctar ignora el parámetro (sus rutas de lectura del bot no leen la consulta, `TestBotReadRoutesIgnoreUnknownQueryParameters`), así que no lleva bandera.
- Informes de asesores (D5, `internal/nectarreports`): con puente, cada `NECTAR_REPORTS_SYNC_MIN` (5) el bot copia tramos
  (`waiting-cycles`, receta §3(a), desde `DataFloor`) y roster (`agents`) a las tablas de la migración 047 y completa las
  escalaciones `nectar:*` (`agent_id` = `nectar:<id>`, primera respuesta, mensajes, solo `expired` sin respuesta→`agent_no_show`; `completed` = un agente pulsó «Resolver», igual que en Bird; la cola vencida la marca el worker); exige la
  clave de CUENTA: con la global (403) se detiene con un solo error en el log. La atención sigue `previous_cycle_id` salvo
  desde un tramo `resolved`: desde el Plan 49 una reapertura apunta al resuelto y es otra atención.
- Menús del agente por paso: cada paso escalable registra sus opciones/campos (`sm.RegisterReturnMenu` y afines, llamado
  donde se registra el estado), más las universales `bot_reanudar`/`bot_reiniciar`/`bot_cerrar`; no hay lista de pasos aplazados.
- Transición (dos líneas): `NEW_LINE_ANNOUNCEMENT` (vacía = apagado) antepone el anuncio de la línea nueva al saludo
  (`GREETING` y `OUT_OF_HOURS`) solo en conversaciones de Bird y en sesiones `nectar:*` con `nectar_line=legacy`, y con el puente armado (`cfg.NectarBridgeArmed`, lo pone
  main); nunca en `nectar:*` main/NULL. Con `post_confirmed` (paciente recién confirmado por aviso) se omite solo en `GREETING`; `OUT_OF_HOURS` no mira `post_confirmed`.
- `AGENTS_SOURCE=bird|nectar` (por defecto `bird`; otro valor tumba el arranque): fuente del informe de agentes. Con puente y
  `bird`, `/api/internal/agents/bird` da el roster de Bird; con `nectar`, 409 `agents_in_nectar`. Sin puente siempre Bird.
  Un despliegue con todos los agentes en Néctar debe poner `nectar`.
- Aviso «🚨 URGENTE — Néctar» (`internal/monitor/urgent.go`): solo con Telegram y puente encendido; disparadores
  `nectar_down`, `proactive_stopped`, `reminders_unsent`, `escalation_failing`; umbrales `URGENT_*`. La persona de turno
  pide a un supervisor de Néctar que rescate las conversaciones del bot (motivo `bot_down`). NO hay vuelta a Bird: su canal
  de WhatsApp y sus plantillas se borraron (2026-12-20); `docs/GUIA-VOLVER-A-BIRD.md` está retirada. Las variables
  `BIRD_TEMPLATE_*_PROJECT_ID` y `VOICE_AGENT_TEMPLATE_PROJECT_ID` siguen siendo las llaves de `NECTAR_TEMPLATE_NAMES`: no borrarlas.
- Línea vieja (`NECTAR_LEGACY_*`, plan `docs/superpowers/plans/2026-11-27-nectar-linea-vieja.md`; spec `docs/superpowers/specs/2026-11-27-nectar-linea-vieja-design.md`): el número viejo de Bird pasa a Néctar como SEGUNDO canal del MISMO Néctar, con su clave. `NECTAR_LEGACY_SERVICE_KEY` y `NECTAR_LEGACY_CHANNEL_ID` (ambas, o ninguna); `NECTAR_LEGACY_REQUEST_SECRET`/`NECTAR_LEGACY_NOTICE_SECRET` por defecto los principales. Config a medias = línea vieja apagada + error; puente principal apagado = vieja apagada; sin variables el bot es como siempre. `cfg.NectarLegacyArmed` lo pone main (no sale de una variable). Ruta `POST /api/webhooks/nectar/legacy`: 404 si no está configurada (clave Y canal); configurada pero sin armar o sin puente → 200 y se descarta; firma con el secreto de avisos de la vieja. El registro `nectar_conversation_line` (migración 049) se escribe SOLO con la vieja armada, tras la firma y antes del WAL (fallo → 500; con plazo propio de 3 s, y con la base local caída 503 sin tocarla, ver ROBUSTEZ). `LineRouter` elige cliente por conversación: sin puente viejo no consulta el registro (main); con la vieja armada, un error al leer el registro hace fallar el envío (nunca cae a la clave principal). Las plantillas NUNCA salen por la vieja: `bird.Client` reabre por main con el teléfono del contacto y el router rechaza con `ErrTemplateOnLegacy`. El anuncio de línea nueva (`NEW_LINE_ANNOUNCEMENT`) sale también en `nectar:*` cuya `nectar_line` = legacy. Columna `nectar_line` (`main`/`legacy`, NULL = main) en `sessions`, `chat_events`, `escalations` y `line` en `nectar_waiting_cycles`. Regla de agrupación de KPI: viejo = Bird o legacy; nuevo = Néctar main/NULL. Con el puente encendido los eventos proactivos/IVR se marcan `main`; `scripts/backfill-nectar-line-notifications.sql` corrige los anteriores (el despliegue fija `@desde` a mano, una vez, idempotente). OCR: ante 404 de la clave principal reintenta con la vieja, por intento. Cada GET firmado a Néctar sin cuerpo (API y descarga de adjuntos) lleva `n=<uuid>` de un solo uso (`nectar.WithNonce`): dos GET iguales en el mismo segundo firmaban igual (401 replay). El circuito de contactos es por línea. Informes: un segundo sincronizador con la clave vieja (estado con prefijo `legacy:`); roster y atenciones solo de main. URGENTE: los fallos de la vieja dan un `slog.Error` una vez por ventana (no es URGENTE); el texto URGENTE siempre pide a un supervisor de Néctar que rescate las conversaciones (motivo `bot_down`). `/health` añade `"nectar_legacy":"armed"` solo armada. Operación: ambos canales usan el MISMO secreto de ida en Néctar (caché de capacidades); los tres equipos deben cubrir los dos canales; `notice_url` del `channel_bot` de la vieja = `https://app.colibrixa.com/api/webhooks/nectar/legacy`. Retirar la vieja: ANTES de quitar `NECTAR_LEGACY_*` hay que desactivar o repuntar ese `channel_bot` en Néctar (sin las variables la ruta da 404 y Néctar reintenta sin fin). No hay vuelta atrás a Bird (su WhatsApp se borró el 2026-12-20): vaciar `NECTAR_BASE_URL` deja al bot sin canal. El registro y la lectura de línea solo existen con la vieja armada: sin ella ni el contacto ni la apertura con plantilla tocan `nectar_conversation_line`.
- Cierre al resolver en Néctar (decisión del dueño 2026-11-29): Néctar manda TODOS los cierres al paciente al resolver («Tu consulta ha sido resuelta…» si el asesor respondió, «Damos por cerrada tu solicitud…» si no); el bot no escribe tras `conversacion_resuelta` (Néctar da 404 en una conversación `resolved`). El resumen del asesor muestra «Motivo» y «Paso donde estaba» legibles (`sm.EscalationReasonForAgent`, `sm.StepForAgent`, nombres en `statemachine/agent_labels.go`, iguales a los del dashboard) y omite los datos vacíos.
- Estado de entrega (lote 11c de Néctar): `kind: "estado_de_entrega"` es un kind conocido (`nectar.KindDeliveryStatus`,
  bloque `delivery{message_id, idempotency_key, status, reason?, meta_error_code?}`; también publicado en las capacidades):
  se acusa con 200 (`Content-Length: 0`) sin pasar por el registro de línea ni por el WAL y se procesa en segundo plano (8 a la
  vez, 8 s; sin cupo o con la base local caída se descarta: solo retrasa el contador); se registra sin PII (los `failed` en Info
  con su código). Encendido en el canal 7
  desde 2026-12-14. Alimenta el contador que suspende los recordatorios a un teléfono (`recordNectarDelivery`): `delivered`/`read`
  lo reinician y de los fallos cuenta solo Meta 131026 (los demás no dicen nada del número); un mensaje entrante de Néctar también
  lo reinicia. El PDF de resultados rechazado → enlace sigue pendiente.
- Descarga de adjuntos (`OCRService.downloadMedia`): además del 404 (aún bajando de WhatsApp) y del 500, el 503 con `Retry-After` ≤10 s (sin plaza de descarga en Néctar) se reintenta
  como mucho 2 veces; el tope deja plazo para leer la orden (75 s por análisis). Vale también para el 503 de la clave de la línea vieja.
- Sin puente no se procesa nada de Néctar, ni por HTTP ni por el WAL (el replay cierra las filas `nectar_notice` con
  `bird.ErrNectarBridgeOff`). Por HTTP, con firma válida se acusa con 200 y se descarta; sin `NECTAR_NOTICE_SECRET`, 401 como
  antes (la alerta `bot_unreachable` de Néctar no salta con el 200): un supervisor
  de Néctar rescata una por una las conversaciones del bot («escalar», motivo `bot_down`). Requisito antes del arranque:
  `escalation_enabled` encendida para Neuro en Néctar (si no, 403).

## ROBUSTEZ (auditoría 2026-11-03)

- Apagado: el contenedor `bot` tiene `stop_grace_period: 75s` (el apagado ordenado suma hasta 72 s, `cmd/server/shutdown.go`; los últimos 5 s esperan las respuestas en vuelo del IVR por Telnyx); se aplica al
  recrearlo (`docker compose up -d bot`). Espera primero las respuestas a plantillas en vuelo (hasta 32 s: cubre `ConfirmBlock`, no 30 s
  más de candado del teléfono) y luego para el pool, cuyo drenado (hasta 15 s) toma los mensajes virtuales que encolaron.
  Residual: el pool espera a los workers en vuelo sin plazo (`wg.Wait`) antes de drenar; si un mensaje en vuelo pasa de
  47 s (`workersStopTimeout`), el drenado no corre y puede perderse el mensaje virtual encolado, que no está en el WAL.
  Una respuesta cortada tras sacar el pending pierde la pulsación, y si el proceso sale antes de que falle no queda ni el error en el log.
- Candado por teléfono (`internal/worker/pool.go`): un mensaje del WAL que no lo consigue no se pierde; se reencola
  en memoria (un solo worker espera por teléfono, los demás se difieren 2 s) durante hasta 10 min, y el aviso
  «Tu mensaje anterior…» sale una vez y solo tras 30 s de espera. `virtual-`/`agent-` siguen como antes.
- Reintentos de envío (`retrySend`, solo turnos del worker, nunca aperturas ni Bird, que sigue con su único reintento
  a los 10 s): en Néctar hasta 2 (10 s, 30 s) solo ante 5xx, transporte o 429, con la MISMA clave en duda; el 429 espera
  su Retry-After si es mayor (≤60 s; más: no se reintenta, evento `infra/send_retry_after_too_long`; 429 tras los dos reintentos o con el reintento descartado por un turno posterior: `infra/send_rate_limited_undelivered`). Corren fuera del
  candado y no dependen del plazo del turno. Ante 5xx, transporte o abandono por plazo nada queda peor que con un solo reintento (tres excepciones a propósito: un 408, un 3xx o un 2xx
  ilegible ya no se reintentan; un Retry-After >60 s tampoco; y el 1.º que un Retry-After alarga se descarta si ya empezó un turno
  posterior): el primero a los 10 s sale siempre; el 2.º, y
  el 1.º que un Retry-After alarga, se descartan (con log) si ya EMPEZÓ un turno posterior de ese teléfono (`beginTurn`, al tomar el
  candado), entregado o no. Los mensajes de un mismo turno no se suprimen entre sí.
  Para `nectar_down` cuentan el envío y el primer reintento (el último no: el aviso salta con los mismos mensajes que con un solo
  reintento), y un envío del turno abandonado por su plazo (`nectar.MarkTurnSend`) no cuenta; cualquier otro plazo corto sí.
  Los envíos del turno por Néctar llevan el plazo que le queda al mensaje (mínimo 5 s, para que un turno que lo gastó aún
  responda); lo abandonado por plazo se reintenta fuera del turno como cualquier fallo, con su clave en duda. Quedan sin plazo propio (15 s del cliente):
  `SendTemplate`, `Available` y los envíos directos con `SendText`.
- Textos largos (2026-12-30): WhatsApp rechaza más de 4.096 caracteres y Néctar lo acepta y falla después, en Meta. Los turnos del worker los
  parten con `statemachine.SplitLongTexts` y los avisos con preparaciones con `bird.Client.SendLongText` (`utils.SplitText`: estudio, párrafo, línea, frase, palabra).
  Las preparaciones iguales (salvo espacios) salen una vez con todos sus estudios (`services.GroupPreparations`); la del recordatorio ya no se corta a 900.
  Residual aceptado: si una parte falla por un corte y se reintenta (10 s), puede llegar después de la siguiente; `SendLongText` no reintenta.
- Avisos resuelta/devuelta de Néctar: su fila del WAL se cierra al procesar el comando; un aviso anterior a la
  escalación vigente (−2 min de tolerancia) se ignora.
- Scheduler: una tarea que falla ANTES de enviar (`ErrNothingSent`) se reintenta cada 5 min, máx. 6 veces y nunca
  después de la hora programada + 30 min; un fallo tras un envío no se reintenta (cada envío se cobra). El
  reintento de `same_day_reminders_HH` calcula su franja desde la hora programada, no desde la suya. Un salto del
  reloj que se come el minuto de una tarea: corre en el primer tic, hasta 10 min tarde y una vez al día (por fecha), si su
  política de catch-up lo permite a esa hora (nunca `CatchupNever`). Lo programado antes del arranque es de
  `RunMissedTasks`, no de este arranque tardío.
- IVR: una llamada por teléfono (`DialPhone`), a la cita más próxima entre sus pendings; el callId va al pending de esa
  cita. La llamada anuncia una sola cita, pero el DTMF confirma o cancela TODAS las del paciente en esa fecha y resuelve
  también sus otros pendings (otra clave de la misma persona, otra cita del día). Los de otros pacientes con el mismo
  teléfono siguen su flujo normal. Un pending llama solo si su cita sigue en la lectura con ese teléfono.
- Bucles de fondo con MySQL: plazo por pasada (2 min) que solo impide empezar la fila siguiente; cada fila tiene su
  propio ctx (2 min) y la marca de un envío ya hecho usa uno nuevo (`utils.MarkContext`).
- Límite de la API interna: la IP del cliente sale de la última entrada de X-Forwarded-For solo si la conexión viene
  del proxy de confianza, reconocido por nombre (`TRUSTED_PROXY_HOSTS`, por defecto `ngrok`; definida vacía = no
  confiar en ninguno, con Warn al arrancar).
- Logs: la clave `text` (mensaje del paciente) se registra como «[redactado: N caracteres]».
- Reducción de escalaciones (2026-11-28, rama `feat/reduccion-escalaciones`):
  - Contactos de Bird con nombre de usuario (sin teléfono): la escalación resuelve la conversación por su BSUID (`resolveBsuid` guarda el alias username→BSUID en `bird.Client`; `GetCachedConversationID` lo consulta); `CreateConversationForPhone` declara el participante con la clave `whatsapp_<portfolio>` (409 con `details.conversationId` = la conversación existente), `LookupConversationByPhone` compara exacto; sin la capa `FetchMessageConversationID`; sin BSUID no hay POST, y `ErrEmptyConversationID` ya no se reintenta. Verificado en vivo 2026-11-28.
  - CUPS con modificador pegado (`utils.StripConcatenatedModifier`, p. ej. `8903640100` → `890364`): en VALIDATE_OCR solo si el código no está en el catálogo; evento `cups_modificador_quitado` (`leido`, `base`) solo cuando la base se aplica; la cantidad no se toca; si la base ya está en la orden es duda → agente. `cups_none` deja nota al agente con los códigos omitidos y los nombres no leídos, y texto propio (`orderNoValidCupsEscalationText`, solo para él).
  - Subir la orden: mensajes por causa (`ocrFailureMessage`: timeout y error propios); en la 2.ª lectura fallida seguida el aviso de último intento va en el texto del primer mensaje con botones, antes de «¿Qué deseas hacer?» (el mensaje termina en la pregunta; botones sin cambio; tope de 3 igual); `ocr_rejected` trae `cups_count`, `skipped_count`, `corrected_count`, `name_assigned_count` y `source` (`pdf_text`/`vision`, ctx `ocr_source`).
  - En la pregunta de ocupación (REG_OCCUPATION), ante la duda las palabras de asesor escalan; son la respuesta solo con una marca clara («soy…», «trabajo como…», «asesora de ventas», «asesor comercial», «talento humano») y sin un verbo de pedido («quiero un asesor de seguros» escala): `IsOccupationAnswer` (`statemachine/occupation.go`), también en el asistente con ese paso (ahí «cuidadora de personas» no pide a nadie). Nunca escala el dato que escribe el asesor al devolver.
  - «ayuda» ya no escala: `HelpWordInterceptor` (tras el de palabras de escalación); sola, en MAIN_MENU/OUT_OF_HOURS_MENU abre la guía y en otros pasos repite `CtxLastBotMsg` + nota de «asesor» sin gastar intento (evento `help_word_repeat`); si `CtxLastBotMsg` llega al tope del worker (`LastBotMsgMaxRunes`, 600: recortado) no lo repite y el paso lo atiende como siempre.
  - Texto libre (`HandlerConfig.TextToOption`, `handlers/free_text_intent.go`): en MAIN_MENU y ASK_CLIENT_TYPE se traduce a la opción por tablas de frases (verbo fuerte gana a «cita» suelta; conflicto o negación «no» = sin traducir; tope de 12 palabras; evento `free_text_translated` solo con estado y opción). En ASK_ENTITY_NUMBER, una sola vez por visita (`entity_help_shown`), la palabra de ayuda muestra la guía + lista sin gastar intento. En estado civil, nivel educativo, tipo de usuario, tipo de afiliación (`rowsTextToOption`), grupo sanguíneo (`bloodTypeTextToOption`: «B +», «b positivo», «0 negativo»; lo dudoso se repregunta) y ASK_EPS_REGIMEN el rótulo escrito (sin mayúsculas, tildes ni puntuación final; «casado»/«casada» por «Casado/a») vale como la fila. SELECT_WAITING_LIST: el número de fila escrito elige esa cita (la siguiente = «cita nueva»); otro texto repite la lista y cuenta el reintento.
  - Páginas de horarios (2026-12-15, conversación 1031): la búsqueda pide 6 y muestra 5; «Ver más» solo si hay un 6.º
    (`slots_has_more`; lista guardada antes del cambio: con 5, sí). La página siguiente sigue desde el MISMO día del último
    horario, sin los ya vistos (`SlotQuery.Exclude`; antes saltaba al día siguiente y perdía el resto de ese día). Solo
    «Ver más» pide página (`slots_more_page`, de un solo uso); cualquier otra entrada a SEARCH_SLOTS (asesor «Buscar horarios
    de nuevo», reintento, horario tomado) busca desde el principio y borra la paginación vieja (antes seguía desde la página
    vieja y daba «no hay agenda» siempre). «Ver más» sin resultados: «No hay más horarios disponibles por ahora» + la misma
    lista sin «Ver más» (evento `more_slots_none`), no lista de espera.
  - SHOW_SLOTS: texto → repite la lista completa (sin gastar intento); la última opción es «Ninguno me sirve» → OFFER_WAITING_LIST con `wl_offer_reason=none_fit` (se borra al salir; evento `slots_none_fit`; menú del agente `slot_ninguno`). «Sí, avisarme» guarda en la entrada los horarios que vio (migración 052, `waiting_list.excluded_slots`, JSON de claves `services.SlotKey` agenda|médico|hora: la lista actual y las páginas anteriores de «Ver más», ctx `slots_seen_keys`, tope 200); el aviso (tarea diaria y liberación de cupo, `notifyWaitingEntries`) los ignora: si solo encajan esos, no avisa y la entrada sigue en espera (`skipped` reason `only_excluded_slots`). NULL = las demás entradas, como siempre. En una reprogramación propia (`reschedule_appt_id` sin `reschedule_skip_cancel=1`) «Ninguno me sirve» da el mismo NOTIF_RESCHEDULE_FALLBACK que sin horarios (evento `slots_none_fit_reschedule_active`), sin lista de espera.
  - Bird: `pickLeastLoadedAgent` solo toma asesores `available` (menor carga); si ninguno, prueba el equipo de respaldo y luego asigna solo al equipo (sin `agentId`).
  - Bird: el «sin atender» y los recordatorios al agente cuentan minutos ABIERTOS (`BusinessHours.OpenDuration`; `InactivityDeps.Hours` = `escalationClockHours(cfg)` sigue el horario vivo); más el tope de 20 h de reloj desde el último mensaje del paciente (`birdNoShowWallCap`) que además exige 300 min de reloj desde `escalated_at` (anti-bucle 11/12-ago); si el tope cae fuera de la ventana de avisos (`config.PatientNoticeWindow`, [07, 20)) se adelanta a las 19:59 del día anterior (o del mismo día si cae a las 20:00 o después), nunca antes de esos 300 min (`noShowWallCapAt`; el log del no-show lleva `by_wall_cap`). `TESTING_ALWAYS_OPEN` o sin horario = reloj. Néctar: su cierre por silencio (`ESCALATION_NECTAR_CLOSE_MIN`, 480) también cuenta minutos abiertos desde 2026-12-14 (antes reloj: un caso de las 16:00 se cerraba a medianoche), con tope de 96 h de reloj (`session.NectarSilenceWallCap`; las métricas del cierre siguen en reloj); el chequeo de zombis da a Néctar esa misma gracia extra (`observability.NectarZombieExtraGrace`); sin no-show ni recordatorios.
  - Vista Fricción del dashboard (2026-11-29, spec `docs/superpowers/specs/2026-11-29-friccion-mensual-design.md`): `session_closed_inactivity` lleva `state` (paso donde quedó), `cups_code` (el en curso) y `cups_codes` (≤20, el en curso y los de `ocr_cups_json`, `inactivityCupsCodes`), leídos en la misma consulta de `FindInactiveSessions`; un JSON roto no impide el cierre.
- Oportunidad de cita y rangos de SIESA (2026-11-29, spec `docs/superpowers/specs/2026-11-29-kpi-periodo-oportunidad-design.md`): `GET /api/internal/siesa/oportunidad?from&to` devuelve histogramas sin PII (asunto y contrato × bot × días de espera; citas no canceladas por `fecha_solicitud`; la fecha deseada cuenta solo entre la solicitud y la cita; entidad = `contratos.alias`); `slot-recovery` y `conciliacion` aceptan `from`/`to` (`to` exclusivo, máx. 92 días, más = 400; `dias` sigue).
- Panel de dirección (2026-11-29, spec `docs/superpowers/specs/2026-11-29-panel-direccion-design.md`): `GET /api/internal/siesa/direccion?from&to` (mismo rango) devuelve solo agregados por asunto: valor a tarifa de las citas ATENDIDAS (por fecha de cita; consulta = `cpa.Valor` y si es 0 o falta la tarifa del contrato; procedimiento/imagen = Σ cantidad × tarifa, código exacto o base), del bot y de asesores, con los criterios de «sin el bot» (fuera de horario con `cfg.Hours().OutOfHours` de HOY también para fechas pasadas; sin `fecha_solicitud` o con la semana cerrada no cuenta; cupo cancelado re-ocupado Y de lista de espera; salvada por recordatorio vía `reschedule_from`), las pendientes del bot y la ocupación del período (ocupados por asunto de la cita, libres por asuntos de la agenda). La cita del bot (`cod_user_asigna_cita`) cuenta como del bot aunque un asesor haya intervenido.
- Vistas de detalle (2026-11-29, spec `docs/superpowers/specs/2026-11-29-kpi-detalle-design.md`): `GET /api/internal/siesa/detalle?from&to` (mismo rango) devuelve agregados por asunto y por contrato (× bot) con citas, canceladas, pasadas, atendidas, sin cerrar e inasistencias (definición de `NoShowByDay`), y por recordatorio: los avisos `confirmation` de `notification_history` (últimos 45 días) se cruzan por (autoid, fecha) con SIESA —un aviso cubre todas las citas del paciente ese día—, gana la mejor categoría (confirmó > otra respuesta > sin respuesta > no consta); `escalated_to_ivr` cuenta como WhatsApp sin respuesta (el IVR se omite); citas con fecha anterior a hoy − 43 días = «sin dato» (el aviso del día antes se crea en D−1; la lectura arranca a las 00:00 de hoy − 45 y el cruce se cachea 5 min). `horario` = `cfg.Hours().OpenHourGrid()` para el mapa de calor.
- `chat_events` (C-04): sin nombre, con celular/correo/documento enmascarados (también lo escrito en los pasos del tipo de documento) y solo el largo de lo escrito en escalación y en los pasos de datos personales; en los demás pasos, las secuencias de 5+ dígitos tapadas (`utils.MaskDigitRuns`, salvo los pasos de CUPS manual); a los 30 días `chat_events_pii_retention` (02:30, catch-up solo de noche) enmascara el teléfono de la fila (no `nectar:`) y quita las claves de PII de primer nivel de `event_data` sin borrar filas. `sessions` conserva el teléfono (recuperable por `session_id`): su retención la decide el dueño (`docs/OBSERVABILIDAD.md`).
- Recordatorio con SIESA caída (D-04, migración 048): «Confirmar»/«Cancelar» quedan pendientes en `notification_history`
  (`siesa_pending`, `siesa_outcome`, `appointment_slot`); el paciente recibe un acuse y el proceso de fondo
  (`SIESA_PENDING_RETRY_MIN`, 5) las aplica al volver: confirma con el mensaje de siempre o abre la confirmación de
  cancelación de siempre, solo en la ventana de avisos (7-20 h, `config.PatientNoticeWindow`; fuera, la fila espera
  sin sumar intento, salvo que esperar a las 07:00 deje la cita a <2 h: entonces se aplica y se avisa de noche). El
  tope de >6 h solo cuenta el tiempo con la ventana abierta y solo se mira con ella abierta; la cita a <2 h (la leída o, con SIESA
  caída, la recordada en `appointment_slot`) va al agente a cualquier hora. Cita movida (otro `appointment_slot`) o >6 h → agente
  (`notificacion_siesa_pendiente`). Sesión ocupada: la fila espera sin sumar intento; vencido el tope, en Bird → agente y en Néctar sigue
  esperando y, si la hora de la cita pasa sin quedar libre, se cierra `unattended` sin escalar (ERROR a Telegram, evento `notification_siesa_unattended`).
- Retoma cuando ningún asesor atiende (2026-12-14, spec `docs/superpowers/specs/2026-12-14-escalacion-retoma-design.md`): paso
  `ESCALATION_RETAKE` («¿Qué prefieres?»). (1) Gate `no_agents` en horario y con un reintento útil (`retakeTarget`, lista CERRADA:
  motivos de la orden → otra foto en UPLOAD_MEDICAL_ORDER/UPLOAD_EMG_ORDER; ciclos del paciente → el mismo paso si espera
  respuesta, no oculta «devolver en el mismo paso» y repite bien su pregunta: texto declarativo o botones con `RetryPrompt`) → «Intentar de nuevo» / «Menú principal» en vez del menú a secas; sin
  reintento útil o fuera de horario, como antes. (2) Nadie tomó el caso (cola vencida de Néctar, no-show de Bird) con el centro
  abierto (`SetRetakeOpen`) y escalación hecha por el bot (estado ESCALATED con `retake_armed`; no las de notificación ni la toma manual) → el bot retoma (escalación `agent_no_show`) con «Intentar de nuevo» / «Seguir esperando» / «Menú
  principal»; «Seguir esperando» re-escala con el motivo y la nota guardados al entregar (`retake_reason`, `retake_note`), una
  sola vez por sesión (`retake_waited`, la gasta la escalación entregada), sin recuperación IA; la segunda vez, fuera de horario o con la ventana de 24 h cerrada
  (Néctar: plantilla + cierre), como antes. «Intentar de nuevo» repite la pregunta del paso con el turno `__resume__`
  (`Machine.RePrompt`). Evento de traza `escalacion/retake_offered`. No se ofrece escribir el CUPS (la orden puede traerlo mal
  impreso y ASK_MANUAL_CUPS agenda un solo procedimiento). Las 8 h hábiles de la cola las fija Néctar.
- Motivo de cada escalación: `escalations.escalation_reason` (migración 051, NULL si no se conoce) lo graba `EscalationRepo.Create` con el motivo de cable; las listas «esperado cerrar» y «el paciente pidió» viven en `escalation_reasons.go` (`ExpectsAgentCloseReasons`, `PatientRequestedReasons`) y el dashboard las copia.
- Chats sin cita (2026-12-15, spec `docs/superpowers/specs/2026-12-15-revision-chats-sin-cita-design.md`): `GET /api/internal/sessions/sin-cita?from&to`
  (`to` exclusivo, por defecto hoy, máx. 7 días y 500 conversaciones con `truncated`) devuelve las conversaciones que intentaron agendar (menú,
  foto con intención, voz, lista de espera, reprogramar; `photo_first_message` no) sin cita, o con procedimientos pendientes tras su última cita
  (`booking_success.next_procedure`), con sus hechos finales y sin PII: contacto de Bird enmascarado (`nectar:<id>` tal cual), `last_bot_msg`
  con dígitos tapados y omitido en identificación, registro (`REG_*`) y CONFIRM_OCR_RESULT, `event_data` por lista permitida, sin `attrs` ni
  nombre del asesor. `chat_events` no guarda las transiciones de paso: las repeticiones se ven en `retry_count`. La clasifica la skill local
  `revisar-dia-sin-cita` (regla en la skill, no en el bot).
- Estudios especiales (EEG, video y sueño; specs `2026-12-16-agendamiento-eeg`, `2026-12-22-agendamiento-video` y `-sueno`): el bot agenda uno solo si la fila BASE de su CUPS está activa con la casilla `agenda_bot`; apagada, asesor (`estudio_sueno`). Todo lo que los distingue vive en `services/special_studies.go` (`CatalogCode`, `SpecialStudyBookable`). Con sedación, más de uno en la orden, o en festivo: nunca.
  - Video (`891901`): viaja y se graba como `891901-N` (N = horas), cantidad 1, un cupo. La duración sale del sufijo, la cantidad (en un 891901 son horas) o el nombre; nunca se supone, y las observaciones solo contradicen (`VideoHours`). Agenda 4, 6, 12 y 24 h, cupos de 5:00 a 6:59, desde mañana; 48 y 72 h, asesor. Máx. 6 equipos por día (`VideosConnected`, incluida la mañana en que termina el de varios días). El de 24 h empieza de lunes a viernes, sin festivo ese día ni el siguiente, con equipo libre los dos días y una cama de sueño libre esa noche, aunque las casillas de sueño estén apagadas (`occupancy.videoFits`: la misma regla al buscar, al grabar y en la lista de espera, que reparte los lugares día a día con `VideoPlaces`). Sin la variante en `sis_proc_precios` no se graba (`ErrVideoNotStorable` → asesor). MRC cuenta las horas.
  - Sueño (`891704`, `891703` = CPAP): código base, cupos de 18:00 a 21:59 del médico 25, una opción por noche. Máx. 8 camas y 2 CPAP; cada video que sigue conectado después de las 18:00 quita una cama (`SleepPlacesFree`). Los dos códigos difieren en un dígito: si el nombre no concuerda → asesor (`SleepNameConflict`). Contrato sin tarifa → asesor, no particular. Espera de 90 días (`WaitingListDays`; el resto, 30).
  - Ocupación: `FindVideoBookings` y `FindSleepBookings` (`siesa/schedule_repo.go`), sin caché; se cuenta al buscar y otra vez al grabar con un candado del proceso (`bookIfFree`, espera máx. 20 s). Sin fuente o con error: cero cupos (`video_capacity_unknown_no_slots`, `sleep_capacity_unknown_no_slots`). La lista de espera corre por familias (EEG, video, sueño, resto), cada una con su capacidad. La preparación de una cita con sufijo sale de la fila base solo con la casilla (`PrepRow`).
- Cambios de flujo (2026-12-22): en OUT_OF_HOURS_MENU con el centro ya abierto, un texto que no es opción sale a CHECK_BUSINESS_HOURS (evento `ooh_menu_now_open`) y una foto empieza a agendar (`Machine.SetOpenNow`); al cancelar desde «Mis citas» hay un tercer botón «Mejor reprogramar» (`cancel_reschedule`, corre `appt_reschedule`); una orden que se queda sin ningún CUPS agendable va al flujo de medicamentos si todas sus líneas (menos los diagnósticos) nombran el medicamento que el paciente tiene en `medication_pending` (`orderNamesPatientMedication`, reason `medicamento_sin_codigo`); si no está en el listado, al asesor como siempre.
- Llamadas del reporte (`/api/internal/agents/bird-calls`): además del detalle por asesor trae `totals` (`inbound, answered_by_agent, rang_no_answer, no_agent_short, no_agent_medium, no_agent_long, not_answered_by_flow, rings_offered, rings_answered, rings_unanswered, ring_answer_median_sec, partial`); el tramo del asesor se une a la llamada del paciente por la hora de fin (±3 s, solo si casa con una única llamada) y las timbradas cuentan una por cada vez que suena un asesor.
- Fechas escritas por el paciente (`handlers/birth_date.go`, registro, resultados y fecha del examen): siempre día/mes (nunca mes/día), con cualquier
  separador o mezcla, 8 dígitos pegados (DDMMAAAA, o AAAAMMDD), mes en letras y año de dos dígitos solo si no puede ser de este siglo; futura o de más de
  120 años, no. En el registro, si el formato no es el pedido, el paso siguiente muestra la fecha entendida.
- Creatinina escrita por el paciente (`handlers/creatinine_text.go`): además del número solo, vale un único número entre palabras de una lista cerrada
  («Creatividad 0.83»), y el paso siguiente muestra lo entendido; otra palabra, otro número u otra unidad se vuelve a preguntar. A quien dice que no tiene
  el resultado se le explica qué hacer (una vez, sin gastar intento, evento `creatinine_missing`); nunca se agenda sin el dato.
- Letra O por un cero en la creatinina y en la fecha del examen: vale solo donde no puede ser otra cosa («O .97», «0.9O», «1,O», «O9/12»), y el paso siguiente muestra
  la creatinina entendida; «1O», «0.9o1», «1o» o «2o» como día (también «primero», «segundo») y «11 o9 2026» (¿«11 o 9»?) se vuelven a preguntar.
- Año de dos cifras en la fecha del examen (`parseExamDate`; la de nacimiento no cambia): siempre DD/MM/20AA y solo si la fecha cae en el último año;
  «01/02/03» o «26/12/05» (año primero) se vuelven a preguntar. Con el año completo, un examen más viejo sigue valiendo con su aviso. «Futura» se mira por
  el día del calendario de aquí, no por la hora UTC.
- `ocr_failed` y `emg_ocr_failed` llevan `file_type` y `file_bytes` del archivo cuando la lectura no trajo procedimientos.
- Topes: cantidad por CUPS >100 → agente (`cantidad_fuera_de_rango`; EMG/NC sin cambios; `/bot cups` de Bird y el
  campo de CUPS de Néctar se le rechazan al asesor con `services.AgentCupsQuantityProblem`); 3 lecturas fallidas
  seguidas de la orden (también la de la EMG, UPLOAD_EMG_ORDER) → agente (`ocr_lecturas_fallidas`); al tope de 3
  escalaciones (persistido; se reinicia cuando un agente atiende y devuelve) suman SOLO los ciclos del paciente,
  entregados o desviados por «no hay asesores» (en horario, los primeros 6 desvíos no suman: `noAgentsFreePasses`, contador `no_agents_passes`): pedir asesor y agotar reintentos (`sm.EscalationCountsTowardCap`,
  tabla en `escalation_reasons.go`; motivo vacío o nuevo sin clasificar suma). Las que dispara el bot (orden dudosa,
  B-05, B-10, SANITAS, fallos) ni suman ni cortan; `bot_disabled` exento. Tras el corte el bot calla salvo sus
  botones y «menú», y lo ignorado no renueva la sesión.
- Llamadas extra al modelo por orden (VALIDATE_OCR): máx. `maxExtraModelCallsPerOrder` (6) entre segundas lecturas
  y elecciones por nombre; pasado el tope, lo que pediría una llamada es duda → agente (un código sin ningún
  procedimiento de nombre parecido se descarta, como con la lectura). La orden se baja y convierte una vez por pasada
  (`OCRService.OrderImages`). `ocr_order_url` se borra al entrar a ASK_MEDICAL_ORDER/UPLOAD_MEDICAL_ORDER/
  UPLOAD_EMG_ORDER (salvo la de su propia foto); `escalation_note` se borra en la escalación entregada y en la
  desviada, no en la salida a la recuperación IA.
- Recuperación IA: el mensaje aclaratorio del modelo no se envía si pasa de 300 caracteres o trae enlace, correo,
  teléfono o número de 7+ dígitos (fechas aparte; el prompt le pide describir los ejemplos con palabras). Si no
  pasa, se reenvía el último mensaje del bot (`CtxLastBotMsg`) y cuenta como un intento; escala solo al agotar los
  intentos, o si no hay último mensaje.
- «¿Es correcto?» (CONFIRM_OCR_RESULT): si la lista no cabe en el cuerpo de botones (1.024), sale COMPLETA antes en
  texto (trozos ≤4.096) y los botones llevan solo el aviso de omitidos y la pregunta; nunca se recorta con «…».
- Vulnerabilidades: `govulncheck ./...` (en Docker con `-m 3g`; en Windows se queda sin memoria). El builder fija el
  parche de Go (`golang:1.26.11-alpine`, GO-2026-6859: el bot usa `MaxBytesReader` en sus webhooks públicos): subirlo
  cuando govulncheck marque otro de la stdlib. Indirectas viejas (`x/crypto`, `x/text`, `edwards25519`) actualizadas el 2026-11-27.
- Imagen (`docker/Dockerfile`): `alpine:3.24.4` (también ngrok, el watcher y `bot-logs-init`), `ghostscript~10.08` (gs en `community`: revisar la fijación, la
  de `bot-logs-init` y `GS_MIN_VERSION` del CI en cada versión de Alpine); el bot corre como `bot` (UID/GID
  10001), no root. El job `image` del CI falla si la imagen corre como root o gs < `GS_MIN_VERSION`. El servicio
  `bot-logs-init` del compose (`chown` de `bot-logs` a 10001, en cada `up`; el watcher lo ignora) deja escribible
  el volumen creado cuando corría como root: sin él no hay logs en archivo ni `/api/internal/logs`.
  `.dockerignore`: sin `**/.env*`, backups, `auditoria/` ni docs. `.git` está en el contexto pero no en ninguna
  capa (`COPY --exclude=.git` + bind mount solo para el `git rev-parse`; `# syntax=docker/dockerfile:1.19`, que
  BuildKit baja de Docker Hub).
- Despliegue de la imagen sin root (primera vez): 1) `docker compose up -d watcher` ANTES que el bot (toma el nuevo
  `IGNORE_CONTAINERS`; si no, avisa «DETENIDO: neuro_bot_logs_init»); 2) `docker compose up -d --build bot`
  (arrastra el init); 3) `docker compose exec bot id -u` = 10001 y `/api/internal/logs` con líneas de hoy. Tras un
  rollback a la imagen vieja (root), volver adelante con `docker compose up -d bot`, NUNCA `restart`: solo `up`
  corre el init y la vieja deja el log del día de root.
- Puertos y base (2026-11-27): bot, base (13308) y API de ngrok (14041) publicados solo en `127.0.0.1`
  (`HOST_BIND_IP`; `0.0.0.0` en un PC que lo necesite, p. ej. el harness e2e por `host.docker.internal`). El
  dashboard entra por la red `neurobotv2_botnet` (nombre fijo; su compose la declara externa): desplegar el bot
  ANTES que el dashboard. La base es `mysql:8.4.13` (`--mysql-native-password=ON`; la subida desde 8.0 no tiene
  vuelta atrás: respaldar antes). Detalle y verificación: `docs/MONITOREO-EXTERNO.md`.
- Migraciones (merge de main, 2026-11-26): la 044 es `044_add_via_administracion` de main; las de la rama son 045-048
  (antes 044-047). Producción en la 44 de main (o en la 43) no necesita nada. Una BD que ya corrió las viejas 044-047 de la rama
  (versión 47) se realinea a mano antes de arrancar: `ALTER TABLE medication_pending ADD COLUMN via_administracion VARCHAR(100)
  NOT NULL DEFAULT '' AFTER numero_autorizacion;` y `UPDATE schema_migrations SET version = 48;` (si no, intentaría la 048 ya aplicada).
  La rama `feat/reduccion-escalaciones` añade la 052 (`052_waiting_list_excluded_slots`, columna nullable): el despliegue deja la BD en la 52.
- Ghostscript (OCR del PDF): `-dSAFER`, `-dMaxBitmap=10000000`, `-dLastPage=maxOCRPages`, toda la conversión
  de un documento (todos sus intentos) acotada a `pdfRenderBudget` (20 s; agotado = fallo de gs, el resto de
  `defaultAnalyzeTimeout` queda para Vision). Si un JPEG convertido pasa 10 MB, o el total 32 MB, se reconvierte a
  la resolución que el tamaño medido a 300 dice que cabe (150 o directo a 100; la foto pasada a PDF a 72-96 DPI);
  solo si ni así cabe se rechaza. Carta/oficio siguen a 300 DPI, una sola conversión.
- Base local caída (incidente 2026-12-21, spec `docs/superpowers/specs/2026-12-21-caida-base-local-design.md`): el webhook de
  Néctar escribe con plazo propio de 3 s (no el de la petición: Néctar corta a los 10 s y dejaba el INSERT vivo) y alimenta un
  disyuntor (`internal/dbbreaker`): 3 fallos seguidos de «base caída» (plazo vencido, conexión rota, MySQL 1040/1205/1213; nunca una
  cancelación ni un error de datos) lo abren. Abierto, el aviso recibe 503 `{"status":"retry","reason":"local_db_down"}` sin tocar
  MySQL (el cuarto aviso, 200 «agent») y Néctar lo reintenta solo; un Warn por minuto con la cuenta. Deja pasar una prueba cada
  15 s (el doble tras cada prueba fallida, techo 2 min; una prueba sin respuesta se repite a los 10 s) y cualquier escritura buena lo
  cierra. Sin tráfico, una sonda (`RunProbe`, cada 5 s solo si está abierto) escribe la fila fija `dbbreaker-probe` de
  `message_inbox` (estado `done`: ni el replay ni el barredor la ven; la limpieza la borra y la sonda la recrea). El ping no sirve de
  señal: no toca el disco. Reintento de un aviso cuya fila sigue `pending` y que nadie tiene en vuelo (el INSERT terminó tarde y su
  petición dio 500): se despacha al llegar, sin esperar al barredor; `dispatchNectar` es idempotente dentro de la fila por
  conversación (lo que ya está en el pool no se repite; lo que atendió por su cuenta —lista blanca, botón de recordatorio, avisos
  sin mensaje— queda en `nectarHandled` 24 h y un segundo despacho solo reintenta cerrar la fila). El contacto no se pregunta si no
  se pudo leer la línea de la conversación (no se le carga el fallo a Néctar).
- Alertas de Telegram (`internal/telegram`): se agrupan por CLASE (mensaje + atributos, sin los de instancia de
  `instanceAttrKeys` y con UUID, hex de 16+, números de 7+, horas, tramos numéricos de ruta, `nectar:N` y «conversación N» como
  `#`; un código de MySQL, un estado HTTP o un puerto sí separan): sale el primer caso entero y luego el conteo. Con el disyuntor
  abierto rige el modo «base local caída» (`down_mode.go`): un 🔴 si sigue caída a los 20 s, los errores de la base local
  (`isLocalDBError`: marca de MySQL en el error, plazo vencido/cancelación en una operación de `localDBMessages`, o la pasada
  vencida de un bucle de `localDBLoops`) se cuentan sin salir desde que abre, recordatorio cada 15 min y un 🟢 al volver con el
  total y los 5 más frecuentes. Un corte de menos de 20 s no da 🔴 ni 🟢: sale un 🟡 «cortes breves» con la cuenta, como mucho uno
  cada 5 min. Los avisos del modo salen por una sola cola, en orden. Un plazo vencido de SIESA, Néctar o Telnyx sale como siempre. No es
  el «🚨 URGENTE»: volver a Bird no arregla la base local. Si el bot se apaga con el disyuntor abierto no hay 🟢.
- Log en archivo (`logging.DailyFileWriter`): una escritura o rotación que falla (disco lleno, solo lectura) no sube a quien
  escribe el log: se cuenta, la primera de la racha sale a stderr y se reintenta abrir en cada línea; al volver deja un renglón
  ERROR «logging: líneas perdidas en el archivo» con la cuenta y lanza un `slog.Error` (llega a Telegram). Mientras dure, `/health`
  añade `"log_file":"error"` (no cambia `status` ni el código).
- MySQL del bot: `--max-connections=150` en el compose (era 50; el pool del bot abre hasta `LOCAL_DB_MAX_OPEN`, 25, y cada
  consulta abandonada por plazo sigue viva en el servidor hasta que termina); el overlay high-load fija 200.
- `/health`: SIESA caído = 200 `degraded` (Docker no lo marca unhealthy); BD local caída = 503 `critical`. Monitor
  externo (keyword `"status":"ok"` cada 1 min): `docs/MONITOREO-EXTERNO.md`; el watcher solo ve eventos de Docker.
- Aviso del mismo día: tras leer SIESA se descartan las citas cuya hora no es posterior a la hora real (la franja
  sigue saliendo de la hora programada).
- Despliegue: al arrancar, `WARN insecure configuration` (no fatal, sin valores) si `DB_PASSWORD`/`DB_ROOT_PASSWORD`
  son las de `.env.example` (root vacía también), `INTERNAL_API_KEY` < 32 caracteres o `EXTERNAL_DB_ENCRYPT` ≠ `true`
  (`config.SecurityWarnings`). `GOMEMLIMIT=1536MiB` va en el compose junto a `memory: 2048M`, y el overlay high-load fija `GOMEMLIMIT=768MiB` junto a su `memory: 1024M` (cambiar cada par). La
  zona horaria se fija antes de la primera goroutine. Activar el cifrado a SIESA, el riesgo aceptado de la API interna por el túnel y cómo comprobar en logs si Bird firma
  el DTMF: `docs/MONITOREO-EXTERNO.md` («Revisiones de despliegue»).
- Zona de la BD local: la sesión de MySQL del bot fija `time_zone='-05:00'` en el DSN (`database.localDSN`; Colombia no tiene
  horario de verano), así que `NOW()` coincide con las horas que Go escribe en Bogotá y ya no depende del `TZ` del contenedor `db`.

## OCR DE LA ORDEN (mejoras tomadas de hdg-bot, 2026-11-03; plan en `docs/PLAN-MEJORA-OCR-CUPS.md`)

- Toda imagen a Vision pide `detail: "high"` (`visionImagePart`).
- PDF: capa de texto primero (`gs -sDEVICE=txtwrite`, un archivo por hoja; ≥40 palabras en total Y ≥20 en CADA
  hoja; con varias hojas, la instrucción multipágina y «--- HOJA N ---»; el prompt avisa que puede venir del OCR del
  escáner). Si alguna hoja no llega, o del texto no sale ningún CUPS con código, o falla: imágenes, todas las hojas
  (máx. `maxOCRPages`) en UNA llamada y, si falla o no trae código, la 1.ª sola. Tope de respuesta de la lectura: 3.000 tokens
  (`orderReadMaxTokens`); una lectura cortada por el tope se descarta entera (`respuesta_cortada`, Warn `openai response
  truncated`), sin caer a la 1.ª hoja.
- Diagnósticos (2026-12-15, conversación 683: la lectura tomó M518 de la impresión diagnóstica y perdió la RM 883230): el prompt
  de la orden dice que la sección de diagnósticos y los códigos CIE-10 (letra + números) nunca son procedimientos y pide todas las
  filas de la tabla. En VALIDATE_OCR un código con forma CIE-10 (`utils.IsDiagnosisCode`) que NO está en el catálogo se quita y el
  procedimiento va por su nombre (evento `cups_codigo_diagnostico`, sin el código: es dato de salud); `hasValidCUP` no lo cuenta
  (el PDF sigue a las imágenes). Igual con un número de menos de seis cifras que no está en el catálogo (`shortCupsCode`): va por su nombre, pero `hasValidCUP` sí lo cuenta como código válido (no se vuelve a leer la orden). La nota de la orden sin código añade los códigos omitidos y el diagnóstico ignorado. El aviso
  de `cups_none` ya no dice «no se pueden agendar por este medio» sino que no se reconocieron.
- `OPENAI_DOC_MODEL` (por defecto `gpt-4.1`): modelo de la segunda lectura del código (`OCRService.ReadCupsCode`,
  una sola tarea; confianza baja → vacío, nunca adivina).
- VALIDATE_OCR (`handlers/cups_resolve.go`): un código inactivo del catálogo se descarta sin más (es real). Uno
  fuera del catálogo o con otra especialidad pasa por la cascada: segunda lectura (con `ocr_order_url`, que vive solo
  en el paso encadenado; sin ella, sin nombre o con <25 s de mensaje se salta; si confirma el mismo código, se
  descarta, salvo que el nombre leído sea el de otro estudio del catálogo: duda con los dos códigos; la especialidad (`OCRSpecialtyMismatch`) choca siempre, salvo que lo leído sea el examen de la fila (misma modalidad y mismas regiones, `namesRowExam`), y entre obstétricas choca nombrar otro estudio; se compara
  sin tildes) → el MISMO procedimiento por nombre (`services.CompareCupsNames`: palabras distintivas IGUALES en los dos
  sentidos tras quitar tildes, números incluidos; región, lateralidad, contraste, primera vez/control… cuentan; si
  solo coinciden por prefijo —singular/plural, bilateral/unilateral— es duda) con código a UN dígito (único) → si
  hay mismos nombres sin ese dígito, solo por prefijo, o el código corregido ya está en la orden, agente
  (`cups_posible_mala_lectura`) → si no, se descarta. Las correcciones (`ocr_cups_corrections`, «CUPS corregidos» en
  el resumen del agente, `agendar/cups_corregido`) se borran al leer una orden nueva.
- Lectura (2026-12-28): los códigos con puntos (`88.3.1.01`) o «null» se limpian al leer y al escribirlos un asesor
  (`utils.CleanReadCupCode`), y un encabezado sin código («Consulta Externa») se quita si hay algo más en la orden. La
  cascada compara nombres con las equivalencias de la asignación (`services.CompareReadToCatalog`: RM = RESONANCIA
  NUCLEAR MAGNETICA, DOPPLER = ECOGRAFIA DOPPLER, CONTROL = CONTROL O DE SEGUIMIENTO). Un código a UNA cifra de uno
  activo cuyo nombre habla de lo mismo (`CupsNamesAlike`) es posible mala lectura para el asistente, no «no lo tramito».
- Orden parcial (2026-12-28, `handlers/order_partial.go`): un renglón en duda ya no detiene lo entendido. «¿Es
  correcto?» lo nombra, dice que no quedará agendado y ofrece otra foto (se suma a la orden) o «asesor»; queda en
  `ocr_pending_lines` hasta confirmar y en «Procedimientos sin código» del asesor (evento `agendar/ocr_partial_order`,
  solo conteos). La orden va ENTERA al asesor si no quedó nada entendido, si el renglón puede ser un estudio que ya está
  en la lista (`MayBeSameStudy`), si es sedación, bloqueo, medicamento, EMG/NC o dependiente, estudio especial,
  reconstrucción o proyección adicional (`LineHoldsWholeOrder`; también por la sedación marcada o las observaciones), si
  va en la misma cita (`BookedTogether`: RM de abdomen y pelvis), o si lo entendido es un medicamento o un bloqueo. Lo
  pendiente y lo no leído de una hoja sigue contando en las siguientes, salga por donde salga la orden, hasta que otra
  hoja traiga ESE renglón (`splitSolvedLines`: el mismo nombre, o uno de sus códigos candidatos con la misma región y sin
  contradecirlo, `SameStudyRead`; parecerse no basta), y el asesor lo ve también tras «Sí, correcto».
- Duda en la orden de EMG (la 2.ª): lo leído de la primera (`emg_dep_cups_json`, `emg_dep_unread_names`) se conserva mientras la foto siga en duda o ilegible, y
  VALIDATE_OCR ofrece al asistente y al asesor dos salidas: `pedir_orden_emg` primero (la misma orden; reemplaza solo la de EMG) y `pedir_orden` (OTRA orden; borra lo
  guardado). «Intentar de nuevo» va a UPLOAD_EMG_ORDER. Tras una duda (`emg_order_doubted`), una foto que no trae nada del bloque de la EMG no se une:
  sigue sola, y al darse por buena se borra lo guardado (`services.MayBeEmgBlock`: por código o por nombre, con siglas y errores). Entonces «¿Es correcto?» avisa que lo de la orden anterior que no esté en la lista no quedará agendado (`emg_first_order_left`: solo lo que
  falta, `services.LinesStillMissing`, sin la neuroconducción si ya está la EMG, que la lleva; también evento sin PII y «Orden anterior sin agendar» en el resumen del asesor) mientras siga faltando, aunque después llegue la EMG; se olvida
  con los CUPS de un asesor o con otro trámite; la primera foto, sin duda previa, se une siempre. Lo guardado se borra también con los CUPS de un
  asesor, al leer otra orden, al elegir en el menú y al terminar. Al unir (`MergeEmgAndDependentCups`), un renglón de la primera se quita solo si la foto trae el
  mismo sin lugar a duda (código con sufijo y nombre como venían escritos —`read_as`, que no pasa a la cita—, cantidad, observaciones, sedación y contraste); si no, quedan los dos; lo que solo trae la primera va marcado `first_order` hasta validarse.
- CUPS escritos por el asesor: uno que no está en el catálogo (o todos inactivos) se le rechaza a él (`AgentUnknownCupsProblem`, en
  `/bot cups` y en el campo de Néctar) y no llega al paciente; un fallo del catálogo o un estudio especial no se rechaza.
- Sin código en la orden (decisión del dueño, 2026-11-03): el prompt de visión YA NO lleva el catálogo ni elige
  códigos; devuelve `cups_code` vacío con el nombre tal cual (y `is_interconsulta`). VALIDATE_OCR, al inicio,
  asigna por nombre (`handlers/cups_name_assign.go` + `services/cups_name.go`, sobre el nombre canónico: sin
  tildes, abreviaturas RM/TAC/ECO/RX/EMG/NC/PET y sinónimos CRÁNEO=CEREBRO, LUMBOSACRA=LUMBAR, TORÁCICA=DORSAL,
  MIEMBRO=EXTREMIDAD… expandidos). Nombre IGUAL a un único procedimiento → se asigna; si no, el modelo de
  `OPENAI_DOC_MODEL` (solo texto, `ChooseCupsByName`) solo puede confirmar, con confianza alta, al ÚNICO candidato
  que ENCAJA: las mismas palabras de contenido en los dos sentidos (salvo `orderNoise`, `catalogNoise` y lo que
  el catálogo pone entre paréntesis) y lo mismo en cada grupo de calificadores (contraste, primera vez/control,
  pediátrica/adultos, lado, superior/inferior, vía, marcador PET, modalidad, doppler, columna, región,
  números). Interconsulta → solo consultas de primera vez (asuntos 1, 8, 10), salvo que diga control o seguimiento (`ReadsFollowUp`): todo el catálogo; «valoración y seguimiento/control» es duda, con las dos consultas. Con candidatos pero sin asignación
  segura → agente (`ocr_sin_codigo`, nota con nombre y candidatos); SIN candidatos → se descarta como antes
  (cuenta como omitido) y queda en `CtxOCRUnreadNames`; si la orden se queda sin CUPS, escala como la orden sin
  código. `/bot orden` con un procedimiento sin código se le rechaza al agente pidiendo el código. Lo asignado:
  `ocr_cups_name_assignments` («CUPS asignados por nombre»), `agendar/cups_asignado_nombre`, y el paciente ve
  «<catálogo> (en tu orden: «<leído, ≤60>»)».
  Contraste (`services/cups_contrast.go`, rondas 4 y 5, cerrado a fallos): el nombre se normaliza antes
  (`foldProcedureText`: siglas con punto unidas —P.A., M.D.—, un solo espacio, la barra pegada a sus letras, «+»
  como Y, N0→NO, C0N→CON, 5IN→SIN; la marca de cantidad «NO» solo vale con signo o pegada a la cifra; los signos y
  casillas —«(-)», «(+)», «( )», «[ ]», «Ø», «✗», «✓», un guion o raya que no une dos palabras, un 0 suelto, y el
  campo vacío «CONTRASTE:» (dos puntos o igual al final sin valor)— quedan como la ficha «?», `contrastSigns`) y UN
  clasificador (`readContrast`; su gramática ES la tabla de
  `TestReadContrast_Grammar`) lee la frase ENTERA del contraste como SIMPLE («SIMPLE»; «SIN|NO [CON] [MEDIO [DE]]
  CONTRASTE|CONTRASTADO|GADOLINIO|CTE»; «S/C», «S/CONTRASTE»; «CONTRASTE: NO» al final y SIN el CON delante: «CON
  CONTRASTE NO» es un nombre cortado, duda), CONTRASTE («[CON] CONTRASTE», «CONTRASTADO», «C/C», «C/CTE», «C/MEDIO
  DE CONTRASTE»; «CONTRASTE: SI» al final) o AMBOS («CON Y|O SIN», «SIN Y|O CON», «CON/SIN», «C/S» seguidos del
  objeto, con o sin «MEDIO DE»; «SIN CONTRASTE O|Y CON CONTRASTE»; «SIMPLE Y [CON] CONTRASTE|CONTRASTADO»). Dos o
  más frases de la gramática seguidas (con Y u O entre ellas) valen si TODAS dicen lo mismo («SIMPLE (SIN
  CONTRASTE)», «SIN CONTRASTE Y SIN CONTRASTE»). Cualquier otra mención —CONTRAST*, GADOLINIO, «C/S» sola, barra con
  C o S («C/X», «C/U», «S/N», «N/A» tras CONTRASTE; las abreviaturas de columna «L/S», «D/L» y «C/D» NO son el
  contraste), «CC»/«SC», «SIMPLE O CONTRASTADO», «CON Y/O SIN», dos frases distintas, una negación suelta junto a la
  mención (NO, NI, NEGATIVO, SIN: «NO REQUIERE CONTRASTE»), un signo o casilla pegado a la mención («CONTRASTE
  (-)», «Ø CONTRASTE», «CONTRASTE: 0», «CON CONTRASTE ( )»: nunca vale CONTRASTE), un nombre cortado en CON o SIN—
  es DESCONOCIDO: nunca se asigna por nombre igual ni por el modelo y va al agente
  (`ocr_sin_codigo` con sus candidatos, o `cups_posible_mala_lectura` con nota propia si trae código). AMBOS solo es
  igual a la fila «SIMPLE Y CON CONTRASTE» (879113): donde no la hay es duda, no el simple ni el contrastado; en la
  guarda, AMBOS frente al código con contraste no es contradicción (está documentado), frente al simple sí. Al
  descartar entre hojas, DESCONOCIDO o CONTRASTE frente a AMBOS es duda, nunca igual. Las palabras
  cortas cuentan (`procedureWords`), salvo `genericProcedureWords` (conectores, AP, PA): el lado en corto (D, OD, MD,
  I, OI, MI, también con puntos) vale lo mismo que la palabra, salvo en un nombre de columna («CERVICAL Y D» es la
  dorsal: duda); el lado no busca candidatos (`retrievalWords`: «EMG MMII D» los tiene). Al ASIGNAR, el nivel de
  columna (L4, C5) y la marca de cantidad (#2, X2, N 2, No. 1) son silencio si el catálogo no los menciona, y si lo
  menciona y es otro nivel, contradicción; también lo es, en la asignación y en la guarda, el nivel que no cabe en la
  región escrita («COLUMNA CERVICAL L4»; C cervical, T o D dorsal (TORACICA y TORACICO), L lumbar y lumbosacra hasta
  S1 —S2 en adelante es duda—, S sacro y coxis, y los discos C7-T1, T12-L1, L5-S1 caben en las dos; DORSOLUMBAR y
  TORACOLUMBAR son «DORSAL LUMBAR» y SACROCOXIGEA es «SACRO COXIS», `orderAbbreviations`; los segmentos viven en
  un solo sitio, `spineGroup`). Una lectura sin región ni segmento frente a DOS o más filas que son ese procedimiento
  MÁS una región —las mismas palabras de contenido, sin lo que el catálogo pone entre paréntesis, sin
  `catalogNoise` ni calificadores— es duda aunque exista la fila a secas («RX COMPARATIVAS» → agente, por PELVIS y
  MASTOIDES; «EMG» sigue a 930860: la de cara es una sola; «RX MIEMBRO INFERIOR AP Y LATERAL» es 873340: MAXILAR
  INFERIOR es otra anatomía). Si el ÚNICO candidato que encaja pone entre paréntesis lo que lo distingue de otra fila
  de su familia (misma modalidad y región, sus palabras de contenido) y el leído no lo dice, es duda («TAC MIEMBROS
  INFERIORES PEDIATRICA» frente a 879523-1 «(AXIALES DE ROTULA O LONGITUD…)»; `annotationDistinguishes`); «(54)»,
  «(TEJIDOS BLANDOS)» o «(UNO O MAS MUSCULOS)» no tienen esa otra fila y siguen sin obligar. Al asignar, el plazo
  («EN 1 MES», «6 MESES», «2 SEMANAS», «1 SESION»), la cantidad escrita («CANT 1», «CANTIDAD: 2»), el código del
  diagnóstico («CIE10 M545», un código CIE suelto que no es nivel de columna), la EPS de la lista CERRADA
  `epsNames` con la palabra EPS delante o detrás («EPS SANITAS», «SANITAS EPS», «NUEVA EPS»; cualquier otra
  palabra tras EPS se queda), «ORDEN <n>», «SEGUN EVOLUCION», «NO POS» y CITA PRIORITARIA son ruido
  (`withoutOrderTails`, `orderNoise`). DIAGNÓSTICO ESCRITO (decisión definitiva, ronda 8): una lectura con marca de
  diagnóstico junto al nombre —lista cerrada `diagnosisMarker`: «DX», «Dx», «DX:», «DX,», «DX.», «DX:TCE»,
  «DX1:», «(DX», «[DX», «D/X», «IDX», «DIAG», «DIAGNOSTICO(S)», «IMP. DX», «IMPRESION DX», «IMPRESION
  DIAGNOSTICA», con cualquier signo o un salto de línea como separador delante («MMII.DX:», «,DX:», «-DX:»);
  DIAGNOSTICA sola, DXA y ELECTRODIAGNOSTICO no son marca— NUNCA se asigna, ni por nombre igual ni por el modelo: es
  duda para un agente con candidatos (`splitDiagnosis` + `diagnosisCandidates`: la unión de los de lo anterior a
  la marca, los de lo posterior y los de cada prefijo y sufijo por palabras de lo posterior, porque el
  procedimiento puede ir tras el diagnóstico, «DX: RADICULOPATIA LUMBAR CRONICA EMG MMII»); en orden: primero lo
  anterior a la marca, luego lo posterior y sus trozos de más largo a más corto, y los que encajan con su trozo
  delante de los que solo se parecen (un candidato sube si un trozo lo hace encajar), para que el estudio escrito
  quede entre los cinco que ve el agente; solo sin candidatos en todas esas formas queda como la orden sin
  candidatos («DX CEFALEA»). Una marca que el OCR rompe («D X», «0X»,
  «DlAGNOSTICO») no se reconoce y la lectura sigue el camino normal. Cuatro rondas de cortar el diagnóstico para asignar (hasta el final, hasta la primera palabra del
  procedimiento, todo o nada con vocabulario) dejaron escapar variantes (ANGIO, FLEXOEXTENSION, IV, YODADO, ALTA RES,
  AMBAS…) y asignaban otro procedimiento: no hay lista de vocabulario. INVARIANTE (ronda 6): los grupos excluyentes
  (el contraste entre ellos) se leen sobre la lectura COMPLETA; si sin colas dicen otra cosa (`tailsChangeMeaning`,
  «TAC CRANEO NO POS CONTRASTE»), es duda para un agente, nunca una asignación. Si sin colas no hay candidatos y la
  lectura acaba en «POR <motivo>», se quita desde el último POR y sigue el camino normal; si aun así no hay
  candidatos, se reintenta con la lectura ENTERA antes de descartar. Sigue sin candidatos (descarte silencioso,
  anotado en `CtxOCRUnreadNames`) lo que no tiene candidatos en ninguna forma: procedimientos que el catálogo no
  trae (mamografía, EEG y PSG no están en el catálogo de prueba: comprobar en la BD real) y lecturas con más de la
  mitad de palabras ajenas al catálogo (p. ej. un diagnóstico largo sin marca); «PET CT CUERPO ENTERO FDG» es el
  PET (`orderPhrases`). Al descartar entre hojas el plazo, el CIE, la EPS y el diagnóstico siguen contando. Rendimiento (ronda 6c): las formas canónicas de cada nombre del CATÁLOGO (canónico,
  palabras, grupos, sin anotaciones) se calculan una vez y se cachean por el nombre tal cual
  (`cups_catalog_cache.go`, `sync.Map`, tope 4096 entradas; un nombre que cambia en el catálogo es otra clave, así
  que una recarga no necesita invalidar nada; lo cacheado es de solo lectura); las lecturas del paciente NO entran
  en la caché (`compareReadNames` calcula sin guardar); la lectura se prepara una vez por resolución (`readSide`),
  no por candidato.
  Para ENCAJAR y para que una región sea la misma solo vale el plural (`pluralWord`); el prefijo de 5+ letras
  (`prefixWord`) solo busca candidatos y sospecha («NEURO», «RX ESTERNOCLAVICULAR», «RM CEREBELO» → agente). «VEZ»
  sola no es primera vez («2 VEZ» → agente; «1 VEZ», «1A VEZ» sí). Al
  DESCARTAR una lectura (`compareReadNames`) cualquier diferencia de los dos es duda. PROCEDIMIENTO, EXAMEN y ESTUDIO
  no son una consulta: se comparan, salvo si el nombre escribe la modalidad («ESTUDIO DE RM CEREBRO» = «RM CEREBRO»).
  OBLICUAS sí distingue (873444, de extremidades; en una columna es ruido al asignar); «3 PROYECCIONES» es ruido al
  asignar y se compara al descartar; EXTREMIDADES solo es ruido en EMG, NC y potenciales; al conservar nombres de otras hojas (`addUncodedFrom`) y al fusionar páginas (`mergeCupsJSON`, `CompareUncodedReadings`), lo igual con otra cantidad, sedación, contraste u observaciones es duda (nunca se pierde); un doppler sin decir VASOS encaja también con el de vasos, y si encajan dos es duda.
  Guarda: un CUPS CON código
  cuyo nombre leído contradice EXPLÍCITAMENTE el del catálogo en un grupo excluyente (contraste, primera
  vez/control, pediátrica/adultos, lado, superior/inferior, vía, marcador PET, nivel de columna, región; los dos
  lo mencionan y no comparten ningún valor tras los sinónimos; NO modalidad) → agente (`cups_posible_mala_lectura`).
  ESTERNOCLAVICULAR es región (frente a TORAX y ESTERNON), y SACRO/COXIS son segmento y además región propia
  (871050 «SACRO COXIS» se escribe sin COLUMNA: frente a «COLUMNA VERTEBRAL TOTAL» o «DINÁMICA DE COLUMNA» es
  contradicción, como «RX COLUMNA» a secas con ese código). Pares de prueba de la guarda en
  `internal/services/testdata/cups_guard_pairs.txt`; barrido catálogo × catálogo a un dígito (el nombre exacto de
  uno con el código del otro) en `TestCupsNamesConflict_OneDigitSiblingsSweep` con sus pares de oro en
  `testdata/cups_one_digit_conflicts.txt` (regenerar con `CUPS_SWEEP_WRITE=1`, que falla si algún par del oro se
  perdería y solo con `CUPS_SWEEP_WRITE=force` los borra, diciendo cuáles) sobre el catálogo activo
  `testdata/cups_catalog_active.tsv`.
- Sugerencia para el asesor (`twinHint`, `sm.AdvisorHint`): si la guarda ve la contradicción (sin duda de contraste), o la segunda lectura confirma un código
  fuera del catálogo, y hay UN solo procedimiento a un dígito con el nombre IGUAL al leído (`oneDigitTwin`, el de la cascada), la nota del asesor lo
  nombra entre corchetes, «sin confirmar». Solo texto: no corrige, no es candidato de `leer_orden`, no la ve el paciente, y `cleanNote` se la quita al
  asistente. Si lo demás de la orden sigue (orden parcial) no hay nota ni sugerencia. Si ese código ya está en la orden, no se sugiere.

## IVR POR TELNYX (2026-12-02; spec `docs/superpowers/specs/2026-12-02-ivr-telnyx-design.md`, guía `docs/GUIA-TELNYX.md`)

- `IVR_PROVIDER` = `bird` (por defecto: Bird Voice como siempre) o `telnyx` (otro valor tumba el arranque). Con `telnyx` y
  sin alguna de `TELNYX_API_KEY`, `TELNYX_PUBLIC_KEY`, `TELNYX_CONNECTION_ID`, `TELNYX_FROM_NUMBER` el IVR queda APAGADO
  (`ivrOff`, nunca cae a Bird) con un error al arrancar. `TELNYX_ACCOUNT_VERIFIED` ≠ `true` → aviso en `SecurityWarnings` (sin el
  KYC Telnyx antepone un aviso en inglés y limita a 100 llamadas/día). `/health` publica `ivr_provider` (`bird`/`telnyx`/`off`).
- Un solo punto de llamada: `notifications.VoiceCaller` (`bird.Client` o `ivr.Engine`), usado por la tarea de las 13:00 y por
  `test-voice-call`; las guardas (kill switch, lista de salida, límite de envíos) son `bird.Client.GuardOutboundCall`, también con Telnyx.
- `internal/telnyx`: transporte (API v2 sin SDK, firma Ed25519 de webhooks ±5 min, reintento único de 5xx con el mismo
  `command_id`). `internal/ivr`: motor. Marca con cupos (`TELNYX_MAX_CONCURRENT`, 2; el cupo se libera con `call.hangup` o a los
  100 s); solo un 403 `D1` (límite de la cuenta) se reintenta (2 veces, otro `command_id`); un 5xx no (duplicaría una llamada
  cobrada). Dial: 30 s de timbre, `time_limit_secs` 57 (corte duro: la llamada nunca pasa de un minuto facturado, decisión del dueño
  2026-12-02), grabación mp3 desde que contesta; cada espera de tecla 8 s.
- Conversación (la conduce el bot; el gather acepta cualquier tecla y decide el bot): 1,5 s de silencio al contestar (`AnswerPause`), aviso «Esta llamada es importante. Te hablamos de
  {centro}. Esta llamada será grabada.» (2026-12-16; «será», igual que Bird, 2026-12-18), «Hola {nombre}, te recordamos tu cita…» + menú (nunca pisa el aviso); 1 confirma; 2 pregunta «Para confirmar la cancelación, oprime 2 otra vez…» (2 cancela, 1 confirma; nunca se cancela
  sin el segundo 2); otra tecla o silencio repite una vez y luego `NoKeyText` (aplica «sin tecla»); pasados 31 s desde que contestó
  (`RepeatCutoff`) no repite: aplica «sin tecla» de una vez (no cabría antes del corte). Dice el resultado REAL
  que devuelve `HandleVoiceGatherResult` (`VoiceOutcome`: confirmed/cancelled/error/no_key/unknown_call/test; error → «No
  pudimos registrar tu respuesta…»); «Un momento, por favor.» si aplicar tarda >3 s; cuelga al terminar ese speak. Eventos
  repetidos (mismo `data.id`, 1 h) se ignoran; un gather tardío mientras aplica no hace nada; una llamada desconocida (reinicio)
  atiende 1 y 2 igual (con 2 pregunta la confirmación) y cuelga lo demás (no tomó cupo: su colgado no lo libera). El cierre «no
  contestada» y el registro del colgado esperan 8 s de gracia: una tecla que llega DESPUÉS del colgado (Telnyx no ordena) se aplica
  igual si es 1 o el segundo 2 (nunca un primer 2); cubre también el colgado que llega antes de `RegisterCallID`. La llamada de
  prueba oye el texto de su tecla. Con Bird la semántica de teclas no cambia (≠1 cancela).
- Buzón de voz (`internal/ivr/voicemail.go`, `TELNYX_VOICEMAIL_DETECTION`, por defecto true; Premium AMD, se cobra por llamada): al
  contestar se calla hasta el veredicto (como máximo 3,5 s desde que contesta, `VerdictWait`; pedido de Telnyx 2026-12-20: hablar mientras
  detecta ensucia el veredicto) y luego solo se dice el aviso de grabación (sin datos), que cubre lo que falte de la espera (5 s, `DetectWait`); persona, duda o sin veredicto → el
  recordatorio de siempre. Buzón → espera el tono (25 s, `BeepWait`), deja `voicemailText` (sin nombre, hora ni dirección) y cuelga; la cita
  queda como «no contestada» (`HandleVoiceCallCompleted`) con el paso `ivr_voicemail`. Un veredicto tardío corta el menú (`gather_stop`)
  salvo que ya haya tecla; un tono con el menú en curso no cuenta.
- La tarea de las 13:00 tiene tope propio de 2 h (`voiceRemindersTimeout`; las demás, 1 h) y antes de cada llamada comprueba que el
  recordatorio siga pendiente: a quien ya respondió por WhatsApp no se le llama.
- `POST /api/internal/ivr/call-appointment` (`{"appointment_id"}` o `{"document","document_type"}`, por defecto CC = su próxima cita sin confirmar) llama YA a esa
  sola cita con el flujo REAL (`Tasks.CallAppointment`, mismas funciones que la tarea de las 13:00): la tecla confirma o cancela en SIESA, se graba y
  queda en el registro. 409 si la cita no se puede llamar, si el teléfono tiene pendiente el aviso de otra cita o con
  `IVR_NOTIFICATIONS_ENABLED=false`. No mira la ventana de avisos. `test-voice-call` sigue siendo la prueba que no toca citas.
- Webhook `POST /api/webhooks/telnyx/voice` (solo registrado con Telnyx armado): firma mala → 401; cuerpo ilegible firmado → 200.
- Migración 053: `communication_calls` (`bird_call_id` VARCHAR(255) para el `call_control_id`; `provider`, `dtmf_keys`,
  `hangup_cause`, `answered_at`) y `ivr_recordings`. Grabaciones (`ivr.RecordingService`): al llegar `call.recording.saved` se
  baja el mp3 a `IVR_RECORDINGS_DIR/AAAA/MM/<sha256(call_id)[:32]>.mp3` (volumen `ivr-recordings`, chown en `bot-logs-init`);
  si falla, reintento cada 10 min con enlace nuevo (`GET /v2/recordings/{id}`; el del aviso vence a los 10 min), máx. 20 y
  luego ERROR. Retención diaria: borra en Telnyx a los `IVR_RECORDING_TELNYX_DAYS` (30) SOLO si la copia local existe; borra
  del disco a los `IVR_RECORDING_LOCAL_DAYS` (365).
- Constancia (API interna): `GET /api/internal/ivr/calls?from&to[&phone|&appointment_id]` (teléfono enmascarado, máx. 92 días),
  `/ivr/calls/summary`, `/ivr/recordings/{call_id}` (mp3 local, o 302 a enlace fresco de Telnyx, o 404; cada acceso al log).
  Traza `notif:<appointment_id>` con `ivr_answered`, `ivr_no_key`, `ivr_hangup` (quién colgó, audio del paciente, teclas oídas), `ivr_recording_saved`, `ivr_recording_failed` (la tarea pasa
  `appointment_id` en los params de la llamada; Bird lo ignora).

## LLAMADAS ENTRANTES DE BIRD SIN FLUJO (2026-12-14; spec `docs/superpowers/specs/2026-12-14-voz-bird-sin-flujo-design.md`, guía `docs/GUIA-VOZ-BIRD-SIN-FLUJO.md`)

- `BIRD_INBOUND_ENABLED` (por defecto false = atiende el flujo de Bird); a medias = apagada + error. Con ella, `internal/birdvoice` contesta los canales
  de `BIRD_INBOUND_CHANNEL_IDS`, lleva la fila (orden de llegada, una llamada timbra a la vez a toda la cola `BIRD_INBOUND_QUEUE_ID`; 10 esperando, 10 min,
  mensaje cada 2) y despide con invitación a WhatsApp. Sin menú: la API de Bird no entrega la tecla. `/health` añade `"inbound_voice":"bot"`.
- Tecla 1 = seguir por WhatsApp (`VOICE_AGENT_TEMPLATE_PROJECT_ID`, con Néctar; vacía = no se ofrece; `cfg.VoiceHandoffOn` enciende el botón «Seguir con mi cita»). Bird
  no informa la tecla: `Offer` deja `gather`+`say`+`hangup` condicionados y `checkKey` la deduce de `hangupSource: api` sin `hungByBot`. Toda llamada a `Hangup` del motor
  debe marcar `hungByBot`, o se le escribiría a quien no eligió. La plantilla sale una vez, máx. una cada 10 min por celular (`cmd/server/bird_inbound_whatsapp.go`).
- Horario: el de Bird (`BIRD_INBOUND_HOURS_ID`), en memoria y releído cada 5 min; falla → último bueno, y antes del primero el del bot. `TESTING_ALWAYS_OPEN` lo salta.
- Webhook firmado `POST /api/webhooks/bird/voice-inbound`; además repasa cada 10 s las llamadas abiertas (avisos perdidos, reinicios). Si el flujo atiende la
  llamada (`flowRun`/`callFlow`), el bot no la toca. Asesor «in-call» sin llamada abierta 20 s = trabado: el bot le devuelve su `lastActivitySet` (autorizado 2026-12-14); si no puede, no cuenta y un ERROR a Telegram.
- Audios de las llamadas (`internal/voicelog`, se bajan con la línea cerrada): solo desde `VOICE_AUDIOS_FROM` (AAAA-MM-DD, Bogotá; decisión
  del dueño 2026-12-18: las grabaciones que ya estaban en Bird no se respaldan). Vacía o inválida = no se baja ni se registra ningún audio (WARN al
  arrancar). El filtro está en `PendingAudios` (`recorded_at >= desde`) y en `saveAudios`; las llamadas y métricas siguen leyendo 30 días.

## RESULTADOS Y SIAU (2026-11-27; spec `docs/superpowers/specs/2026-11-27-resultados-y-siau-design.md`)

- Variables (`.env.example` ya las trae): `RESULTS_API_URL` (base sin barra final; vacía = apagada), `RESULTS_API_KEY` (opcional, va en el
  encabezado `X-API-Key`), `RESULTS_PDF_ENABLED` (por defecto false), `RESULTS_HASH_SECRET` (clave HMAC del hash del documento; `openssl rand -hex 32`; vacía = el flujo queda APAGADO y, con `RESULTS_API_URL` definida, el arranque da un WARN que nombra la variable, sin valor, en `SecurityWarnings`), `IMAGING_RESULTS_URL` (portal de imágenes; vacía = la opción no aparece)
  y `NECTAR_TEAM_BY_GROUP` acepta además `siau:<id>` (`NectarGroupSIAU`; no es un grupo de CUPS, `SuggestedTeamForCups` no lo usa;
  grupo desconocido sigue tumbando el arranque).
- Bandera (`resultsFeatureOn`): «Resultados de estudios» entra al flujo nuevo SOLO con `RESULTS_API_URL` + `RESULTS_HASH_SECRET` + `RESULTS_PDF_ENABLED=true` + sesión de
  Néctar (`nectar:*`); si falta cualquiera, el enlace de siempre (`SHOW_RESULTS`/`RESULTS_URL`). Con los valores por defecto el flujo de resultados no cambia (el menú sí gana la fila SIAU). Los handlers `RESULTS_*` se registran SIEMPRE y cada paso re-revisa la bandera (`resultsGated`): una sesión huérfana en un paso `RESULTS_*` (función apagada después, sesión de Bird, sin cliente) recibe el enlace de siempre sin ningún envío facturable.
- Menú principal: 8 filas (7 sin `IMAGING_RESULTS_URL`): «Resultados estudios» (`resultados`), «Resultados imágenes» (`imagenes`, solo con URL;
  `SHOW_IMAGING` envía el enlace y cierra) y «Atención al usuario» (`siau`). El menú fuera de horario también ofrece resultados e imágenes
  (`ooh_resultados`, `ooh_imagenes`; los resultados no dependen del horario): `ooh_resultados` entra al mismo flujo (`RESULTS_START`) con la
  bandera encendida y, si no, manda el enlace. Títulos de fila ≤ 24 caracteres (WhatsApp rechaza más;
  lo impone un test en `greeting_test.go`). Los menús del agente (`RegisterStaticReturnMenu`) siguen las mismas filas.
- Verificación (`handlers/results_flow.go`): `RESULTS_START` (mira el tope del teléfono) → tipo de documento → número (ya bloqueado: no
  pide fecha) → fecha de nacimiento, contra `FindByDocument` de SIESA, comparando solo la fecha. Paciente inexistente y fecha distinta dan
  el MISMO mensaje («Los datos no coinciden…»). SIESA caída (o `patients` nil) → portal, sin gastar intento. Un contexto sin
  documento (p. ej. retorno del agente) vuelve al tipo de documento sin contar intento.
- Tope (migración 050, `results_verification_attempts`, `local.ResultsAttemptsRepo`): 3 fallos en 24 h bloquean 24 h POR documento
  (clave `doc:` = HMAC-SHA256 con `RESULTS_HASH_SECRET` de «tipo:número» en hex, `local.HashDocument(secret, tipo, número)`, nunca en claro; cambiar la clave reinicia los topes por documento) Y por teléfono (`phone:`: el contacto de Néctar, `session.ContactPhoneOf`, o la clave
  de la sesión). El intento se RESERVA antes de comparar: `RecordFailure` suma a las dos filas en una transacción y devuelve el
  número de intento (el mayor de las dos); solo se compara si es ≤3 (4.º o más, también el de una sesión concurrente, se rechaza sin
  comparar), así que son exactamente 3 fallos. Acierto → `Reset` del documento y `Release` del teléfono (el acierto no deja intento
  gastado; la spec solo decía borrar el del documento). El 3.º fallo cierra con portal + SIAU, sin escalar a un asesor. Ni «menú» ni una
  sesión nueva reinician el tope. Falla la BD local → cierra con el portal (`results_fallback_link` reason `attempts_down`, no se
  verifica sin tope). Eventos sin PII: `results_verification_failed` (solo `attempt`), `results_verified`, `results_fallback_link`
  (`locked`, `siesa_down`, `attempts_down`…).
- Lista y envío: `RESULTS_LOOKUP` busca por número en la API (`internal/results`: 400 y 404 = vacío, error = «sin resultados»; búsqueda 10 s,
  descarga 20 s, PDF ≤ 16 MiB; no sigue redirecciones: un 3xx es error y `X-API-Key` no sale del anfitrión). Filtra por nombre ANTES de listar (`results.PatientName.Matches`, regla del
  dueño 2026-12-13: basta un apellido de SIESA, o sus dos nombres; sin importar orden ni signos, con Ñ dañada y una letra de
  diferencia en palabras de 4+; el mismo número con otro tipo de documento es otra persona) y ordena/deduplica
  (`SortAndDedupe`); con estudios pero ninguno a su nombre escala (`resultados_nombre_distinto`, no suma al tope; evento
  `results_name_mismatch` con `reason` sin nombres), nunca «no encontramos». Máx. 10 más
  recientes (si hay más, enlace al portal para los anteriores); 1 → se envía directo; varios → lista (`result_N`, título = tipo de estudio ≤24).
  `RESULTS_SEND`: texto de espera directo, baja el PDF a memoria y lo envía por Néctar (`bird.Client.SendDocumentCtx` → `Bridge.SendDocument`:
  `POST /api/bot/uploads` multipart con clave determinista UUID v5 de conversación+nombre+SHA-256, luego mensaje `type=attachment`, contrato
  del lote 11a; el 503 con Retry-After ≤30 s se reintenta una vez, solo la subida; esta lleva su propio plazo de 40 s, el resto de las llamadas a Néctar siguen en 15 s; antes de subir, el bot exige que los bytes empiecen por `%PDF`, si no cierra con `results_fallback_link` reason `not_pdf`), con presupuesto de turno de 45 s (`resultsSendBudget`). Cualquier falla
  (descarga, 413/415, `attachment_unavailable`, ventana cerrada, plazo, Bird sin soporte de adjuntos) cierra con el enlace al portal y
  `results_fallback_link` con el motivo; un fallo en duda no se reintenta en el turno. Al terminar (envío o fallback) se borra todo el
  contexto del flujo (`resultsFlowKeys`, que vive en `session.ResultsFlowKeys`); también se borra al escalar (`escalationExit`), al cerrar la sesión (`TERMINATED`) y en el cierre por inactividad. El PDF vive solo en memoria; nunca van a logs ni a `chat_events` el documento, la fecha, el
  nombre, `archivo` ni el contenido (`results_sent` solo lleva el tipo de estudio).
- SIAU solo por Néctar (dueño 2026-12-16): con el puente armado, un chat del número de Bird no ve la fila SIAU (`siauOffered`) y si la
  pide igual (menú viejo, «tengo una queja») lee que se atiende por el número nuevo (+ `NEW_LINE_ANNOUNCEMENT`) y vuelve al menú; sin puente, como siempre.
- SIAU: la opción escala con motivo `siau` (`EscalationReasonSIAU`), que SÍ suma al tope de 3 escalaciones (pedido por el paciente, como pedir
  asesor), y la escalación a Néctar sugiere el equipo `siau` de `NECTAR_TEAM_BY_GROUP` (`SuggestedTeamForSIAU`; sin la clave, sin equipo sugerido).
- Operación: 1) crear el equipo SIAU en Néctar y poner su id en `NECTAR_TEAM_BY_GROUP` (`siau:<id>`); 2) `RESULTS_PDF_ENABLED=true` solo
  cuando Néctar tenga desplegado el lote 11 (adjuntos del bot; una bandera sirve a las dos líneas); 3) al mover el número del chatbot de
  resultados a Néctar, en n8n desactivar el chatbot de resultados («Samuel Bot - Solo Resultados v2 prod»), «Re-engagement 24h» y «SIAU -
  Finalizar sesión»; ENVIOAUTO (`neurodx-wa-send`) y el cierre de tickets de GLPI se quedan en n8n. Recargar la BD de integración tras la 050.

## ASISTENTE VIRTUAL CON IA (2026-12-15; spec `docs/superpowers/specs/2026-12-15-agente-ia-escalacion-design.md`)

- Antes del asesor, ciertas escalaciones de sesiones `nectar:*` van a un asistente (Claude, `internal/aiagent`) que conversa y
  devuelve el chat al bot por el MISMO camino que un asesor (`worker.AgentCommand` con `Source: ai_agent`) o lo pasa a una persona
  con la escalación de siempre. Fase 1: no agenda, ni da horarios, precios, médicos, preparaciones ni indicaciones clínicas. Bird nunca lo usa.
- Variables (`.env.example`): `AI_AGENT_ENABLED` (por defecto false = el bot como siempre), `ANTHROPIC_API_KEY`, `AI_AGENT_MODEL`,
  `AI_AGENT_ORDER_MODEL` (segunda lectura de la orden; vacía = `AI_AGENT_MODEL`), `AI_AGENT_ORDER_CHAT_MODEL` (modelo de la
  CONVERSACIÓN en los motivos de duda de la orden, `orderReasons`; vacía = `AI_AGENT_MODEL`; con espacios = apagado + error; fijo por
  conversación porque sale del motivo, `aiagent.Config.ModelFor`; el banco lo usa igual y nombra el informe `…-<modelo>+orden-<modelo>.md`), `AI_AGENT_EFFORT` (`output_config.effort` de la
  conversación Y de la segunda lectura: low|medium|high|xhigh|max; vacía = la del modelo; otro valor = apagado + error; recomendado `low`), `AI_AGENT_REASONS` (sin definir = lista por defecto de
  `config.defaultAIAgentReasons`; definida vacía = ninguno), `AI_AGENT_MAX_ENTRIES` (6), `AI_AGENT_MAX_TURNS` (12), `AI_AGENT_MAX_MINUTES`
  (30), `AI_AGENT_MONTHLY_LIMIT` (0 = sin tope). Encendido a medias (sin clave o sin modelo) = apagado + un error que nombra la variable,
  sin valores; sin puente de Néctar = apagado. Conexión en `cmd/server/ai_agent_wiring.go`; `/health` publica `"ai_agent":"on"|"off"`.
- Presentación y menú (2026-12-28): la presentación fija sale una vez por sesión (`ai_agent_presented`, en `AIAgentMemoryKeys`: si una persona
  atiende el caso, vuelve a salir), también si iba en la frase de una devolución;
  se anota solo si el envío salió. Lo último que el paciente escribió en MAIN_MENU u OUT_OF_HOURS_MENU
  y el menú no entendió (`menu_unread`, ≤120 caracteres, enmascarado) abre la conversación del asistente si entra desde ese menú; elegir otra
  opción lo olvida.
- Nota de la orden: en los motivos de orden (`orderReasons`) el asistente ve además la `escalation_note` del bot (nombre leído, candidatos), copiada al entrar en `ai_agent_note` (≤600 caracteres, una línea, se borra al salir) como primera línea del mensaje de cada turno, nunca en el prompt de sistema; jamás se registra en logs.
- Motivos: los de `AI_AGENT_REASONS`, nunca los «siempre humano» (`aiagent.alwaysHumanReasons`: SANITAS, cobertura, póliza, SOAT, liga,
  medicamentos, entidades, EMG, sueño, resultados, dato rechazado, bot desactivado, notificaciones y reprogramar) aunque se listen.
- Topes: 2 entradas por paso (la 3.ª a persona), `AI_AGENT_MAX_ENTRIES` por sesión, `AI_AGENT_MAX_TURNS` turnos o `AI_AGENT_MAX_MINUTES` por
  atención (los minutos son de conversación seguida: tras un silencio del paciente más largo que ese tope desde la última respuesta del
  asistente, `ai_agent_last_turn_at`, el reloj arranca de nuevo; los turnos cuentan toda la atención), el mensual y, por turno, 25 s y 4 acciones. Hablar con el asistente no suma al tope de 3 escalaciones; pasar a persona sí.
- Néctar (Plan 63, AÚN NO desplegado): el asistente habla solo si `GET …/state` trae `assistant_enabled=true` (ausente = false: con el Néctar de
  hoy queda apagado aunque `AI_AGENT_ENABLED=true`: al entrar, la escalación sigue como sin asistente; con una atención en curso
  (`aiagent.disabledExit`), si el paciente pidió una persona —`patient_asked_for_agent` o un motivo de `PatientRequestedReasons`— va a una
  persona con la escalación de siempre, y si no, sale al menú con un aviso sin firmar). Sus textos llevan `"author":"assistant"`; un 409
  `assistant_disabled` (`nectar.ErrAssistantDisabled`) = no salió: el worker no lo reenvía, guarda el turno sin mensajes y le da al asistente
  el aviso virtual (`__ai_disabled_entry__` en la entrada, `__ai_disabled__` después), que decide igual que con `/state` (bitácora `disabled`);
  si el turno ya salía del asistente (también el de una devolución aplicada), reenvía ese texto sin firma. `/state` 404 o cualquier error = de una persona: el asistente calla.
- Orden dudosa (`cups_posible_mala_lectura`, `leer_orden`): la foto de la orden va a Anthropic (autorizado por el dueño) SOLO mientras se
  atiende, nunca al log; decide el código el bot (regla del dueño 2026-12-15): con un solo procedimiento, la lectura segura de Claude vale si es uno
  de los candidatos de la duda (`ai_agent_order_candidates`, de VALIDATE_OCR), aunque difiera de OpenAI, pasa las reglas del catálogo de hoy
  (`internal/aiagent/orderrules`) y el nombre leído es el MISMO procedimiento que el de ese código (`CompareCupsNames` igual; por prefijo,
  singular/plural, es duda); si no, persona. Excepción: si la segunda lectura no sale segura (`order_not_confident`), la primera vez en el
  paso el asistente se lo dice al paciente (`orderPhotoAgainText`) y lo devuelve al bot con la salida que pide de nuevo la foto
  (`pedir_orden`); la segunda vez, persona. `leer_orden` solo existe con `cups_posible_mala_lectura`: en los demás motivos de orden el
  asistente no ve fotos y, ante una foto nueva, devuelve al bot con `pedir_orden`.
- Pase que nadie tomó (`internal/aiagent/prior_handoff.go`): si el asistente pasa el caso y el gate lo desvía, el resumen y lo último hablado quedan en
  `ai_agent_prior_handoff` (contexto de sesión) y, si el paciente vuelve al asistente, van como nota en el mensaje al modelo (nunca en el prompt de
  sistema): no repite preguntas ya contestadas. Se borra al entregar el caso, al tomarlo una persona, si cambia el documento o «No soy yo», y al terminar la sesión (`session.AIAgentMemoryKeys`, con `order_reading` y `medication_result`).
- Quien esperó a un asesor que no llegó y elige el asistente (`ai_agent_unattended`, `statemachine/unattended_wait.go`): la nota «Espera sin respuesta» le dice cuánto esperó y qué se le había dejado al asesor (`retake_note`, que vuelve a `escalation_note`). Solo dura esa estancia.
- Botón pulsado: el modelo ve su título (`sm.ShownButtonTitle`, de `_shown_buttons`, que se conserva al entrar al asistente). En SIAU, quien
  solo pulsó el botón pasa de una vez si hay asesores; si no, el asistente pregunta una vez qué necesita. Si hay asesores lo dice la nota «Asesores» del turno
  de entrada (`_ai_agent_agents_turn`: lo que ya consultó la escalación o, en SIAU, la pregunta del gate). «Hablar con agente» pulsado dentro del asistente = persona.
  Si el gate lo encolaría para el próximo día hábil (`aiAgentCaseQueued`, la misma función en los dos sitios), la nota lo dice y el asistente lo pasa.
- Nunca promete que el caso queda pendiente, en cola o que lo contactarán (también lo frena el guard, `promisesContact`: la forma negada pasa solo si nada más en el texto la revierte, promete otra cosa o, en «no te llamarán», da una referencia de tiempo; ante la duda bloquea), salvo en ese caso. Lo citado en las notas va sin «» propias (`quoted`).
- Última lectura de la orden (`order_reading`, `statemachine/order_reading.go`: categoría cerrada, cuántas seguidas y una huella corta, sin códigos ni nombres):
  la anotan la subida, VALIDATE_OCR y «No, corregir», y la borra una lectura que sirve. En los motivos de orden y en el paso de subirla el modelo la recibe
  como nota: sabe que la foto llegó y, con dos iguales, no pide otra (si es `ilegible`, sí: una más clara o el PDF). No cuentan los fallos del servicio
  (`ocr_error`, `ocr_timeout`) ni validar CUPS sin archivo (`_order_file_read`); se borra al empezar a agendar. Suma solo si el resultado Y lo leído (por la huella: código, nombre, cantidad y el parecido de otra hoja; en «No, corregir» también los pendientes;
  un renglón repetido no cuenta) son iguales a los de la lectura anterior; si cambia, vuelve a 1 y la nota dice que fue distinta de la anterior (`d`), nunca de lo guardado sin huella
  (sin contenido —ilegible, sin procedimientos— cuenta el resultado; lo guardado sin huella no coincide con una lectura con contenido). Fotos distintas sin fin: las para el tope de entradas del asistente (2 por paso, 6 por sesión). El archivo que trajo al asistente va marcado «(el bot ya lo leyó)»: no es una foto nueva.
- Cita para aplicarse un medicamento: el asistente lo lleva a la opción `medicamentos` (o al menú principal con `terminar`), sin pedir la orden. Si en la
  sesión ya pasó por ahí y no está en el listado, no tiene autorización o su entidad no tiene el servicio (`medication_result`), va a una persona con ese dato.
- Cupo mensual: al llegar al 80 % de `AI_AGENT_MONTHLY_LIMIT` y al agotarlo sale un ERROR (Telegram), una vez cada uno por mes aunque el bot se reinicie
  (el contador `ai_agent_monthly` da cada número a una sola reserva; el de agotado queda en la fila `FAA-MM`, por mes y tope, y también sale si ya estaba lleno). Con el cupo lleno `Offerable` es falso: no se ofrece el asistente.
- Menú de retorno del asistente (`returnMenuJSON`): solo lo que puede usar (sin `bot_reiniciar` ni `bot_cerrar`), con el campo del dato; una opción sin su dato
  obligatorio se le corrige en la misma vuelta; en un paso de lista, el nombre exacto se traduce a su número y lo que no está se corrige igual. Lo que el paciente contestó viaja a la persona aunque el pase salga sin resumen del modelo.
- `devolver_al_bot` acepta `mensaje` (opcional): una frase firmada que pasa el mismo guard. La envía el worker al APLICAR la devolución
  (`ai_agent_return_message`), antes de lo que envíe el bot: si se descarta (`stale_turn`) o el paso la rechaza, no sale; si el
  paso falla, el paciente recibe el error de siempre. La presentación sale con lo primero que le llega (`ai_agent_unpresented`).
- Al pasar a una persona el asistente no promete que alguien atiende ya (puede no haber asesores); en SIAU, si piden una persona, pasa de una vez.
- Prompt (2026-12-21): una sola pregunta por mensaje; al pedir asesor, si lo que quiere está en el menú principal y el paso no deja devolverlo (o el bot rechaza la devolución; el rechazo de «reiniciar», `aiReturnResetProblem`, se lo recuerda), el asistente usa `terminar`, que lo deja en el menú principal, en vez de pasarlo a una persona (no en `OUT_OF_HOURS_MENU`: ese menú no ofrece citas); en los motivos de orden, frase fija sin «agendar», que el guard frena («no logré identificar los procedimientos de tu orden» con `ocr_sin_codigo`/`ocr_lecturas_fallidas`; «lo que trae tu orden no lo puedo tramitar por aquí» con `cups_no_validos`) y ante una línea genérica sin examen ni especialidad («Consulta Externa») no pide otra foto: una pregunta y, si no se aclara, persona; a quien no sabe escribir un dato se le explica con palabras, sin correo ni dominio de ejemplo (el guard los frena).
- Costo (`internal/llm/anthropic`, HTTP sin SDK, `anthropic-version: 2026-10-21`): el sistema va como bloques con `cache_control` efímero en el último (cachea herramientas +
  sistema, que dependen solo de motivo y paso: no meter nada variable ahí); sin marca en los mensajes (la transcripción se rehace cada turno).
  Sin `thinking` ni `temperature`/`top_p`: el modelo piensa adaptativo y los bloques de pensamiento (con firma) vuelven sin cambios en el
  bucle de herramientas (`llm.Message.Raw`). `refusal` o `max_tokens` = persona, sin enviar ni ejecutar nada (en la orden, «sin código»).
  Topes 4096 (conversación) y 1024 (orden): el pensamiento cuenta dentro.
- Bitácora (migraciones 055 y 056, `ai_agent_conversations`, sin texto del paciente; `input_tokens` es solo la entrada sin caché, la caché va en
  `cache_write_tokens`/`cache_read_tokens`; el despliegue deja la BD en la 56): el cierre por inactividad la marca `abandoned`. Consulta:
  `GET /api/internal/ai-agent/summary?from&to` (como `/ivr/calls`: `to` exclusivo, máx. 92 días, más = 400) por motivo y desenlace (`open` = sin cerrar) y turnos.
- Apagarlo: `AI_AGENT_ENABLED=false` y `docker compose up -d bot` (o apagarlo para la entidad en Néctar, sin redespliegue).

## PRESENCIA DE ASESORES (2026-12-18, `internal/presence`)

- Captura cada minuto el estado de los asesores de Néctar (con el puente encendido, cliente principal, nunca el de la línea vieja) y de Bird (con
  `BIRD_API_KEY_VOICE` y `BIRD_WORKSPACE_ID`, aunque `BIRD_INBOUND_ENABLED` esté apagada) y guarda SOLO los cambios. Solo lee: no cambia el estado de nadie.
- Tablas de la migración 060: `agent_presence_changes` (un cambio por fila), `agent_presence_heartbeat` (última lectura buena por plataforma),
  `agent_presence_gaps` (tramos sin lectura), `bird_agents` (directorio de Bird con correo), `agent_links` y `agent_links_log` (vínculos entre
  cuentas, los escribe el dashboard) y `agent_shift_windows` (ventanas del turno por día y canal: chats = horario del bot; llamadas = horario de la voz entrante armada).
- Variables: `AGENT_PRESENCE_ENABLED` (por defecto true; sin fuentes no arranca) y `AGENT_PRESENCE_RETENTION_DAYS` (400; menor que 1 vuelve a 400 con un Warn).
  `TESTING_ALWAYS_OPEN` no escribe ventanas de turno.
- La lectura de Néctar no cuenta para `nectar_down` (aviso URGENTE): un fallo de la captura no dispara el aviso urgente.
- Huecos: si pasa más de 3 min desde el último latido (reinicio, caída, lectura fallida) se registra un tramo en `agent_presence_gaps`; ahí no hay dato, no «sin cambios».
- Retención: la purga diaria (desde las 03:00) borra cambios y huecos de más de 400 días. Es un dato laboral (`docs/OBSERVABILIDAD.md`).
- Néctar `can_receive`: el código ya lo lee; si viene false baja `available` a `away` (raw `/sin_senal`); si falta se trata como desconocido y manda `presence`.
- Bird: la `activity` manda (`available` = disponible, `in-call` = ocupado, cualquier otra = no recibe llamadas: `away`, u `offline` si el estado es offline/inactive); solo con la `activity` vacía decide el `status` (`active` = disponible).
- Contrato del lector: mientras la captura está caída o apagada la última fila de cada asesor sigue «abierta». El lector debe tratar como «sin dato» todo lo posterior a `agent_presence_heartbeat.last_ok_at` + 3 min (por plataforma), además de los tramos de `agent_presence_gaps`, y no alargar el último estado más allá de eso.
