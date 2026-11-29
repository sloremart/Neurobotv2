# Reducción de escalaciones y abandonos — diseño

Fecha: 2026-11-28. Rama: `feat/reduccion-escalaciones` (desde `feat/migracion-nectar`). Repo: Neurobotv2 (bot).

## Por qué

En la copia de producción (versión `main`, sep–nov 2026), las escalaciones a asesor y los abandonos se concentran en
unos pocos pasos. En noviembre, además, el 76 % de las escalaciones no las atendió nadie. El dueño quiere bajar las
escalaciones evitables y que el paciente no se pierda en el flujo, para después medir el efecto mes a mes.

## Decisiones del dueño (2026-11-28)

1. Estudios del sueño (891901, 891402, 891704, 891703): siguen yendo a un asesor. Sin cambios.
2. Orden sin CUPS agendable: solo mejoras seguras. Ningún caso se cierra sin asesor; nada de un aviso general de «no lo
   realizamos». Verificado en SIESA: el 56 % de los códigos descartados no existe en ningún catálogo (malas lecturas) y
   el 44 % son CUPS reales, varios que Neuro sí presta.
3. Subir la orden: aplicar las mejoras de mensajes y registro.
4. EMG 930860 sin convenio (contrato 6): en SIESA tiene tarifa 0 en los manuales 8 (MRC) y 11 (Evento). Regla del
   dueño: tarifa 0 = salió del contrato, el bot hace lo correcto. Sin cambios.
5. «ayuda» deja de escalar; aplicar las demás mejoras de texto libre.
6. Elegir horario: corregir (lista al escribir texto, opción «ninguno me sirve»).
7. Escalaciones sin atender: todo menos la alerta por Telegram. Más la corrección del error «empty conversation ID».

## Cambios

### A. Códigos con modificador pegado (decisión 2)
- Hoy `utils.BaseCupCode` solo quita sufijos con guion (`891509-16`). El OCR lee `8903640100`, `891402000`,
  `8914020000`, `891901000`, `8902640200`, `871070000`… y se descartan. En 3 meses: 202 casos (~65/mes) cuyo prefijo de 6
  dígitos es un CUPS ACTIVO del catálogo.
- Regla: un código solo con dígitos, de 7 a 11, que no está en el catálogo, cuyo prefijo de 6 dígitos es un CUPS
  ACTIVO, y cuyo resto es cero o un modificador de ceros (`^0*[1-9]?0*$`: `0`, `00`, `000`, `0000`, `100`, `0100`,
  `0200`, `2000`), se toma como ese CUPS de 6 dígitos. Cualquier otro resto no se toca. Evento
  `cups_modificador_quitado` con el código leído y el base. No cambia la cantidad.
- Se aplica al validar la orden (VALIDATE_OCR), antes de la cascada de corrección, para que el código siga su camino
  normal (un estudio del sueño sigue yendo al asesor con su motivo).

### B. Orden sin CUPS agendable: mejor traspaso (decisión 2)
- La escalación `cups_none` pone en `escalation_note` los códigos omitidos y los nombres no leídos (hoy solo viajan en
  el evento), para que el asesor responda sin pedir la orden de nuevo.
- Texto al paciente más claro que «No pudimos procesar…»: que su orden la revisará un asesor y por qué (los
  procedimientos no se pueden agendar por este medio). Sigue escalando igual.

### C. Subir la orden (decisión 3)
- Mensajes de fallo útiles por causa: en el tiempo agotado y el error genérico, sugerir enviar el PDF o una foto más
  liviana y de toda la tabla.
- En la 2.ª lectura fallida seguida, avisar que si la próxima falla lo atiende un asesor (el tope de 3 no cambia).
- El evento `ocr_rejected` (el paciente dice que lo leído está mal) gana atributos sin PII: cuántos CUPS, cuántos
  omitidos, si hubo corrección o asignación por nombre, y si vino de la capa de texto del PDF o de Vision.

### D. «ayuda» y texto libre en menús (decisión 5)
- «ayuda» sale de las palabras que piden asesor. «asesor», «agente», «humano» (y plurales) siguen igual.
- «ayuda» escrita SOLA (sin más palabras, tolerando signos): en el menú principal y en el de fuera de horario lleva a
  «Cómo usar el bot» (como su fila); en cualquier otro paso interactivo reenvía el último mensaje del bot
  (`CtxLastBotMsg`) más «Si prefieres hablar con un asesor, escribe *asesor*», sin gastar intento. Dentro de una frase no
  hace nada especial: el paso sigue normal.
- Menú principal: texto simple se traduce a la fila ofrecida (solo si esa fila está en el menú que se mostró):
  agendar/cita/agenda/programar → agendar; resultado(s) → resultados; imagen(es) → imagenes; mis citas/citas
  programadas/consultar/cancelar/confirmar/reprogramar → consultar; ubicación/dirección/dónde quedan → ubicacion;
  siau/queja/reclamo/sugerencia/petición → siau; medicamento(s) → medicamentos. Sin coincidencia única = como hoy.
- Tipo de cliente: el texto que nombra una categoría se acepta (particular, eps, prepagada / medicina prepagada,
  régimen especial, arl, póliza). Sin coincidencia única = como hoy.
