# Cierres hacia Néctar ante un límite o una caída

Fecha: 2026-12-26. Autorizado por el dueño (rama local, sin subir). Origen: Néctar pondrá cupos a las
peticiones del bot (`/close` 600/min con ráfaga 300; demás escrituras 600/100; lecturas 300/60) y responderá
429 con `Retry-After` de 1 a 5 s. No frena hasta que el bot reintente `/close` y el dueño lo autorice.

## Hoy
- `/close` no se reintenta: un 429, un 5xx o un corte deja la conversación abierta en Néctar para siempre.
- Los recordatorios sin respuesta vencen todos a las 19:59:00 y cada uno cierra por su lado (29 en un
  segundo el 21-dic).
- `/escalate` ignora `Retry-After`; tres de sus cuatro llamadores no reintentan nada.

## Decisiones
1. **Reintento de `/close`** (`nectar.CloseRetrier`, usado por `LineRouter.Close`, el único paso de todos los
   cierres). El primer intento y su error quedan como hoy; si el fallo es de transporte, 5xx o 429, se
   reintenta en segundo plano a los 5 s, 30 s, 2 min y 5 min (o `Retry-After` si es mayor), con hasta un 50 %
   más al azar para no volver todos juntos. Un 404 es cierre cumplido. No cuentan para el aviso URGENTE.
2. **Cierres repartidos**: cada recordatorio vence entre las 19:56 y las 19:59 según su clave (fijo por
   conversación, no al azar).
3. **`/escalate`**: ante 429 o 503 con `Retry-After` de hasta 10 s, el cliente espera eso y repite una vez.
   Vive en el cliente para servir a los cuatro llamadores; el bucle del paso de escalación sigue igual.

## Refutaciones
- *Un reintento tardío cierra una conversación que el paciente reabrió.* Antes de cada reintento se mira si la
  conversación está en uso (sesión activa o escalada, o aviso pendiente): en uso = se abandona. Si no se puede
  comprobar, no se cierra en ese intento. La sesión que sigue viva la cierra luego la inactividad.
- *Repartir después de las 19:59* dejaría pendings vivos fuera de la ventana de avisos; por eso es antes. Cuesta
  como mucho 3 minutos de un botón tardío.
- *Esperar turno al cerrar* (en vez de repartir) retendría el candado del teléfono.
- *Reintentar dentro del turno* también: por eso va en segundo plano.
- *Persistir los reintentos*: no. Un reinicio del bot en esos minutos los pierde, como hoy.
- *Reusar `RetryAfter(err)` con el 503* cambiaría los reintentos de `/messages`; `/escalate` lee la cabecera aparte.
- Peor caso de la escalación con `Retry-After: 10`: 33 s de un turno de 2 min.
