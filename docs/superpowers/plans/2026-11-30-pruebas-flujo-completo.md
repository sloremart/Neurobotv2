# Pruebas del flujo completo sobre Néctar — plan de implementación

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Dar el veredicto de salida a producción de la migración a Néctar probando todas las salidas de negocio del bot: por el canal 2 de Néctar (camino real) y por las pruebas automáticas.

**Architecture:** Un cambio de código previo (las listas aceptan el título escrito), la configuración de salida en el override local, el inventario de cobertura con las pruebas que falten, los datos de prueba sembrados en la copia de SIESA, los guiones por recorrido que ejecuta la sesión de Néctar, y el cruce + veredicto que publico.

**Tech Stack:** Go 1.26 (bot), MySQL local, SQL Server (copia `siesa_db`), Docker, Néctar (`enviopruebas` en core), ngrok.

**Spec:** `docs/superpowers/specs/2026-11-30-pruebas-flujo-completo-design.md` (aprobado, 530c560)

## Global Constraints

- Rama de trabajo: `test/flujo-completo` desde `feat/migracion-nectar` (ea29899 + 530c560). Sin push ni merge sin autorización del dueño por vez; nunca `main`.
- Lint de lefthook en cada commit, nunca `--no-verify`. Pruebas en español en comentarios, identificadores en inglés.
- Ningún mensaje a pacientes reales: `WHATSAPP_NOTIFICATIONS_ENABLED=false` salvo filas de avisos, y entonces `TESTING_OUTBOUND_WHITELIST_ONLY=true`; IVR siempre `false`.
- Canal paciente: canal 2 de Néctar, +57 311 5685762 (ya en `TESTING_WHITELIST_PHONES`). El número del canal 3 de HDG NUNCA entra a la lista (bucle bot↔bot).
- Ningún teléfono, nombre, documento ni clave impreso en salidas o informes (solo agregados o enmascarados).
- Veredicto por gravedad (spec §8): grave abierto = NO LISTO; solo menores con dueño y fecha = LISTO CON CONDICIONES; todo pasa = LISTO.
- Configuración de salida (spec §9): `TESTING_ALWAYS_OPEN=false`, `NECTAR_SCHEDULE_ENABLED=false`, `AGENTS_SOURCE=nectar`, `AI_RECOVERY_ENABLED=true`, `NEW_LINE_ANNOUNCEMENT` definida, `RESULTS_PDF_ENABLED=false`, `IMAGING_RESULTS_URL` vacía, `siau:<id>` cuando el dueño cree el equipo.
- Los ficticios creados se quedan (decisión del dueño); los contadores locales de prueba se pueden limpiar entre filas.

## Review Focus

- Dos filas de una lista con el mismo título normalizado (p. ej. dos horarios iguales en días distintos con el mismo texto): no se debe elegir ninguna por texto; el paso sigue como hoy.
- Una lista y unos botones en el mismo turno: manda el ÚLTIMO mensaje interactivo enviado.
- El paso ya tenía su propio `TextToOption` (estado civil, nivel educativo, menú principal): la traducción genérica no debe cambiar lo que ese paso ya entendía.
- Con `TESTING_ALWAYS_OPEN=false`, una fila corrida fuera del horario real desvía a «fuera de horario»: el guion debe indicar la ventana horaria o forzar el horario de prueba.
- Una fila que deja la sesión en un paso con contador (tope de 3 escalaciones, intentos de resultados) contamina la siguiente: el guion cierra la conversación y, si hace falta, limpia el contador antes.

---

### Task 1: Las listas aceptan el título de la fila escrito (P1)

**Files:**
- Modify: `internal/statemachine/typed_button.go` (generaliza a listas; renombrar el archivo a `typed_reply.go` con `git mv`)
- Modify: `internal/statemachine/typed_button_test.go` → `typed_reply_test.go`
- Modify: `CLAUDE.md` (la línea «Título de botón ESCRITO = pulsarlo» pasa a «Título de botón o de fila de lista ESCRITO = pulsarlo»)

**Interfaces:**
- Consumes: `ListMessage{Sections []ListSection{Rows []ListRow{ID, Title}}}`, `ButtonMessage{Buttons []Button{Text, Payload}}`.
- Produces: `CtxShownButtons` se mantiene como clave (`_shown_buttons`) y ahora guarda las opciones del ÚLTIMO mensaje interactivo (botones o filas); `rememberShownButtons`/`typedButtonAsPostback` renombradas a `rememberShownReplies(sess, result)` / `typedReplyAsPostback(sess, msg)`. Títulos repetidos tras normalizar se descartan (ninguno traduce).

