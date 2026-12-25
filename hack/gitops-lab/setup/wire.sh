#!/usr/bin/env bash
# Connect Gitea repos to Vesta.
#
#   wire.sh secrets                      Actions secrets VESTA_URL/VESTA_TOKEN on every sample repo
#   wire.sh hook REPO PROVIDER [SECRET]  add a push webhook -> /api/v1/webhooks/PROVIDER
#   wire.sh hook-conn REPO PROVIDER CONNECTION_ID [SECRET]
#                                        same, to the connection-scoped URL
#   wire.sh unhook REPO                  remove every webhook on REPO
#   wire.sh hooks REPO                   list webhooks and their last deliveries
#   wire.sh actions REPO on|off          enable/disable Gitea Actions on REPO
. "$(dirname "$0")/lib.sh"

REPOS=(sample-dockerfile sample-node sample-python)
cmd="${1:-}"; shift || true

case "$cmd" in
  secrets)
    [ -n "${VESTA_TOKEN:-}" ] || die "no VESTA_TOKEN: run setup/vesta-bootstrap.sh first"
    for r in "${REPOS[@]}"; do
      for kv in "VESTA_URL=$VESTA_URL_IN_NET" "VESTA_TOKEN=$VESTA_TOKEN"; do
        k="${kv%%=*}"; v="${kv#*=}"
        fj PUT "/repos/$GITEA_ORG/$r/actions/secrets/$k" "$(python3 -c 'import json,sys;print(json.dumps({"data":sys.argv[1]}))' "$v")" >/dev/null
      done
      log "secrets set on $r"
    done ;;
  hook|hook-conn)
    repo="$1"; provider="$2"
    if [ "$cmd" = hook-conn ]; then url="$VESTA_URL_IN_NET/api/v1/webhooks/$provider/$3"; secret="${4:-}"
    else url="$VESTA_URL_IN_NET/api/v1/webhooks/$provider"; secret="${3:-}"; fi
    # Type "gitea": its deliveries also carry X-GitHub-Event and X-Hub-Signature-256, which
    # is the only reason a github endpoint could accept them at all.
    body=$(python3 - "$url" "$secret" <<'EOF'
import json,sys
print(json.dumps({"type":"gitea","active":True,"events":["push"],"branch_filter":"*",
  "config":{"url":sys.argv[1],"content_type":"json","secret":sys.argv[2]}}))
EOF
)
    fj POST "/repos/$GITEA_ORG/$repo/hooks" "$body" | python3 -c 'import sys,json;d=json.load(sys.stdin);print("hook",d.get("id"),d.get("config",{}).get("url"),d.get("message",""))' ;;
  unhook)
    repo="$1"
    for id in $(fj GET "/repos/$GITEA_ORG/$repo/hooks" | python3 -c 'import sys,json;[print(h["id"]) for h in json.load(sys.stdin)]'); do
      fj DELETE "/repos/$GITEA_ORG/$repo/hooks/$id" >/dev/null; log "removed hook $id"
    done ;;
  hooks)
    repo="$1"
    fj GET "/repos/$GITEA_ORG/$repo/hooks" | python3 -c 'import sys,json;[print(h["id"],h["type"],h["config"]["url"]) for h in json.load(sys.stdin)]' ;;
  actions)
    repo="$1"; on=$([ "$2" = on ] && echo true || echo false)
    fj PATCH "/repos/$GITEA_ORG/$repo" "{\"has_actions\":$on}" >/dev/null; log "actions on $repo: $on" ;;
  *) sed -n '2,11p' "$0"; exit 1 ;;
esac
