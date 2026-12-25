#!/usr/bin/env bash
# Create the Vesta side of the lab through the Vesta API only: admin (first-run setup),
# an API token, project "lab", environment "dev" (branch main, autoDeploy), and one app per
# trigger/build mode. Safe to re-run: existing objects answer 409 and are left alone.
#
# Needs a running Vesta API on $VESTA_URL (default http://localhost:8092).
. "$(dirname "$0")/lib.sh"

j() { python3 -c "import sys,json; d=json.load(sys.stdin); print($1)"; }

wait_http "$VESTA_URL/api/v1/setup/status" 10 || die "no Vesta API at $VESTA_URL (start it with PORT=$VESTA_PORT make run-api)"

[ -n "${VESTA_ADMIN:-}" ]    || setenv VESTA_ADMIN labadmin
[ -n "${VESTA_PASSWORD:-}" ] || setenv VESTA_PASSWORD "Lab-$(randhex 8)"

if [ "$(curl -sS "$VESTA_URL/api/v1/setup/status" | j 'd["needsSetup"]')" = "True" ]; then
  log "first-run setup: admin $VESTA_ADMIN, team lab"
  curl -sS -X POST "$VESTA_URL/api/v1/setup" -H 'Content-Type: application/json' \
    --data "{\"username\":\"$VESTA_ADMIN\",\"email\":\"$VESTA_ADMIN@lab.local\",\"password\":\"$VESTA_PASSWORD\",\"teamName\":\"lab\"}" >/dev/null
fi

if [ -z "${VESTA_TOKEN:-}" ] || [ "$(curl -s -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $VESTA_TOKEN" "$VESTA_URL/api/v1/projects")" != 200 ]; then
  log "logging in and minting an API token"
  jwt="$(curl -sS -X POST "$VESTA_URL/api/v1/auth/login" -H 'Content-Type: application/json' \
    --data "{\"username\":\"$VESTA_ADMIN\",\"password\":\"$VESTA_PASSWORD\"}" | j 'd.get("token","")')"
  [ -n "$jwt" ] || die "login failed for $VESTA_ADMIN (an existing install? set VESTA_ADMIN/VESTA_PASSWORD in $ENV_FILE)"
  setenv VESTA_TOKEN "$(curl -sS -X POST "$VESTA_URL/api/v1/auth/tokens" -H "Authorization: Bearer $jwt" \
    -H 'Content-Type: application/json' --data '{"name":"gitops-lab","scopes":["read","write","deploy"]}' | j 'd["token"]')"
fi

log "project lab / environment dev"
vs POST /projects '{"name":"lab","displayName":"GitOps lab","team":"lab"}'
vs POST /projects/lab/environments '{"name":"dev","order":1,"branch":"main","autoDeploy":true}'

# app NAME IMAGE_REPO [GIT_REPO] [STRATEGY]
#   no GIT_REPO -> deployed only through the deploy API (CI-driven)
#   GIT_REPO, no STRATEGY -> webhook pins the commit's short SHA (CI pushed the image)
#   GIT_REPO + STRATEGY -> webhook triggers a Vesta build
app() {
  local name="$1" image="$2" repo="${3:-}" strategy="${4:-}" git="" build=""
  # provider github: the only one a Gitea push can plausibly match today (Gitea sends
  # GitHub-compatible headers). host is the truth: where the repo actually lives.
  [ -n "$repo" ] && git=",\"git\":{\"provider\":\"github\",\"host\":\"gitea:3300\",\"repository\":\"$GITEA_ORG/$repo\",\"branch\":\"main\"}"
  [ -n "$strategy" ] && build=",\"build\":{\"strategy\":\"$strategy\"}"
  vs POST /projects/lab/apps "{\"start\":true,\"name\":\"$name\",\"environments\":[{\"name\":\"dev\",\"replicas\":1}],\"image\":{\"repository\":\"$image\",\"pullPolicy\":\"IfNotPresent\"},\"runtime\":{\"port\":8080}$git$build}"
}

log "apps"
app ci-docker       registry:5000/sample-dockerfile                                 # tests 1, 2
app ci-node         registry:5000/sample-node                                       # test 1b
app ci-python       registry:5000/sample-python                                     # test 1b
app hook-prebuilt   registry:5000/sample-dockerfile sample-dockerfile               # test 4
app hook-dockerfile registry:5000/hook-dockerfile   sample-dockerfile dockerfile    # test 5
app hook-nixpacks   registry:5000/hook-nixpacks     sample-node       nixpacks      # tests 5a, 5c
app hook-buildpacks registry:5000/hook-buildpacks   sample-python     buildpacks    # test 5b

log "done. Token saved to $ENV_FILE as VESTA_TOKEN. Next: setup/wire.sh"
