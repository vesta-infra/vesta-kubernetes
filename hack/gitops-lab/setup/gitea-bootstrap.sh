#!/usr/bin/env bash
# Bring up Gitea + registry + dind, create the admin, an API token, the runner, and the
# sample repos (empty; setup/push.sh fills them). Safe to re-run.
. "$(dirname "$0")/lib.sh"

podman network exists kind || die "podman network 'kind' is missing: start the kind cluster first (podman start local-cluster-control-plane)"

log "starting gitea, registry, dind"
compose up -d gitea registry dind vesta-db
wait_http "$GITEA_URL/api/healthz" 60 || die "gitea did not become healthy"

[ -n "${GITEA_PASSWORD:-}" ] || setenv GITEA_PASSWORD "Lab-$(randhex 8)"

fjcli() { podman exec -u git gitea gitea "$@"; }

if ! fjcli admin user list 2>/dev/null | awk '{print $2}' | grep -qx "$GITEA_ADMIN"; then
  log "creating admin $GITEA_ADMIN"
  fjcli admin user create --admin --username "$GITEA_ADMIN" --password "$GITEA_PASSWORD" \
    --email "$GITEA_ADMIN@lab.local" --must-change-password=false
fi

if [ -z "${GITEA_TOKEN:-}" ] || ! curl -fsS -o /dev/null -H "Authorization: token $GITEA_TOKEN" "$GITEA_URL/api/v1/user"; then
  log "minting admin API token"
  setenv GITEA_TOKEN "$(fjcli admin user generate-access-token --username "$GITEA_ADMIN" \
    --token-name "lab-$(date +%s)" --scopes all --raw)"
fi

if ! podman volume exists gitops-lab_runner-data || \
   ! podman run --rm -v gitops-lab_runner-data:/d docker.io/library/alpine:3 test -f /d/.runner 2>/dev/null; then
  log "generating runner registration token"
  tok="$(fjcli actions generate-runner-token | tail -1)"
  setenv GITEA_RUNNER_TOKEN "$tok"
fi
log "starting gitea-runner"
compose up -d gitea-runner

log "org $GITEA_ORG and sample repos"
fj POST /orgs "{\"username\":\"$GITEA_ORG\",\"visibility\":\"public\"}" >/dev/null || true
for repo in sample-dockerfile sample-node sample-python; do
  fj POST "/orgs/$GITEA_ORG/repos" "{\"name\":\"$repo\",\"default_branch\":\"main\",\"private\":false}" >/dev/null || true
done

log "done"
echo "  Gitea:  $GITEA_URL  (user $GITEA_ADMIN, password in $ENV_FILE)"
echo "  Registry: http://localhost:5050/v2/_catalog"
echo "  Next:     setup/vesta-bootstrap.sh"
