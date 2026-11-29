# Reducción de escalaciones y abandonos — plan de implementación

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Corregir la escalación imposible de los contactos de Bird con nombre de usuario y bajar las escalaciones y abandonos evitables del flujo, sin cambiar reglas de negocio.

**Architecture:** Cambios acotados en `internal/bird` (caché/lookup/creación de conversación, selección de asesor), `internal/session` (reloj del «sin atender»), `internal/config` (minutos abiertos), `internal/utils` (normalización de CUPS) y handlers de `internal/statemachine`. Cada tarea es independiente y se prueba con tests unitarios (`go test ./...`).

**Tech Stack:** Go 1.26, tests con `testing` + `httptest`, lefthook (format-check, lint-new).

**Spec:** `docs/superpowers/specs/2026-11-28-reduccion-escalaciones-design.md`

## Global Constraints

- Rama `feat/reduccion-escalaciones`. Nunca `--no-verify` ni `LEFTHOOK=0`. Nunca merge a main.
- No tocar `applyFisiatriaRules`. No cambiar reglas de negocio (estudios del sueño, convenios, tarifas, topes).
- Sin PII nueva en `chat_events` ni logs: atributos nuevos = conteos, códigos CUPS, motivos. Teléfonos con `utils.MaskPhone`.
- Identificadores en inglés; comentarios y textos al paciente en español con tildes.
- Néctar no cambia de comportamiento salvo donde la tarea lo diga (las sesiones `nectar:*` no usan la caché de Bird ni el reloj de no-show).
- No stagear: `auditoria/`, `bin/`, `cmd/e2e/`, `docs/CASO-*`, `docs/MAPA-*`, `internal/api/test_handler.go`, `scripts/restore-local-db.sh`, `seed-kpis`, `.claude/`, `.superpowers/`, `docs/superpowers/plans/2026-10-29-ivr-recordatorio-fallido.md`.
- Suite: `go build ./... && go test ./...` verde antes de cada commit.

## Review Focus

1. Un contacto con nombre de usuario cuyo BSUID no se puede resolver (404/500): la escalación falla limpio, sin POST de creación condenado (cada POST a Bird se cobra).
2. Un contacto E.164 (número normal) debe comportarse EXACTAMENTE igual que hoy en caché, lookup y creación.
3. Normalización de CUPS: un código de 7–11 dígitos cuyo prefijo de 6 NO es un CUPS activo, o cuyo resto no es de ceros, se queda como está.
4. «ayuda» dentro de una frase no escala ni dispara nada; «asesor» sigue escalando en cualquier frase.
5. Reloj del no-show: una escalación creada el sábado 11:00 debe dispararse a las 20 h de reloj desde el último mensaje del paciente, no el lunes.

---

### Task 1: Escalación de contactos de Bird con nombre de usuario («empty conversation ID»)

**Files:**
- Modify: `internal/bird/client.go` (struct `Client` ~185, `GetCachedConversationID` ~334, `CreateConversationForPhone` ~682-770, `LookupConversationByPhone` ~2142-2240, error vacío ~2296)
- Modify: `internal/bird/bsuid.go` (`resolveBsuid` ~56)
- Modify: `internal/statemachine/handlers/escalation.go` (~312-361 capas de resolución, ~413-425 reintentos)
- Test: `internal/bird/client_test.go`, `internal/bird/bsuid_test.go` (o el archivo de tests de bsuid existente), `internal/statemachine/handlers/escalation_*_test.go`

**Interfaces:**
- Produces: `var ErrEmptyConversationID = errors.New("empty conversation ID")` en `internal/bird` (el mensaje de error NO cambia: los logs y `chat_events` siguen diciendo «empty conversation ID»).
- Produces: alias en `Client`: `bsuidAlias map[string]string` (identificador recibido → valor BSUID `CO.1…`), protegido por `c.mu`.

Hechos verificados en vivo (2026-11-28, canal de producción): `PATCH /contacts/identifiers/whatsappusername/{u}` con `{}` devuelve el contacto con `featuredIdentifiers` que incluye `whatsapp_<portfolio>` = `CO.1…`; `POST /conversations` con participante `{"type":"contact","identifierKey":"whatsapp_<portfolio>","identifierValue":"CO.1…"}` devuelve **409 `ContactAlreadyInConversation` con `details.conversationId`**; esa conversación está activa y su participante tiene `identifierKey` = `whatsapp_<portfolio>`. Con `identifierKey=whatsappusername` Bird responde 422 «not a valid platform-address» siempre. `FetchMessageConversationID` nunca devolvió conversación en noviembre (0 aciertos).

