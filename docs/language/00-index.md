---
id: index
slug: /language/
title: TideRT App Language Reference
sidebar_label: Overview
---

TideRT apps are declared in a single YAML file. The compiler
parses that YAML and the daemon runs it.

There is **one canonical schema (v2)**. The usual surface is
**eight top-level blocks**, plus additional first-class blocks
when you need them (`context`, `documents`, `docs`, `templates`, `requirements`). Every field has exactly one home; two flat root
keys (`modules:`, `capabilities:`) are still accepted as aliases -
see [The two root-level aliases](#the-two-root-level-aliases) below
for the full, exact list. Anything else at the root is an
unknown-key compile error.

The optional `schema_version: 1` declaration at the top of the file
future-proofs against breaking changes.

## The usual 8 blocks

| Block | Required | What it holds | Doc |
|-------|----------|---------------|-----|
| `app:` | **Yes** | Identity - `app_id`, `name`, `version`, `icon`, `color`, `tags`, `quick_prompts`. | [App Configuration](02-app-config.md) |
| `runtime:` | No (defaults) | Lifecycle - `mode`, `entry_agent`, `max_turns`, `timeout`, `hooks`, `middleware`, `context`, `workdir`, `modes` / `default_mode`. | [App Configuration](02-app-config.md), [Modes](42-modes.md), [Middleware](17-middleware.md), [Tool Hooks](31-tool-hooks.md), [Context Management](06-context-management.md) |
| `agents:` | At least 1 in practice | List of agents. Each has `id`, `role`, `brain`, `system_prompt`, `modules`, `pool`, `delegate_to`. | [Agents](03-agents.md), [Multi-Agent](12-multi-agent.md) |
| `tools:` | No | What the agent can call: `modules` (dict), `capabilities` (grant / deny), `channels` (dict). | [Tools](04-tools.md), [Built-in Tools](04b-builtin-tools.md), [MCP Servers](04d-mcp.md), [Channels](40-channels.md), [Security](11-security.md) |
| `security:` | No | `credentials_schema` and `guard` - the two sub-keys. Path confinement (the "sandbox") isn't declared under `security:` at all; it's automatic, tuned per module via `tools.modules.<id>.constraints`. | [Workdir Sandbox](../reference/runtime/workdir-sandbox.md), [credentials.md](../reference/runtime/credentials.md) |
| `ui:` | No | Client display: `theme`, `features`, `widgets`, `workspace` (renderer), `slash_commands`, `quick_prompts`, `greeting`. Mostly client-side; the daemon still reads a few UI fields (for example activity / tool-call inject hints). Live app preview is the `preview` / `previewshot` modules plus HTTP `/preview/serve/...`. | [Client Manifest](44-client-manifest.md) |
| `dev:` | No | Developer affordances: `skills`, `variables`, `include` (fragmentation). | [Skills System](21-skills.md), [Bundle namespaces](38-bundle-namespaces.md) |
| `flow:` | No | Optional declarative orchestration graph for multi-agent apps. Top-level since v2 because it changes how agents coordinate (explicit scenography vs implicit `Agent()` calls). | [Flows](07-flows.md) |

Also accepted on the root (see [App Configuration → Top-level blocks](02-app-config.md#top-level-blocks-appdefinition)):
`context:`, `documents:`, `docs:`, `templates:`, `requirements:`.

The `ui.workspace` block (renderer) is a different concept from
`runtime.workdir` (filesystem path) - don't confuse the two.

## Quick example

This example uses a local Ollama model so no external credentials
are required. Replace the brain block to use any other provider
(`provider: openai`, `provider: anthropic`, `provider: deepseek`,
etc.); see [Agents](03-agents.md) for the full list.

```yaml title="app.yaml"
app:
  app_id: my-assistant
  name: My Assistant

runtime:
  mode: conversation

agents:
  - id: assistant
    role: assistant
    brain:
      provider: ollama
      model: qwen2.5:7b-16k
      backend: openai_compat
      config:
        base_url: http://localhost:11434/v1
        api_key: ollama
    system_prompt: |
      You are a helpful assistant. Reply concisely.

tools:
  modules:
    memory: {}
  capabilities:
    default_policy: auto
    grant:
      - module: memory
        actions: [remember]

ui:
  greeting: "Hello! How can I help?"
```

`qwen2.5:7b-16k` is `qwen2.5:7b` with a 16384-token window;
[Getting started](01-getting-started.md) shows how to make it. Ollama's
default 4096-token window is too small for the runtime's instructions.

Deploy and chat with it:

```bash
tided -config config.yaml                  # daemon if not running (subcommand `run` is optional)
tide install my-assistant.yaml             # deploy + arm channel providers
tide chat my-assistant                     # talk to it
```

## The two root-level aliases

Only two legacy flat keys are still accepted directly on the YAML
root - everything else needs its canonical home under `tools:` /
`security:` / `ui:` / `dev:` / `runtime:` or it's an unknown-key
compile error, full stop:

| Root key | Folds into | Merge behavior |
|----------|------------|-----------------|
| `modules:` | `tools.modules` | Per-entry: a name already declared under `tools.modules` wins over the root-level one. |
| `capabilities:` | `tools.capabilities` | Whole-block: only applies if `tools.capabilities` isn't set at all. |

Separately, `workspace` used as a *module id* (under `tools.modules`
or a root-level `modules:`) is always rewritten to `filesystem` -
see [Built-in Tools](04b-builtin-tools.md#file-tools-filesystem).
That's a module-name alias, not a shape migration.

## Documentation by topic

### Getting started

- [Getting Started](01-getting-started.md) - install, first app, run loop
- [App Configuration](02-app-config.md) - exhaustive reference for the 8 blocks
- [Examples](15-examples.md) - complete real-world apps

### Agents and tools

- [Agents](03-agents.md) - agent definition, brain, providers, fallback
- [Multi-Agent](12-multi-agent.md) - coordinator + specialists, `agent_spawn`, isolation
- [Tools](04-tools.md) - adaptive tool injection, discovery, semantic search
- [Built-in Tools](04b-builtin-tools.md) - delegation, memory, todo, messaging
- [Execution Primitives](04c-primitives.md) - parallel execution, watch loops, scheduler
- [MCP Servers](04d-mcp.md) - connect external MCP servers, OAuth2
- [Web Module](19-web.md) - search + fetch + parse
- [LSP Diagnostics](27-lsp.md) - real-time code diagnostics

### Memory and context

- [Cognitive Memory](05-memory.md) - working memory, tasks, notes, facts
- [Context Management](06-context-management.md) - compaction, summary brain, hooks
- [Knowledge bases](37-rag.md) - hybrid retrieval, citations, multiple vector-store backends

### Runtime control

- [Flows](07-flows.md) - declarative orchestration graph
- [Middleware Pipeline](17-middleware.md) - secret masking, content filter, response filtering
- [Tool Hooks](31-tool-hooks.md) - pre/post hooks around tool calls
- [Skills System](21-skills.md) - `/commit`, `/review`, custom commands
- [Channels (background mode / bidirectional I/O)](40-channels.md) - cron, webhook, telegram, discord, whatsapp, rss, connector
- [Background Sessions](38-background-sessions.md) - mono / multi session modes
- [Macros](08-macros.md) - reusable YAML fragments
- [Composition](22-composition.md) - referencing other apps
- [Rules](33-rules.md) - modular project instructions

### Security

- [Capabilities](11-security.md) - `default_policy`, grant / deny, approve gates
- [Guard](43-guard.md) - a decision model checks the calls you choose
- [Modes](42-modes.md) - Plan/Build-style overlays; user- or agent-switched (`change_mode`)
- [Auth](22-auth.md) - JWT, per-user installs

### UI and client

- [Client Manifest](44-client-manifest.md) - `features`, `theme`, `slash_commands`
- Widgets - declarative UI primitives
- [filesystem](../reference/modules/filesystem.md) / [workspace](../reference/modules/workspace.md) - file I/O, Git tracking
- [Bundle namespaces](38-bundle-namespaces.md) - `{{prompt.X}}`, `{{include:}}`, `app-reload`

### Shipping apps

- [Production checklist](36-production.md) - harden app YAML for real use
- [Multi-tenant installs](45-multi-tenant.md) - system-wide vs per-user apps
- [Bundle namespaces](38-bundle-namespaces.md) - prompts, skills, assets
- [External APIs](14-api-integration.md) - `http` module from an app
- [Expressions](10-expressions.md) - `{{env.X}}`, `{{secret.X}}`, …

## Modules

See [YAML building blocks](../concepts/yaml-surface.md) for the
inventory. Per-module pages:
[reference/modules/](/docs/reference/modules/).

Common modules: `bash`, `browser`, `database`, `filesystem`,
`http`, `lsp`, `mcp`, `connector`, `rag`, `scheduler`, `web`,
`workspace`, `appdb`, `decide`, `vcs`, `whatsapp`, plus `memory`, `agent_spawn`,
`context_builder`, and `channels`. Widgets live under
`ui.widgets`.

## From YAML to a running chat

```mermaid
flowchart LR
    yaml["Write app.yaml"] --> install["tide install"]
    install --> chat["tide chat / UI"]
```

1. Author the YAML (and optional bundle files).
2. Install into your TideRT instance - the daemon compiles it
   server-side and reports diagnostics if anything's wrong.
3. Chat, or let a background channel provider wake the app.

### Tool delivery - direct, compact, or discovery

Control how many tool schemas the model sees up front with
`runtime.tool_injection` (or let TideRT pick from tool count):

- **direct** - full schemas up front (small apps).
- **compact_direct** - short descriptions; full schema via `get_tool`.
- **discovery** - meta-tools (`search_tools`, `get_tool`,
  `execute_tool`, `run_parallel`, `background_run`, …) first;
  domain tools on demand.

See [Discovery tutorial](../tutorial/advanced-03-discovery.md).

### LLM compatibility

Three backends are supported via `agents[].brain.backend`:
`openai_compat` (default), `anthropic`, and `github_copilot`.

- `openai_compat` - any OpenAI-compatible `/v1` endpoint
  (OpenAI, DeepSeek, Groq, Mistral, Together, Ollama, vLLM, LM Studio,
  OpenRouter, Cerebras, Perplexity, Fireworks, xAI, Gemini, ...).
- `anthropic` - Anthropic SDK.
- `github_copilot` - uses your GitHub Copilot subscription.

Tool schemas always go out through the API's native `tools=`
parameter, whatever the backend. Some models - small local ones
especially - answer with a tool call shaped as plain text instead
of a structured `tool_calls` reply anyway; when that happens, a
multi-format recovery parser tries to salvage a call out of the
text before giving up. See
[Tools → When a model answers in plain text instead of calling a tool](04-tools.md#when-a-model-answers-in-plain-text-instead-of-calling-a-tool).

```bash
# Auth
tide login
tide logout
tide whoami

# App lifecycle
tide install <app.yaml>
tide list
tide uninstall <app-id>
tide enable <app-id>
tide disable <app-id>
tide app-reload <app-id>
tide app-info <app-id>
tide app-status <app-id>

# Secrets
tide secret list <app-id>
tide secret get <app-id> <key>
tide secret set <app-id> <key>
tide secret delete <app-id> <key>

# Chat
tide chat <app-id>
tide chat <app-id> -s <sid>
echo "Summarise README.md" | tide chat <app-id>   # no terminal: one turn per line, answers on stdout
tide sessions <app-id>

# Daemon reachability (CLI client)
tide status
tide doctor
tide daemon-stats
```

Without a terminal (a pipe, a file, a CI job), `tide chat` sends each line of
its input as a message, waits for the turn to end and writes the agent's
answers to stdout; the session id goes to stderr. It exits with an error when
a turn fails, or when the agent waits for an approval, which needs the
interactive chat (`tide chat <app-id> -s <sid>`).

Full flag lists: `tide --help`. For installing `tided` as a
system service (`install` / `start` / `stop` / ...), see
[Install](../install.md) and [Production Deployment](36-production.md).
