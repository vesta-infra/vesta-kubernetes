#!/usr/bin/env bash
# push.sh REPO [MESSAGE]: sync samples/REPO into the Gitea repo and push a new commit to
# main. Every run makes a commit (a stamp file changes), so every run is a fresh push event.
. "$(dirname "$0")/lib.sh"

repo="${1:?usage: push.sh REPO [MESSAGE]}"; msg="${2:-lab push $(date -u +%FT%TZ)}"
src="$LAB_DIR/samples/$repo"; [ -d "$src" ] || die "no sample $src"

work="$(mktemp -d)"; trap 'rm -rf "$work"' EXIT
remote="http://$GITEA_ADMIN:$GITEA_TOKEN@localhost:3300/$GITEA_ORG/$repo.git"

git clone -q "$remote" "$work/r" 2>/dev/null || { git init -q -b main "$work/r"; git -C "$work/r" remote add origin "$remote"; }
rsync -a --delete --exclude .git "$src/" "$work/r/"
date -u +%FT%TZ > "$work/r/.lab-stamp"
git -C "$work/r" add -A
git -C "$work/r" -c user.name=lab -c user.email=lab@lab.local commit -q -m "$msg"
git -C "$work/r" push -q origin HEAD:main
log "pushed $repo @ $(git -C "$work/r" rev-parse --short=8 HEAD)"
