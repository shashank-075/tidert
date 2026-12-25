---
id: yaml-surface
title: What you can use in app YAML
sidebar_label: YAML building blocks
description: Modules, tools, and primitives available when writing a TideRT app.
---

# What you can use in app YAML

This page is the inventory for **app authors**. Everything below
is something you declare or call from `app.yaml` (and optional
bundle files). Copy examples from the tutorials and paste them
into your own app.

## Modules you can enable

Declare them under `tools.modules`:

| Module | Tools (actions) | Typical use |
|--------|-----------------|-------------|
| `bash` | `run` | Shell commands |
| `browser` | `open`, `act`, `read` | Browser automation |
| `database` | `connect`, `query`, `disconnect` | SQL / data stores |
| `filesystem` | `read`, `write`, `edit`, `multi_edit`, `glob`, `grep`, `delete` | Files in the workdir |
| `http` | `request`, `download`, `upload` | HTTP calls |
| `lsp` | `diagnostics`, `notify_change`, `reload_app` | Language-server feedback |
| `mcp` | Virtual tools from MCP servers | External tool servers |
| `connector` | Dynamic (connected connectors) | TideRT connectors |
| `rag` | Search / ingest family (see [rag](../reference/modules/rag.md)) | Knowledge bases |
| `scheduler` | `schedule` | Timed wake-ups |
| `web` | `search`, `fetch` | Web search and fetch |

Also available without a full module page in every tutorial:

| Id | Role in YAML |
|----|----------------|
| `memory` | Goals, remember, tasks |
| `context_builder` | Meta-tools (discovery, parallel, background) |
| `agent_spawn` | Multi-agent `agent` tool |
| `channels` | Background I/O adapters (webhook, cron, …) |

## Built-in meta tools

When discovery / context injection is on, agents can use tools such as:

`search_tools`, `get_tool`, `execute_tool`, `run_parallel`,
`background_run` (including watch loops), and when enabled
`ask_user`, `use_skill`, memory helpers, `agent`.

Details: [Built-in tools](../language/04b-builtin-tools.md),
[Primitives](../language/04c-primitives.md).

## Channels you can declare

Under `tools.modules.channels.config.providers`, adapters such as
**webhook**, **cron**, **rss**, **telegram**, **discord**,
**whatsapp**, and **connector** start a background app. See
[Channels](../language/40-channels.md). To let people talk with an agent on
WhatsApp, Telegram or another platform, declare a `channel:` there instead:
[Connect a messaging channel](../howtos/connect-a-channel.md).

## Next steps

- Start writing: [Getting started](../language/01-getting-started.md)
- Full grammar: [Language](../language/00-index.md)
- Per-module pages: [Module reference](/docs/reference/modules/)
