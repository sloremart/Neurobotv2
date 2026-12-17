# Agendamiento de estudios del sueño, EEG y videotelemetría: patrón real en SIESA

**Fuente:** base `ZeusSalud_Neuro` (copia local), consultada el 14-dic-2026.
**Datos:** citas de mar-2026 a feb-2027 sin canceladas (estados `C` y `CC`); cupos de jun a dic-2026.
**Estado:** solo información. Nada de esto está implementado en el bot; se entrega para la rama que configura el proyecto.

Hoy el bot **no agenda** estos CUPS. 891704, 891703, 891402 y 891901 están en `sleepStudyCups`
(`internal/statemachine/handlers/medical_validation.go`) y escalan siempre a un asesor.

---

## 1. Profesionales y configuración en SIESA

| | Estudios del sueño | EEG y videotelemetría |
|---|---|---|
| Profesional | médico 25 (sueño) | médico 24 (EEG y video) |
| `cod_medi` (`sis_medi.codigo`) | **25** | **24** |
| Asunto (`sis_asunto`) | **13** POLISOMNOGRAFIAS | **14** ELECTROENCEFALOGRAMAS-VIDEOTELEMETRIAS |
| `sis_asuntoMedico` | solo asunto 13 | solo asunto 14 |
| Consultorio | **26** POLISOMNOGRAFIAS | **27** ELECTROENCEFALOGRAMAS-VIDEOTELEMETRIAS |
| `id_sede` | **2** | **2** |
| Tipo de cita | Procedimiento (`citas_procedimientos`) | Procedimiento (`citas_procedimientos`) |

---

## 2. CUPS

### 2.1 Estudios del sueño (el médico 25, asunto 13)

| CUPS | Nombre (`sis_proc.nombreve`) | Servicio | Citas | Estado |
|---|---|---|---|---|
| **891704** | ESTUDIO FISIOLÓGICO COMPLETO DEL SUEÑO [POLISOMNOGRAFÍA] | 14 | 1.668 | Activo |
| **891703** | POLISOMNOGRAMA EN TITULACIÓN DE DISPOSITIVO MÉDICO (CPAP) | 14 | 359 | Activo |
| **891704-1** | ESTUDIO FISIOLÓGICO COMPLETO DEL SUEÑO [POLISOMNOGRAFÍA] - PEDIÁTRICA | 14 | 8 | Activo |
| **891703-1** | POLISOMNOGRAMA EN TITULACIÓN DE DISPOSITIVO MÉDICO - PEDIÁTRICA | 14 | 1 | Activo |
| 891804 | MONITOREO DE PRESIÓN POSITIVA DURANTE EL SUEÑO | 16 | 1 (lo hizo el médico 24) | Activo. Sin patrón: dejar con asesor |
| 891701 | ESTUDIO POLISOMNOGRÁFICO SIN… (alterno 891704) | — | 0 | **Inactivo**, no habilitado en citas |
| 891702 | ESTUDIO POLISOMNOGRÁFICO COMPLETO (CON OXIMETRÍA) | — | 0 | **Inactivo**, no habilitado en citas |

### 2.2 EEG (el médico 24, asunto 14, franja diurna)

| CUPS | Nombre | Servicio | Citas | Estado |
|---|---|---|---|---|
| **891402** | ELECTROENCEFALOGRAMA COMPUTARIZADO | 15 | 706 | Activo |
| **891401** | ELECTROENCEFALOGRAMA CONVENCIONAL | 15 | 96 | Activo |
| **891402-1** | ELECTROENCEFALOGRAMA COMPUTARIZADO - PEDIÁTRICA | 15 | 5 | Activo |
| **891401-1** | ELECTROENCEFALOGRAMA CONVENCIONAL PEDIÁTRICA | 15 | 1 | Activo |

### 2.3 Videotelemetría (el médico 24, asunto 14, franja de madrugada)

El sufijo es la **duración en horas**. Cada duración es un código propio en `sis_proc` (`CodigoAlterno` = el mismo
código, `ProcedimientoBase` = 0).