- Número de entidad: «no sé», «otra», «no aparece», «ninguna», «eps», «particular» vuelven a mostrar la lista con una
  ayuda (cómo buscarla y que puede escribir *asesor*) sin gastar intento, una sola vez por paso (marca en el contexto);
  la segunda vez cuenta como siempre.
- No se extiende la recuperación con IA a estos pasos (costo y riesgo); se mide primero el efecto de lo anterior.

### E. Elegir horario (decisión 6)
- Texto que no es número: se vuelve a mostrar la lista completa con la instrucción (hoy solo la instrucción).
- Nueva última opción «Ninguno me sirve» (después de «Ver más horarios» si se ofrece): lleva a la oferta de lista de
  espera con un texto propio («¿Quieres que te avisemos si se libera otro horario?»), y desde ahí «No, gracias» vuelve al
  menú como hoy. El agente ve la opción en su menú de retorno.

### F. Bird: escalaciones sin atender (decisión 7)
- Asignación: no asignar a un asesor que no está «available». Si no hay ninguno disponible en el equipo, se prueba el
  equipo de respaldo y, si tampoco, se asigna solo al equipo (hoy cae en un asesor conectado pero ausente, en su
  bandeja personal).
- Reloj del «sin atender» y de los recordatorios: cuenta solo minutos con el horario abierto (más festivos), no 5 h de
  reloj. Para no salirse de la ventana de 24 h de WhatsApp (el aviso de devolución se cobra aunque falle), el «sin
  atender» se dispara igual a las 20 h de reloj desde el último mensaje del paciente (el mismo tope que la cola de
  Néctar, `DefaultQueueMaxWaitMin`). Néctar no cambia (no usa este reloj).

### G. «empty conversation ID» (decisión 7)
Diagnóstico (logs de producción y copia de la base, noviembre 2026):
- Afecta SOLO a los contactos de Bird que escriben con nombre de usuario de WhatsApp (número oculto,
  `whatsappusername`), y les pasa siempre: noviembre 230 fallos y 0 escalaciones logradas (sep 492, oct 370); los
  contactos con número, 1.596 logradas y 0 fallos. ~7 % de las sesiones. Cualquier paso; lo decide el tipo de contacto.
- El paciente recibe «Estamos teniendo un inconveniente…», no se crea fila en `escalations` y ningún asesor ve el chat
  (solo una alerta «PICKUP MANUAL» en Telegram). Cada fallo tarda ~31 s.
- Causa, capa por capa (comprobado):
  1. Caché: los webhooks de conversación guardan el id bajo el identificador de privacidad (BSUID `CO.1…`), pero la
     sesión usa el nombre de usuario: nunca coinciden (`webhook_handler.go` ~380 y ~650, `client.go` `GetCachedConversationID`).
  2. Consulta del mensaje recién enviado (`FetchMessageConversationID`): Bird nunca trae `conversationId` (0 aciertos en
     noviembre, también con números) y suma ~14 s.
  3. Búsqueda en la lista: compara con `utils.SamePhone`, que solo mira dígitos; un nombre de usuario nunca coincide.
  4. Creación: `identifierKey=whatsappusername` → Bird responde 422 «not a valid platform-address» (238 de 238). El
     comentario del código ya decía que esa variante no se había probado.
- La versión nueva no lo corrige; Néctar no aplica (la clave `nectar:<id>` ya es la conversación).

Corrección (solo Bird):
- Alias nombre de usuario ↔ BSUID en `bird.Client`, llenado donde ya se resuelve el BSUID (`bsuid.go`); la caché de
  conversación consulta también el alias. Es la corrección principal: el webhook ya trae la conversación bajo el BSUID.
- Búsqueda en la lista: si el identificador no es E.164, comparar exacto contra el nombre de usuario o su BSUID.
- Creación: si no es E.164, no usar `whatsappusername`. Usar la clave del BSUID SOLO tras validarla en vivo contra el
  canal de pruebas con el visto bueno del dueño; mientras tanto, no intentar crear (se evita un 422 seguro).
- Quitar la consulta del mensaje recién enviado del camino de escalación (nunca acierta) y no repetir la búsqueda de 10
  páginas en los reintentos cuando el error es «empty conversation ID».
- Pruebas con `httptest` en `internal/bird` (alias en la caché, búsqueda por BSUID/usuario, sin creación con
  `whatsappusername`) y del handler de escalación con un contacto con nombre de usuario. Tras desplegar: `escalation_failed`
  de contactos no numéricos a 0 y filas en `escalations` con identificador no numérico.

## Fuera de alcance
- Alerta por Telegram de cola creciente (decisión 7).
- Reglas de estudios del sueño, convenios y tarifas (decisiones 1 y 4).
- La vista del dashboard «Fricción por paso» y «no agendado por especialidad»: plan aparte, después de esto.

## Restricciones
- No tocar `applyFisiatriaRules`. Los cambios de texto no alteran botones de plantillas de Meta.
- Nada de PII nueva en `chat_events`/logs (los atributos nuevos son conteos y códigos).
- Cada cambio con su test; suite verde; sin `--no-verify`.
- Lo que hace el asesor en su menú de retorno debe seguir funcionando en Bird y en Néctar.

## Cómo se mide después
Con la migración 051 y la vista futura: escalaciones por paso y motivo, abandonos por paso, eventos nuevos
(`cups_modificador_quitado`, atributos de `ocr_rejected`, la opción «Ninguno me sirve»).