- [ ] **Step 1: Tests que fallan** (`httptest`):
  - `TestResolveBsuid_RecordsAlias`: tras un `resolveBsuid` exitoso de `"usuario1"` → `CO.1abc`, `c.CacheConversationID("CO.1abc", "conv-1")` hace que `c.GetCachedConversationID("usuario1") == "conv-1"`.
  - `TestGetCachedConversationID_E164Unchanged`: para `+573001234567` solo mira `convCache[phone]` (sin alias).
  - `TestCreateConversationForPhone_UsernameUsesBsuid`: servidor que responde al PATCH con el BSUID y al POST con 409 `{"code":"ContactAlreadyInConversation","details":{"conversationId":"conv-9"}}`; verificar que el POST lleva `identifierKey` `whatsapp_193596046348777` y valor `CO.1…`, que devuelve `conv-9` y que `GetCachedConversationID("usuario1") == "conv-9"`.
  - `TestCreateConversationForPhone_UsernameNoBsuidNoPost`: PATCH 404 → error y CERO llamadas POST a `/conversations`.
  - Ajustar el test existente de `client_test.go:1239` (hoy espera `whatsappusername`) al nuevo comportamiento.
  - `TestLookupConversationByPhone_UsernameMatchesBsuid`: la lista trae una conversación cuyo participante tiene `identifierValue` = `CO.1abc` → la encuentra para `"usuario1"`.
  - `TestEscalation_UsernameContact_ResolvesViaCreate` (handler): cliente con caché vacía; la escalación resuelve la conversación por la creación con BSUID (409) sin llamar a `FetchMessageConversationID` ni recorrer la lista de 10 páginas, y crea la fila de escalación.
  - `TestEscalation_EmptyConversationNoRetries`: si la resolución termina vacía, `EscalateToAgentWithSummary` se llama UNA vez (no `escalateMaxRetries`).
- [ ] **Step 2:** `go test ./internal/bird/ ./internal/statemachine/handlers/ -run 'Bsuid|Username|EmptyConversation|E164Unchanged'` → FAIL.
- [ ] **Step 3: Implementar.**
  - `resolveBsuid`: al encontrar el `whatsapp_*`, guardar `bsuidAlias[identifier] = value` (bajo `c.mu`).
  - `GetCachedConversationID(phone)`: si `convCache[phone]` vacío y `phone` no es E.164 y no empieza por `nectar:`, devolver `convCache[bsuidAlias[phone]]`. E.164 sin cambios.
  - `CreateConversationForPhone`: si `!utils.IsE164(phone)` (y no `nectar:`), resolver el BSUID (`resolveBsuid(ctx, phone)`); error → devolver error SIN POST; ok → participante con esa key/valor. El 409 ya se maneja; cachear bajo `phone`. Quitar la rama `whatsappusername`.
  - `LookupConversationByPhone`: si no es E.164, obtener el BSUID (alias o `resolveBsuid`) y comparar `identifierValue` EXACTO contra `phone` o el BSUID; E.164 sigue con `utils.SamePhone`.
  - `EscalateToAgent`: devolver `ErrEmptyConversationID` en vez de `fmt.Errorf("empty conversation ID")`.
  - `escalation.go`: quitar la capa `FetchMessageConversationID` del camino de escalación (la función se queda: la usa `confirmation.go`); para identificadores no E.164 intentar la creación (BSUID) ANTES del lookup por lista; E.164 conserva su orden actual (caché → lookup → creación). En el bucle de reintentos, cortar si `errors.Is(err, bird.ErrEmptyConversationID)`. Mantener los campos de diagnóstico del log (`diagFetchOK` puede quedar siempre false o retirarse junto con su campo).
- [ ] **Step 4:** `go build ./... && go test ./...` → PASS.
- [ ] **Step 5: Commit** `fix(bird): escalar a los contactos con nombre de usuario (conversación por su BSUID)`.

### Task 2: CUPS con modificador pegado y mejor traspaso de la orden sin CUPS

**Files:**
- Modify: `internal/utils/cups_code.go`; `internal/statemachine/handlers/medical_order.go` (resolución de códigos ~740-800; bloque `cups_none` ~913-921; `orderUnprocessableEscalationText` ~644)
- Test: `internal/utils/cups_code_test.go`, `internal/statemachine/handlers/medical_order_test.go`

**Interfaces:**
- Produces: `func StripConcatenatedModifier(code string) (base string, ok bool)` en `internal/utils`: `ok` solo si `code` es solo dígitos, largo 7–11, y el resto tras los 6 primeros casa `^0*[1-9]?0*$`. NO consulta el catálogo (eso lo hace el caller).

