# Log-native memory

Status: proposal. The session log is already the single source of truth of TideRT; this design makes it the agent's memory as well, from the first event, without ever changing an event once written.

## Goals

1. Nothing said or done is ever lost: every answer can be traced to the events it comes from.
2. Memory never blocks a turn and adds no model call and no store access to the send path.
3. What the model sees, what the agent remembers and what it can prove come from one log, so they never disagree.
4. Memory improves when its derivations improve: replaying the log rebuilds every layer with the new method, for conversations of any age.
5. Measured, not claimed: every layer stays only if it wins on the benchmarks below, at equal reader, judge and questions.

## Where we start (verified in the code, 2026-12-12)

- One append-only JSONL log per session; events carry `seq`, `ts`, `session_id`, `app_id`, `user_id`, a typed payload; messages carry role, parts (text, tool call, tool result, media), reasoning and `extra`.
- Log rotation merges messages into the snapshot, so `Bus.Transcript` returns every message of a session after any compaction.
- Context compaction is metadata over the log (`ContextCompaction`, `SummarySegments`, `PreparedSummary`); the log is never truncated by it.
- Working memory (`goal`, `facts`, todos) is per session.
- `recall.Index` (branch `feat/recall-index`): incremental BM25 over log documents keyed by `seq`, with model-free benchmarks on LoCoMo and LongMemEval-S.

## Principles

- **The log is immutable truth; memory is derived views.** Like the indexes of a database: built from the log, keyed by `seq` and offsets, rebuildable, versioned. A derived item is never the only copy of anything.
- **Corrections are new events.** A changed fact is an event that supersedes an earlier one by reference; nothing is overwritten. Both "what is it now" and "what was it then" stay answerable.
- **Originals answer, summaries orient.** Summaries are written from original events only (rewrite depth at most one), never from other summaries. Recall returns original spans.
- **Off the critical path.** Derivations run in the background after the event is durable; the send path reads in-memory structures only.
- **Model calls are the exception.** Everything that can be derived without a model is (passages, lexical index, dates, neighbours); model work (embeddings, extraction, summaries) is batched and bounded by configuration.
- **Generic.** No domain, language or vendor is assumed; every limit is configuration.

## Event additions

All optional and backward compatible; old logs stay valid and are indexed with what they have.

| Field | On | Purpose |
|---|---|---|
| `speaker` | message | who spoke when it is not the role (a named user, another agent, a channel contact) |
| `occurred_at` | message, memory | when the thing happened, when it differs from `ts` (a scheduled event, a backfilled import) |
| `scope` | event | memory scope the event belongs to: session (default), user, app, organization |
| `content_hash` | message | stable identity of a span, for deduplication and citation checks |
| `supersedes` | memory | `seq` (and span) of the fact this event replaces |

New event types: `memory_fact_superseded` (a correction), `memory_layer_built` (a derived layer reached a `seq` with a given derivation version; lets readers know what is indexed and lets replay resume).

## Derived layers

Each layer records the derivation version and the last `seq` it covers, per scope. Each item points back to `(session, seq, part, byte range)`.

1. **Passages.** Messages and tool results split into passages of bounded size on sentence and structure boundaries, each with date, speaker, role and position. Long tool output stops being all-or-nothing.
2. **Lexical index.** BM25 over passages, with a context field built from neighbouring passages; analyzer per language.
3. **Dense index.** Embeddings of passages, computed in batches by a configured model; exact search to begin with, an approximate index when a scope grows past a configured size.
4. **Timeline.** Dated events extracted from passages with their `occurred_at` and relative dates resolved against the message time.
5. **Entities.** Entity, property and value triples with their source span and validity interval; supersession links from correction events.
6. **Summary tree.** The tree of the paper: nodes over closed ranges of the log, each written from original messages, recorded as events, used to represent ranges the budget cannot show verbatim.

Layers 1 to 2 need no model. Layers 3 to 6 are optional and measured one by one.

## Read path

At each model call, in memory, without a model call:

1. **Demand.** The current request, the agent's open task and its last tool calls form the query; a gate skips recall when the turn is self-contained.
2. **Retrieve.** Lexical and dense rankings over the scopes the session may read, fused by rank; timeline and entity lookups when the query is temporal or about an entity.
3. **Assemble.** Original passages, deduplicated by span, admitted in rank order under the exact token budget of the view (the prompt ledger); ranges that do not fit are represented by the covering node of the summary tree, so every part of the history is represented once.
4. **Cite.** Every recalled span carries its `seq`; the agent can open any of them in full with `read_history`, and search beyond the view with `search_history`.

## Scopes

A session reads its own log and the derived layers of the scopes it is granted: its user's other sessions, its app, its organization. Indexes are per scope; a query fans out to the granted scopes and fuses the results. Access rules come from configuration and the existing identity of the session.

## Performance budget

- Send path: no network call, no disk read, no tokenization of uncounted text beyond the existing ledger; recall under a configured latency target measured by benchmark (lexical search on 100k passages in single-digit milliseconds).
- Background: derivation throughput and lag are metrics; lag never blocks a turn.
- Memory footprint per scope is reported by the benchmarks.

## Evaluation

Model-free first, then with a reader and a judge identical to the published systems:

| Benchmark | Measures | Published best (self-reported) |
|---|---|---|
| LongMemEval-S / -M | single and multi-session recall, temporal, updates, abstention | 95-96% |
| LoCoMo categories 1-4 | long conversations, multi-hop, temporal | 93-94% |
| LongMemEval-V2 | experience from web-agent trajectories | 74.9% (84.0% claimed) |
| An agent task suite with forced compactions | task success after 1, 5, 20 compactions | to be set |

Tuning is done on a development split and reported on held-out questions; every component is ablated.

## Milestones

1. Passages and passage-level benchmarks (no model).
2. Hybrid ranking with embeddings; cost announced before any run.
3. Read path in the engine under the prompt ledger, replacing the agent-only search tool as the primary recall.
4. Supersession events and the timeline.
5. Entities and cross-scope recall.
6. Summary tree built incrementally from the log.
7. Full benchmark runs and the paper section.

Data protection (erasure in an append-only log) is deliberately out of scope of this version.