- [ ] **Step 1: Write the failing tests** en `typed_reply_test.go`:
  - `TestTypedListRow_ActsAsPostback`: un handler que responde `WithList(...)` con filas `{ID:"slot_1",Title:"Jue 03/12 7:40 AM"}`, `{ID:"slot_2",Title:"Vie 04/12 8:00 AM"}`; el siguiente texto `"jue 03/12 7:40 am"` llega con `IsPostback=true`, `PostbackPayload="slot_1"`.
  - `TestTypedReply_DuplicateTitlesNotTranslated`: dos filas con título `"Ver más"` (o normalizados iguales) → el texto `"ver mas"` NO se traduce.
  - `TestTypedReply_LastInteractiveWins`: un turno con botones y DESPUÉS una lista → solo traducen los títulos de la lista.
  - `TestTypedReply_AgreesWithStepTextToOption`: con el menú principal real (`buildMainMenuList`), escribir el título de cada fila llega como el mismo id que hoy devuelve su `TextToOption` (no cambia lo que el paso ya entendía).
  - Los dos tests de botones existentes siguen pasando renombrados.
- [ ] **Step 2: Run** `go test ./internal/statemachine/ -run 'TestTyped' -count=1` — Expected: FAIL en los tres nuevos.
- [ ] **Step 3: Implement** en `typed_reply.go`: recorrer `result.Messages` guardando el último `*ButtonMessage` o `*ListMessage`; mapa título normalizado → payload/ID; si un título aparece dos veces, se borra del mapa y se marca como ambiguo para no reinsertarlo.
- [ ] **Step 4: Run** `go test ./... -count=1` — Expected: todo ok (incluye `handlers`, donde `rowsTextToOption` sigue igual).
- [ ] **Step 5: Commit** `feat(flujo): el título de una fila de lista escrito vale como elegirla`.

### Task 2: Configuración de salida en el override local

**Files:**
- Modify: `docker-compose.override.yml` (gitignored; no se commitea)
- Modify: `auditoria/pruebas-flujo/CONFIG.md` (create): tabla de la spec §9 con el valor aplicado y la fecha, sin secretos.

**Interfaces:**
- Produces: el bot local arrancado con la configuración de salida; `CONFIG.md` es la referencia de las tareas 6-7.

- [ ] **Step 1:** Agregar al override `TESTING_ALWAYS_OPEN=false`, `AGENTS_SOURCE=nectar`, `AI_RECOVERY_ENABLED=true`, `AI_RECOVERY_MODEL=gpt-4.1-mini`, `NECTAR_SCHEDULE_ENABLED=false`, `RESULTS_PDF_ENABLED=false`, `IMAGING_RESULTS_URL=` (vacía). Mantener `WHATSAPP_NOTIFICATIONS_ENABLED=false`, `IVR_NOTIFICATIONS_ENABLED=false`, `NECTAR_TEMPLATE_NAMES` del juego A `_anuncio` (reprogramación `_anuncio_v2`).
- [ ] **Step 2:** `docker compose up -d bot` y comprobar: `/health` = ok; `docker exec neuro_bot printenv` de cada variable (sin imprimir secretos) coincide con `CONFIG.md`; el log de arranque NO dice «lista de salida de pruebas activa».
- [ ] **Step 3:** Mandar «menú» desde el canal 2 (Néctar) dentro y fuera del horario real y anotar en `CONFIG.md` la ventana horaria del centro que regirá los guiones.

### Task 3: Arreglar las pruebas de integración que fallan por datos de la copia

**Files:**
- Create: `scripts/seed-integration-siesa.sql` (solo sobre la copia local; idempotente)
- Test: `internal/repository/siesa/appointment_multislot_integration_test.go`, `appointment_reschedule_integration_test.go` (sin cambios de código salvo que el fallo sea de la prueba)

- [ ] **Step 1: Run** `SIESA_DSN='sqlserver://sa:<clave local>@localhost:1433?database=ZeusSalud_Neuro&encrypt=disable' go test -tags integration -count=1 ./internal/repository/siesa/` — Expected: FAIL `TestCreateMultiSlot` («buscar tramo de 3 slots contiguos libres») y `TestRescheduleDayOfAgenda` (PK_citas en 2026-07-16).
- [ ] **Step 2:** Leer cada prueba y escribir en el script el dato que le falta: un tramo de 3 cupos contiguos libres del médico/consultorio que busca la prueba, y la agenda destino del día de reprogramación sin citas que choquen (o mover la fecha de la prueba a un día libre si la prueba fija una fecha pasada).
- [ ] **Step 3:** Aplicar el script a la copia y re-correr — Expected: ok (las dos).
- [ ] **Step 4: Commit** `test(siesa): datos de la copia para las pruebas de multislot y reprogramación`.

### Task 4: Inventario de cobertura y pruebas que falten

**Files:**
- Create: `auditoria/pruebas-flujo/COBERTURA.md`
- Create/Modify: `internal/statemachine/handlers/*_test.go` según los huecos

