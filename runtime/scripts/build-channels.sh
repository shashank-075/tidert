#!/usr/bin/env bash
# Builds the channel plugins shipped with the runtime into <dest-dir>/<name>/<version>/, where tide-background finds them
# beside its binary. Further arguments go to "go build".
set -euo pipefail

[ $# -ge 1 ] || { echo "usage: $0 <dest-dir> [go build flags]" >&2; exit 2; }
mkdir -p "$1"
dest=$(cd "$1" && pwd)
shift
cd "$(dirname "$0")/.."

for manifest in channels/*/channel.yaml; do
  name=$(basename "$(dirname "$manifest")")
  version=$(sed -n 's/^version: *//p' "$manifest")
  rm -rf "${dest:?}/$name"
  mkdir -p "$dest/$name/$version"
  CGO_ENABLED=0 ${GO:-go} build -trimpath -ldflags "-s -w" "$@" -o "$dest/$name/$version/$name${EXT:-}" "./channels/$name"
  cp "$manifest" "$dest/$name/$version/"
done
