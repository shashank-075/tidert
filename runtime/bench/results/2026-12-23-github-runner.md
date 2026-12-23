# TideRT and LangGraph: the same agent, the same model

| | |
|---|---|
| CPU | AMD EPYC 9V45 96-Core Processor, 4 cores |
| Memory | 16 GB |
| OS | Linux 7.0.0-1024-azure |
| TideRT | v0.6.0-2-g9046ce7f |
| Go | go1.27.5 |
| Python | 3.13.18 |
| LangGraph | langgraph==1.3.3, langchain-openai==1.8.9 |

Run 51347429237 of the Bench workflow, `model` scenario only, one run per level.

Each turn is a model call that asks for a tool, one HTTP tool call, and a model call that answers, against the same mock model. Figures are the median of 1 runs. Memory and CPU are the runtime's own processes; the database server is not counted on either side.

## model

Each model call takes 1 s, like a real model: how many conversations the runtime carries at once.

### postgres

| Concurrent conversations | Turns/s TideRT | Turns/s LangGraph | × | p99 TideRT | p99 LangGraph | Peak memory TideRT | Peak memory LangGraph | CPU per turn TideRT | CPU per turn LangGraph | Errors |
|---|---|---|---|---|---|---|---|---|---|---|
| 500 | 241 | 143 | 1.7 | 2510 ms | 5085 ms | 1515 MB | 738 MB | 5.42 ms | 22.17 ms | 0 |
| 1000 | 372 | 141 | 2.6 | 3773 ms | 8729 ms | 2729 MB | 784 MB | 5.20 ms | 22.70 ms | 0 |
| 2000 | 462 | 143 | 3.2 | 6242 ms | 19259 ms | 3940 MB | 890 MB | 4.83 ms | 22.42 ms | 0 |
| 5000 | 512 | 131 | 3.9 | 13680 ms | 56578 ms | 5035 MB | 1209 MB | 4.54 ms | 23.60 ms | 768 |

### sqlite

| Concurrent conversations | Turns/s TideRT | Turns/s LangGraph | × | p99 TideRT | p99 LangGraph | Peak memory TideRT | Peak memory LangGraph | CPU per turn TideRT | CPU per turn LangGraph | Errors |
|---|---|---|---|---|---|---|---|---|---|---|
| 500 | 237 | 73 | 3.2 | 3145 ms | 8540 ms | 1571 MB | 209 MB | 5.98 ms | 13.00 ms | 0 |
| 1000 | 350 | 72 | 4.9 | 4039 ms | 15690 ms | 2737 MB | 259 MB | 5.94 ms | 13.25 ms | 0 |
| 2000 | 467 | 66 | 7.1 | 5742 ms | 33821 ms | 3886 MB | 379 MB | 5.16 ms | 14.57 ms | 0 |
| 5000 | 504 | 55 | 9.1 | 14749 ms | 99217 ms | 5339 MB | 739 MB | 4.71 ms | 17.35 ms | 1002 |

Reproduce: `bench/suite.sh` (see bench/README.md). Raw results: `all.jsonl`.

