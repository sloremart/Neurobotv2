# Pruebas del flujo completo del bot sobre Néctar — diseño

Fecha: 2026-11-30. Estado: APROBADO por el dueño (diseño y configuración de la sección 9). Rama base: `feat/migracion-nectar` (en `ea29899`, con todos los arreglos de las pruebas de escalaciones y
plantillas).

## 1. Para qué

El dueño quiere **corroborar que la migración a Néctar está lista y que el bot se comporta bien** en todo su flujo, no solo en
las escalaciones (probadas en dos vueltas, `auditoria/CRUCE-PRUEBA-ESCALACIONES-V1/V2.md`) y las plantillas (probadas,
`auditoria/plantillas-bird/PLAN-PRUEBAS-PLANTILLAS.md`). Las pruebas se hacen **apoyadas por Néctar, con el canal 2 de Néctar
como paciente** (+57 311 5685762, «WhatsApp Prueba HDG», cuenta 2, ya en `TESTING_WHITELIST_PHONES`), para que cada mensaje
recorra el camino real Meta → Néctar → bot → Néctar → Meta.

El resultado es un **veredicto de salida a producción**: listo / listo con condiciones / no listo, con la evidencia por rama.

## 2. Metas, no-metas y anti-metas

Metas:
- Recorrer por el canal 2 los caminos de negocio completos y las ramas que importan para la migración (sección 5).
- Cubrir las combinaciones finas (cada inválido, cada regla clínica) con las pruebas automáticas del bot, revisando qué falta y
  agregándolo.
- Verificar en cada fila todas las capas: lo que el paciente recibe, lo que guarda el bot (sesión, eventos, `chat_events`,
  `flow_events`), lo que escribe en SIESA (copia local) y, si escala, lo que ve el asesor en Néctar.
- Corregir lo que salga (bot por mí, Néctar por la sesión de Néctar) y volver a probar la fila, como en las vueltas anteriores.

No-metas:
- Repetir las escalaciones y las plantillas ya probadas (se reutilizan sus informes; solo se re-prueba lo que un arreglo nuevo toque).
- Probar la línea vieja de Néctar (`NECTAR_LEGACY_*`) ni la vuelta a Bird: no están armadas en local.
- Probar el IVR (Bird Voice) con llamadas reales: queda apagado; su lógica la cubren las pruebas automáticas.
- Probar contra producción, o con datos de pacientes reales.

Anti-metas (si pasa esto, la prueba fracasó aunque «funcione»):
- Que un mensaje o plantilla salga a un paciente real de la copia de producción.
- Que una cita creada en la prueba quede en la SIESA de producción (solo existe la copia local).
- Que el canal 2 entre en bucle con otro bot (lo que pasó con el canal 3 de HDG).
- Que una rama quede marcada «probada» sin evidencia en los registros.

## 3. Restricciones

- Bot local (Docker) contra la copia de SIESA (`siesa_db`) y la base local; túnel `neuro_bot_ngrok` hacia Néctar, canal 6.
- `WHATSAPP_NOTIFICATIONS_ENABLED=false` salvo en las filas de avisos, y entonces con `TESTING_OUTBOUND_WHITELIST_ONLY=true`
  (lista de salida, commit 46bf5c1). IVR siempre apagado.
- El canal 2 es un número de empresa: Meta NO le entrega interactivos (botones ni listas, error 131026). Los botones se contestan
  escribiendo su título (cc6f83e). Las listas necesitan el mismo trato (prerrequisito P1, sección 6).
- Datos: pacientes ficticios (los 9990000101-105 se quedan, decisión del dueño; los nuevos que se creen también se quedan salvo
  que el dueño diga otra cosa) y citas solo en la copia.
- Reglas de siempre: nada de push/merge sin autorización por vez; nunca `main`; lint sin `--no-verify`; Néctar aditivo; ningún
  dato personal impreso.
