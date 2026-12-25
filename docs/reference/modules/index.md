---
id: modules-index
title: Module reference
---

# Module reference

Each agent-facing module has a page below. To enable a module in an
app, add it under `tools.modules.<id>` in the YAML; the
[language reference](../../language/04-tools.md) documents the shape
of that block.

`context_builder` is auto-loaded on every app and is not declared
explicitly for ordinary apps.

:::tip The live source of truth
These pages are the *why and when*. For the exact tools and parameters of any
module, ask the running system: **`catalog.list_modules`** and
**`catalog.describe_module <id>`** read the real registry the compiler validates
against, so they can never be out of date. A builder agent should look modules
up there rather than trusting any hand-written list.
:::

## By category

### Core I/O

| Module | One-liner |
|--------|-----------|
| [filesystem](filesystem.md) | read, write, edit, multi_edit, glob, grep, delete. |
| [bash](bash.md) | Run shell commands from the session workdir. |
| [http](http.md) | HTTP requests. |
| [web](web.md) | Web search + fetch (extract is a `fetch` parameter, not a separate tool). |
| [browser](browser.md) | Drive a real browser session (open / act / read). |
| [database](database.md) | Connect to a database (postgres, mysql, mongodb, redis). |
| [appdb](appdb.md) | SQL on a SQLite database the runtime keeps in the session's folder. |
| [image](image.md) | Read, crop, resize, retouch, split and combine the images of the workspace. |

### Intelligence and orchestration

| Module | One-liner |
|--------|-----------|
| [memory](memory.md) | Cognitive memory: goal, todos, facts (system catalog module). |
| [agent_spawn](agent_spawn.md) | Spawn sub-agents (modes via one `Agent` tool). |
| [context_builder](context_builder.md) | Auto-loaded. Tool index, discovery meta-tools, prompt assembly. |
| [decide](decide.md) | Calibrated yes/no, choice and score decisions from a small model. |
| [scheduler](scheduler.md) | Recurring session wake-up (`schedule` → tide-background). |
| [llm_provider](llm_provider.md) | Brain / LLM call configuration. |

### Knowledge and retrieval

| Module | One-liner |
|--------|-----------|
| [rag](rag.md) | Hybrid retrieval over knowledge bases (BM25 + semantic, fused via RRF). |
| [database](database.md) | Connect to an external SQL/NoSQL database (see Core I/O). |

### Discovery and deployment

| Module | One-liner |
|--------|-----------|
| [catalog](catalog.md) | Discover the real modules/tools with exact params (`list_modules`, `describe_module`). |

### Workspace and source control

| Module | One-liner |
|--------|-----------|
| [workspace](workspace.md) | Git-backed change tracking (baseline / diff / approve). File I/O: see filesystem. |
| [vcs](vcs.md) | Git and GitHub: branch, commit, push, pull request. |


### Integration

| Module | One-liner |
|--------|-----------|
| [mcp](mcp.md) | Connect to external MCP servers. |
| [channels](channels.md) | Bidirectional I/O: webhook, cron, rss, telegram, discord, whatsapp, connector. |
| [connector](connector.md) | Native connectors (Gmail, Slack, GitHub, …) as agent tools. |
| [whatsapp](whatsapp.md) | Send a WhatsApp message from the connected number. |
| [lsp](lsp.md) | Language Server Protocol diagnostics (`notify_change`, `diagnostics`). |

**Registered in `tided`:** `appdb`, `bash`, `browser`, `catalog`,
`connector`, `database`, `decide`, `filesystem`, `http`, `image`, `lsp`, `mcp`,
`rag`, `scheduler`, `vcs`, `web`, `whatsapp`, `workspace`. (The authoritative, always-current
list is `catalog.list_modules`.)

**System catalog modules (built into the runtime directly, not a
separate registered module):** `memory`, `agent_spawn`,
`context_builder`, `channels` (manifest for background).

**Not a module:** [eventemitter](eventemitter.md) is the helper that `bash`,
`http` and the browser publish events with; it has no tools and is not
declared.

## YAML aliases

| Written in YAML | Becomes at compile time |
|-----------------|-------------------------|
| `tools.modules.workspace` (legacy file I/O intent) | `filesystem` |

The Git change-tracking module is still registered as `workspace`
in the runtime; do not confuse it with the filesystem alias.
`bash` has no separate `shell` alias - it's the module's own id.

## Tool naming

Modules expose actions via a fully-qualified name (FQN) like
`bash.run` or `filesystem.write`. The LLM always calls the
sanitised FQN (`bash__run`, `filesystem__write` - dots become
double underscores for provider function-name compatibility);
there's no short-name variant in the function-calling schema
itself.

The short names you see in a tool call bubble (`Bash`, `Write`,
`Edit`, `Grep`, `Glob`, `Agent`, `Remember`, ...) are a **chat
client display transform**, computed client-side from the FQN's
last segment - the daemon never sends a short name, and the model
never sees one. When restricting per-agent module access
([Agents - Tool surface](../../language/03-agents.md#tool-surface)),
list the action names in their FQN suffix form
(`{ bash: [run] }`, not `{ bash: [Bash] }`).

## How modules are exposed

Modules are the runtime's built-in capability set. Each module
exposes its own surface (config, params, constraints) that you wire
up from YAML.
