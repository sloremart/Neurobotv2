# KPIs parte 1: período común, conversión oficial, metas y oportunidad de cita — diseño

Fecha: 2026-11-29. Repos: neuro-dashboard (principal) y Neurobotv2 (un endpoint de SIESA). Rama `feat/kpi-periodo` en
ambos, desde `feat/migracion-nectar`.

## Por qué

El dueño quiere que el dashboard sirva para decidir mes a mes. Hoy no sirve bien para eso:
- casi todas las páginas muestran «últimos 7/14/30 días» fijos;
- algunas mezclan el día elegido con 30 días fijos;
- hay tres «conversiones» que no cuadran;
- las metas están sueltas en el código.

Además falta el indicador de calidad que más pesa ante las EPS: la **oportunidad de la cita**.

Esta es la parte 1 de un programa que debe cubrir, al final, todo lo que se propuso en el análisis del 2026-11-29:
- **Parte 2, panel de dirección:** demanda sin atender frente a capacidad, ingresos protegidos y horas de asesor
  ahorradas.
- **Parte 3, vistas de detalle:** entidad/contrato, inasistencias por especialidad/entidad/canal, demanda por hora y cola
  de Néctar.

El costo por cita está descartado. Los datos nuevos en el bot (satisfacción, motivo de cancelación, confianza del OCR)
quedan como deuda técnica.

## Decisiones del dueño

1. Conversión oficial = **de intención, por conversaciones** (opción A, 2026-11-29): conversaciones que terminaron en
   cita ÷ conversaciones que entraron a agendar. No pasa del 100 % y la meta de 30 % conserva su sentido. Junto a ella,
   una línea de verificación con SIESA: «de las citas que el bot dice haber dado, X % están en SIESA» (sale de la
   conciliación que ya existe). La versión «citas en SIESA ÷ pacientes» se descartó: SIESA cuenta citas, no pacientes,
   una orden con varios CUPS da varias citas y unir cita con conversación exigiría cruzar documentos. La conversión
   «real» (÷ todas las conversaciones iniciadas por el paciente) y la «bruta» quedan como detalle, con su nombre
   explícito.
2. **Selector de período común** en las páginas principales (enfoque 1), no una página mensual aparte ni solo el
   informe.
3. **Metas configurables.** Todas las metas, también la de oportunidad, se cambian sin tocar código. El dueño no sabe si
   hay metas pactadas con las EPS: la oportunidad se construye igual, con una meta inicial propuesta que se ajusta
   cuando se conozcan las de los contratos.

## Enfoques considerados

1. **Selector común** (elegido): arregla la mezcla de períodos de raíz.
2. Página mensual nueva: rápida, pero deja las contradicciones y duplica el panel de la parte 2.
3. Solo el informe descargable: no cambia lo que se ve en pantalla.

## Alcance

### A. Selector de período común
- **Componente compartido** en la cabecera de las páginas principales.
  - Modo **Día** (fecha) o **Mes** (◀ mes ▶). El mes en curso cuenta hasta hoy.
  - Muestra contra qué se compara: el día anterior o el mes anterior.
  - El período elegido se recuerda al cambiar de página (estado global del frontend; en la URL si es barato).
- **Páginas:** Resumen, Conversión, Sesiones, Citas (Agendamiento), Escalación, Notificaciones, Lista de espera, OCR,
  Pacientes, Recuperación IA, Recuperación de cupos y Operación SIESA (salvo «Ocupación próximos 14 días» y
  «Próximas citas», que miran al futuro y siguen igual, rotuladas así).
  - Fricción ya tiene su selector de mes: se pasa al componente común.
  - Agenda, Catálogo, Tickets y Sistema no cambian.
- **Backend:** cada consulta que hoy recibe `days` acepta `from`/`to` (YYYY-MM-DD, `to` exclusivo, hora de Colombia como
  el resto). `days` se mantiene por compatibilidad (Informes y exportaciones lo usan). Las consultas de SIESA que pasan
  por el bot reciben el mismo rango.
- **Variación:** el frontend pide el mismo rango del período anterior y pinta la variación en las tarjetas principales
  (▲/▼ con color según si subir es bueno o malo para ese indicador).
- **Mismo período en toda la página:** ningún bloque usa una ventana distinta a la elegida. Las series diarias muestran
  los días del período. Las excepciones a futuro van rotuladas.

### B. Una conversión oficial
- En Resumen y Conversión la tarjeta principal es «Conversión de intención» con su meta, y debajo la línea de
  verificación con SIESA del mismo período.
- «Conversión real» y la antigua «bruta» pasan a detalle con nombre y fórmula en el texto de ayuda (no se borran).
- Que el número sea el mismo en todas las páginas para el mismo período.

### C. Metas en un solo lugar
- Un archivo de configuración del backend con, por indicador:
  - clave;
  - meta y umbral de alerta;
  - si subir es bueno o malo.