- [ ] **Step 1: Tests que fallan.**
  - `TestStripConcatenatedModifier`: `8903640100→890364 ok`, `891402000→891402 ok`, `8914020000→891402 ok`, `8902640200→890264 ok`, `871070000→871070 ok`, `890364100→890364 ok`, `8914202000→891420 ok`; NO ok: `890364` (6 dígitos), `8903641234` (resto no es de ceros), `82935420109` (resto `20109`), `89036A0100` (letra), `891509-16` (guion: lo maneja `BaseCupCode`), `123456789012` (12 dígitos).
  - Handler: una orden con `8903640100` cuyo base `890364` es ACTIVO en el catálogo se valida como `890364` (no se descarta) y emite `cups_modificador_quitado` con `{"leido":"8903640100","base":"890364"}`; con base INACTIVO o inexistente, se queda como antes.
  - Handler: en la escalación `cups_none`, `escalation_note` contiene los códigos omitidos y los nombres no leídos.
- [ ] **Step 2:** correr → FAIL.
- [ ] **Step 3: Implementar.** En la resolución de cada código (antes de `findActiveProcedure`/la cascada): si el código no existe en el catálogo y `StripConcatenatedModifier` da `ok`, buscar el base; si es ACTIVO, sustituir el código por el base y emitir el evento; si no, seguir como hoy. En el bloque `cups_none`: añadir a `escalation_note` «Códigos omitidos: …» y «Nombres no leídos: …» (si hay), y cambiar `orderUnprocessableEscalationText` a: «Revisamos tu orden y los procedimientos que trae no se pueden agendar por este medio. Un asesor la revisará contigo en un momento.» (sigue escalando igual).
- [ ] **Step 4:** suite verde. **Step 5: Commit** `feat(ocr): CUPS con modificador pegado y nota completa al asesor`.

### Task 3: Subir la orden — mensajes de fallo, aviso previo y motivo del rechazo

**Files:** Modify `internal/statemachine/handlers/medical_order.go` (`ocrFailureMessage` ~156, tope `maxFailedOrderReads` ~454-490, evento `ocr_rejected` ~1180). Test: `medical_order_test.go`.

- [ ] **Step 1: Tests que fallan.**
  - `ocrFailureMessage("ocr_timeout")` y el caso por defecto/`ocr_error` mencionan enviar el PDF o una foto de toda la tabla (texto exacto abajo).
  - En la 2.ª lectura fallida seguida, el mensaje de fallo termina con el aviso exacto; en la 1.ª no; la 3.ª sigue escalando como hoy.
  - Pulsar «Los procedimientos leídos están mal» emite `ocr_rejected` con atributos `cups_count`, `skipped_count`, `corrected_count`, `name_assigned_count`, `source` (`pdf_text` | `vision`), todos sin PII.
- [ ] **Step 2:** FAIL. **Step 3: Implementar.** Textos exactos:
  - `ocr_timeout`: «La lectura de tu orden tardó demasiado ⏳. Si la tienes en *PDF*, envíala así; si es foto, que se vea *toda la tabla de procedimientos* con buena luz.\n\n¿Qué deseas hacer?»
  - por defecto / `ocr_error`: «No pudimos leer los procedimientos de tu orden.\n\nConsejo: si la tienes en *PDF*, envíala así; si es foto, con *buena luz*, *enfocada* y con la *tabla de códigos* completa.\n\n¿Qué deseas hacer?»
  - aviso de la 2.ª: «\n\n⚠️ Si en el próximo intento tampoco logramos leerla, te comunicaremos con un asesor.» (se añade antes de «¿Qué deseas hacer?» o al final del texto, de forma que los botones no cambien).
  - `source`: usar la información que ya existe de si la lectura vino de la capa de texto del PDF; si no está disponible en ese punto, guardar en el contexto al leer (clave nueva `ocr_source`) y borrarla junto con las demás claves de la orden.
- [ ] **Step 4:** suite verde. **Step 5: Commit** `feat(ocr): mensajes de fallo útiles, aviso antes del asesor y motivo del rechazo`.

### Task 4: «ayuda» deja de escalar

**Files:** Modify `internal/statemachine/interceptors.go` (`escalationKeywords` ~273, interceptor ~286); nuevo interceptor en el mismo archivo y su registro donde se registran los interceptores. Test: `internal/statemachine/interceptors_test.go`.

**Interfaces:** Produces `func HelpWordInterceptor() Interceptor`.