- Las respuestas del modelo (lectura de órdenes, recuperación IA) cuestan y no son deterministas: se prueban con un juego fijo
  de órdenes.

## 4. Enfoques considerados

- **A. Todo por el canal 2.** Camino real en cada caso, pero lento, caro en mensajes de Meta, y deja fuera lo que dependa de
  listas o fotos si no se resuelven.
- **B. Mixto (elegido por el dueño).** El canal 2 recorre los caminos de negocio y las ramas clave; las combinaciones finas van
  por las pruebas automáticas del bot (unitarias y de integración contra la copia de SIESA). Prueba el camino real sin miles de
  mensajes; algunas ramas quedan probadas solo por código, y el informe lo dice por rama.
- **C. Solo con el simulador del bot (`cmd/e2e`).** Descartado: no pasa por Néctar, que es lo que se quiere corroborar.

## 5. Inventario de recorridos (lo que se prueba)

Cada recorrido se descompone en filas en el guion (sección 7). «Canal» = por el canal 2 vía Néctar; «Código» = por las pruebas
automáticas. Las ramas marcadas «ya probado» remiten a los informes existentes.

| # | Recorrido | Por canal | Por código |
|---|---|---|---|
| R1 | Entrada: horario abierto/cerrado, festivo de Néctar, saludo, menú principal (texto libre, número, nombre de fila) | sí | sí |
| R2 | Identificación: tipo y número de documento, paciente encontrado/no encontrado, «¿Eres tú?», datos de contacto (confirmar/actualizar celular y correo) | sí | sí |
| R3 | Registro de paciente nuevo completo, con corrección de un dato | sí | sí |
| R4 | Entidad: EPS con régimen, particular, otras categorías, lista de entidades, municipio | sí (una por categoría) | sí (todas) |
| R5 | Orden médica: foto, PDF, sin orden, lectura fallida (3), CUPS manual, varios procedimientos, «¿Es correcto?» sí/no | sí (si P2) | sí |
| R6 | Reglas clínicas: contraste, embarazo, peso del bebé, TFG (creatinina, fecha, talla, peso, enfermedad, resultado, no elegible), sedación, semanas de gestación, consulta previa, tope MRC, edad, CUPS especiales, cita existente | sí (camino principal de cada una) | sí (todas las salidas) |
| R7 | Horarios y agendamiento: búsqueda, sin convenio (particular / asesor), lista, «Ver más», «Ninguno me sirve» → lista de espera, confirmar, reconfirmar, crear cita en SIESA, éxito, fallo | sí (agendar de verdad al menos: consulta, imagen, procedimiento) | sí |
| R8 | Varios procedimientos en una orden: avanzar al siguiente, agendar cada uno | sí | sí |
| R9 | EMG/NC: orden de EMG, consolidación con cita existente (sí/no) | sí | sí |
| R10 | Mis citas: listar, confirmar, cancelar con motivo, reprogramar (propia) | sí | sí |
| R11 | Lista de espera: elegir cita en espera antes de la orden, inscribirse, aviso y respuesta (ya probado en plantillas), doble validación de convenio | sí (inscripción y elección) | sí |
| R12 | Medicamentos SANITAS (`MEDICATION_*`) | sí (si aplica a un ficticio) | sí |
| R13 | Resultados (flujo nuevo si la bandera está; si no, enlace), imágenes, SIAU, ubicaciones, ayuda | sí | sí |
| R14 | Transversales: «menú» en cualquier paso, «ayuda», palabras de escalación, tope de 3 escalaciones, foto fuera de contexto, dos mensajes seguidos, sesión vencida por inactividad, despedida y terminar chat | sí (muestra) | sí |
| R15 | Avisos proactivos y respuestas (ya probado en plantillas T1-T11); cola del próximo día hábil fuera de horario | — (ya probado) / sí la cola | sí |
| R16 | Escalaciones y retorno del asesor por paso (ya probado en dos vueltas) | solo lo que toquen arreglos nuevos | sí |

