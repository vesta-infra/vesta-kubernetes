#!/usr/bin/env bash
# run-vesta.sh operator|api: run Vesta locally against kind-local-cluster and nothing else.
# Ignores the shell's KUBECONFIG on purpose: it may name a production cluster.
. "$(dirname "$0")/lib.sh"
CTX=kind-local-cluster
export KUBECONFIG="$LAB_DIR/.kubeconfig"
(umask 077; kubectl --kubeconfig "${LAB_KUBECONFIG_SOURCE:-$HOME/.kube/config}" config view \
  --raw --minify --flatten --context "$CTX" > "$KUBECONFIG") || die "context $CTX not found"
server="$(kubectl --kubeconfig "$KUBECONFIG" config view -o jsonpath='{.clusters[0].cluster.server}')"
case "$server" in
  https://127.0.0.1:*|https://localhost:*) log "using $CTX at $server" ;;
  *) die "refusing: $CTX points at $server, not loopback" ;;
esac
ROOT="$(cd "$LAB_DIR/../.." && pwd)"
case "${1:-}" in
  operator) cd "$ROOT" && exec make run-operator ;;
  api) port="$VESTA_PORT"; cd "$ROOT/api"
       [ ! -f .env ] || { set -a; . ./.env; set +a; }
       export DATABASE_URL="postgres://vesta:vesta-lab@localhost:5434/vesta?sslmode=disable"
       export PORT="$port"; exec go run ./cmd/main.go ;;
  *) die "usage: run-vesta.sh operator|api" ;;
esac
