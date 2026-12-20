# Plan de paso a Néctar (salida a producción)

Runbook de la salida a producción con Néctar: qué pasa con cada canal, qué configura Colibrixa en el bot y en Néctar,
y qué hace el equipo de tecnología de Neuro en n8n, Chatwoot y la API de resultados. Acordado con el dueño el
2026-11-30. La versión para entregar a Neuro (formato Colibrixa) vive fuera del repo; este archivo es la referencia
técnica. Nunca poner aquí valores de secretos ni números de teléfono.

## Los dos números de WhatsApp

| Nombre en este plan | Qué número es | Hoy |
|---|---|---|
| **Canal nuevo** | El número de resultados que atiende el chatbot de n8n («Samuel Bot - Solo Resultados v2 prod») | n8n + Chatwoot |
| **Canal principal actual** | El número de citas | Bird |

## Etapas

| Momento | Canal nuevo | Canal principal actual (Bird) | Asesores |
|---|---|---|---|
| Día 0 (salida) | Entra a Néctar como línea principal del bot. Por aquí salen TODAS las plantillas (recordatorios, confirmaciones, lista de espera) | Sigue en Bird, atendido por el bot; el saludo antepone el anuncio de la línea nueva | WhatsApp repartido: unos en Néctar (canal nuevo) y otros en Bird (canal principal). Voz en Bird |
| Día +7 | Igual | Pasa a Néctar como **segunda línea** del mismo bot (línea vieja); sigue el anuncio | WhatsApp: todos en Néctar, una sola bandeja para los dos números. Voz en Bird |
| ≤ 4 meses | Igual | Igual | La voz también pasa a Néctar (todo en un lugar, con una bandeja a la medida de Neuro) |

- El IVR de recordatorio (13:00) sigue por Bird Voice hasta que migre la voz, o antes por Telnyx con `IVR_PROVIDER=telnyx`
  (`docs/GUIA-TELNYX.md`).
- La semana con asesores en los dos lados es obligatoria: cada número escala a SU plataforma (canal nuevo → Néctar;
  canal de Bird → bandeja de Bird). Un lado sin asesores deja a sus pacientes sin atención (el bot desvía con «no hay
  asesores»).

## Configuración del bot por etapa (Colibrixa)

Solo el `.env` de producción (nunca en el repo). Cada cambio se aplica con `docker compose up -d bot`.

| Variable | Día 0 | Día +7 | Notas |
|---|---|---|---|
| `NECTAR_BASE_URL`, `NECTAR_SERVICE_KEY`, `NECTAR_NOTICE_SECRET`, `NECTAR_REQUEST_SECRET` | Puestas | Igual | Clave de CUENTA de Néctar (la global detiene informes y festivos) |
| `NECTAR_CHANNEL_ID`, `NECTAR_TEMPLATE_NAMES` | Canal nuevo y sus plantillas | Igual | Las plantillas tienen que estar aprobadas en Meta para el canal nuevo, con los botones exactos (`internal/notifications/template_buttons.go`) |
| `NEW_LINE_ANNOUNCEMENT` | Texto del anuncio | Igual | Sale en Bird y en la línea vieja de Néctar, nunca en la principal |
| `NECTAR_TEAM_BY_GROUP` | `imagenes:8,neuro:8,callcenter:8` | Igual | `,siau:7` solo cuando el equipo 7 tenga asesores y el canal asociado (si no, Néctar deja el caso en su cola vacía) |
| `AGENTS_SOURCE` | `bird` | `nectar` | Informe de agentes; con todos los de WhatsApp en Néctar va `nectar` |
| `NECTAR_LEGACY_SERVICE_KEY`, `NECTAR_LEGACY_CHANNEL_ID` | Vacías | Puestas (las dos) | Línea vieja. `notice_url` del `channel_bot` de la vieja = `https://app.colibrixa.com/api/webhooks/nectar/legacy`. Ver CLAUDE.md («Línea vieja») |
| `NECTAR_SCHEDULE_ENABLED` | `false` | `false` | Encender solo cuando los equipos tengan horario en Néctar |
| `RESULTS_API_URL` | `http://192.168.1.211:8095` | Igual | API de resultados de estudios (`neurodx-frontend`) |
| `RESULTS_HASH_SECRET` | `openssl rand -hex 32` | Igual | Vacía = flujo de resultados apagado |
| `RESULTS_PDF_ENABLED` | `true` | Igual | Lote 11 de Néctar ya desplegado; avisos de entrega (`delivery_notices`) apagados, el bot no los usa aún |
| `RESULTS_API_KEY` | Vacía | La que entregue Neuro | Solo cuando Neuro le ponga clave a la API (después de apagar n8n) |
| `IMAGING_RESULTS_URL` | El enlace de Lumier que hoy manda n8n | Igual | Lumier corre en el servidor de prod de Neuro; no se pudo probar desde local |
| `AI_RECOVERY_MODEL` | `gpt-4.1-mini` (valor por defecto) | Igual | `gpt-4.1-nano` ya no existe (404) |

