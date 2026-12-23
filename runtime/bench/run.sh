#!/usr/bin/env bash
# Runs the same agent on TideRT and on LangGraph against the same mock model,
# at several concurrency levels, and prints one table.
#
#   bench/run.sh                     # both runtimes, c = 1 10 100
#   ONLY=tide bench/run.sh       # one runtime
#   LEVELS="1 50" TURNS=5 bench/run.sh
#   LATENCY=200ms bench/run.sh       # each model call takes 200 ms
#   BACKEND=postgres PG_DSN=postgres://... bench/run.sh   # both on Postgres
#
# Needs Go, Python 3.10+ (for LangGraph), curl and jq. Linux for memory figures.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
WORK=${WORK:-$(mktemp -d -t tide-bench-XXXX)}
LEVELS=${LEVELS:-"1 10 100"}
TURNS=${TURNS:-5}
# Conversations per level; default 10 per concurrent conversation.
CONVS=${CONVS:-}
LATENCY=${LATENCY:-0s}
ONLY=${ONLY:-}
# sqlite: TideRT's SQLite and LangGraph's AsyncSqliteSaver, one LangGraph process.
# postgres: both on PG_DSN (one database each), LangGraph on LG_WORKERS uvicorn workers.
BACKEND=${BACKEND:-sqlite}
PG_DSN=${PG_DSN:-}
LG_WORKERS=${LG_WORKERS:-$(nproc)}
# Cores the runtimes run on (taskset list, e.g. 0-5); the mock and the load
# generator then run on the others. Empty: no pinning.
SERVER_CPUS=${SERVER_CPUS:-}
CLIENT_CPUS=${CLIENT_CPUS:-}
MOCK_PORT=${MOCK_PORT:-9101}
DG_PORT=${DG_PORT:-8100}
LG_PORT=${LG_PORT:-8200}
MOCK="http://127.0.0.1:$MOCK_PORT"
RESULTS="$WORK/results.jsonl"
VENV=${VENV:-$WORK/venv}
PIDS=()

cleanup() {
  for p in "${PIDS[@]:-}"; do [ -n "$p" ] && kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
}
trap cleanup EXIT

say() { printf '\n== %s\n' "$*"; }

wait_http() { # url, seconds
  for _ in $(seq 1 $(($2 * 5))); do
    curl -fsS -o /dev/null "$1" 2>/dev/null && return 0
    sleep 0.2
  done
  echo "timed out waiting for $1" >&2
  return 1
}

pin() { # cpus, command... : replaces the calling (sub)shell, so $! is the program
  local cpus=$1; shift
  if [ -n "$cpus" ]; then exec taskset -c "$cpus" "$@"; else exec "$@"; fi
}

pgdb() { # database name -> DSN of a fresh database on PG_DSN
  local admin=$PG_DSN name=$1
  psql "$admin" -qtAc "DROP DATABASE IF EXISTS $name" >/dev/null
  psql "$admin" -qtAc "CREATE DATABASE $name" >/dev/null
  python3 -c 'import sys, urllib.parse as u; p = u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/" + sys.argv[2])))' "$admin" "$name"
}

if [ "$BACKEND" = postgres ] && [ -z "$PG_DSN" ]; then
  echo "BACKEND=postgres needs PG_DSN (an admin DSN that may create databases)" >&2
  exit 2
fi

