# Estudios del sueño, EEG y videotelemetría: verificación en producción y plan para el bot

**Fecha:** 14-dic-2026
**Parte de:** `ESPEC-AGENDAMIENTO-SUENO-EEG.md` (análisis sobre la copia local de SIESA).
**Fuentes en producción** (solo lectura, por la API interna del bot, sin datos de pacientes):
- `siesa/doctor-agendas-on-date`: cada día del 15-nov-2026 al 28-feb-2027, médicos 24 y 25.
- `siesa/agendas`.
- `siesa/medicos`.
- `siesa/mrc-consumption` (dic-2026).
- `flow-events` del bot, del 1-sep al 14-dic. Solo hay datos desde noviembre.

La base SIESA de producción no se alcanza desde este equipo. Por eso todo lo que depende del CUPS
de cada cita queda sin confirmar en producción (ver §2).

---

## 1. Lo que confirma producción

| Punto del documento | Producción | Veredicto |
|---|---|---|
| Profesionales: el médico 25 = 25, el médico 24 = 24 | `sis_medi`: 24 médico 24 (EEG y video), 25 médico 25 (sueño) | ✅ Confirmado |
| Consultorios | Las agendas de 25 están todas en POLISOMNOGRAFIAS (167 días-agenda). Las de 24, todas en ELECTROENCEFALOGRAMAS-VIDEOTELEMETRIAS (97) | ✅ Confirmado |
| EEG: lunes a viernes, 8–11 y 14–16, cada 60 min, 7 cupos | 29 días: bloque 08:00–11:00 (4 cupos) + 14:00–16:00 (3 cupos), 60 min, solo L-V | ✅ Confirmado |
| Video: 5:30 a 6:00, cada 5 min, 5 a 6 cupos | 05:30–05:55 (6 cupos) en 26 días; 05:30–05:50 (5) en 4. Solo L-V | ✅ Confirmado |
| Sueño: todos los días, también festivos, 8 cupos de 5 min | 7 días a la semana. Hubo agenda los festivos 16-nov, 8-dic y 11-ene. 8 cupos en 77 de 99 noches (9 en 8, menos en el resto) | ✅ Confirmado |
| Sueño: ocupación de 92 a 97 % | Nov 98 %, dic 93 %, **ene 100 %, feb 100 %** (1 cupo libre en enero y febrero) | ✅ Reforzado: está llena hasta el 28-feb |
| EEG/video: festivos sin atención | El 8-dic no se creó agenda para 24 (el documento decía «cupos creados pero sin ocupar») | ✅ Mismo resultado: ese día no se agenda |

---

## 2. Lo que corrige o añade producción

1. **el médico 24 tiene un cupo suelto a las 17:00** en 9 días hábiles (18-nov a 22-dic) en el mismo consultorio. Casi
   siempre está ocupado (1 libre en 9). El documento no lo menciona.
   - Puede ser un video que empieza en la tarde (24 h o más) o un uso especial.
   - **El bot no debe ofrecerlo hasta saber qué es.**
2. **el médico 25 abre la noche en varias agendas a la vez:**
   - 1 a 5 agendas por noche: lo más común son 2, por ejemplo 6+2 cupos.
   - Las horas varían entre 18:15 y 19:10.
   - Hubo una noche rara: el 7-dic, a las 21:00 y con cupos de 2 min.
   - El bot debe sumar todas las agendas de la noche y no fijar la franja «18:20–18:55».
3. **el médico 24 abre agenda con poca anticipación:**
   - EEG: agenda creada hasta el 30-dic.
   - Video: días sueltos hasta el 20-ene.
   - el médico 25, en cambio, tiene agenda hasta el 28-feb.
   - Para EEG y video el bot muchas veces dirá «no hay agenda» más allá de 2–3 semanas. Eso lleva a lista de espera, no a un error.
4. **Ocupación de EEG y video, mucho más baja que la del sueño:**
   - EEG: 64 % en noviembre, 52 % en diciembre.
   - Video: 65 % y 53 %.
   - Aquí el bot sí puede agendar al momento.
5. **Demanda que hoy va a los asesores:**
   - El bot escaló **765 conversaciones** por `sleep_study` entre el 1-nov y el 14-dic, unas 520 al mes. Por CUPS:

     | CUPS | Nov | 1-14 dic |
     |---|---|---|
     | 891704 | 330 | 142 |
     | 891901 | 64 | 41 |
     | 891402 | 62 | 30 |
     | 891703 | 61 | 35 |

   - Cuenta sesiones, no pacientes: el mismo paciente puede volver varias veces.
