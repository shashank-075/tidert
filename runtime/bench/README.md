# Benchmark: TideRT and LangGraph, same agent, same model

Don't take our numbers for it: run them.

```bash
bench/run.sh
```

## What is measured

The same shop-assistant agent runs on both runtimes. Each turn is one user message answered by the agent:

1. a model call that asks for a tool,
2. one HTTP tool call,
3. a model call that writes the answer.

The model is `bench/mockllm`, a deterministic OpenAI-compatible server on the same machine. It answers at once by default, so the figures are the cost of the runtime itself: API, agent loop, tool dispatch, persistence. Set `LATENCY=500ms` to add the time a real model takes.

| | TideRT | LangGraph |
|---|---|---|
| Agent | `bench/tide/bench-agent/app.yaml` | `bench/langgraph/server.py`, `create_react_agent` |
| Served by | `tided`, public API `/v1/conversations` with `wait` | FastAPI and uvicorn |
| Tool | `http.get` | an `httpx` tool |
| Storage, `BACKEND=sqlite` | SQLite and the session journal | `AsyncSqliteSaver`, one process (SQLite does not take several writers) |
| Storage, `BACKEND=postgres` | Postgres | `AsyncPostgresSaver` over a `psycopg` pool, `LG_WORKERS` uvicorn workers (default: one per core) |

The LangGraph side follows LangGraph's own production guidance, and its
versions are pinned in `bench/langgraph/requirements.txt`.

`bench/load` opens conversations at a fixed concurrency and sends `TURNS` messages in each. For each level it reports:

- turns per second, and p50, p95 and p99 latency per turn;
- the peak resident memory of the server and all its descendant processes (Linux);
- the CPU time, user and system, those processes used per turn: what a turn costs in server time.

The database server is counted on neither side.

The runtime runs with `server.profile: server`, the sizing a production server gets. Without authentication it would otherwise take the `local` profile, which allows 32 model calls in flight and makes any level above that measure the queue.

The mock counts the model calls and tool calls it receives. The script prints the totals: each turn must cost two model calls and one tool call on both sides.

## The published series

```bash
PG_DSN=postgres://user:pass@127.0.0.1:5432/postgres bench/suite.sh
```

| Scenario | Model latency | Concurrent conversations | Turns each | Question |
|---|---|---|---|---|
| `overhead` | 0 | 1, 10, 50, 100 | 5 | What does the runtime itself cost per turn? |
| `model` | 1 s per call | 100, 500, 1000 | 3 | How many conversations waiting on a model does it carry? |
| `long` | 0 | 10 | 60 | Does a turn get slower as the conversation grows? |

Each scenario runs on SQLite and, with `PG_DSN`, on Postgres, `REPEAT` times
(default 3). `bench/report.py` writes `REPORT.md`: the machine, the versions,
and the median of the runs side by side. The `Bench` workflow runs the series
on a GitHub runner and attaches the report and the raw results.

For figures to publish, use a dedicated machine, and keep the runtimes off
the cores of the load generator and the mock: `SERVER_CPUS=0-11 CLIENT_CPUS=12-15`.

## Options

| Variable | Default | |
|---|---|---|
| `LEVELS` | `1 10 100` | concurrency levels |
| `TURNS` | `5` | messages per conversation |
| `LATENCY` | `0s` | time each model call takes |
| `ONLY` | | `tide` or `langgraph` |
| `BACKEND` | `sqlite` | `sqlite` or `postgres` |
| `PG_DSN` | | a Postgres DSN allowed to create databases, for `postgres` |
| `LG_WORKERS` | cores | uvicorn workers for LangGraph on Postgres |
| `SERVER_CPUS`, `CLIENT_CPUS` | | `taskset` core lists for the runtimes and for the mock and load generator |
| `CONVS` | 10 × concurrency | conversations per level |
| `WORK` | a temp dir | where builds, logs, databases and `results.jsonl` go |

Needs Go, Python 3.10+, `curl` and `jq`. The LangGraph side installs its packages in a virtualenv inside `WORK`.

## Results

- [2026-12-14, GitHub-hosted runner](results/2026-12-14-github-runner.md): 4 cores, 16 GB, the published series on
  SQLite and Postgres, median of 3 runs. A shared runner, not a dedicated machine: take the ratios more than the
  absolute figures, and run the series yourself to compare on your hardware.

## Sub-agents in parallel

```bash
bench/parallel/run.sh
```

A coordinator hands one task each to N sub-agents at once and waits for all of them. Each sub-agent runs `STEPS` steps. One step is a model call that takes `WAIT_MS`, followed by `CPU_MS` of work in the agent's own code: parsing a reply, cutting a mail, counting tokens. The model is simulated on both sides, so the figures are the cost of the runtime: starting the sub-agents, running them, persisting them, gathering the results.

| | TideRT | LangGraph |
|---|---|---|
| Code | `bench/parallel/tide` | `bench/parallel/langgraph/fanout.py` |
| Fan-out | `SpawnBatch` and `WaitAll` of the sub-agent manager | `Send` to a worker node, `max_concurrency` = N |
| Each sub-agent | its own conversation, written to the journal | one async node |
| Persistence | the production journal settings of `config.Defaults()`: fsync on | `AsyncSqliteSaver` |

The two scenarios answer two questions:

- **`CPU_MS=0`**: how many sub-agents waiting on a model the runtime carries, and what each one costs.
- **`CPU_MS=1.25`**: whether the sub-agents' own work runs on every core. The same TideRT run is repeated with `CORES` cores. With true parallelism, the time falls as cores are added.

Each measurement runs in a new process. The script prints the time to finish all sub-agents, the peak memory per sub-agent and the persistence used. Every line also goes to `results.jsonl`.

| Variable | Default | |
|---|---|---|
| `AGENTS` | `100 1000 5000 10000` | sub-agents started at once |
| `STEPS` | `4` | model calls per sub-agent |
| `WAIT_MS` | `250` | time each model call takes |
| `CPU_MS` | `0 1.25` | work after each model call, per scenario |
| `CORES` | `1 4 8 16` | core counts for the TideRT scaling run |
| `ONLY` | | `tide` or `langgraph` |
| `WORK` | a temp dir | builds, virtualenv and `results.jsonl` |

The full series starts tens of thousands of sub-agents: run it on a machine you can load.

### Results

To be filled from a run on a dedicated machine. Write down the CPU, the RAM, the disk, the OS and the commit.

## Making it fairer

Open an issue or a pull request if you think one side is set up badly. The aim is a comparison both communities agree with, not a flattering one.