for port in $MOCK_PORT $DG_PORT $LG_PORT; do
  if (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then
    echo "port $port is already in use: stop what listens there, or set MOCK_PORT, DG_PORT, LG_PORT" >&2
    exit 2
  fi
done

say "work dir: $WORK"
: >"$RESULTS"

say "building"
(cd "$ROOT" && go build -o "$WORK/mockllm" ./bench/mockllm && go build -o "$WORK/load" ./bench/load)
if [ "$ONLY" != "langgraph" ]; then
  (cd "$ROOT" && make -s build-daemon build-workers)
fi

say "mock model on $MOCK (latency $LATENCY)"
(pin "$CLIENT_CPUS" "$WORK/mockllm" -addr "127.0.0.1:$MOCK_PORT" -latency "$LATENCY") >"$WORK/mockllm.log" 2>&1 &
PIDS+=($!)
wait_http "$MOCK/v1/models" 10

# Every turn must make two model calls and one tool call; a runtime that skips
# the tool would look faster than it is. Printed after each runtime.
check_calls() { # label
  local s; s=$(curl -fsS "$MOCK/stats")
  echo "$1: mock saw $(echo "$s" | jq .model_calls) model calls and $(echo "$s" | jq .tool_calls) tool calls in total so far"
}

run_levels() { # target, url, pids, extra args...
  local target=$1 url=$2 pids=$3
  shift 3
  for c in $LEVELS; do
    local convs=()
    if [ -n "$CONVS" ]; then convs=(-convs "$((CONVS > c ? CONVS : c))"); fi
    (pin "$CLIENT_CPUS" "$WORK/load" -target "$target" -url "$url" -c "$c" -turns "$TURNS" -pids "$pids" -out "$RESULTS" "${convs[@]}" "$@")
  done
}

# ---------------------------------------------------------------- TideRT
if [ "$ONLY" != "langgraph" ]; then
  say "TideRT on :$DG_PORT"
  DG="http://127.0.0.1:$DG_PORT"
  mkdir -p "$WORK/dg/app/bench-agent"
  TIDE_DB_DRIVER=sqlite TIDE_DB_DSN="$WORK/dg/tide.db"
  if [ "$BACKEND" = postgres ]; then TIDE_DB_DRIVER=postgres TIDE_DB_DSN=$(pgdb bench_tide); fi
  sed "s|__MOCK_URL__|$MOCK|" "$ROOT/bench/tide/bench-agent/app.yaml" >"$WORK/dg/app/bench-agent/app.yaml"
  cat >"$WORK/dg/config.yaml" <<EOF
server:
  host: "127.0.0.1"
  port: $DG_PORT
  profile: server
  auth_enabled: false
auth:
  enabled: false
  dev_mode: true
public_api:
  enabled: true
database:
  driver: $TIDE_DB_DRIVER
  dsn: "$TIDE_DB_DSN"
sessions:
  root: "$WORK/dg/sessions"
apps:
  root: "$WORK/dg/apps"
logging:
  level: warn
EOF
  T0=$(date +%s%N)
  (pin "$SERVER_CPUS" "$ROOT/bin/tided" -config "$WORK/dg/config.yaml" -data "$WORK/dg/data" run) >"$WORK/tided.log" 2>&1 &
  DG_PID=$!
  PIDS+=($DG_PID)
  wait_http "$DG/ready" 60
  echo "ready in $(( ($(date +%s%N) - T0) / 1000000 )) ms"

  H=(-H "Content-Type: application/json" -H "X-User-ID: bench")
  curl -fsS "${H[@]}" -X POST "$DG/api/apps/install" -d "{\"source\":\"$WORK/dg/app/bench-agent\"}" >/dev/null
  PROJECT=$(curl -fsS "${H[@]}" -X POST "$DG/api/published-projects" -d '{"name":"bench"}' | jq -r .id)
  curl -fsS "${H[@]}" -X PATCH "$DG/api/published-projects/$PROJECT" -d '{"enabled":true,"agents":["bench-agent"]}' >/dev/null
  KEY=$(curl -fsS "${H[@]}" -X POST "$DG/api/published-projects/$PROJECT/keys" -d '{"kind":"sk"}' | jq -r '.key // empty')
  [ -n "$KEY" ] || { echo "could not create a project key" >&2; exit 1; }

  say "TideRT: warm-up"
  "$WORK/load" -target tide -url "$DG" -key "$KEY" -c 4 -turns 2 -convs 8 >/dev/null
  say "TideRT: idle memory $(awk '/VmRSS/{printf "%.0f MB", $2/1024}' /proc/$DG_PID/status 2>/dev/null || echo n/a) (daemon only)"
  run_levels tide "$DG" "$DG_PID" -key "$KEY"
  check_calls TideRT
  kill "$DG_PID" 2>/dev/null || true
fi

# ---------------------------------------------------------------- LangGraph
if [ "$ONLY" != "tide" ]; then
  say "LangGraph on :$LG_PORT"
  LG="http://127.0.0.1:$LG_PORT"
  if [ ! -x "$VENV/bin/uvicorn" ]; then
    python3 -m venv "$VENV"
    "$VENV/bin/pip" install -q -r "$ROOT/bench/langgraph/requirements.txt"
  fi
  LG_ENV=(MOCK_URL="$MOCK" LANGGRAPH_DB="$WORK/langgraph.db")
  LG_ARGS=()
  if [ "$BACKEND" = postgres ]; then
    LG_ENV+=(LANGGRAPH_PG_DSN="$(pgdb bench_langgraph)")
    LG_ARGS=(--workers "$LG_WORKERS")
    (cd "$ROOT/bench/langgraph" && env "${LG_ENV[@]}" "$VENV/bin/python" server.py setup)
  fi
  T0=$(date +%s%N)
  (cd "$ROOT/bench/langgraph" && exec env "${LG_ENV[@]}" taskset -c "${SERVER_CPUS:-0-$(($(nproc) - 1))}" \
    "$VENV/bin/uvicorn" server:app --host 127.0.0.1 --port "$LG_PORT" --log-level warning "${LG_ARGS[@]}") >"$WORK/langgraph.log" 2>&1 &
  LG_PID=$!
  PIDS+=($LG_PID)
  wait_http "$LG/ready" 60
  echo "ready in $(( ($(date +%s%N) - T0) / 1000000 )) ms"

  say "LangGraph: warm-up"
  "$WORK/load" -target langgraph -url "$LG" -c 4 -turns 2 -convs 8 >/dev/null
  run_levels langgraph "$LG" "$LG_PID"
  check_calls "TideRT + LangGraph"
  kill "$LG_PID" 2>/dev/null || true
fi

say "results: $RESULTS"
command -v jq >/dev/null && jq -r '[.target, .concurrency, .turns, .errors, (.turns_per_s|floor), .p50_ms, .p95_ms, .p99_ms, (.peak_rss_mb|floor)] | @tsv' "$RESULTS" |
  (echo -e "runtime\tconc\tturns\terrors\tturns/s\tp50_ms\tp95_ms\tp99_ms\tpeak_rss_mb"; cat) | column -t
