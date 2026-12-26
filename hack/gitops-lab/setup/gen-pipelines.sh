#!/usr/bin/env bash
# Regenerate each sample's CI files from one template, so the three CIs and three repos
# never drift apart. ci/build-and-deploy.sh is copied from sample-dockerfile.
set -euo pipefail
S="$(cd "$(dirname "$0")/../samples" && pwd)"

gen() { # dir app image mode
  local d="$S/$1" app="$2" image="$3" mode="$4"
  mkdir -p "$d/ci" "$d/.gitea/workflows"
  [ "$1" = sample-dockerfile ] || cp "$S/sample-dockerfile/ci/build-and-deploy.sh" "$d/ci/"
  chmod +x "$d/ci/build-and-deploy.sh"

  cat > "$d/.gitea/workflows/deploy.yaml" <<YAML
on:
  push:
    branches: [main]
jobs:
  deploy:
    runs-on: docker
    defaults:
      run:
        shell: sh
    steps:
      # Plain git rather than actions/checkout: one fewer thing fetched from outside.
      - name: checkout
        run: |
          git clone -q "\${{ github.server_url }}/\${{ github.repository }}.git" .
          git checkout -q "\${{ github.sha }}"
      - name: build and deploy
        env:
          APP: $app
          IMAGE: $image
          MODE: $mode
          SHA: \${{ github.sha }}
          CI_NAME: gitea-actions
          VESTA_URL: \${{ secrets.VESTA_URL }}
          VESTA_TOKEN: \${{ secrets.VESTA_TOKEN }}
        run: sh ci/build-and-deploy.sh
YAML

  cat > "$d/.woodpecker.yaml" <<YAML
when:
  - event: push
    branch: main
steps:
  - name: build-and-deploy
    image: docker.io/library/docker:28-cli
    environment:
      DOCKER_HOST: tcp://dind:2375
      APP: $app
      IMAGE: $image
      MODE: $mode
      CI_NAME: woodpecker
      VESTA_URL:
        from_secret: vesta_url
      VESTA_TOKEN:
        from_secret: vesta_token
    commands:
      - SHA=\$CI_COMMIT_SHA sh ci/build-and-deploy.sh
YAML

  cat > "$d/.gitlab-ci.yml" <<YAML
# VESTA_URL and VESTA_TOKEN come from the project's CI/CD variables.
deploy:
  image: docker.io/library/docker:28-cli
  rules:
    - if: \$CI_COMMIT_BRANCH == "main"
  variables:
    DOCKER_HOST: tcp://dind:2375
    APP: $app
    IMAGE: $image
    MODE: $mode
    CI_NAME: gitlab-ci
  script:
    - SHA=\$CI_COMMIT_SHA sh ci/build-and-deploy.sh
YAML
}

gen sample-dockerfile ci-docker sample-dockerfile dockerfile
gen sample-node       ci-node   sample-node       pack       # MODE nixpacks also works, but its base image is on ghcr.io
gen sample-python     ci-python sample-python     pack
echo "pipelines regenerated"
