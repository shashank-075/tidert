---
id: howtos-rag
title: Give an agent a knowledge base
sidebar_label: Knowledge base
---

An agent with a knowledge base answers questions from your documents. The agent
indexes the folder once, then on each question retrieves the
relevant chunks and uses them as context for the reply. Citations
make it easy to verify what the agent claims.

This how-to puts together three things from the tutorials:
**memory** isn't needed (the knowledge base keeps its own state), **tools** are the `rag.*` actions, and the agent loop is
unchanged.

## What you'll build

- A folder of three small markdown files about a fictional SaaS
  product (pricing, onboarding, refund policy).
- A YAML app `rag-bot` that uses the `rag` module.
- A two-question session where the agent retrieves the right file
  and quotes from it.

## Prerequisites

- A vector database the runtime can reach, named once in the
  runtime's config. Any of these works; the runtime does the rest
  (chunking, embeddings, indexing, search):

  ```yaml title="config.yaml"
  knowledge:
    vector:
      type: qdrant
      url: http://127.0.0.1:6334
      # type: postgres      # pgvector; add dsn: unless the runtime itself runs on Postgres
      # type: elasticsearch
      # url: http://127.0.0.1:9200
  ```

  For a local try, Qdrant runs in one command:
  `docker run -d -p 127.0.0.1:6333:6333 -p 127.0.0.1:6334:6334 qdrant/qdrant`.
  With `type: postgres` and no `dsn`, the runtime uses its own
  database, which only works when that database is Postgres; on the
  default SQLite install the daemon refuses to start and says so. The
  runtime creates the `vector` extension, which needs a role allowed
  to. Setting `knowledge.vector` also starts the
  embeddings worker: release builds compute embeddings on your
  machine, with a model downloaded on first use into
  `~/.tide/models`.
- A model key for the agent. Adjust the `brain` block to taste.

## Sample data

Three markdown files in a single directory.

```bash
mkdir -p ./rag-data
```

`rag-data/pricing.md`:

```markdown
# Pricing notes

Our SaaS plans:
- Starter: $29/month, 1 user, basic features
- Team: $99/month, 5 users, all features
- Enterprise: custom pricing, contact sales

Annual plans get 20% off. We do NOT offer free trials.
```

`rag-data/onboarding.md`:

```markdown
# Onboarding flow

New users go through:
1. Signup form (email + password, no SSO yet)
2. Email verification (link expires in 24h)
3. Workspace creation (one workspace per account)
4. Invite teammates (Team plan and above)

Average completion time: 8 minutes. Drop-off is highest at step 2.
```

`rag-data/refunds.md`:

```markdown
# Refund policy

Full refunds are issued within 30 days of purchase, no questions
asked. After 30 days, refunds are pro-rated for the unused portion
of the billing period. Annual plans cancelled mid-year are refunded
the remaining months minus a 10% admin fee.
```

## The YAML

```yaml title="app.yaml"
app:
  app_id: rag-bot
  name: Docs assistant
  version: "1.0"

runtime:
  mode: conversation
  workdir_mode: auto

agents:
  - id: main
    role: assistant
    brain:
      provider: deepseek
      model: deepseek-chat
      backend: openai_compat
      config:
        api_key: "{{secret.DEEPSEEK_API_KEY}}"
        base_url: https://api.deepseek.com/v1
      temperature: 0
      max_tokens: 512
    system_prompt: |
      You answer questions about a knowledge base named "docs".

      On the FIRST turn the knowledge base may not exist yet. If
      the user asks you to index something, do it in this order:
        1. rag.create_knowledge_base(name="docs")
        2. rag.ingest_directory(knowledge_base="docs", path=<the path>,
           extensions=[".md"])
      Then confirm in one short sentence.

      On follow-up turns, call rag.query(knowledge_base="docs",
      query=<the user question>) and answer based on the retrieved
      chunks. Cite the file name in your reply, e.g. (from pricing.md).

tools:
  modules:
    rag: {}
  capabilities:
    default_policy: auto

ui:
  greeting: "Ask me to index a folder, then ask questions about its content."
```

## Deploy and chat

```bash
tide install rag-bot.yaml
tide chat rag-bot --workdir ./rag-data
```

The CLI doesn't prompt for a working directory - it silently
defaults to whatever directory it's run from. Pass `-w`/`--workdir`
explicitly (or `cd ./rag-data` first) so the session's workdir is
the folder you want indexed.

## What the tools return

Run against a daemon with Qdrant, the three calls the prompt asks
for return:

```json
{"created": true, "dimension": 384, "model": "minilm-l12", "name": "docs"}
{"chunks": 3, "files": 3, "knowledge_base": "docs"}
```

Each small file is one chunk. Asked *"What's the refund policy
after 30 days?"*, `rag.query` returns `refunds.md` first, with a
score of 1:

```json
{"knowledge_base": "docs", "source": "refunds.md", "chunk": 0, "score": 1,
 "text": "# Refund policy\n\nFull refunds are issued within 30 days of purchase, ..."}
```

The agent answers from that text and cites `refunds.md`. The
`model` is whatever embeddings model the runtime is set to use.

## What's actually happening

The default `rag` module pipeline does **hybrid retrieval**: it
runs both BM25 (keyword) and semantic (vector) search in parallel,
fuses the results with reciprocal-rank fusion, and returns the
top-k chunks. With only three small files the fusion barely
matters, but the same pipeline scales to thousands of documents
without configuration changes.

The chunking strategy is `recursive` by default - the splitter
prefers paragraph boundaries, falls back to sentence boundaries,
then to fixed-size as a last resort. Override with
`chunking: { strategy: paragraph, size: 1000 }` under the rag
module config if your documents are unusual.

## What the system prompt is doing

`rag.ingest_directory` (and every ingest tool) creates the
knowledge base on the fly if it doesn't exist yet - `create_knowledge_base`
first isn't strictly required. The prompt still spells out the
two-step order because it reads clearly and keeps the two actions
conceptually separate, not because skipping the first step would
error.

The "cite the file name" rule turns the answer from a black box into
something verifiable. The user can `cat pricing.md` and check the
quote line by line. Without the citation rule the agent often
paraphrases without attribution.

## Hardening for production

The demo YAML is fine locally. For production:

- One vector database serves every app (`knowledge.vector`). An app
  that needs its own sets `tools.modules.rag.config.backend`
  (`type`, `url` or `dsn`, `api_key`), which wins over the runtime's.
- Use the real tool names: `rag.create_knowledge_base`,
  `rag.ingest_directory`, `rag.query`, etc. (see
  [rag](../reference/modules/rag.md) for the full list).

## Cross-references

- [rag module reference](../reference/modules/rag.md)
- [Knowledge bases in YAML](../language/37-rag.md)
- [YAML building blocks](../concepts/yaml-surface.md)