Vuelta atrás a Bird: ya no existe (guía retirada el 2026-12-20). Con la línea vieja armada, antes de quitar `NECTAR_LEGACY_*` hay que
desactivar o repuntar su `channel_bot` en Néctar.

## Néctar (Colibrixa)

Workspace 3 (Neurodx): equipo **8 «Callcenter-Neurodx»** (agenda todas las especialidades) y **7 «SIAU - Neurodx»**.
El 6 «Test team» es el de pruebas.

1. Antes del día 0: asociar el canal nuevo al equipo 8 y dar de alta a los asesores de WhatsApp de la primera semana.
2. Equipo 7: cargar los asesores de SIAU que entregue Neuro; asociarle el canal SOLO cuando tenga gente.
3. Día +7: alta de la línea vieja (segundo `channel_bot`, mismo secreto de ida), asociarla a los equipos y dar de alta
   al resto de asesores de WhatsApp.

La disponibilidad de Néctar (`GET …/availability`) es por canal, no por equipo; una sugerencia a un equipo asociado se
respeta aunque esté vacío.

## Tareas del equipo de tecnología de Neuro

| Paso | Cuándo |
|---|---|
| Confirmar que el servidor del bot llega a `192.168.1.211:8095` | Antes del día 0 |
| Entregar el enlace de Lumier que hoy manda n8n | Antes del día 0 |
| Entregar la lista de asesores de SIAU y definir qué asesores de WhatsApp van a Néctar y cuáles a Bird la primera semana | Antes del día 0 |
| Desactivar (no borrar) en n8n: el chatbot de resultados, «Re-engagement 24h» y «SIAU - Finalizar sesión». ENVIOAUTO (`neurodx-wa-send`) y GLPI se quedan | Día 0, justo después de mover el canal nuevo a Néctar |
| Cerrar la bandeja de Chatwoot del canal nuevo (revisar casos SIAU abiertos y exportar historial si hace falta) | Después de apagar n8n |
| Ponerle clave (`X-API-Key`) a la API de resultados y entregarla a Colibrixa por canal privado (recomendado) | Después de apagar n8n: si se activa antes, n8n falla porque no la manda |
| Mover a Néctar a los asesores de WhatsApp que seguían en Bird; los de voz siguen en Bird | Día +7 |

## Comprobación del día 0

- El canal nuevo responde con el bot (no n8n): resultados de estudios con PDF tras verificar documento y fecha de
  nacimiento; con fecha equivocada «Los datos no coinciden» y nada enviado.
- «Resultados imágenes» envía el enlace de Lumier y abre con datos móviles.
- «Atención al usuario» llega a un asesor en Néctar.
- El canal de Bird sigue atendiendo con el anuncio de la línea nueva; una escalación llega a un asesor de Bird.
- Un recordatorio sale por el canal nuevo.
- Agendar una CONSULTA (con su precio en SIESA) y una escalación con asesor: lo único de riesgo medio que no se probó
  en vivo en las pruebas del flujo completo del 2026-11-30.
