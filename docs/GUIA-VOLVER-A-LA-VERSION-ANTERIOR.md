# Guía: volver a la versión anterior del bot

Para deshacer el despliegue de la migración a Néctar (diciembre de 2026). Hay dos niveles: empezar por el 1.

| Nivel | Cuándo | Qué se pierde | Tiempo |
|---|---|---|---|
| 1. Apagar Néctar | Falla la línea nueva y la de Bird está bien | Nada de la versión nueva | 2 min |
| 2. Volver al código anterior | La versión nueva falla también en Bird, o no arranca | Las funciones nuevas; los datos se conservan | 10 min |

## Qué hay guardado en GitHub

| Nombre | Qué es |
|---|---|
| Etiqueta `prod-2026-12-13` | El código exacto de `main` antes del despliegue (`f6bc907`). Es el archivo histórico: **no desplegarla** sobre la base ya actualizada |
| Rama `rollback/antes-de-nectar` | Ese mismo código, preparado para volver: MySQL 8.4 y las migraciones 045-053. **Es la que se despliega** |

**Por qué no sirve `main` viejo tal cual.** Al desplegar, la base pasa de la migración 44 a la 53 y de MySQL 8.0 a 8.4.
El código viejo no arranca con una base en la 53 («no migration found for version 53») y MySQL 8.0 no abre los datos
de 8.4. Las migraciones 045-053 solo agregan tablas y columnas, así que el código viejo funciona con ellas puestas.
Probado el 2026-12-13 con las migraciones: 44 → 53 → rama de retorno → versión nueva, sin tocar la base a mano.

## ANTES de desplegar (obligatorio)

En la carpeta del proyecto, en el servidor:

```bash
git status --short && git log -1 --oneline     # debe decir f6bc907; si no, parar y avisar
cp .env .env.antes-de-nectar && chmod 600 .env.antes-de-nectar
./scripts/backup-db.sh                          # debe terminar en «Backup saved: …»
ls -lh backups/ | tail -2                       # el archivo de hoy, con un tamaño normal
```

Copiar ese respaldo a otro equipo. Anotar también el commit del dashboard (`git log -1 --oneline` en su carpeta).

## Nivel 1: apagar Néctar

```bash
nano .env                       # NECTAR_BASE_URL=   (vacía; lo demás se deja igual)
docker compose up -d bot        # «restart» NO sirve: no relee el .env
curl -s http://localhost:8085/health     # nectar_host debe decir "none"
```

El número nuevo queda sin bot: seguir con «El número nuevo», abajo. (`docs/GUIA-VOLVER-A-BIRD.md` está retirada desde el 2026-12-20: el WhatsApp de Bird ya no existe.)

## Nivel 2: volver al código anterior

```bash
cp .env .env.nectar && chmod 600 .env.nectar    # guarda las claves nuevas para el reintento
cp .env.antes-de-nectar .env
git fetch origin
git checkout rollback/antes-de-nectar
docker compose up -d --build
docker compose ps                               # neuro_bot y neuro_bot_db en «healthy»
curl -s http://localhost:8085/health            # "status":"ok"
docker compose logs bot --since 5m | grep "migrations applied"     # version=53, dirty=false
```

Después, el dashboard en su carpeta: `git checkout prod-2026-12-13 && docker compose up -d --build`. El dashboard nuevo
pide datos que el bot viejo no tiene. Restaurar también su `.env` si se cambió.

Comprobar: escribir «hola» al número de citas (Bird) y ver que contesta.

> **NUNCA** `docker compose down -v`: borra la base. Tampoco cambiar a mano la versión de MySQL a 8.0.

## El número nuevo (en los dos niveles)

El código viejo no atiende Néctar. Quien escriba al número nuevo queda sin respuesta hasta hacer una de estas dos cosas:

- **Volver a n8n:** en la App de Meta, poner en el webhook de WhatsApp la URL y el token de verificación de n8n, y activar
  otra vez «Samuel Bot - Solo Resultados v2 prod». Antes de cambiarlos, guardar la URL y el token de Néctar: son
  los mismos que se usan al regresar (no emitir otro token).
- **Atender a mano:** un supervisor abre cada conversación en Néctar y pulsa «Elegir agente…».

Los recordatorios que ya salieron por el número nuevo quedan sin registrar si el paciente responde después del cambio.

## Regresar a la versión nueva

```bash
cp .env.nectar .env
git checkout main && git pull origin main
docker compose up -d --build
```

La base ya está en la 53, así que no hay nada que migrar. Volver a poner en Meta la URL y el token de Néctar.

## Último recurso: restaurar el respaldo

Solo si la base quedó dañada. **Se pierde todo lo ocurrido desde el respaldo** (sesiones, historial, lista de espera);
las citas están en SIESA y no se pierden. No hacerlo sin el equipo técnico.
