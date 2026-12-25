---
id: advanced-21-rag-kb
title: "Advanced 21 - Knowledge base query"
sidebar_label: "Advanced 21: Knowledge base"
---

The `rag` module ships a complete retrieval-augmented
generation pipeline: pluggable vector backend (Qdrant,
pgvector, Elasticsearch),
embeddings worker embeddings, hybrid search (semantic + BM25),
chunking, cache, and citations. This tutorial walks the
agent through the **bootstrap → ingest → query → answer
with citations** loop.

## The YAML

```yaml title="app.yaml"
schema_version: 1

app:
  app_id: tuto-rag-kb
  name: Tuto - Knowledge Base Query
  version: "1.0"

runtime:
  mode: conversation
  workdir_mode: none
  tool_injection: direct

agents:
  - id: main
    role: assistant
    brain:
      provider: openai
      backend: openai_compat
      model: gpt-5-mini
      config:
        api_key: placeholder
        base_url: https://api.openai.com/v1
      temperature: 0.1
      max_tokens: 4096
    system_prompt: |
      You are a TideRT documentation assistant.

      First-turn bootstrap (only once per session):
      1. Call rag.list_knowledge_bases. If "default" is not in the
         result, call rag.ingest_directory with
         knowledge_base="default", path="./rag-kb",
         extensions=[".md"]. Wait for it to finish (it returns the
         chunk count). Ingesting into a knowledge base that does
         not exist yet creates it automatically - a separate
         rag.create_knowledge_base call is not required first.

      Then, on EVERY user question:
      1. Call rag.query with knowledge_base="default",
         query=<the user question rephrased as a search>,
         top_k=3.
      2. Answer based on what rag.query returned. Cite the
         file path for each fact. If the result list is
         empty, say so explicitly instead of guessing.

tools:
  modules:
    rag:
      config:
        embedding_model: minilm-l12
        backend:
          type: qdrant
          url: localhost:6334
        sources:
          - type: file
            path: "./rag-kb"
            extensions: [".md"]
            recursive: false
        auto_index:
          on_start: true
        max_documents: 1000
  capabilities:
    default_policy: auto
    max_risk_level: low
    grant:
      - module: rag
        actions:
          - query
          - list_knowledge_bases
          - knowledge_base_stats
          - ingest_directory
          - create_knowledge_base
```

## What it needs to run

- **A vector store.** `qdrant` talks to a Qdrant server at
  `backend.url` (gRPC, `localhost:6334` when omitted; a `6333`
  port is mapped to `6334`). There is no in-memory mode: with no
  server running, every rag tool fails with `connection refused`.
  For a local try, `docker run -p 6334:6334 qdrant/qdrant`.
  `pgvector` and `elasticsearch` are the other backends.
- **The embeddings worker.** `tide-worker-embeddings` turns text
  into vectors. The Linux release ships it next to `tided`;
  without it, ingesting fails with `embed: embeddings unavailable`
  and so does a query.

## Pitfalls to know

- **`config:` is optional.** A key written directly under `rag:`
  (anything other than `setup:`, `constraints:`, `middleware:`,
  `credential:` or `editable:`) is read as part of `config:`; if
  both carry the same key, the one under `config:` wins.
- **Relative paths start from the app's folder** when the app has
  no workdir (`workdir_mode: none`): `./rag-kb` is the folder
  next to `app.yaml`. A folder that is not there is refused:
  `directory "./rag-kb" not found`.
- **`auto_index.on_start: true` fires lazily, per app, the
  first time the rag engine is built for that app** (its first
  rag tool call in a session), not at daemon boot. Until then the
  configured sources have not been synced, so the tutorial's
  agent-driven ingest is the reliable path.
- **Ingesting auto-creates the knowledge base.**
  `rag.ingest_directory` (and `rag.ingest`/`rag.ingest_file`)
  create the target knowledge base if it doesn't exist yet.
- **A failed search is an error, not an empty result.** When the
  store or the embeddings cannot be reached, `rag.query` fails
  with `search failed: ...`, so the agent does not answer "nothing
  found" by mistake. With several knowledge bases, the ones that
  failed are listed under `failed_knowledge_bases`.
- **Grant the right actions.** Agents need `ingest_directory`
  in addition to `query` to run this tutorial's bootstrap. The
  default direct-tools build only exposes what
  `capabilities.grant` lists.

## Sample knowledge base

Three small Markdown files in a `rag-kb/` folder next to
`app.yaml`:

- `hooks.md`: how the Hooks V2 engine works, the list of
  events, condition types, action types.
- `sub-agents.md`: the 7 invocation modes of the Agent
  tool, what `role: coordinator` and `role: specialist`
  do.