## 6. Prerrequisitos

- **P1 (bot, aprobado por el dueño como cambio PERMANENTE, igual que los botones):** que toda lista acepte el TÍTULO de la fila escrito (sin mayúsculas, tildes ni puntuación
  final), igual que los botones (`statemachine/typed_button.go`), para que el canal 2 no se trabe donde hoy solo vale el número.
  Mismo alcance: solo la última lista mostrada y solo en su paso. Con TDD y su commit propio.
- **P2 (Néctar, confirmado 2026-11-30):** `enviopruebas -image` ya manda fotos desde el canal 2 (tiene las órdenes a–k);
  `-document` para PDF lo agrega Néctar (~15 min) al arrancar. Respaldo decidido por el dueño si algo falla: por el canal se
  prueba el camino con CUPS escritos y la lectura de la foto queda por código y simulador, marcado en el informe.
- **P3:** juego fijo de órdenes médicas de prueba (fotos/PDF ficticios) por tipo: consulta, imagen con y sin contraste,
  procedimiento, EMG/NC, varios CUPS, orden ilegible.
- **P4:** pacientes ficticios por caso (existente con contacto, nuevo, particular, SANITAS MRC, otra EPS), en la copia de SIESA.
- **P5:** que el simulador `cmd/e2e` sepa firmar avisos de Néctar (hoy solo firma webhooks de Bird), para reproducir rápido un
  hallazgo sin gastar el canal. Opcional; si no se hace, se reproduce por el canal.

## 7. Cómo se ejecuta

1. **Capa de código primero:** inventario de qué ramas de la sección 5 tienen prueba automática; las que falten se agregan.
   Suite completa verde y las de integración contra la copia de SIESA (las dos que hoy fallan por datos de la copia se arreglan o
   se marcan con el motivo).
2. **Guion por canal:** un guion por recorrido (filas numeradas, entradas exactas, qué debe responder el bot, qué debe quedar en
   la base, en SIESA y en Néctar). Néctar lo ejecuta desde el canal 2 y manda hora y resultado por fila; yo cruzo cada fila con
   los registros del bot y las bases.
3. **Hallazgos:** los del bot los corrijo con TDD y reconstruyo en una pausa; los de Néctar los corrige su sesión; la fila se
   vuelve a probar. Igual que en las vueltas de escalaciones, sin pedir permiso para corregir, y sin push ni merge.
4. **Informe de cruce** por recorrido y **veredicto final** de salida a producción, publicado para el dueño.

Las decisiones de producto que salgan (como las de hoy: botones escritos, convenio en lista de espera) se le preguntan al dueño;
no se cambian por cuenta propia.

## 8. Decisiones del dueño y del diseño

Del dueño (2026-11-30):
- **Veredicto por gravedad.** NO LISTO si queda abierto algún hallazgo grave: cita o dato mal escrito en SIESA, paciente sin
  respuesta o perdido, envío a un paciente real, convenio o cobro mal aplicado, escalación que no llega al asesor. LISTO CON
  CONDICIONES si solo quedan menores (textos, cosméticos, mejoras) con dueño y fecha. LISTO si todas las salidas de negocio pasan.
- **Orden médica sin fotos por el canal:** código + CUPS escrito (arriba, P2).
- **Configuración:** se prueba con la configuración de SALIDA a producción, que el dueño aprueba antes de empezar (sección 9).
- **Listas escritas:** permanente (P1).

Llamadas del diseño (corregibles):
- **Unidad de cobertura:** cada «salida de negocio» de la sección 5 (lo que el paciente puede lograr o el motivo por el que el
  bot lo desvía), no cada transición de estado. El informe trae una tabla salida → fila del guion y/o prueba automática que la
  cubre; una salida sin ninguna de las dos es un hueco y se marca.
