#!/usr/bin/env bash
# Llamadas entrantes de Bird atendidas por el bot. Guía: docs/GUIA-VOZ-BIRD-SIN-FLUJO.md
#
#   preparar <cola> <horario>  escribe las variables en .env (crea la clave del aviso si falta; nunca la muestra)
#   registrar                  crea en Bird el aviso voice.inbound del canal de voz, con esa misma clave
#   estado                     dice qué hay puesto, sin valores
#   quitar                     borra el aviso y apaga BIRD_INBOUND_ENABLED (después: docker compose up -d bot)
set -euo pipefail
cd "$(dirname "$0")/.."
ENV_FILE="${ENV_FILE:-.env}"
URL="${WEBHOOK_URL:-https://app.colibrixa.com/api/webhooks/bird/voice-inbound}"
API="${BIRD_API_BASE:-https://api.bird.com}"
TEMPLATE=seguir_cita_llamada

get() { sed -n "s/^$1=//p" "$ENV_FILE" | tail -n 1 | sed -E 's/[[:space:]]+#.*$//; s/\r$//; s/[[:space:]]+$//; s/^"(.*)"$/\1/'; }

put() { # put CLAVE VALOR: cambia la línea o la añade
  if grep -q "^$1=" "$ENV_FILE"; then
    sed -i "s|^$1=.*|$1=$2|" "$ENV_FILE"
  else
    [ -z "$(tail -c 1 "$ENV_FILE")" ] || echo >> "$ENV_FILE"
    echo "$1=$2" >> "$ENV_FILE"
  fi
}

need() { [ -n "$(get "$1")" ] || { echo "Falta $1 en $ENV_FILE" >&2; exit 1; }; }

# La clave va por la entrada estándar: en los argumentos la vería cualquiera con `ps`.
bird() { # bird MÉTODO RUTA [CUERPO]
  {
    echo "header = \"Authorization: AccessKey $(get BIRD_API_KEY_VOICE)\""
    [ $# -lt 3 ] || printf 'header = "Content-Type: application/json"\ndata = "%s"\n' "$(printf '%s' "$3" | sed 's/\\/\\\\/g; s/"/\\"/g')"
  } | curl -sS --fail-with-body -m 30 -X "$1" -K - "$API/workspaces/$(get BIRD_WORKSPACE_ID)/$2"
}

# ids de los avisos voice.inbound que apuntan a este servidor
hooks() {
  bird GET 'webhook-subscriptions?limit=100' | sed 's/{"id":"/\n&/g' |
    grep -F '"voice.inbound"' | grep -F "\"$URL\"" | sed -E 's/^\{"id":"([^"]+)".*/\1/' || true
}

remove_hooks() { for id in $(hooks); do bird DELETE "webhook-subscriptions/$id" > /dev/null; echo "Aviso anterior borrado"; done; }

case "${1:-}" in
  preparar)
    [ $# -eq 3 ] || { echo "uso: $0 preparar <cola> <horario>" >&2; exit 1; }
    for k in BIRD_VOICE_CHANNEL_ID BIRD_API_KEY_VOICE BIRD_WORKSPACE_ID; do need "$k"; done
    # solo la primera vez: repetir el paso no debe pisar la copia buena
    [ -e "$ENV_FILE.antes-voz" ] || (umask 077; cp "$ENV_FILE" "$ENV_FILE.antes-voz")
    put BIRD_INBOUND_CHANNEL_IDS "$(get BIRD_VOICE_CHANNEL_ID)"
    put BIRD_INBOUND_QUEUE_ID "$2"
    put BIRD_INBOUND_HOURS_ID "$3"
    [ -n "$(get BIRD_INBOUND_WEBHOOK_SECRET)" ] || put BIRD_INBOUND_WEBHOOK_SECRET "$(openssl rand -hex 32)"
    names="$(get NECTAR_TEMPLATE_NAMES)"
    case ",$names," in *",$TEMPLATE="*) ;; *) put NECTAR_TEMPLATE_NAMES "${names:+$names,}$TEMPLATE=$TEMPLATE" ;; esac
    put VOICE_AGENT_TEMPLATE_PROJECT_ID "$TEMPLATE"
    put BIRD_INBOUND_ENABLED true
    echo "Listo. Copia del .env anterior: $ENV_FILE.antes-voz"
    ;;
  registrar)
    for k in BIRD_INBOUND_WEBHOOK_SECRET BIRD_INBOUND_CHANNEL_IDS BIRD_API_KEY_VOICE BIRD_WORKSPACE_ID; do need "$k"; done
    remove_hooks
    for ch in $(get BIRD_INBOUND_CHANNEL_IDS | tr ',' ' '); do
      bird POST webhook-subscriptions "{\"service\":\"channels\",\"event\":\"voice.inbound\",\"url\":\"$URL\",\"signingKey\":\"$(get BIRD_INBOUND_WEBHOOK_SECRET)\",\"eventFilters\":[{\"key\":\"channelId\",\"value\":\"$ch\"}]}" > /dev/null
    done
    echo "Avisos registrados: $(hooks | grep -c .)"
    ;;
  estado)
    for k in BIRD_INBOUND_ENABLED VOICE_AGENT_TEMPLATE_PROJECT_ID; do echo "$k=$(get $k)"; done
    for k in BIRD_INBOUND_CHANNEL_IDS BIRD_INBOUND_QUEUE_ID BIRD_INBOUND_HOURS_ID BIRD_INBOUND_WEBHOOK_SECRET; do
      [ -n "$(get $k)" ] && echo "$k: con valor" || echo "$k: VACÍA"
    done
    echo "Avisos en Bird: $(hooks | grep -c . || true)"
    ;;
  quitar)
    remove_hooks
    put BIRD_INBOUND_ENABLED false
    echo "Apagado. Falta: docker compose up -d bot (con el flujo de Bird ya encendido)"
    ;;
  *) sed -n '2,8p' "$0"; exit 1 ;;
esac
