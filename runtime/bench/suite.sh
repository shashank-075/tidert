#!/usr/bin/env bash
# The benchmark series behind the published comparison: every scenario, on
# each storage, repeated, then REPORT.md.
#
#   bench/suite.sh                                  # SQLite only
#   PG_DSN=postgres://u:p@127.0.0.1:5432/postgres bench/suite.sh   # SQLite and Postgres
#
# REPEAT (default 3) runs of each; the report keeps the median.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
OUT=${OUT:-$(mktemp -d -t tide-suite-XXXX)}
REPEAT=${REPEAT:-3}
BACKENDS=${BACKENDS:-sqlite${PG_DSN:+ postgres}}
mkdir -p "$OUT"
ALL="$OUT/all.jsonl"
: >"$ALL"

# name | LATENCY | LEVELS | TURNS | CONVS
SCENARIOS=${SCENARIOS:-"overhead|0s|1 10 50 100|5|
model|1s|100 500 1000|3|2000
long|0s|10|60|20"}

while IFS='|' read -r name latency levels turns convs; do
  [ -n "$name" ] || continue
  for backend in $BACKENDS; do
    for r in $(seq 1 "$REPEAT"); do
      work="$OUT/$name-$backend-$r"
      mkdir -p "$work"
      echo "== $name / $backend / run $r"
      VENV="$OUT/venv" WORK="$work" BACKEND="$backend" LATENCY="$latency" LEVELS="$levels" TURNS="$turns" CONVS="$convs" \
        bash "$ROOT/bench/run.sh" >"$work/run.log" 2>&1 || { echo "failed: see $work/run.log"; tail -20 "$work/run.log"; exit 1; }
      jq -c --arg s "$name" --arg b "$backend" --argjson r "$r" --arg l "$latency" '. + {scenario: $s, backend: $b, run: $r, model_latency: $l}' "$work/results.jsonl" >>"$ALL"
    done
  done
done <<<"$SCENARIOS"

python3 "$ROOT/bench/report.py" "$ALL" >"$OUT/REPORT.md"
echo "report: $OUT/REPORT.md"
