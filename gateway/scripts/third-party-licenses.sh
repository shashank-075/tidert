#!/usr/bin/env bash
# Writes the licence of every Go module linked into the given commands, for the archives and images that ship them.
# usage: third-party-licenses.sh <output file> <module dir>:<package>[:<tags>]...
set -euo pipefail
shopt -s nocaseglob

[ $# -ge 2 ] || { echo "usage: $0 <output file> <module dir>:<package>[:<tags>]..." >&2; exit 2; }
out=$1
shift

list=""
for target in "$@"; do
  IFS=: read -r dir pkg tags <<<"$target"
  found=$(go list -C "$dir" -deps -tags "${tags:-}" \
    -f '{{with .Module}}{{if .Version}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' "$pkg")
  list="$list$found"$'\n'
done
list=$(sort -u <<<"$list")

missing=""
{
  echo "Go modules linked into this distribution, each under its own licence."
  echo "Go standard library: https://go.dev/LICENSE"
  while read -r path version dir; do
    case "$path" in ""|github.com/tidert/tidert/*) continue ;; esac
    printf '\n================================================================\n%s %s\n' "$path" "$version"
    licence=""
    for f in "$dir"/license* "$dir"/licence* "$dir"/copying* "$dir"/unlicense* "$dir"/notice*; do
      [ -f "$f" ] || continue
      case "$(basename "$f")" in [Nn][Oo][Tt][Ii][Cc][Ee]*) ;; *) licence=1 ;; esac
      printf -- '----------------------------------------------------------------\n'
      cat "$f"
      echo
    done
    [ -n "$licence" ] || missing="$missing $path"
  done <<<"$list"
} >"$out"

if [ -n "$missing" ]; then
  echo "third-party-licenses: no licence file in:$missing" >&2
  exit 1
fi