| CUPS | Duración | Servicio | Citas | Estado |
|---|---|---|---|---|
| **891901-4** | 4 h | 16 | 18 | Activo |
| **891901-6** | 6 h | 16 | 143 | Activo |
| **891901-12** | 12 h | 16 | 416 | Activo |
| **891901-24** | 24 h | 16 | 29 | Activo |
| **891901-48** | 48 h | 16 | 2 | Activo |
| **891901-72** | 72 h | 16 | 2 | Activo |
| 891901 | Sin duración en el código | 16 | 31 | Activo. Forma vieja: las horas iban en `Cantidad` |
| 891901-1 | Pediátrica, sin duración | 16 | 1 | Activo. El `-1` aquí NO es una hora |

`891901` y `891901-1` no dicen la duración, así que no se puede saber cuántas horas ocupan: dejarlos con asesor
o pedir la duración.

### 2.4 Precio
En los manuales revisados (8, 10, 11, 15 y 34), todas las duraciones de 891901 tienen **el mismo precio que el
base**. Es un precio unitario, igual que la neuroconducción (`891509-8`). Hay que confirmar con facturación si la
factura se expande por horas.

---

## 3. Agendas (horarios, días y espacios)

### 3.1 Polisomnografía y titulación (el médico 25, consultorio 26)

| Regla | Valor |
|---|---|
| Días | **Lunes a domingo** (mismo volumen todos los días) |
| Festivos | **Sí atiende** (todos los festivos de jun-dic 2026 tuvieron citas) |
| Franja | **6:20 pm a 7:15 pm** (hora de llegada; el paciente se queda la noche) |
| Intervalo del cupo | **5 min** |
| Cupos por noche | **8** (creados en la agenda) |
| Pacientes por noche (real) | 8 lo más común; 9 con frecuencia; 10 a 12 solo con adicionales |
| Cupos que ocupa cada cita | **1** |
| Ocupación | 92 a 97 % |
| Anticipación media | ~45 días (máximo 179) |
| Fin de semana | Mismo horario que entre semana |

Polisomnografía y titulación **comparten** la misma agenda, franja y cupos.

### 3.2 EEG (el médico 24, consultorio 27, franja diurna)

| Regla | Valor |
|---|---|
| Días | **Lunes a viernes**; nunca sábado ni domingo |
| Festivos | **No atiende** (hay cupos creados, pero nunca se ocupan) |
| Franja | **8:00 a 12:00 y 2:00 a 5:00 pm** (cupos a las 8, 9, 10, 11, 2, 3 y 4) |
| Intervalo del cupo | **60 min** (`programacion_medico.intervalo = 60`) |
| Cupos por día | **7** |
| Cupos que ocupa cada cita | **1** |
| EEG por día (real) | ~6 |
| Anticipación media | 4 a 5 días (máximo 28) |

### 3.3 Videotelemetría (el médico 24, consultorio 27, franja de madrugada)

| Regla | Valor |
|---|---|
| Días | **Lunes a viernes**; nunca sábado ni domingo |
| Festivos | **No atiende** |
| Franja | **5:30 a 6:00 am** (inicio del estudio) |
| Intervalo del cupo | **5 min** |
| Cupos por día | **5 a 6** |
| Cupos que ocupa cada cita | **1**, sin importar la duración |
| Hora de inicio según duración | Todas las duraciones (4 a 72 h) empiezan en esta franja (>90 %) |
| Anticipación media | 6 a 7 días (máximo 48) |

**El EEG va solo a los cupos de 60 min y el video solo a los de madrugada.** Las dos franjas están en agendas del
mismo médico, asunto y consultorio; lo único que las distingue es el intervalo (60 frente a 5 min) y la hora.

---

## 4. Reglas de capacidad (deducidas del historial, no configuradas en SIESA)

SIESA **no** guarda duración (`sis_proc.DuracionProcedimiento = 0`) ni cama, equipo o sala (`citas.id_cama`,
`IdEquipo`, `IdSala` e `Id_Consultorio` vienen vacíos en las 3.500 citas). Estas reglas salen de cómo agenda el
personal:

