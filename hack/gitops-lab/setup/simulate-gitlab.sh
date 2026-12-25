#!/usr/bin/env bash
# Exercise Vesta's GitLab webhook path without running GitLab (which needs ~4 GB).
# The payload is hand-written in GitLab's push format; the repo and commit are real ones in
# the lab's Gitea. It does NOT cover GitLab's API (repo listing, commit statuses).
. "$(dirname "$0")/lib.sh"
j() { python3 -c "import sys,json; d=json.load(sys.stdin); print($1)"; }
jwt="$(curl -sS "$VESTA_URL/api/v1/auth/login" -H 'Content-Type: application/json' --data "{\"username\":\"$VESTA_ADMIN\",\"password\":\"$VESTA_PASSWORD\"}" | j 'd["token"]')"
if [ -z "${GITLAB_SIM_CONN:-}" ]; then
  setenv GITLAB_SIM_SECRET "$(randhex 16)"
  r="$(curl -sS "$VESTA_URL/api/v1/settings/git-connections" -H "Authorization: Bearer $jwt" -H 'Content-Type: application/json' \
    --data "{\"provider\":\"gitlab\",\"displayName\":\"sim\",\"baseUrl\":\"http://gitea:3300\",\"token\":\"$GITEA_TOKEN\",\"webhookSecret\":\"$GITLAB_SIM_SECRET\"}")"
  case "$r" in *'"id"'*) echo "connection created" ;; *) die "connection: $r" ;; esac; setenv GITLAB_SIM_CONN "$(printf %s "$r" | j 'd["id"]')"
fi
for a in "gl-prebuilt::sample-dockerfile" "gl-dockerfile:dockerfile:gl-dockerfile"; do
  IFS=: read -r n st img <<<"$a"; b=""; [ -z "$st" ] || b=",\"build\":{\"strategy\":\"$st\"}"
  vs POST /projects/lab/apps "{\"start\":true,\"name\":\"$n\",\"environments\":[{\"name\":\"dev\",\"replicas\":1}],\"image\":{\"repository\":\"registry:5000/$img\"},\"runtime\":{\"port\":8080},\"git\":{\"provider\":\"gitlab\",\"host\":\"gitea:3300\",\"repository\":\"lab/sample-dockerfile\",\"branch\":\"main\"}$b}" | tail -1
done
sha="$(fj GET /repos/lab/sample-dockerfile/branches/main | j 'd["commit"]["id"]')"
body="{\"object_kind\":\"push\",\"ref\":\"refs/heads/main\",\"checkout_sha\":\"$sha\",\"after\":\"$sha\",\"user_username\":\"lab\",\"project\":{\"path_with_namespace\":\"lab/sample-dockerfile\"}}"
hook() { printf '%-34s ' "$1"; shift; curl -sS -w ' HTTP %{http_code}\n' -H 'Content-Type: application/json' -H 'X-Gitlab-Event: Push Hook' "$@"; }
U="$VESTA_URL/api/v1/webhooks"
hook "wrong token, scoped URL:"   -H 'X-Gitlab-Token: nope' --data "$body" "$U/gitlab/$GITLAB_SIM_CONN"
hook "NO token, scoped URL (tag event):" --data '{"object_kind":"tag_push"}' "$U/gitlab/$GITLAB_SIM_CONN"
hook "NO token, legacy URL:"      --data "$body" "$U/gitlab"
hook "correct token, scoped URL:" -H "X-Gitlab-Token: $GITLAB_SIM_SECRET" --data "$body" "$U/gitlab/$GITLAB_SIM_CONN"
