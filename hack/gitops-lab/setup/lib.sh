# Shared helpers for the lab scripts. Sourced, not run.
set -euo pipefail

LAB_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ENV_FILE="$LAB_DIR/.env"
touch "$ENV_FILE"
chmod 600 "$ENV_FILE"

# shellcheck disable=SC1090
set -a; . "$ENV_FILE"; set +a

: "${VESTA_PORT:=8092}"
: "${GITEA_URL:=http://localhost:3300}"        # from the Mac
: "${GITEA_ADMIN:=labadmin}"
: "${GITEA_ORG:=lab}"
: "${VESTA_URL:=http://localhost:$VESTA_PORT}"   # from the Mac
# The same Vesta API as seen from inside the kind network (Gitea, CI jobs).
: "${VESTA_URL_IN_NET:=http://host.containers.internal:$VESTA_PORT}"

compose() { podman compose -f "$LAB_DIR/compose.yaml" --env-file "$ENV_FILE" "$@"; }

# setenv KEY VALUE: persist into .env (replacing any previous value) and export.
setenv() {
  local k="$1" v="$2"
  grep -v "^$k=" "$ENV_FILE" > "$ENV_FILE.tmp" || true
  printf '%s=%s\n' "$k" "$v" >> "$ENV_FILE.tmp"
  mv "$ENV_FILE.tmp" "$ENV_FILE"; chmod 600 "$ENV_FILE"
  export "$k=$v"
}

randhex() { openssl rand -hex "${1:-16}"; }

log() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
die() { printf '\033[1;31mxx\033[0m %s\n' "$*" >&2; exit 1; }

# fj METHOD PATH [JSON]: Gitea API as the admin.
fj() {
  local m="$1" p="$2" body="${3:-}"
  curl -sS -X "$m" "$GITEA_URL/api/v1$p" \
    -H "Authorization: token $GITEA_TOKEN" -H 'Content-Type: application/json' \
    ${body:+--data "$body"}
}

# vs METHOD PATH [JSON]: Vesta API with the lab token. Prints body, then HTTP code on stderr.
vs() {
  local m="$1" p="$2" body="${3:-}"
  curl -sS -X "$m" "$VESTA_URL/api/v1$p" \
    -H "Authorization: Bearer $VESTA_TOKEN" -H 'Content-Type: application/json' \
    ${body:+--data "$body"} -w '\n%{http_code}\n'
}

wait_http() { # URL [tries]
  local url="$1" n="${2:-60}"
  for _ in $(seq 1 "$n"); do curl -fsS -o /dev/null "$url" 2>/dev/null && return 0; sleep 3; done
  return 1
}
