# Agendamiento de polisomnografía y CPAP por el bot (fase 3): diseño

**Fecha:** 2026-12-22 · **Estado:** por aprobar; refutado contra el código el 22-dic (2 críticos y 9 importantes, incorporados). **Base:** `docs/sueno-eeg/`, la fase 1 (EEG, en producción) y la fase 2 (video,
`2026-12-22-agendamiento-video-design.md`), cuya capacidad, candado, grabación y lista de espera se reutilizan. Se construye **sobre la rama
de la fase 2**.

## Por qué

- Es el estudio especial que más pesa: 764 citas del 23-sep al 22-dic (619 polisomnografías, 142 CPAP y 3 pediátricas) y la mayor parte de
  las escalaciones `estudio_sueno`.
- Producción hoy: agenda abierta hasta el 9 de marzo; de 72 noches, 46 tienen 8 citas, 17 tienen 7 y 5 tienen menos. Hay camas sueltas que
  el paciente no ve, y cuando no las hay el valor está en quedar en lista de espera sin pasar por un asesor.

## Objetivos

1. Con la casilla marcada en `891704` o `891703`, el bot agenda ese estudio en la agenda de la noche: un cupo por cita, código base,
   `Cantidad = 1`.
2. Nunca más de 8 pacientes por noche, ni más de 2 CPAP, y una cama menos por cada video conectado esa noche.
3. Sin cama, lista de espera; al liberarse una, aviso.
4. Con las casillas apagadas, todo sigue como hoy. EEG y video no cambian.

## No objetivos

- `891804` (no se presta, ya resuelto en la fase 1). Dos estudios especiales en una orden → asesor (igual que hoy).
- Avisar al siguiente en cuanto vence una oferta de lista de espera (6 h): lo recoge la tarea del día siguiente, como hoy.
- Tarea diaria de espera en fin de semana: el cupo que se libera por el bot avisa los 7 días; lo demás lo recoge la del lunes.
- Los cupos «adicionales» que abre el personal (9.ª cama): el bot nunca pasa de 8.
- El valor del tope MRC (57 al mes, compartido por los dos estudios).

## Decisiones del área ya dadas (16-dic)

8 camas, nunca un 9.º · 2 CPAP por noche · un video de varios días quita una cama · ninguna agenda de la noche es exclusiva · nada en
festivo · pediátrico = código de adulto, sin preguntar edad · sin requisitos previos · contrato según la entidad del paciente · llegada 30
minutos antes y preparación del catálogo (22-dic, como los demás).

## Diseño

### A. Código, nombre y casilla
- `891704`, `891703` y sus variantes (`-1`, `PED`) se tratan y graban con el código base, como el EEG. Agendable = fila base activa con
  `agenda_bot`, sin sedación. Cada código tiene su casilla. Cantidad mayor que 1 → asesor.
- **Los dos códigos difieren en un dígito y son estudios distintos.** Si el nombre leído dice TITULACION, CPAP, BPAP o PRESION POSITIVA y el
  código es `891704`, o el código es `891703` y el nombre no dice ninguna → asesor (`cups_posible_mala_lectura`). Sin nombre (lo escribió
  un asesor), o si el nombre ya es el del catálogo (revalidación), no se mira. Para `891704` se miran también las observaciones; BIPAP cuenta.
- Las reglas nuevas (nombre y cantidad) rigen **solo con la casilla marcada**: apagada, la orden sigue como hoy y solo el sueño va al asesor.
- Contrato que no cubre el estudio → **asesor**, no la oferta de particular: la Policía tiene un contrato propio de sueño (el 10) y el del
  paciente puede no traerlo.

### B. Cupos
- Franja `[18, 22)`. Suma todas las agendas del médico. Festivos por la fecha de la noche. Nunca el mismo día, tampoco al grabar (lista vista a las
  23:50 y confirmada a las 00:10). Un cupo siempre.
- **Una opción por noche**: los cupos van cada 5 minutos y la lista mostraría cinco veces la misma. «Ver más» y «Ninguno me sirve» excluyen la
  noche entera, no la hora. (El video tiene el mismo problema; queda para después, porque es comodidad.)
- Solo cuentan los cupos del médico 25, el de las camas: si el catálogo trae otro médico, no hay cupos.

### C. Capacidad de la noche
- Una cama = una cita no cancelada del médico 25 esa noche, traiga el código que traiga. Lectura propia (la de video es del médico 24), con una
  marca de CPAP que se conserva si la cita trae varias filas.
- **Camas libres** = 8 − citas de sueño − videos conectados esa noche: los que empezaron ese día o antes y siguen en curso después de las 18:00, por su
  hora real de inicio y su duración (de la lectura de video, desde tres días antes). Así cuentan los de 24 h o más y el de 12 h de las 17:00, y
  no el de 12 h de las 5:30. **CPAP** = el menor entre camas libres y 2 − CPAP de esa noche.
- La usan la búsqueda, la comprobación al grabar y la lista de espera. Sin caché. Sin fuente o con error, cero cupos. Al reprogramar se descuenta
  la cita que se mueve.

### D. Al grabar
- El candado y la segunda comprobación de la fase 2. `primera_vez_control = 1` para el asunto 13 (SIESA: 702 de 764).

### E. Lista de espera
- El aviso por cupo liberado mide la capacidad con el primer código **agendable**: con una sola casilla marcada, el representante de hoy podría ser el
  apagado y no avisar nunca.
- La tarea diaria corre los dos códigos en **una** fila por orden de llegada, con dos contadores: camas y CPAP. Hoy corre código por código y
  con una cama avisaría a dos personas.
- **La espera de sueño dura 90 días**, no 30: la agenda está casi llena dos meses. El texto dice los días que son.
- Una cita del personal con `-1` o `PED` cuenta como cita ya existente.

### F. Tope MRC
- Sin cambios: el grupo `polisomnografia` (57 al mes) ya cuenta estos códigos. Con el mes lleno se ofrecen los siguientes o la lista de espera.

## Encendido y vuelta atrás

1. Antes de desplegar: las casillas de `891704` y `891703` **desmarcadas**. Hoy no hacen nada.
2. El cliente llena médico 25, asunto 13 y preparación en las filas base. Sin médico no hay cupos y el paciente cae en lista de espera, no
   en un asesor: llenarlo **antes** de marcar.
3. Comprobar por contrato el servicio 14 y el precio de los dos códigos.
4. Marcar primero `891703` (menos volumen), validar una cita real en SIESA y cancelarla; después `891704`.
5. Desmarcar devuelve las órdenes nuevas al asesor; las esperas quedan en pausa.

## Riesgos

| Riesgo | Mitigación |
|---|---|
| Un asesor y el bot toman la última cama a la vez | Segunda comprobación al grabar; queda el mismo segundo de margen que en video |
| El personal ya puso 9 en una noche | El bot la ve llena; no la toca |
| La agenda tiene más cupos que camas útiles esa noche | Manda la cuenta de camas, no los cupos |
| Quien agenda después de las 7:00 para la noche siguiente no recibe recordatorio | Ya pasa con todos los estudios; se acepta |
| Muchos avisos por una sola cama | La capacidad del aviso es el número de camas, no de cupos |

## Respuestas del área (22-dic)

1. Un video de 24 h **sí** quita una cama.
2. El cupo de las 5:00 p. m. del médico 24 es para videos de 12 h: el paciente está conectado **toda la noche**, así que también quita una cama. El
   bot sigue sin ofrecer ese cupo.