6. **La regla de escalación solo atrapa 4 códigos exactos** (`isSleepStudy`).
   - `891901-12`, `891704-1`, `891401` o `891402-1` no caen ahí: acaban en «CUPS fuera del catálogo» y escalan por otro motivo.
   - La demanda real es mayor que la del punto 5.
7. **Tope MRC del sueño ya superado en diciembre:**
   - Polisomnografía: 67 de 57.
   - EEG: 123 de 172.
   - Con el bot agendando, los pacientes MRC de polisomnografía quedarían bloqueados por el tope (regla que ya existe). Es lo esperado, pero hay que decirlo bien al paciente.
8. **Dato sin explicar:** el informe MRC marca 6 citas del grupo EEG creadas en diciembre con el usuario del bot.
   - En los eventos del bot no aparece ninguna cita así.
   - Puede ser un asesor que usa el usuario del bot en SIESA, o una reprogramación.
   - Hay que mirarlo en SIESA: código de las citas con `cod_user_asigna_cita` del bot, asunto 14, diciembre.
9. **`primera_vez_control`, en conflicto:**
   - El documento dice que SIESA graba **1** en más del 90 % de estas citas.
   - El bot hoy graba 2 en todo procedimiento: en su código, 1 = control y 2 = primera vez o procedimiento (con una duda anotada sobre el significado).
   - Para estos asuntos hay que **copiar lo que hace SIESA (1)**, o confirmar con SIESA qué significa.

**Sin confirmar en producción, por falta de acceso a la base:**
- los conteos por CUPS;
- los servicios 14/15/16;
- `Cantidad` = 1;
- las reglas de capacidad R1–R6;
- los precios por duración.

Para confirmarlos sin abrir la base se propone la lectura nueva del paso 0.

---

## 3. Decisiones que necesita el área (antes de programar)

1. Equipos de video simultáneos (R1 = 7).
2. Camas por noche (R5 = 8; ¿se aceptan 9?).
3. Titulaciones por noche (R6 = 3).
4. ¿Los videos de 48 y 72 h solo se pueden lunes, martes y jueves (R3)? ¿El de 24 h, también el viernes?
5. Qué es el cupo de las 17:00 de el médico 24.
6. **891901 y 891901-1 sin duración:** ¿el bot pregunta la duración o los deja con un asesor? Recomendación: asesor.
7. Textos de preparación para el paciente (sueño, EEG, video): qué traer, ayuno, cabello, medicamentos, a qué hora
   llegar y cuánto se queda.
8. Facturación: ¿el video se factura por horas (como la neuroconducción) o a precio único?
9. **Contrato 10** «POLICIA ESTUDIOS DEL SUEÑO»: ¿el bot lo reconoce por la entidad del paciente?
10. `primera_vez_control` = 1 para estos asuntos: confirmar con SIESA.

---

## 4. Plan de integración

Orden recomendado: **EEG primero, luego video, luego sueño.**
- EEG: tiene la regla más simple, ocupación baja y espera corta.
- Video: añade la duración y los equipos.
- Sueño: está lleno hasta febrero, así que lo que más aporta es la lista de espera.

Cada grupo se enciende con una bandera propia, así se puede apagar sin desplegar.

### Paso 0. Lectura de control en producción (sin datos de pacientes)
- Endpoint nuevo: `GET /api/internal/siesa/estudios-sueno?from&to`.
- Lee solo de SIESA y devuelve conteos por médico 24/25 × CUPS × día de la semana × hora × `tipo_servicio` ×
  `primera_vez_control` × `Cantidad`, más los videos en curso por hora.
- Sirve para confirmar en producción el §2 del documento y las reglas R1–R6, y luego para vigilar al bot.
- Responde a la pregunta de si el bot expone citas por CUPS: hoy no, salvo la conciliación, que solo cubre lo que agenda el bot.

### Paso 1. Catálogo del bot
- Migración de datos en `cups_procedimientos` y `cups_medico`:
  - 891704, 891703 y sus `-1` → médico 25, asunto 13, servicio 14;
  - 891402, 891401 y sus `-1` → médico 24, asunto 14, servicio 15;
  - 891901-4/-6/-12/-24/-48/-72 → médico 24, asunto 14, servicio 16.
