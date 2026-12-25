---
id: database
title: database Module
sidebar_label: database
sidebar_position: 8
description: SQL/NoSQL connections - connect, query, disconnect.
---

# database

Connect to a database and run queries: `connect` opens a connection, `query`
runs SQL (or the store's query language), `disconnect` closes it. Supports
Postgres, MySQL, MongoDB and Redis.

:::tip Exact tools and parameters
**`catalog.describe_module database`** returns the real tools and every
parameter, from the live registry - the authority for what actually runs.
:::

Tools, at a glance: `connect`, `query`, `disconnect`.

## Gotchas

- Configure named databases in the module config; raw `dsn` connect is gated by
  module policy (`allow_raw_dsn` and related settings).
- Keep the agent read-only unless it truly needs to write - grant only `connect`
  + `query` for an analyst, and describe the schema in the prompt so it doesn't
  guess table names.

## A working app

Compiles as-is. The brain calls the provider directly with your key; on a runtime connected to a TideRT gateway, use a model the gateway serves instead (see [where the model runs](../../language/03-agents.md#where-the-model-runs-directly-or-through-your-gateway)).

```yaml
app:
  app_id: db_analyst
  name: Database Analyst
runtime:
  mode: conversation
  entry_agent: main
agents:
  - id: main
    system_prompt: |
      Answer questions about the database: connect, run read-only SQL to
      explore, and summarise results. Disconnect when done.
    brain:
      provider: openai
      backend: openai_compat
      model: gpt-4.1
      config:
        api_key: "{{secret.OPENAI_API_KEY}}"
        base_url: https://api.openai.com/v1
tools:
  modules:
    database: {}
  capabilities:
    grant:
      - module: database
        tools: [connect, query, disconnect]
```

## Related

- [Security / capabilities](../../language/11-security.md)