- Se sirven con `GET /api/targets`.
- Las páginas e Informes las leen de ahí; se borran los números escritos en las páginas.
- Valores iniciales: los que ya usa el código (conversión de intención 30/20, confirmación de recordatorios 60/45,
  inasistencia 8/12, pérdida real 9/12, mensajes sin respuesta 200/500, conversión real 15, registro exitoso 80,
  escalaciones atendidas 80, fricción real 15/30). Oportunidad: ver D.
- Cada meta se puede sobrescribir con una variable de entorno del dashboard (p. ej. `TARGET_OPORTUNIDAD_CONSULTA=15`),
  así se cambia en el `.env` y se reinicia, sin desplegar código. Variable vacía = vale el archivo; valor inválido = vale
  el archivo + aviso en el arranque.
- Una meta puede quedar **sin valor**: la tarjeta muestra el número y su variación, sin color de meta ni «% dentro de la
  meta».
- Editarlas desde la pantalla queda fuera.

### D. Oportunidad de la cita
- **Fuente: SIESA, todas las citas de Neuro** (bot y asesores), por endpoint nuevo del bot
  `GET /api/internal/siesa/oportunidad?from&to`, en solo lectura como los demás de SIESA.
- **Definición:** días calendario entre la solicitud y la fecha asignada (`DATEDIFF(DAY, base, fecha)`).
  - La base es `fecha_solicitud`; si la cita trae `fecha_usuario_desea_cita` posterior a la solicitud, se mide desde esa
    fecha (el paciente pidió una fecha más tarde).
  - Citas con `fecha_solicitud` en el período, cualquier estado salvo las anuladas por error si SIESA las distingue
    (lo comprueba el plan).
- **Meta (configurable, ver C):** dos metas en días, una por tipo de cita. Valores iniciales propuestos, a falta de los
  pactados con las EPS: **consultas de especialista ≤ 15 días** (asuntos 1, 7, 8, 9, 10, 11) e **imágenes y
  procedimientos ≤ 10 días** (los demás). Cada cita se compara con la meta de su tipo.
- **Resultado:** promedio y mediana de días, y % dentro de la meta. Desglosado por:
  - especialidad (mismo mapa asunto → especialidad que Fricción, en un solo sitio del dashboard);
  - entidad (contrato → alias);
  - bot vs. asesores (`cod_user_asigna_cita` = usuario del bot).
- **Pantalla:**
  - una tarjeta «Oportunidad de cita» en Resumen con su meta y variación;
  - un bloque en Citas con tablas por especialidad y por entidad, cada fila con bot y asesores lado a lado.

### Decisiones del diseñador (tras la revisión; el dueño puede corregirlas)
1. **Oportunidad, citas canceladas:** se excluyen las de `estado='C'`, igual que el informe de inasistencias por
   antelación (SIESA no distingue «anulada por error»).
2. **Fecha deseada:** solo cuenta si cae entre `fecha_solicitud` y `fecha`. Vacía, de 1900 o fuera de ese rango se
   ignora. La base es entonces `fecha_solicitud`. El plan lo comprueba en `siesa_db`.
3. **Reprogramadas:** se acepta que una cita reprogramada mida desde su nueva solicitud. Queda escrito en la ayuda de la
   tarjeta.
4. **Entidad:** el nombre del contrato en SIESA (`contratos`). Los contratos sin nombre salen como «Contrato <código>».
5. **Consultas de SIESA con `dias`:** `slot-recovery` y `conciliacion` pasan a aceptar `from`/`to` en el bot, porque
   sus páginas siguen el período. `ocupacion` sigue mirando al futuro. El cambio en el bot es más que un endpoint.
6. **Tope del rango:** como mucho 92 días por consulta. Más es 400.
7. **Informes y exportaciones:** siguen con sus períodos propios. Solo leen las metas del archivo común.

## Fuera de alcance
- Partes 2 y 3 del programa (diseños propios después de esta).
- Editar metas desde la pantalla.
- Cambiar el reporte descargable más allá de leer las metas del archivo común.

## Restricciones
- Sin PII en respuestas nuevas (conteos, días, especialidades, entidades).
- SIESA solo lectura, por el bot, con el plazo y la conexión de solo lectura que ya usan los endpoints de analítica.
- No cambiar el flujo del bot.
- Tests: unitarios de rangos/variación/metas en el dashboard; integración build-tagged donde ya existe el patrón;
  endpoint de SIESA probado contra la copia local de SIESA (`siesa_db`).
- El `web/` del dashboard no se commitea. Push solo con autorización.

## Lo que queda al constructor
- El orden de migración de las páginas (puede ser en tandas).
- Cómo recordar el período entre páginas.
- Qué tarjetas de cada página llevan variación (las principales, no cada cifra).
