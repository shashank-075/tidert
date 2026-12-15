# TideRT and LangGraph: the same agent, the same model

| | |
|---|---|
| CPU | Intel(R) Xeon(R) 6973P-C, 4 cores |
| Memory | 16 GB |
| OS | Linux 7.0.0-1020-azure |
| TideRT | v0.2.0-17-g9ca45da |
| Go | go1.27.4 |
| Python | 3.13.18 |
| LangGraph | langgraph==1.3.3, langchain-openai==1.8.9 |

Each turn is a model call that asks for a tool, one HTTP tool call, and a model call that answers, against the same mock model. Figures are the median of 3 runs. Memory and CPU are the runtime's own processes; the database server is not counted on either side.

## overhead

The model answers at once: what the runtime itself costs per turn.

### postgres

| Concurrent conversations | Turns/s TideRT | Turns/s LangGraph | × | p99 TideRT | p99 LangGraph | Peak memory TideRT | Peak memory LangGraph | CPU per turn TideRT | CPU per turn LangGraph | Errors |
|---|---|---|---|---|---|---|---|---|---|---|
| 1 | 131 | 60 | 2.2 | 13 ms | 22 ms | 183 MB | 559 MB | 5.40 ms | 15.60 ms | 0 |
| 10 | 552 | 142 | 3.9 | 38 ms | 140 ms | 210 MB | 571 MB | 3.74 ms | 21.76 ms | 0 |
| 50 | 464 | 145 | 3.2 | 336 ms | 694 ms | 272 MB | 598 MB | 3.85 ms | 21.60 ms | 0 |
| 100 | 512 | 149 | 3.4 | 461 ms | 1008 ms | 396 MB | 636 MB | 4.11 ms | 21.72 ms | 0 |

### sqlite

| Concurrent conversations | Turns/s TideRT | Turns/s LangGraph | × | p99 TideRT | p99 LangGraph | Peak memory TideRT | Peak memory LangGraph | CPU per turn TideRT | CPU per turn LangGraph | Errors |
|---|---|---|---|---|---|---|---|---|---|---|
| 1 | 126 | 55 | 2.3 | 14 ms | 25 ms | 191 MB | 121 MB | 5.20 ms | 15.80 ms | 0 |
| 10 | 492 | 59 | 8.4 | 41 ms | 285 ms | 213 MB | 127 MB | 3.86 ms | 15.46 ms | 0 |
| 50 | 524 | 58 | 9.1 | 173 ms | 1185 ms | 285 MB | 150 MB | 4.08 ms | 15.56 ms | 0 |
| 100 | 497 | 58 | 8.5 | 469 ms | 2116 ms | 398 MB | 155 MB | 4.11 ms | 15.38 ms | 0 |

## model

Each model call takes 1 s, like a real model: how many conversations the runtime carries at once.

### postgres

| Concurrent conversations | Turns/s TideRT | Turns/s LangGraph | × | p99 TideRT | p99 LangGraph | Peak memory TideRT | Peak memory LangGraph | CPU per turn TideRT | CPU per turn LangGraph | Errors |
|---|---|---|---|---|---|---|---|---|---|---|
| 100 | 49 | 49 | 1.0 | 2225 ms | 2237 ms | 356 MB | 622 MB | 4.81 ms | 19.24 ms | 0 |
| 500 | 236 | 137 | 1.7 | 2761 ms | 5319 ms | 681 MB | 731 MB | 4.20 ms | 22.56 ms | 0 |
| 1000 | 399 | 132 | 3.0 | 3410 ms | 9549 ms | 1069 MB | 774 MB | 4.04 ms | 23.34 ms | 0 |

### sqlite

| Concurrent conversations | Turns/s TideRT | Turns/s LangGraph | × | p99 TideRT | p99 LangGraph | Peak memory TideRT | Peak memory LangGraph | CPU per turn TideRT | CPU per turn LangGraph | Errors |
|---|---|---|---|---|---|---|---|---|---|---|
| 100 | 49 | 48 | 1.0 | 2184 ms | 2451 ms | 360 MB | 171 MB | 4.56 ms | 14.46 ms | 0 |
| 500 | 238 | 58 | 4.1 | 2672 ms | 9380 ms | 689 MB | 197 MB | 4.10 ms | 15.57 ms | 0 |
| 1000 | 402 | 58 | 6.9 | 3290 ms | 18717 ms | 1052 MB | 254 MB | 3.95 ms | 15.47 ms | 0 |

## long

60 turns per conversation: whether a turn gets slower as the conversation grows.

### postgres

| Concurrent conversations | Turns/s TideRT | Turns/s LangGraph | × | p99 TideRT | p99 LangGraph | Peak memory TideRT | Peak memory LangGraph | CPU per turn TideRT | CPU per turn LangGraph | Errors |
|---|---|---|---|---|---|---|---|---|---|---|
| 10 | 367 | 45 | 8.2 | 52 ms | 638 ms | 241 MB | 632 MB | 5.70 ms | 67.34 ms | 0 |

### sqlite

| Concurrent conversations | Turns/s TideRT | Turns/s LangGraph | × | p99 TideRT | p99 LangGraph | Peak memory TideRT | Peak memory LangGraph | CPU per turn TideRT | CPU per turn LangGraph | Errors |
|---|---|---|---|---|---|---|---|---|---|---|
| 10 | 407 | 21 | 19.5 | 45 ms | 889 ms | 239 MB | 174 MB | 5.48 ms | 44.59 ms | 0 |

Reproduce: `bench/suite.sh` (see bench/README.md). Raw results: `all.jsonl`.