**Interfaces:**
- Produces: `COBERTURA.md` con una fila por salida de negocio (R1-R16 de la spec §5): `salida | prueba(s) automática(s) que la cubren (archivo:Test) | fila(s) de guion | hueco sí/no`. Las tareas 6-8 lo leen.

- [ ] **Step 1:** Por cada recorrido R1-R16, listar sus salidas de negocio leyendo los handlers (estados de `internal/statemachine/states.go` del recorrido y sus `NewResult(...)`) y buscar la prueba que las ejerce (`grep` del estado/payload en `*_test.go`).
- [ ] **Step 2:** Por cada hueco, escribir la prueba (fallando primero si destapa un fallo; si pasa de entrada, es cobertura y se deja). Un commit por recorrido: `test(<recorrido>): cobertura de <salidas>`.
- [ ] **Step 3: Run** `go test ./... -count=1` — Expected: ok. Si una prueba nueva destapa un fallo real, se corrige con TDD en su propio commit `fix(...)` y se anota en `COBERTURA.md`.

### Task 5: Datos de prueba (pacientes y órdenes)

**Files:**
- Create: `scripts/seed-pruebas-flujo-siesa.sql` (pacientes ficticios por caso en la copia; idempotente; documentos 99900002xx)
- Create: `auditoria/pruebas-flujo/DATOS.md` (qué paciente sirve para qué caso, sin teléfonos)

**Interfaces:**
- Produces: un paciente por caso de la spec P4 (existente con contacto válido, existente sin celular, particular, SANITAS MRC, SANITAS evento, otra EPS contributivo y subsidiado, menor de edad, mujer en edad fértil) y el juego de órdenes P3 (las fotos a–k de Néctar + PDF), mapeado por tipo (consulta, imagen con/sin contraste, procedimiento, EMG/NC, varios CUPS, ilegible).

- [ ] **Step 1:** Escribir el script con `INSERT` en `sis_paci` (y contrato/entidad) siguiendo `patient_create_integration_test.go`; aplicarlo y comprobar con un `SELECT COUNT(*)` por documento.
- [ ] **Step 2:** Pedir a Néctar la lista de fotos a–k con su contenido (tipo de orden y CUPS) y completar `DATOS.md`; confirmar `-document` para el PDF.
- [ ] **Step 3: Commit** `test(datos): pacientes ficticios para las pruebas del flujo completo`.

### Task 6: Guiones por recorrido

**Files:**
- Create: `auditoria/pruebas-flujo/GUION-R01.md` … `GUION-R16.md` (uno por recorrido; R15/R16 solo lo que no está probado)

**Interfaces:**
- Consumes: `COBERTURA.md` (filas marcadas «por canal»), `DATOS.md`, `CONFIG.md`.
- Produces: filas `Rnn.m | entrada exacta (texto/foto) | respuesta esperada del bot | debe quedar en la base local | debe quedar en SIESA | debe ver el asesor (si escala)`; cada guion empieza con la precondición (paciente, conversación cerrada, horario) y termina cerrando la conversación.

- [ ] **Step 1:** Escribir los guiones en el orden R1-R4 → R5-R8 → R10-R11 → R9, R12, R13 → R14-R16; toda salida «por canal» de `COBERTURA.md` tiene al menos una fila.
- [ ] **Step 2:** Pasar a la sesión de Néctar el guion R01 (los demás según avance) por mensaje, con la ruta del archivo.

### Task 7: Ejecución, cruce y arreglos (por recorrido)

**Files:**
- Create: `auditoria/pruebas-flujo/CRUCE-Rnn.md` por recorrido

- [ ] **Step 1:** Por cada fila que Néctar reporte (hora + resultado), cruzar con los registros del bot (`docker logs`, `chat_events`, `escalations`, sesión) y SIESA; anotar COINCIDE / DIFIERE / SIN REGISTRO.
- [ ] **Step 2:** Hallazgo del bot → arreglo con TDD (`fix(...)`), reconstruir en una pausa, verificar el hash con `git log` ANTES de decírselo a Néctar, y re-probar la fila. Hallazgo de Néctar → lo corrige su sesión. Decisión de producto → al dueño.
- [ ] **Step 3:** Al cerrar un recorrido, `go test ./... -count=1` ok y el cruce del recorrido completo.

### Task 8: Informe final y veredicto

**Files:**
- Create: `auditoria/pruebas-flujo/INFORME-FINAL.md` y un Artifact publicado para el dueño

- [ ] **Step 1:** Consolidar `COBERTURA.md` + cruces: por salida de negocio, cómo quedó probada (canal / código / hueco), hallazgos y su estado.
- [ ] **Step 2:** Aplicar el criterio por gravedad y escribir el veredicto con las condiciones (dueño y fecha) si las hay.
- [ ] **Step 3:** Restaurar la configuración local (avisos apagados) y publicar el informe; pedir al dueño la autorización para subir/fusionar la rama.