- 891901, 891901-1 y 891804 siguen con asesor.
- Grupo MRC de EEG: añadir los códigos con duración (`891901-4` … `-72`).

### Paso 2. Interruptor por grupo
- Cambiar `sleepStudyCups` por una regla por grupo, con las banderas `SLEEP_EEG_BOOKING` = `off|eeg|eeg,video|eeg,video,psg`.
- Apagada (por defecto), el bot se comporta como hoy.
- Además, la regla de escalación debe reconocer también los códigos con sufijo (punto 6 del §2), para que la escalación sea coherente.

### Paso 3. Franja por tipo de estudio (búsqueda de cupos)
- Regla por CUPS sobre el cupo que devuelve SIESA:
  - EEG: solo cupos de 60 min entre 08:00 y 17:00;
  - video: solo cupos que empiezan antes de las 07:00;
  - sueño: cupos de la noche de el médico 25 (cualquier agenda de esa noche).
- Nunca el cupo de 17:00 de el médico 24.
- `AvailableSlot.Duration` y la hora ya traen el dato: se filtra en `SlotService`, sin consultas nuevas.
- Festivos: EEG y video no se ofrecen en festivo aunque haya cupo; el sueño sí.

### Paso 4. Duración en el código, no en la cantidad
- Para `891901-N` el sufijo son **horas**: `CupQuantity` no debe tomarlo como cantidad.
- La cita lleva 1 cupo y `Cantidad = 1`.
- El `-1` de los pediátricos tampoco es cantidad.
- Golden tests:
  - cada código de la tabla del documento → cupos a ocupar y `Cantidad`;
  - comprobar que `891509-8` sigue igual. **No tocar** `applyFisiatriaRules`.

### Paso 5. Capacidad (reglas R1–R6), según lo que confirme el área
- Lectura SIESA nueva, una consulta por búsqueda: citas activas de los médicos 24/25 con su CUPS en la ventana buscada, más 3 días antes para los videos largos.
- Con eso:
  - video: un día se descarta si con el nuevo habría más de 7 equipos a la vez, contando los de 24–72 h que siguen conectados;
  - 48 y 72 h solo en los días permitidos;
  - titulación: máximo 3 por noche;
  - sueño: tope por noche.
- Se vuelve a comprobar dentro de la transacción de la cita, antes de insertar, para que dos pacientes a la vez no pasen el tope.
- Pruebas con historiales armados a mano: 7 conectados → no ofrece; un video de 72 h del lunes → resta el martes y el miércoles.

### Paso 6. Grabar la cita como lo hace SIESA
Flujo B de procedimiento:
- `tipo_servicio` y `citas_procedimientos.Servicio` 14/15/16;
- 1 cupo;
- `Cantidad = 1`;
- `primera_vez_control` según la decisión 10;
- `id_sede = 2`.

Prueba de integración con la SIESA local (build tag): la fila queda igual a la de una cita del personal.

### Paso 7. Mensajes al paciente
- **Confirmación de la cita:**
  - Sueño: «llegar entre 6:20 y 7:15 p. m., pasará la noche».
  - Video: «llegar a las 5:30 a. m.» y su duración.
  - EEG: la hora.
  - Más la preparación que dé el área.
- **Recordatorios:**
  - El del día antes sirve tal cual.
  - El del mismo día no sirve para un video de las 5:30 a. m.: para el video, solo el del día antes.
  - El IVR de las 13:00 funciona igual.
- Nombres de paso y textos nuevos en el panel de indicadores.

### Paso 8. Lista de espera
- **Sueño:** sin cupos hasta febrero, «Ninguno me sirve» y «sin horarios» llevan a lista de espera, que ya avisa por cupo liberado del asunto 13.
- El aviso de lista de espera también debe respetar las reglas del paso 5, para no ofrecer un cupo que luego no se puede tomar.

### Paso 9. Pruebas de punta a punta y salida
1. **Pruebas en local**, con el arnés y una SIESA local: orden con cada CUPS → cupos correctos → cita grabada → cancelación → aviso a la lista de espera.
2. **Puesta en producción**, de a un grupo:
   - EEG una semana, revisando cada cita del bot contra las del personal con la lectura del paso 0;
   - luego video;
   - luego sueño.
3. **Vuelta atrás:** apagar la bandera; no hace falta desplegar.

