#!/usr/bin/env bash
# api.sh vesta|gitea METHOD PATH [JSON]: call either API with the lab's token.
. "$(dirname "$0")/lib.sh"
case "${1:-}" in
  vesta) shift; vs "$@" ;;
  gitea) shift; fj "$@"; echo ;;
  *) sed -n 2p "$0"; exit 1 ;;
esac
