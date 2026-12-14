---
id: rag
title: Knowledge bases (rag module)
sidebar_label: Knowledge bases
sidebar_position: 37
description: Knowledge bases, ingest, query, reindex.
---

# Knowledge bases (rag module)

The `rag` module indexes sources into knowledge bases and retrieves
for agents.

Authoritative tool table:
[reference/modules/rag](../reference/modules/rag.md).

## Agent tools (11)

`create_knowledge_base`, `delete_knowledge_base`,
`list_knowledge_bases`, `knowledge_base_stats`, `index_stats`,
`ingest`, `ingest_file`, `ingest_directory`, `query`, `reindex`,
`migrate_embeddings`.

## Zero-config

```yaml
tools:
  modules:
    rag: {}
```

## Configuration (high level)

Config is bound from YAML under `tools.modules.rag` (and related
module config). Important groups from `Config` in Go:

| Area | Notes |
|------|-------|
| `embedding_model` | String shortcut or `{id, dimensions, pooling}` |
| `backend` | Vector store settings (Qdrant / pgvector / Elasticsearch appear in code) |
| `pipeline` / `chunking` / `citations` / `cache` / `acl` | Retrieval and safety knobs |
| `sources` | File, DB, web, kafka-style source entries for the indexer |
| `auto_index` | `on_start`, `schedule` (cron string for indexer triggers) |
| `default_knowledge_base` | Default KB name |
| `max_knowledge_bases` / `max_documents` | Caps |

Source entries can carry their own `triggers` (`type`, `every`,
`cron`).

## Example

```yaml
tools:
  modules:
    rag:
      config:
        embedding_model: minilm-l12
        default_knowledge_base: docs
        auto_index:
          on_start: true
          schedule: ""   # optional cron for the indexer
        sources:
          - name: handbook
            type: file
            path: "{{workdir}}/docs"
            extensions: [.md, .txt]
            recursive: true
  capabilities:
    grant:
      - module: rag
```

## Related

- [rag module reference](../reference/modules/rag.md)
- [Built-in tools](04b-builtin-tools.md)
- [scheduler](../reference/modules/scheduler.md) for session wake-ups (unrelated to knowledge-base auto_index)