### Riesgos
| Riesgo | Mitigación |
|---|---|
| Sobrecupo de equipos o camas | Pasos 3 y 5 + segunda comprobación en la transacción |
| Video largo grabado con N cupos | Paso 4 con golden tests |
| Ofrecer el cupo de 17:00 o uno en festivo | Paso 3 |
| Datos de SIESA que cambian (nuevas agendas, otra franja) | La lectura del paso 0 vigila; la franja es configurable |
| Pacientes MRC bloqueados por el tope | Ya existe la regla; revisar el texto del mensaje |

---

## 5. Respuestas del área (16-dic-2026)

Las 10 decisiones del §3 se ampliaron a 18 preguntas y el área las respondió. Lo que corrige al historial (§4 del
análisis) manda sobre lo deducido.

| # | Pregunta | Respuesta del área | Efecto en el plan |
|---|---|---|---|
| 1 | Equipos de video simultáneos | Máximo **6 videos y 1 EEG** | R1 pasa de 7 a 6 videos |
| 2 | Camas de sueño por noche | **8**, nunca un 9.º | R5 = 8 fijo |
| 3 | Titulaciones CPAP (891703) por noche | **2** | R6 pasa de 3 a 2 |
| 4 | Videos largos | 48 y 72 h solo lunes, martes o jueves; **un video largo quita una cama de sueño** (esos días 7 polisomnografías, no 8). El de 24 h puede ir el viernes y termina el sábado a las 6:00. Un video de varios días ocupa el equipo todos esos días | Nueva regla cruzada video ↔ sueño en el paso 5 |
| 5 | Cupo de las 5:00 p. m. del médico 24 | El bot **no lo toca** | Paso 3: excluirlo siempre |
| 6 | 891901 sin duración | **Siempre a un asesor** | Como proponía el plan |
| 7 | Preparación de cada estudio | *Sin respuesta* | Pendiente para el paso 7 |
| 8 | Facturación del video | «CANTIDAD 12. CÓDIGO ALTERNO UN ESPACIO» | **Contradice el análisis** (Cantidad 1, horas en el código): aclarar antes del paso 4 |
| 9 | Contrato 10 «POLICÍA ESTUDIOS DEL SUEÑO» | Según la **entidad del paciente** | Sin regla especial |
| 10 | `primera_vez_control` | «Ya no se maneja en estudio» | Copiar lo que graba SIESA (1); confirmar en el paso 0 |
| 11 | Festivos | EEG y video: **no**. Sueño: **no se agenda** | Paso 3: ningún grupo ofrece festivos (corrige el «sueño sí» del plan) |
| 12 | Apertura de agenda de EEG y video (2-3 semanas) | *Sin respuesta* | Sin regla: más allá, lista de espera |
| 13 | Pediátricos (`-1`) | Se agenda con el **CUPS de adulto**. Edad, sedación y franja: *sin respuesta* | Paso 1: el `-1` se convierte al código base |
| 14 | Requisitos previos | Ninguno; la historia clínica es **opcional** (decirle al paciente que la envíe) | Texto en el paso 7 |
| 15 | Agendas de la noche | Ninguna es exclusiva; la del 7-dic fue un caso puntual | Sumar todas las agendas de la noche |
| 16 | Varios estudios en la misma orden | **No se combinan: asesor**. Nunca sueño + videotelemetría | Nueva regla de escalación |
| 17 | 891401 y 891804 | 891401 se agenda como los demás; **891804 no se hace** | 891401 entra con EEG; 891804 = «no lo realizamos» |
| 18 | Plazo para cancelar o cambiar | Ninguno; se reprograma | Sin regla especial |

### Segunda tanda (16-dic-2026)

- 891401 (EEG convencional) **sí se hace**.
- 12: la agenda se abre según la disponibilidad del médico.
- 13: los códigos pediátricos no se usan; se agenda con el código de adulto y no se pregunta la edad.
- 8 (aclarada): las horas van en el código alterno (`-12`, `-8`… según la orden) y el video ocupa **un solo cupo**,
  diga 12, 24 o 72 h. Confirma el §5 del análisis (Cantidad 1). Pendiente: `891901-8` no existe hoy en `sis_proc`.
- 7: la preparación la pidió el área en un documento.
- Duración de video que no existe en SIESA (p. ej. `891901-8`): no llega en la práctica, y si llega el bot **no la
  agenda** (va al asesor, como el `891901` sin duración). Solo se agendan las duraciones creadas en `sis_proc`
  (4, 6, 12, 24, 48 y 72 h).
