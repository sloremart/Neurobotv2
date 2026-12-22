# Agendamiento de polisomnografía y CPAP por el bot (fase 3): diseño

**Fecha:** 2026-12-22 · **Estado:** por refutar. **Base:** `docs/sueno-eeg/`, la fase 1 (EEG, en producción) y la fase 2 (video,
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
2. Nunca más de 8 pacientes por noche, ni más de 2 CPAP, y una cama menos por cada video largo conectado esa noche.
3. Sin cama, lista de espera; al liberarse una, aviso.
4. Con las casillas apagadas, todo sigue como hoy. EEG y video no cambian.

## No objetivos

- `891804` (no se presta, ya resuelto en la fase 1). Dos estudios especiales en una orden → asesor (igual que hoy).
- Los cupos «adicionales» que abre el personal (9.ª cama): el bot nunca pasa de 8.
- El valor del tope MRC (57 al mes, compartido por los dos estudios).

## Decisiones del área ya dadas (16-dic)

8 camas, nunca un 9.º · 2 CPAP por noche · un video de varios días quita una cama · ninguna agenda de la noche es exclusiva · nada en
festivo · pediátrico = código de adulto, sin preguntar edad · sin requisitos previos · contrato según la entidad del paciente · llegada 30
minutos antes y preparación del catálogo (22-dic, como los demás).

## Diseño

### A. Código y casilla
- `891704`, `891703` y sus variantes (`-1`, `PED`) se tratan y graban con el código base, como el EEG. Agendable = fila base activa con
  `agenda_bot`, sin sedación. Cada código tiene su propia casilla.
- Cantidad mayor que 1 → asesor, como el EEG.

### B. Cupos
- Franja `[18, 22)` por minuto de inicio (la historia: 18:15 a 19:10 y diez citas a las 21:00). Suma todas las agendas del médico.
- Festivos: el filtro de la fase 1, por la fecha de la noche. Nunca el mismo día: hay preparación y el recordatorio ya no saldría.
- Un cupo siempre.

### C. Capacidad de la noche
- **Camas libres** = 8 − citas de sueño de esa noche − videos de 24 h o más conectados esa noche. **CPAP** = además, 2 − CPAP de esa noche.
- Un video ocupa la noche del día D si empieza en D o antes y termina después de D: inicio + horas/24 > D. No es la cuenta de equipos de
  la fase 2, que incluye la mañana en que termina.
- La lectura de la fase 2 se amplía a los tres códigos y devuelve también el código. Una sola función responde «cuántos lugares quedan ese día
  para este estudio», y la usan la búsqueda, la comprobación al grabar y la lista de espera.
- Al reprogramar se descuenta la cita que se mueve.

### D. Al grabar
- El mismo candado y la misma segunda comprobación de la fase 2, para los tres estudios.
- `primera_vez_control = 1` para el asunto 13: SIESA graba 1 en 702 de 764 citas.
- Código base sin sufijo ni variante: no aplica la regla «sin variante → asesor».

### E. Lista de espera
- Sueño es otra familia, con dos cupos propios: CPAP y polisomnografía comparten camas pero no el límite. Una cama libre y ningún CPAP
  disponible avisa solo a polisomnografía.
- Se respeta el orden de llegada entre los dos; cada aviso descuenta una cama y, si es CPAP, también un CPAP.

### F. Tope MRC
- Sin cambios: el grupo `polisomnografia` ya cuenta estos códigos. El paciente MRC con el mes lleno ve los meses que tengan cupo o queda en
  lista de espera, como en cualquier otro estudio.

## Encendido y vuelta atrás

1. Antes de desplegar: las casillas de `891704` y `891703` **desmarcadas**. Hoy no hacen nada.
2. El cliente llena médico 25, asunto 13 y preparación en las filas base.
3. Marcar primero `891703` (menos volumen), validar una cita real en SIESA y cancelarla; después `891704`.
4. Desmarcar devuelve todo al asesor.

## Riesgos

| Riesgo | Mitigación |
|---|---|
| Un asesor y el bot toman la última cama a la vez | Segunda comprobación al grabar; queda el mismo segundo de margen que en video |
| El personal ya puso 9 en una noche | El bot la ve llena; no la toca |
| La agenda tiene más cupos que camas útiles esa noche | Manda la cuenta de camas, no los cupos |
| Muchos avisos por una sola cama | La capacidad del aviso es el número de camas, no de cupos |

## Pregunta para el área (no bloquea)

1. ¿Un video de 24 h también quita una cama? Se diseña que sí (es lo prudente); si no, solo los de 48 y 72 h.