| # | Regla | Evidencia |
|---|---|---|
| R1 | **Video EEG: máximo 7 pacientes conectados al mismo tiempo** | Barrido hora por hora abr-dic: 7 a la vez en 39 horas; nunca 8 |
| R2 | **Un video de 24, 48 o 72 h resta un equipo en los días siguientes** mientras dure | Sin arrastre: 4,9 inicios por día, máximo 8; con un video de días previos: 4,7, máximo 6; el total nunca pasó de 7 |
| R3 | **Video de 48 y 72 h solo lunes, martes o jueves** (terminan dentro de la semana) | 48 h: lunes y jueves; 72 h: lunes y martes |
| R4 | Video de 24 h: lunes a viernes; el del viernes termina el sábado | 7 / 6 / 4 / 6 / 6 citas de lunes a viernes |
| R5 | **Polisomnografía: 8 por noche** (9 como tope habitual) | 74 noches con 8 y 60 con 9; más de 9 solo con adicionales |
| R6 | **Titulación CPAP (891703): máximo 3 por noche** | Nunca más de 3 en 192 noches; promedio 1,4 |
| R7 | EEG diurno independiente del video | ~6 EEG por día con 0 o 7 videos en curso |
| R8 | Pediátricos: misma franja y reglas que el adulto | Sin sedación (asunto 17) el mismo día en ninguno de los 16 casos |

**Hay que confirmar con el área** antes de tomarlas como regla fija: los 7 equipos de video, las 8 o 9 camas, los
3 equipos de titulación, y si los videos de 48 y 72 h están permitidos otros días.

---

## 5. Cómo se graban las citas en SIESA

| Campo | Polisomnografía / titulación | EEG | Videotelemetría |
|---|---|---|---|
| `citas.cod_medi` | 25 | 24 | 24 |
| `citas.asunto` | 13 | 14 | 14 |
| `citas.id_sede` | 2 | 2 | 2 |
| `citas.tipo_servicio` | 14 | 15 | 16 |
| `citas.primera_vez_control` | **1** (94 %) | **1** (93 %) | **1** (92 %) |
| `citas.lugarAtencion` | 0 | 0 | 0 |
| `citas_procedimientos.id_procedimiento` | el CUPS | el CUPS | el CUPS **con** sufijo de horas |
| `citas_procedimientos.Servicio` | 14 | 15 | 16 |
| `citas_procedimientos.tipo` | `'256'` | `'256'` | `'256'` |
| `citas_procedimientos.Cantidad` | **1** | **1** | **1** (las horas van en el código, no aquí) |
| Cupos a marcar en `programacion_medico_detalle` | **1** | **1** | **1** |

---

## 6. Puntos de atención para la implementación

1. **`primera_vez_control`:** CLAUDE.md dice «siempre 2» para procedimientos, pero en estas citas SIESA graba
   **1** en más del 90 % de los casos.
2. **Servicios:** CLAUDE.md dice servicio 16 para el asunto 13 y 15 para el 14. Los reales son **14 para
   polisomnografía, 15 para EEG y 16 para videotelemetría**.
3. **`CupQuantity`** (`internal/utils/cups_code.go`) toma el sufijo como cantidad: `891901-12` daría 12. Para
   videotelemetría el sufijo son horas; la cita lleva `Cantidad = 1` y ocupa 1 cupo. Si se usa para calcular cupos
   a bloquear, intentaría ocupar 12 cupos de 5 min.
4. **El flujo de procedimientos** bloquea `cantidad × intervalo` cupos. Aquí siempre es 1 cupo.
5. **Cruce de agenda y consultorio:** `programacion_medico_relacion` se une por `pm.id_programacion`, **no** por
   `pm.id` (con `pm.id` salen consultorios equivocados). La consulta de ejemplo de CLAUDE.md usa `pm.id`; el
   código del bot ya usa el cruce correcto.
6. **`programacion_medico.id_medico` es NULL** en estas agendas: el médico sale de `programacion_medico_detalle.Medico`.
7. **El asunto de la agenda** está en `programacion_medico_relacion_asunto.IdAsunto`
   (`programacion_medico_relacion.id_asunto` es NULL).
