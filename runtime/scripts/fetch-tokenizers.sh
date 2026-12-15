#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "usage: $0 <os> <arch> <dest-dir>   (os: linux|darwin, arch: amd64|arm64)" >&2
  exit 2
}

[ $# -eq 3 ] || usage
os=$1
arch=$2
dest=$3

here=$(cd "$(dirname "$0")/.." && pwd)
version=$(awk '$1 == "github.com/daulet/tokenizers" { print $2; exit }' "$here/go.mod")
[ -n "$version" ] || { echo "fetch-tokenizers: github.com/daulet/tokenizers is not in $here/go.mod" >&2; exit 1; }

case "$os/$arch" in
  linux/amd64) asset=libtokenizers.linux-amd64.tar.gz ;;
  linux/arm64) asset=libtokenizers.linux-arm64.tar.gz ;;
  darwin/amd64) asset=libtokenizers.darwin-x86_64.tar.gz ;;
  darwin/arm64) asset=libtokenizers.darwin-arm64.tar.gz ;;
  *) echo "fetch-tokenizers: no prebuilt tokenizers library for $os/$arch" >&2; exit 1 ;;
esac

case "$version/$asset" in
  v1.27.0/libtokenizers.linux-amd64.tar.gz) sum=72556cdca798dd4ea7cdaba308e5f0d68a8cb93b67c96edf485b7a0edd7b07f4 ;;
  v1.27.0/libtokenizers.linux-arm64.tar.gz) sum=e96545ad05930c26f51f63d932ee6d3bbd32bbed149e102c5290d587a2293067 ;;
  v1.27.0/libtokenizers.darwin-x86_64.tar.gz) sum=6239efe5a81fde8089ef2df8ae710366542b4e5deab6d8ecb74d7d1862db2ddb ;;
  v1.27.0/libtokenizers.darwin-arm64.tar.gz) sum=fb84b8b2e349a5952767ffe80ccd862fc44084de47f3b0cc3f0b7c9d4e649cf7 ;;
  *) echo "fetch-tokenizers: no known checksum for $asset at $version; add it to $0 from the release page of github.com/daulet/tokenizers" >&2; exit 1 ;;
esac

mkdir -p "$dest"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
curl -fsSL --retry 3 -o "$tmp/$asset" "https://github.com/daulet/tokenizers/releases/download/$version/$asset"
if command -v sha256sum >/dev/null 2>&1; then
  got=$(sha256sum "$tmp/$asset" | awk '{ print $1 }')
else
  got=$(shasum -a 256 "$tmp/$asset" | awk '{ print $1 }')
fi
[ "$got" = "$sum" ] || { echo "fetch-tokenizers: checksum mismatch for $asset: got $got, want $sum" >&2; exit 1; }
tar -xzf "$tmp/$asset" -C "$tmp"
lib=$(find "$tmp" -name libtokenizers.a -type f | head -n 1)
[ -n "$lib" ] || { echo "fetch-tokenizers: $asset holds no libtokenizers.a" >&2; exit 1; }
cp "$lib" "$dest/libtokenizers.a"
echo "$dest/libtokenizers.a ($version, $os/$arch)"
