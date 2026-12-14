# Guía: llamadas entrantes de Bird sin el flujo

Diseño: `docs/superpowers/specs/2026-12-14-voz-bird-sin-flujo-design.md`.

## Encender el 300

Fuera del horario de atención, en la carpeta del bot en el servidor. El script no muestra claves.

1. `bash scripts/voz-bird-entrante.sh preparar <cola> <horario>`: escribe las variables en el `.env` (copia anterior en
   `.env.antes-voz`), incluida la opción de WhatsApp.
2. `docker compose up -d --build bot`. `/health` debe decir `"inbound_voice":"bot"`.
3. `bash scripts/voz-bird-entrante.sh registrar`: crea el aviso en Bird. Debe decir «Avisos registrados: 1».
4. Apagar el flujo del 300 en Bird. Mientras siga encendido, atiende el flujo.
5. Llamar, contestar, y en otra llamada oprimir 1.

Sin el paso 3 el bot igual atiende, pero tarda hasta 10 segundos más en contestar.

## La opción de WhatsApp (tecla 1)

1. La plantilla `seguir_cita_llamada` (`es_CO`) debe estar APROBADA en Meta. Antes de eso, dejar vacía la variable del paso 2.
2. En el `.env`: `VOICE_AGENT_TEMPLATE_PROJECT_ID=seguir_cita_llamada` y añadir
   `,seguir_cita_llamada=seguir_cita_llamada` al final de `NECTAR_TEMPLATE_NAMES`. `docker compose up -d bot`.
3. Llamar, oprimir 1, recibir el WhatsApp y tocar «Seguir con mi cita».

Para quitarla: dejar vacía `VOICE_AGENT_TEMPLATE_PROJECT_ID`. Los textos vuelven solos a los de antes.

## Volver al flujo

1. Encender el flujo del número en Bird.
2. `bash scripts/voz-bird-entrante.sh quitar` y `docker compose up -d bot`.

Con el bot caído basta el paso 1.

## Avisos por Telegram

- «asesor trabado «en llamada»»: el bot no pudo liberarlo solo; que pase a Ausente y vuelva a Disponible.
- «no se pudo contestar una llamada» o «Bird no hizo timbrar a los asesores»: si se repite, volver al flujo.
- «faltan variables»: el bot no está atendiendo; encender el flujo.

## Horario

Se cambia en Bird («Horario neurodx»); el bot lo toma en unos 5 minutos.
