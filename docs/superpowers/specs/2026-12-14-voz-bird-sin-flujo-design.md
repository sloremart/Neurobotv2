# Llamadas entrantes de Bird sin su flujo

Aprobado por el dueño el 2026-12-14, tras probar con el número 608 que Bird permite contestar, hablar, poner
música y hacer timbrar una cola por API.

## Por qué

El flujo «Call Distribution» se cobra por llamada (0,05 €; unas 4.800 al mes) y es más de la mitad del gasto de
voz de Bird. La voz sale de Bird en unos meses: esto es un puente, no una plataforma.

## Reglas aprobadas

- Sin menú: todos los asesores atienden todo. (Además, la API de Bird no entrega la tecla marcada.)
- Horario: el de Bird («Horario neurodx», el mismo del flujo), con sus festivos. El bot guarda una copia y la
  relee cada 5 minutos; si Bird no responde sigue la última buena, y antes de la primera rige el horario del bot.
- Orden de llegada. Timbra una llamada a la vez, la más antigua, a toda la cola; al contestarla timbra la
  siguiente.
- Espera máxima 10 minutos; un mensaje cada 2 con el puesto en la fila y la invitación a WhatsApp.
- Hasta 10 esperando; la siguiente oye un mensaje y termina.
- Nadie conectado: lo dice, invita a WhatsApp y cuelga. Todos ocupados: entra a la fila.

## Cómo funciona (`internal/birdvoice`)

- Aviso `voice.inbound` firmado → `POST /api/webhooks/bird/voice-inbound` → `Engine`.
- Cada 10 s (y al arrancar) el motor repasa las llamadas abiertas del canal: cubre avisos perdidos y reinicios.
  Al apagar no cuelga a quien espera.
- Asesores: «en llamada» más de 3 minutos sin ninguna conferencia abierta = trabado (no cuenta, y un ERROR a
  Telegram, una vez). «Disponible» al que dos timbres seguidos no le llegan = sin conexión (no cuenta por 2
  minutos). Si no se puede leer el estado se supone que hay alguien.
- Si el flujo de Bird atiende la llamada (`flowRun`, o ya tiene órdenes), el bot no la toca.
- Antes de hablarle, ponerle música, timbrar o colgar, el bot relee la conferencia: si un asesor ya contestó, la
  suelta. Si no puede leerla, no hace nada y reintenta; nunca cuelga a ciegas.
- Un fallo pasajero de Bird al contestar suelta la llamada para que el repaso la retome (hasta 5 veces).
- Los errores de Bird se registran sin cuerpo: puede traer el teléfono del paciente.

## Descartado

- Leer la tecla: el flujo usa un evento interno (`call_command_gather_finished`); al registrarlo como webhook Bird
  responde que no existe, igual que con otros nueve nombres probados y repartir a un asesor concreto (pierde el timbre simultáneo).
- Guardar cada llamada en la BD del bot: el dashboard ya las lee de Bird.

## Riesgos

- Rutas de Bird sin documentar: pueden cambiar. La vuelta atrás es encender el flujo.
- Con el bot caído no contesta nadie; el flujo queda apagado pero intacto.
- Por comprobar en vivo: segunda puesta de la música (Bird devolvió 500 una vez), reinicio con llamadas en
  espera y dos llamadas a la vez.