- **Operación:** la sesión de Claude de Néctar opera el canal 2 con `enviopruebas`; una sola conversación a la vez, filas en
  secuencia. Entre recorridos se cierra la conversación (como en las plantillas) para que no se mezcle el estado.
- **Estado entre filas:** se permite limpiar contadores locales de prueba (tope de escalaciones, intentos de resultados, lista de
  espera) y sembrar pacientes ficticios distintos por caso en la copia; lo creado se deja (el dueño decidió conservar los ficticios).
- **Horario y fecha:** las filas de horario se fuerzan con la configuración (`TESTING_ALWAYS_OPEN` apagado y horario/festivo de
  prueba) en vez de esperar la hora real; la copia tiene agenda futura (p. ej. RM, agenda 2038, diciembre libre); si a un asunto
  le falta, se siembra.
- **Evidencia en Néctar:** lo que ve el asesor lo reporta la sesión de Néctar con id de mensaje y hora; yo lo cruzo con los
  registros del bot. Las dos fuentes deben coincidir; si solo hay una, la fila queda «sin registro».
- **Pruebas de integración que hoy fallan** (`TestCreateMultiSlot`: sin tramo de 3 cupos libres en la copia;
  `TestRescheduleDayOfAgenda`: choque de llave en un día de la copia): se arreglan sembrando el dato que falta; no tocan código.
- **Simulador con firma de Néctar (P5):** fuera del plan base; solo si un hallazgo lo necesita para reproducirse rápido.
- **Resultados y medicamentos:** sin servicio de resultados en local, R13 por canal prueba el enlace (bandera apagada) y el flujo
  nuevo va por código con un servidor de prueba; R12 por canal solo si un ficticio SANITAS entra al flujo, si no por código.

## 9. Configuración de salida a probar (propuesta para aprobar)

| Interruptor | Local hoy | Propuesta para producción y para la prueba |
|---|---|---|
| `AI_RECOVERY_ENABLED` / `AI_RECOVERY_MODEL` | true / por defecto (gpt-4.1-mini) | true / gpt-4.1-mini |
| `TESTING_ALWAYS_OPEN` | true | **false** (en producción manda el horario real) |
| `NECTAR_SCHEDULE_ENABLED` | apagado | apagado hasta que los tres equipos tengan horario en Néctar (CLAUDE.md); se prueba apagado |
| `NEW_LINE_ANNOUNCEMENT` | definida | definida (transición de dos líneas) |
| `RESULTS_PDF_ENABLED` + `RESULTS_API_URL` | apagado / vacía | apagado hasta el lote 11 de Néctar (enlace de siempre) |
| `IMAGING_RESULTS_URL` | vacía | vacía: el portal está en el servidor local de Neuro y no se ve desde la prueba (decisión del dueño, descartado por ahora); se prueba que la opción NO aparece |
| `NECTAR_TEAM_BY_GROUP` con `siau:<id>` | sin `siau` | con el equipo SIAU (lo crea el dueño en Néctar; con su id se agrega `siau:<id>`). Mientras no exista, la fila SIAU prueba la escalación sin equipo sugerido y se repite cuando esté |
| `AGENTS_SOURCE` | bird (por defecto) | nectar (todos los asesores en Néctar) |
| `WHATSAPP_NOTIFICATIONS_ENABLED` / `IVR_NOTIFICATIONS_ENABLED` | false / false | true / true en producción; en la prueba false salvo las filas de avisos, con lista de salida |
| `CONFIRM_FOLLOWUP_ENABLED` | por defecto | el de producción actual |

## 10. Lo que queda al constructor

- El orden exacto de los recorridos (sugerencia: R1-R4 → R5-R8 → R10-R11 → R9, R12, R13 → R14-R16).
- Cuántas filas por recorrido, siempre que cada salida de negocio de la sección 5 tenga al menos una fila por canal o por código.
- El formato del guion y del informe (el de las vueltas de escalaciones sirve).