8. **Catálogo del bot:** ninguno de estos CUPS está en `cups_procedimientos` ni en `cups_medico`. Faltan para
   asignar 25 a los del sueño y 24 a EEG y video.
9. **Topes MRC ya existentes** (`internal/services/appointment_service.go`, contratos 5 y 6): polisomnografía 57
   por mes (891704, 891703 y pediátricos); EEG 172 por mes (891402, 891901, 891401 y pediátricos). Los videos con
   sufijo de horas (`891901-6`, `-12`…) **no** están en la lista del grupo EEG.
10. **Contrato 10 «POLICIA ESTUDIOS DEL SUEÑO 084-7-20»:** contrato exclusivo, con 109 citas de el médico 25 y 66 de el médico 24.
11. **Inconsistencias históricas** (no copiar): 5 videos con sufijo y además `Cantidad` = horas; 23 `891901` sin
    sufijo con `Cantidad` 2 a 12; 3 `891704` con `Cantidad` 2.

---

## 7. Consultas para validar contra producción

```sql
-- Agendas vigentes de los dos profesionales: franja, intervalo, días, consultorio y asunto
SELECT d.Medico, pm.id, pm.fechainicio, pm.fechafin,
       pm.horainicio + pm.meridianoi AS hi, pm.horafinal + pm.meridianof AS hf, pm.intervalo,
       pm.lun, pm.mar, pm.mie, pm.jue, pm.vie, pm.sab, pm.dom,
       r.id_consultorio, ra.IdAsunto
FROM (SELECT DISTINCT Medico, IdProgramacionMedico FROM programacion_medico_detalle
      WHERE Medico IN (24, 25) AND Fecha >= CAST(GETDATE() AS DATE)) d
JOIN programacion_medico pm ON pm.id = d.IdProgramacionMedico AND pm.activo = 1
JOIN programacion_medico_relacion r ON r.id_programacion = pm.id_programacion
LEFT JOIN programacion_medico_relacion_asunto ra ON ra.IdProgramacionMedicoRelacion = r.Id
ORDER BY d.Medico, pm.fechainicio;

-- Cupos libres por día y franja (60 min = EEG, 5 min madrugada = video, 5 min noche = sueño)
SELECT pmd.Medico, CAST(pmd.Fecha AS DATE) AS dia, pm.intervalo,
       COUNT(*) AS cupos, SUM(IIF(pmd.IdCita IS NULL AND pmd.Bloqueado = 0, 1, 0)) AS libres
FROM programacion_medico_detalle pmd
JOIN programacion_medico pm ON pm.id = pmd.IdProgramacionMedico AND pm.activo = 1
WHERE pmd.Medico IN (24, 25) AND pmd.Fecha >= CAST(GETDATE() AS DATE)
GROUP BY pmd.Medico, CAST(pmd.Fecha AS DATE), pm.intervalo
ORDER BY 1, 2, 3;

-- Videos en curso en un momento dado (para la regla de 7 equipos)
DECLARE @t DATETIME = '2026-12-15 10:00';
SELECT COUNT(*) AS videos_conectados
FROM citas c JOIN citas_procedimientos cp ON cp.id_cita = c.id
WHERE c.cod_medi = 24 AND c.estado IN ('A', 'P') AND cp.id_procedimiento LIKE '891901-%'
  AND cp.id_procedimiento <> '891901-1'  -- el -1 es pediátrico, no 1 hora
  AND DATEADD(MINUTE, DATEDIFF(MINUTE, 0, CAST(c.hora + ' ' + c.meridiano AS TIME)), CAST(c.fecha AS DATETIME)) <= @t
  AND DATEADD(HOUR, TRY_CAST(SUBSTRING(cp.id_procedimiento, 8, 3) AS INT),
      DATEADD(MINUTE, DATEDIFF(MINUTE, 0, CAST(c.hora + ' ' + c.meridiano AS TIME)), CAST(c.fecha AS DATETIME))) > @t;
```
