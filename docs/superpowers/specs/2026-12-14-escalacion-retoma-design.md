# El bot retoma cuando ningún asesor atiende (diseño corto)

Aprobado por el dueño el 2026-12-14 («siii»). Rama `feat/escalacion-retoma`, solo local.

## Por qué

El chat 669 (orden dudosa, sin asesores conectados) volvió al menú y el paciente perdió lo que
llevaba. Y un caso que queda en la cola de Néctar sin que nadie lo tome se cierra a las 8 horas
hábiles con una disculpa: el bot nunca retoma. El dueño quiere que el paciente no dependa
siempre del asesor, en todos los pasos que escalan, no solo en el de la orden.

## Qué cambia

Un paso nuevo, `ESCALATION_RETAKE` («¿Qué prefieres?»), con hasta tres botones:

| Botón | Qué hace |
|---|---|
| «Intentar de nuevo» | Vuelve al paso donde estaba y repite su pregunta (en la orden: «Envía otra foto o PDF…»). Solo si reintentar puede cambiar el resultado (abajo). |
| «Seguir esperando» | Solo cuando nadie tomó el caso, y **una sola vez** por sesión: vuelve a escalar con el mismo motivo y la misma nota para el asesor. |
| «Menú principal» | El menú de siempre. |

Se llega a él por dos caminos:

1. **No hay asesores conectados al escalar** (gate `no_agents`, en horario): en vez de «no hay
   asesores» + menú, el aviso + los botones «Intentar de nuevo» y «Menú principal». Si reintentar
   no sirve, queda como hoy (aviso + menú). Fuera de horario, como hoy.
2. **Nadie tomó el caso:**
   - Néctar (`cola_vencida`): si la sesión no esperó ya una vez y el centro está abierto, el bot
     retoma la conversación con los tres botones en vez de cerrarla. Si la ventana de 24 h de
     WhatsApp está cerrada, o ya esperó una vez, o está cerrado el centro: como hoy (aviso o
     plantilla y cierre).
   - Bird (no-show a los 300 min abiertos): la misma pregunta en vez de volver al paso a secas;
     la segunda vez, como hoy.

## Cuándo «Intentar de nuevo» sirve (lista cerrada)

- Orden (`ocr_sin_codigo`, `ocr_lecturas_fallidas`, `cups_posible_mala_lectura`,
  `cantidad_fuera_de_rango`, `cups_no_validos`, `ocr_json_invalido`, `ocr_pidio_agente`): vuelve a
  pedir la foto (UPLOAD_MEDICAL_ORDER; la EMG a UPLOAD_EMG_ORDER).
- Ciclos del paciente (`paciente_pidio_asesor` o la marca de que lo pidió, `max_reintentos`,
  `ia_recuperacion_agotada`, `emg_pidio_agente`, `sin_convenio`): el mismo paso, si es un paso que
  espera respuesta, no oculta «devolver en el mismo paso» (`HidePlainResume`) y repite bien su
  pregunta: de texto con validación declarativa, o de botones con `RetryPrompt` (uno de botones sin
  él solo diría «selecciona una opción» sin los botones; uno con handler propio no se sabe).
- Cualquier otro motivo (reglas del negocio como el bloqueo de Sanitas, SOAT, póliza, fallos del
  sistema, notificaciones, SIAU, motivo vacío o nuevo): no se ofrece; reintentar daría lo mismo.

## Decisiones

- «Escribir el CUPS» NO se ofrece (cambio frente a la propuesta): en el 669 la orden traía el
  código mal impreso (090226 en los dos procedimientos), así que el paciente escribiría el mismo
  código malo; y el paso manual (ASK_MANUAL_CUPS) busca por nombre y agenda un solo
  procedimiento, con lo que una orden de varios perdería los demás. «Intentar de nuevo» pide otra
  foto.
- Anti-bucle: cada vuelta exige que el paciente pulse un botón; nada se repite solo. El reintento
  repite la pregunta del paso con el turno sin dato (`RePrompt`); si ese paso escalara, el corte del
  `__resume__` no aplica (la cadena lleva el botón pulsado), pero sale el gate de siempre y la
  pregunta otra vez, solo tras otra pulsación. «Seguir esperando» solo una vez (`retake_waited`), y
  la gasta la escalación ENTREGADA (si se desvía por falta de asesores, no se pierde). El tope de 3
  escalaciones sigue igual.
- El worker solo retoma una escalación que hizo el bot: la sesión sigue en ESCALATED con la marca
  `retake_armed` que deja la escalación entregada. Las de notificaciones y la toma manual de un
  asesor no la tienen, y se cierran o vuelven como antes.
- El desvío a la pregunta solo con el centro abierto: de noche Bird no tiene presencia y el gate dice
  «no hay asesores», pero el paciente debe leer el horario.
- Las 2 horas en Néctar dependen de Néctar: hoy su barredor devuelve a las 8 horas hábiles. Se le
  pide que sea configurable por canal (aditivo: hdg-bot sigue en 8).
