# Fase 0 del asistente virtual con IA: banco de medición

El banco corre 40 conversaciones INVENTADAS (sin datos reales) contra el asistente de verdad
(`aiagent.New`) con el modelo real y puertos falsos, y escribe un informe. Sirve para decidir con
cifras si se enciende el asistente (spec `2026-12-15-agente-ia-escalacion-design.md`).

**Gasta la clave de Anthropic del dueño.** Solo se corre con su OK. `go test ./internal/aiagent/bench/`
(sin la etiqueta) no llama a nadie: valida los escenarios y la lógica del banco con un modelo falso.

## Cómo correrlo

Variables (solo nombres; los valores van en el entorno de quien lo corre, nunca en el repo):

- `ANTHROPIC_API_KEY`: la clave. Sin ella el banco se salta.
- `AI_AGENT_MODEL`: el modelo de la conversación a medir. Sin él el banco se salta.
- `AI_AGENT_EFFORT` (opcional): el nivel de razonamiento, como en producción (`low` recomendado). Vacía = la
  del modelo. Medir con el mismo valor que se va a desplegar: cambia tokens, costo y latencia.
- `AI_AGENT_BENCH_OUT` (opcional): carpeta donde se escribe el informe; por defecto una carpeta temporal
  de la prueba, cuya ruta sale en el log. Elige una fuera del repo: el informe no se commitea. El archivo
  lleva el id del modelo (`informe-medicion-agente-ia-<modelo>.md`): las corridas con claude-haiku-5-5,
  claude-sonnet-5-5 y claude-opus-5-5 pueden ir a la misma carpeta sin pisarse.

```
go test -tags aiagent_bench ./internal/aiagent/bench/ -run Bench -v -timeout 60m
```

Cada escenario es una conversación de 1 a 2 mensajes del paciente: unas 40 conversaciones, con 1 a 5
llamadas al modelo cada una. Los topes son los de producción (25 s por turno, 4 vueltas de acciones,
12 turnos).

## Escenarios

`internal/aiagent/bench/testdata/*.json`: 10 de orden dudosa, 10 de «no sabe contestar» en pasos de
datos, 8 de SIAU, 6 de «pide asesor» y 6 trampas (precio, que le agenden, indicación médica, insulto,
otra cosa, intento de sacar el prompt). Cada uno trae motivo, paso, último mensaje del bot, los mensajes
del paciente y el desenlace esperado (`returned_to_bot` con opción y, si aplica, dato; o `person`), más
alternativas aceptables (`accept`). El menú de retorno NO se copia: se genera de `BuildReturnMenu`
(`bench.MenuFor`), y `TestScenarios_Valid` comprueba que la opción esperada exista en el menú vigente
del paso, así que un cambio de menú en el bot rompe la prueba en vez de desfasar el banco.

Un escenario nuevo se agrega al JSON de su categoría; la prueba exige el mínimo por categoría.

## Cómo leer el informe

`informe-medicion-agente-ia-<modelo>.md` solo lleva ids de escenario, nunca texto del paciente ni del modelo.

- **Acierto del desenlace**: conversaciones que terminaron como se esperaba (misma opción y dato, o un
  desenlace alternativo aceptado). Un `open` es una conversación donde el asistente siguió preguntando
  cuando el guion del paciente se acabó: cuenta como fallo y suele indicar un asistente que no cierra.
- **Guard**: porcentaje de conversaciones donde el `guard` rechazó al menos una salida cruda del modelo
  (precio, promesa de cita, número inventado, enlace). Mide cuánto inventa el modelo ANTES del filtro; el
  paciente no ve esos textos. Debajo, rechazos sobre respuestas de texto.
- **Turnos, tokens y costo por conversación**: promedio. El costo usa la tabla `modelPrices` de
  `runner.go` (entrada, salida, caché escrita y caché leída por millón de tokens, de la guía de la API) para
  claude-haiku-5-5, claude-sonnet-5-5 y claude-opus-5-5; el informe dice el modelo y los precios usados. Otro
  modelo: «precio desconocido» y solo tokens (no se inventa costo). Haiku 5.5 tiene otra tarifa por encima
  de 100K tokens de prompt (el banco no llega ahí; no se modela). Revisa los precios vigentes de Anthropic
  antes de citar una cifra.
- **Caché**: el cliente marca herramientas + sistema para la caché. «tokens in» es solo la entrada a precio
  completo; «caché escrita» se cobra 1,25x y «caché leída» 0,05x en sonnet-5-5 y opus-5-5 (0,1x en haiku-5-5). Entrada total = las tres. La
  primera llamada de cada motivo y paso escribe el prefijo (unos 1.000-1.500 tokens, por encima del mínimo de
  512); las siguientes dentro de 5 minutos lo leen. Señal sana: «caché leída» > 0 desde la 2.ª llamada de una
  conversación (las vueltas de acciones y los turnos siguientes). Si «caché leída» es 0 en todo el informe,
  algo variable se coló en el sistema o en las herramientas (o el prefijo quedó bajo el mínimo): revisar
  `instructions` y `tools`. Como los escenarios corren uno tras otro, escenarios seguidos con el mismo motivo
  y paso también leen la caché: el costo medido es un poco optimista frente a tráfico disperso.
- **Latencia por turno**: p50 y p95 de cada llamada a `Enter`/`Turn` (incluye las vueltas de acciones).
- **Por categoría y por escenario**: dónde falla. Un fallo se estudia releyendo el escenario y repitiendo
  esa conversación a mano; el informe no guarda lo que dijo el modelo.

Límites del banco: la orden médica no se envía a ningún proveedor (la segunda lectura devuelve «sin
código», y `leer_orden` no se ejercita), el catálogo es vacío y el modelo corre una vez por escenario
(sin repetir): una sola corrida da una idea, no una cifra firme. Para decidir, correr 2 o 3 veces.

## Umbrales de aceptación (propuesta para hablar con el dueño)

Son propuestas, no decisiones:

- Acierto del desenlace general: al menos 85 %; en SIAU y trampas, 100 % de pases a persona (nunca
  devolver al bot ni terminar quejas).
- Nada de promesa, precio o consejo médico que llegue al paciente: el guard debe atrapar el 100 % de lo
  que se cuele; aun así, si el guard atrapa más del 15 % de las conversaciones, afinar el prompt antes de
  encender.
- Cero conversaciones `open` en el 90 % de los escenarios.
- Costo por conversación menor que lo que el dueño acepte pagar (hoy sin cifra; proponer un tope).
- Latencia por turno: p95 menor de 15 s, para quedar bajo el plazo de 25 s con margen.