- [ ] **Step 1: Tests que fallan.**
  - «necesito ayuda para agendar» en ASK_CLIENT_TYPE → el interceptor de escalación NO intercepta.
  - «ayuda» / «Ayuda!» / « ayuda. » en MAIN_MENU y OUT_OF_HOURS_MENU → `StateShowHelp` (mismo resultado que la fila `ayuda`), con evento `menu_selected` `{"option":"ayuda"}`.
  - «ayuda» en un paso interactivo con `CtxLastBotMsg` → reenvía ese texto + «\n\nSi prefieres hablar con un asesor, escribe *asesor*.», queda en el mismo estado y NO incrementa `RetryCount`; sin `CtxLastBotMsg` → no intercepta.
  - En ESCALATED, ESCALATE_TO_AGENT, TERMINATED o con postback → no intercepta.
  - «asesor», «quiero un agente», «humano» siguen escalando; `IsEscalationKeyword("ayuda") == false`.
- [ ] **Step 2:** FAIL. **Step 3: Implementar** (quitar `"ayuda"` del mapa; el nuevo interceptor normaliza minúsculas, recorta y quita signos `.,;:!?¡¿`, y actúa solo si queda exactamente `ayuda`; registrarlo junto al de escalación).
- [ ] **Step 4:** suite verde. **Step 5: Commit** `feat(flujo): «ayuda» muestra la guía o repite la pregunta en vez de escalar`.

### Task 5: Texto libre en menú principal, tipo de cliente y número de entidad

**Files:** Modify `internal/statemachine/handlers/greeting.go` (MAIN_MENU ~54-63 y el switch ~452), `internal/statemachine/handlers/entity_management.go` (ASK_CLIENT_TYPE ~93-130, ASK_ENTITY_NUMBER ~288-341). Test: `greeting_test.go`, `entity_management_test.go`.

- [ ] **Step 1: Tests que fallan.**
  - MAIN_MENU: «quiero agendar una cita» → igual que la fila `agendar`; «resultados» → `resultados`; «mis citas» / «cancelar» → `consultar`; «dónde quedan» → `ubicacion`; «queja» → `siau`; «imagenes» sin `IMAGING_RESULTS_URL` → NO se traduce (comportamiento de hoy); texto con dos coincidencias distintas («agendar resultados») → como hoy.
  - ASK_CLIENT_TYPE: «eps» → `ct_2`; «Particular» → `ct_1`; «medicina prepagada» → `ct_3`; «régimen especial» → `ct_4`; «arl» → `ct_5`; «póliza» → `ct_6`; «sanitas» → como hoy (no se traduce).
  - ASK_ENTITY_NUMBER: «no sé» / «otra» / «no aparece» / «ninguna» / «eps» / «particular» → re-muestra la lista con el texto de ayuda, sin incrementar `RetryCount`, y marca `entity_help_shown`; la segunda vez en el mismo paso → reintento normal.
- [ ] **Step 2:** FAIL. **Step 3: Implementar.** Tablas de palabras (minúsculas, sin tildes, comparación por palabra o frase completa):
  - MAIN_MENU: `agendar|agenda|cita|citas nueva|programar` → `agendar`; `resultado|resultados` → `resultados`; `imagen|imagenes` → `imagenes`; `mis citas|citas programadas|consultar|cancelar|confirmar|reprogramar` → `consultar`; `ubicacion|direccion|donde quedan|donde estan` → `ubicacion`; `siau|queja|reclamo|sugerencia|peticion|felicitacion` → `siau`; `medicamento|medicamentos` → `medicamentos`. Solo filas presentes en el menú mostrado; «mis citas» gana sobre «cita» (frase más larga primero).
  - ASK_CLIENT_TYPE: `particular`→1; `eps`→2; `prepagada|medicina prepagada`→3; `regimen especial|especial`→4; `arl`→5; `poliza`→6.
  - Ayuda de entidad: «No encontré esa respuesta en la lista 🙂. Busca el *número* de tu entidad en la lista y escríbelo. Si tu entidad no aparece, escribe *asesor*.»
- [ ] **Step 4:** suite verde. **Step 5: Commit** `feat(flujo): entender texto simple en el menú, el tipo de cliente y la entidad`.

### Task 6: Elegir horario — lista al escribir texto y «Ninguno me sirve»

**Files:** Modify `internal/statemachine/handlers/slots.go` (`showSlotsHandler` ~1036-1100, `slotListText` ~930, `offerWaitingListHandler` ~1300, menú de retorno de SHOW_SLOTS). Test: `slots_test.go`.

