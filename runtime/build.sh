#!/usr/bin/env bash
#
# Build the tide daemon + CLI + workers on Linux, WITH the treesitter
# code-intel (grep call-graph enrichment + full repo-map).
#
# This is the Linux equivalent of build.ps1.
#
# Usage:
#   ./build.sh            # build everything
#   ./build.sh --run      # build, then (re)launch the daemon
#   ./build.sh --no-stop  # build without stopping a running daemon
#

set -euo pipefail
cd "$(dirname "$0")"

RUN=false
NO_STOP=false
for arg in "$@"; do
  case "$arg" in
    --run)      RUN=true ;;
    --no-stop)  NO_STOP=true ;;
    *)          echo "unknown option: $arg"; exit 1 ;;
  esac
done

PKG='github.com/tidert/tidert'
VERSION=$(git describe --tags --always --dirty 2>/dev/null || true)
[ -z "$VERSION" ] && VERSION='dev'
DATE=$(date -u '+%Y-%m-%dT%H:%M:%SZ')
LDFLAGS="-s -w -X ${PKG}/internal/platform/version.Version=${VERSION} -X ${PKG}/internal/platform/version.BuildDate=${DATE}"
BASE_TAGS='treesitter'

# treesitter (code-intel) and onnx (real embeddings) both use cgo.
export CGO_ENABLED=1

# Stop running daemon/workers unless --no-stop (avoids file-lock issues).
if [ "$NO_STOP" = false ]; then
  pkill -f 'tided|tide-worker|tide-background' 2>/dev/null || true
  sleep 0.6
fi

mkdir -p bin

TARGETS=(
  "bin/tided|./cmd/tided|${BASE_TAGS}"
  "bin/tide-worker|./cmd/tide-worker|${BASE_TAGS}"
  "bin/tide-worker-llm|./cmd/tide-worker-llm|${BASE_TAGS}"
  "bin/tide-worker-embeddings|./cmd/tide-worker-embeddings|${BASE_TAGS} onnx"
  "bin/tide-background|./cmd/tide-background|${BASE_TAGS}"
)

for entry in "${TARGETS[@]}"; do
  IFS='|' read -r out src tags <<< "$entry"
  echo -e "\033[36mbuilding ${out} (tags: ${tags})\033[0m"
  if [ -f "$src/go.mod" ]; then
    go build -C "$src" -trimpath -tags "$tags" -ldflags "$LDFLAGS" -o "$PWD/$out" .
  else
    go build -trimpath -tags "$tags" -ldflags "$LDFLAGS" -o "$out" "$src"
  fi
done

echo -e "\033[36mbuilding bin/tide (the CLI, from clients/cli)\033[0m"
go build -C ../clients/cli -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o "$PWD/bin/tide" ./cmd/tide

echo -e "\033[32mOK - daemon + CLI + workers built (embeddings: +onnx, version: ${VERSION})\033[0m"

if [ "$RUN" = true ]; then
  ./bin/tided -config ./config.yaml &
  echo -e "\033[32mlaunched daemon (-config ./config.yaml)\033[0m"
fi