- `modules.md`: the module system, shared vs per-app
  instances, direct vs discovery injection modes.

## Deploy and run

```bash
tide install tuto-rag-kb/   # the folder holding app.yaml and rag-kb/
tide chat tuto-rag-kb
```

`chat` is interactive - type (or paste) this as your first message:

```text
EXACT bootstrap then question. Follow this order, do not skip a step:
  1. Call rag.ingest_directory(knowledge_base="default", path="./rag-kb", extensions=[".md"]).
  2. Call rag.query(knowledge_base="default", query="hooks TideRT", top_k=3).
  3. Based on the rag.query results, answer: How do hooks work in TideRT? Cite the file path for each fact.
```

The hyper-explicit user prompt is needed because smaller
models often skip a tool when they think the data is
available from a previous call. A larger model would follow
the system_prompt's bootstrap order without hand-holding.

## Sample flow

**Tool call 1: `rag.ingest_directory`**

```json
params:
{
  "knowledge_base": "default",
  "path": "./rag-kb",
  "extensions": [".md"],
  "recursive": true,
  "max_files": 1000
}

result:
{
  "knowledge_base": "default",
  "files": 3,
  "chunks": 10
}
```

3 files ingested, chunked into 10 passages, written to the
Qdrant collection (created on the fly - there was no
`default` collection before this call).

**Tool call 2: `rag.query`**

```json
params:
{
  "knowledge_base": "default",
  "query": "hooks TideRT",
  "top_k": 3
}

result:
{
  "knowledge_bases": ["default"],
  "results": [
    {
      "text": "# Hooks in TideRT\n\nThe Hooks V2 engine intercepts every tool call before and after execution. Each hook declares an event (tool_start, tool_end, turn_start, turn_end, session_start, session_end, pre_compact, error, approval_request, agent_spawn, agent_complete), a condition, and an action.",
      "source": "hooks.md",
      "chunk": 0,
      "score": 1,
      "knowledge_base": "default"
    },
    ...
  ],
  "count": 3
}
```

`results[]` entries carry `source` (the citation label - the
filename by default) and `chunk` (its index within that file),
which is what the agent cites from.
`score` ranks the hits of one search: the best scores 1. Replayed on
v0.6.0 with a local Qdrant and three short files, the next two came
back at 0.5 and 0.33, so compare scores within a search, not across
searches.

**Assistant's final reply**:

```text
Plan: I ingested the Markdown docs, ran a search for
"hooks TideRT", and will answer based on the retrieved
results (citing sources).

What I did:
- Ingested ./rag-kb (Markdown).
  Ingest result: 3 files, 10 chunks added to KB "default".
- Queried the KB for "hooks TideRT" (top_k=3). The
  query returned relevant passages from:
    - hooks.md
    - modules.md (less relevant)

Answer - How hooks work in TideRT (facts with source):
- The Hooks V2 engine intercepts every tool call both
  before and after execution.
  [hooks.md]
- Each hook is defined by three parts: an event it
  listens for, a condition that must hold, and an action
  to run when triggered.
  [hooks.md]
- The supported hook events include: tool_start,
  tool_end, turn_start, turn_end, session_start,
  session_end, pre_compact, error, approval_request,
  agent_spawn, and agent_complete.
  [hooks.md]
- Hooks fire during the agent loop.
  [hooks.md]
- Hook state is isolated per session.
  [hooks.md]
```

Every fact is grounded in the indexed document, with the
file path inline.

## When to reach for this

- Documentation Q&A: the agent answers from your project
  docs, code comments, or wiki, with citations the user
  can verify.
- Compliance / audit: ground every answer in a primary
  reference so the auditor can re-read the cited passage.
- Long-running projects: re-index the configured `sources`
  on a schedule (`auto_index.schedule: 10m`, or a cron
  expression) so the knowledge stays fresh without manual
  re-ingest.

For sessionless, one-shot semantic search (no agent loop), call
`rag.query` via the HTTP / module execute API when your deploy
exposes it. There is **no** `rag.sql_query` tool in this build;
structure SQL access through `database.query` or knowledge-base sources
configured for DB ingestion.

## Production deployment

- Use a persistent backend in production:
  `backend: {type: qdrant, path: "<workspace>/qdrant_data"}`
  for local, or `{type: qdrant, url: "https://...", api_key: "..."}`
  for Qdrant Cloud.
- Pre-build the KB offline with the
  tool so the agent does not pay the ingest cost on first
  user turn.
- Set `cache.enabled: true` (opt-in, off unless declared) to
  dedupe repeated near-identical queries via the semantic
  cache.
- For multilingual content beyond English/French, swap
  the embedding model to `bge-m3` (100+ languages).