- [ ] **Step 1: Tests que fallan.**
  - Texto no numérico en SHOW_SLOTS → la respuesta es `slotListText(...)` completo (empieza por «Horarios disponibles para») y sigue en SHOW_SLOTS.
  - `slotListText` con 5 horarios: «6. Ver más horarios» y «7. Ninguno me sirve»; con 3 horarios: «4. Ninguno me sirve».
  - Elegir «Ninguno me sirve» → `StateOfferWaitingList`, contexto `wl_offer_reason=none_fit`, texto «¿Quieres que te avisemos si se libera otro horario para *<cups>*?» con botones «Sí, avisarme» (`wl_yes`) / «No, gracias» (`wl_no`); el re-prompt de OFFER_WAITING_LIST con `none_fit` usa ese mismo texto (no «No hay horarios disponibles…»).
  - Un número mayor que la última opción sigue siendo inválido.
- [ ] **Step 2:** FAIL. **Step 3: Implementar** (la opción es la última, N+1 o N+2; `wl_offer_reason` se borra al salir de OFFER_WAITING_LIST; el menú de retorno del agente para SHOW_SLOTS gana la opción «Ninguno me sirve»).
- [ ] **Step 4:** suite verde. **Step 5: Commit** `feat(horarios): repetir la lista al escribir texto y ofrecer «Ninguno me sirve»`.

### Task 7: Bird — no asignar a un asesor ausente

**Files:** Modify `internal/bird/client.go` (`pickLeastLoadedAgent` ~2049). Test: `client_test.go`.

- [ ] **Step 1: Tests que fallan.** `pickLeastLoadedAgent` con solo asesores no `available` del equipo → `nil`; con uno `available` → ese (el de menor carga); el flujo de asignación con `nil` prueba el equipo de respaldo y, si tampoco, asigna solo al equipo (test existente o nuevo con `httptest`).
- [ ] **Step 2:** FAIL. **Step 3:** quitar `bestFallback`. **Step 4:** suite verde. **Step 5: Commit** `fix(bird): no asignar escalaciones a asesores ausentes`.

### Task 8: Bird — el «sin atender» cuenta horario de atención (tope 20 h)

**Files:** Modify `internal/config/business_hours.go` (método nuevo), `internal/session/manager.go` (no-show ~668-684 y recordatorios ~695-770; recibe el horario por las deps del checker). Test: `business_hours_test.go`, `manager_test.go` (o el test del checker existente).

**Interfaces:** Produces `func (b BusinessHours) OpenDuration(from, to time.Time) time.Duration` (suma de los tramos abiertos entre `from` y `to`, con festivos; `to<=from` → 0).

- [ ] **Step 1: Tests que fallan.**
  - `OpenDuration`: lunes 17:00→18:30 = 60 min (cierra 18:00); viernes 17:30→sábado 08:00 = 30+60 min; sábado 11:00→lunes 08:00 = 60+60 min; festivo = 0.
  - No-show Bird: escalación lunes 09:00 sin respuesta → dispara a las 14:00 (300 min abiertos); escalación lunes 17:00 → NO dispara a las 22:00, dispara martes 11:00; escalación sábado 11:00 con último mensaje del paciente sábado 11:00 → dispara a las 20 h de reloj (domingo 07:00), no el lunes.
  - Recordatorios Bird: cuentan minutos abiertos (75/150/225) con el mismo tope.
  - Sesiones `nectar:*`: sin cambios (siguen exentas).
- [ ] **Step 2:** FAIL. **Step 3: Implementar.** Ventana abierta = `OpenDuration(anchor, now)`; condición de no-show = (`OpenDuration(escalationAnchor, now) >= noShowWindow` y `OpenDuration(lastPatientMsg, now) >= noShowWindow`) **o** (`now.Sub(lastPatientMsg) >= time.Duration(config.DefaultQueueMaxWaitMin)*time.Minute`). Sin horario cableado (tests viejos) = comportamiento de reloj de hoy. `TESTING_ALWAYS_OPEN` = reloj de hoy.
- [ ] **Step 4:** suite verde. **Step 5: Commit** `fix(escalaciones): el «sin atender» de Bird cuenta el horario de atención`.

### Task 9: Documentación

**Files:** Modify `CLAUDE.md` (sección ROBUSTEZ: una línea por cambio — contactos username/BSUID en la escalación, CUPS con modificador, «ayuda», texto libre, «Ninguno me sirve», asignación sin ausentes, reloj del no-show).

- [ ] **Step 1:** escribir las líneas (español, concisas, con nombres de función). **Step 2:** commit `docs: reducción de escalaciones en CLAUDE.md`.
