# Guía: llamadas entrantes de Bird sin el flujo

Diseño: `docs/superpowers/specs/2026-12-14-voz-bird-sin-flujo-design.md`.

## Encender (primero el 608, después el 300)

Fuera del horario de atención:

1. En el `.env` del servidor: `BIRD_INBOUND_ENABLED=true`, `BIRD_INBOUND_CHANNEL_IDS` (canal de voz; varios con
   coma), `BIRD_INBOUND_QUEUE_ID`, `BIRD_INBOUND_HOURS_ID` y `BIRD_INBOUND_WEBHOOK_SECRET` (`openssl rand -hex 32`).
2. `docker compose up -d bot`. `/health` debe decir `"inbound_voice":"bot"`.
3. Registrar en Bird el aviso `voice.inbound` (servicio `channels`) de ese canal hacia
   `https://app.colibrixa.com/api/webhooks/bird/voice-inbound`, con la misma clave. Un aviso por canal.
4. Apagar el flujo de ese número en Bird. Mientras siga encendido, atiende el flujo y el bot no toca la llamada.
5. Llamar y contestar.

Si el paso 3 falta, el bot igual atiende, pero tarda hasta 10 segundos más en contestar.

## La opción de WhatsApp (tecla 1)

1. La plantilla `seguir_cita_llamada` (`es_CO`) debe estar APROBADA en Meta. Antes de eso, dejar vacía la variable del paso 2.
2. En el `.env`: `VOICE_AGENT_TEMPLATE_PROJECT_ID=seguir_cita_llamada` y añadir
   `,seguir_cita_llamada=seguir_cita_llamada` al final de `NECTAR_TEMPLATE_NAMES`. `docker compose up -d bot`.
3. Llamar, oprimir 1, recibir el WhatsApp y tocar «Seguir con mi cita».

Para quitarla: dejar vacía `VOICE_AGENT_TEMPLATE_PROJECT_ID`. Los textos vuelven solos a los de antes.

## Volver al flujo

1. Encender el flujo del número en Bird.
2. `BIRD_INBOUND_ENABLED=false` y `docker compose up -d bot`.

Con el bot caído basta el paso 1.

## Avisos por Telegram

- «asesor trabado «en llamada»»: el bot no pudo liberarlo solo; que pase a Ausente y vuelva a Disponible.
- «no se pudo contestar una llamada» o «Bird no hizo timbrar a los asesores»: si se repite, volver al flujo.
- «faltan variables»: el bot no está atendiendo; encender el flujo.

## Horario

Se cambia en Bird («Horario neurodx»); el bot lo toma en unos 5 minutos.
