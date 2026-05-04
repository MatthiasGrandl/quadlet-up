#!/usr/bin/env bash
# deploy.sh — build quadlet-up, push it to a host, run it.
#
# usage: ./deploy.sh <host> [-- args-for-quadlet-up...]
#    or: QUADLET_UP_HOST=user@host ./deploy.sh -- <args>
#
# env overrides:
#   GOOS      target os   (default: linux)
#   GOARCH    target arch (default: amd64)
#   REMOTE_DIR  install dir on host (default: /var/quadlet-up)

set -euo pipefail

HOST="${1:-${QUADLET_UP_HOST:-}}"
if [[ -z "$HOST" ]]; then
  echo "usage: $0 <host> [-- args-for-quadlet-up...]" >&2
  exit 1
fi
shift
[[ "${1:-}" == "--" ]] && shift

REMOTE_DIR="${REMOTE_DIR:-/var/quadlet-up}"
GOOS="${GOOS:-linux}"
GOARCH="${GOARCH:-amd64}"

cd "$(dirname "$0")"
mkdir -p bin

echo "==> build $GOOS/$GOARCH"
GOOS="$GOOS" GOARCH="$GOARCH" CGO_ENABLED=0 \
  go build -trimpath -ldflags='-s -w' -o bin/quadlet-up .

echo "==> mkdir $REMOTE_DIR on $HOST"
ssh "$HOST" "sudo mkdir -p $REMOTE_DIR"

echo "==> rsync"
rsync -az --rsync-path="sudo rsync" --chmod=u=rwx,go=rx \
  bin/quadlet-up "$HOST:$REMOTE_DIR/quadlet-up"

if [[ $# -eq 0 ]]; then
  echo "==> deployed; no command supplied"
  exit 0
fi

# safely forward args through ssh's single-string command interface
printf -v args ' %q' "$@"
echo "==> run: quadlet-up$args"
exec ssh -t "$HOST" "sudo $REMOTE_DIR/quadlet-up$args"
