#!/bin/sh
# Build, push to the lab registry, and tell Vesta to deploy. Shared by every CI so the
# only difference between runs is the CI system itself.
#   APP        Vesta app to deploy          MODE  dockerfile | pack | nixpacks
#   IMAGE      image name in registry:5000  SHA   full commit SHA
#   CI_NAME    shown as the deploy reason   VESTA_URL, VESTA_TOKEN
set -eu
SHA8=$(printf '%s' "$SHA" | cut -c1-8)
REF="registry:5000/$IMAGE:$SHA8"
ARCH=$(uname -m | sed 's/x86_64/x64/; s/aarch64/arm64/')
echo "building $REF with $MODE on $ARCH"

case "$MODE" in
  dockerfile)
    docker build -t "$REF" . ;;
  pack)
    # The CLI comes out of its Docker Hub image: GitHub release downloads can be very slow.
    command -v pack >/dev/null || {
      c=$(docker create docker.io/buildpacksio/pack:0.41.0)
      docker cp "$c:/usr/local/bin/pack" /usr/local/bin/pack; docker rm "$c" >/dev/null
    }
    # heroku/builder:24 is multi-arch; the paketo jammy builders are amd64-only.
    pack build "$REF" --builder docker.io/heroku/builder:24 --path . --pull-policy if-not-present --trust-builder ;;
  nixpacks)
    command -v nixpacks >/dev/null || {
      v=1.41.0; a=$([ "$ARCH" = arm64 ] && echo aarch64 || echo x86_64)
      wget -qO- "https://github.com/railwayapp/nixpacks/releases/download/v$v/nixpacks-v$v-$a-unknown-linux-musl.tar.gz" | tar -xz -C /usr/local/bin nixpacks
    }
    nixpacks build . --name "$REF" ;;
  *) echo "unknown MODE $MODE" >&2; exit 2 ;;
esac

docker push "$REF"

body=$(printf '{"environment":"dev","tag":"%s","commitSHA":"%s","reason":"%s"}' "$SHA8" "$SHA" "$CI_NAME")
# busybox wget, so the job needs no package installs: exits non-zero on any HTTP error.
echo "calling Vesta: deploy $APP $SHA8"
wget -qO- --header "Authorization: Bearer $VESTA_TOKEN" --header 'Content-Type: application/json' \
  --post-data "$body" "$VESTA_URL/api/v1/apps/$APP/deploy"
echo; echo "vesta accepted the deploy"
