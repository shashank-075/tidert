#!/usr/bin/env bash
# Downloads the ONNX Runtime shared library the embeddings worker loads (tool search by meaning, knowledge bases),
# checks its SHA-256 and puts it in <dest-dir> under the name the worker looks for next to its binary.
set -euo pipefail

usage() {
  echo "usage: $0 <os> <arch> <dest-dir>   (os: linux|darwin, arch: amd64|arm64)" >&2
  exit 2
}

[ $# -eq 3 ] || usage
os=$1
arch=$2
dest=$3

# Tested with github.com/yalue/onnxruntime_go from go.mod: change both together.
version=1.32.0

case "$os/$arch" in
  linux/amd64) asset=onnxruntime-linux-x64-$version.tgz; sum=bb169b7e374731730d2ae406fb39de7be4b315f413a9132efe896261c31bb503; lib=libonnxruntime.so ;;
  linux/arm64) asset=onnxruntime-linux-aarch64-$version.tgz; sum=81a46251dd90da4122f4b9ceb4433f836fbc79ee1eddffca7c09033af81a1939; lib=libonnxruntime.so ;;
  darwin/arm64) asset=onnxruntime-osx-arm64-$version.tgz; sum=8ddca23f532b9d4fbb279ba9b08dab6c0ac94fdc9aec2eb44a1db7049216c043; lib=libonnxruntime.dylib ;;
  *) echo "fetch-onnxruntime: no ONNX Runtime $version build for $os/$arch; tool search will rank by keywords there" >&2; exit 1 ;;
esac

mkdir -p "$dest"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
curl -fsSL --retry 3 -o "$tmp/$asset" "https://github.com/microsoft/onnxruntime/releases/download/v$version/$asset"
if command -v sha256sum >/dev/null 2>&1; then
  got=$(sha256sum "$tmp/$asset" | awk '{ print $1 }')
else
  got=$(shasum -a 256 "$tmp/$asset" | awk '{ print $1 }')
fi
if [ "$got" != "$sum" ]; then
  echo "fetch-onnxruntime: checksum mismatch for $asset: got $got, want $sum" >&2
  exit 1
fi
tar -xzf "$tmp/$asset" -C "$tmp"
real=$(find "$tmp" -path "*/lib/$lib.$version" -o -path "*/lib/libonnxruntime.$version.dylib" | head -1)
[ -n "$real" ] || { echo "fetch-onnxruntime: $lib not found in $asset" >&2; exit 1; }
cp "$real" "$dest/$lib"
echo "fetch-onnxruntime: $dest/$lib (ONNX Runtime $version)"
