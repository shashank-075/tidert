---
id: rag
title: rag Module
sidebar_label: rag
sidebar_position: 15
description: Self-hosted knowledge bases - ingest, query, reindex.
---

# rag

Knowledge bases you host yourself: ingest documents, then retrieve relevant
passages at query time (hybrid BM25 + semantic). Reach for this when you want
control over the vector backend and chunking.

:::tip Exact tools and parameters
**`catalog.describe_module rag`** returns the real tools and every parameter,
from the live registry - the authority for what actually runs.
:::

Tools, at a glance: `create_knowledge_base`, `list_knowledge_bases`,
`knowledge_base_stats`, `delete_knowledge_base`, `ingest`, `ingest_file`,
`ingest_directory`, `query`, `reindex`, `index_stats`, `migrate_embeddings`.

## Gotchas

- `query` retrieves; it does **not** write the answer. The agent's own model
  writes the answer from what `query` returned.
- Database/web sources are configured on the module and driven by the indexer as
  background indexing - that's config, not agent tool calls. `auto_index.schedule`
  is a cron string handled by the indexer directly.

## A working app

Compiles as-is. The brain calls the provider directly with your key; on a runtime connected to a TideRT gateway, use a model the gateway serves instead (see [where the model runs](../../language/03-agents.md#where-the-model-runs-directly-or-through-your-gateway)).

```yaml
app:
  app_id: kb_assistant
  name: Knowledge Assistant
runtime:
  mode: conversation
  entry_agent: main
agents:
  - id: main
    system_prompt: |
      Answer from the knowledge bases: query for relevant passages, then write
      the answer from what you retrieved. Ingest new documents when asked.
    brain:
      provider: openai
      backend: openai_compat
      model: gpt-4.1
      config:
        api_key: "{{secret.OPENAI_API_KEY}}"
        base_url: https://api.openai.com/v1
tools:
  modules:
    rag: {}
  capabilities:
    grant:
      - module: rag
        tools: [query, create_knowledge_base, ingest, ingest_file, list_knowledge_bases]
```

## Related

- Longer YAML / concepts: [Knowledge bases](../../language/37-rag.md)
