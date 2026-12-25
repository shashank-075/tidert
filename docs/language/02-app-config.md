---
id: app-config
---

# App Configuration

Canonical app YAML for TideRT. Unknown keys are rejected when the
compiler schema enforces them. The [app.yaml reference](app-yaml-reference.md)
lists every field, what it accepts and what it does.

> Tool names in examples must match registered modules. Prefer
> `database.query`, `http.request`, `scheduler.schedule`. See
> [YAML building blocks](../concepts/yaml-surface.md).

## Top-level blocks (`AppDefinition`)

| Block | Required | Role |
|-------|----------|------|
| `schema_version` | no | Version of the format: `1`, the default. `2`, its former number, is accepted with a warning; any other value stops the install. |
| `app` | yes | Identity (`app_id`, `name`, ...) |
| `runtime` | no | Modes, workdir, hooks, injection |
| `agents` | no | Agent list |
| `tools` | no | `modules`, `capabilities`, `channels` |
| `security` | no | Credentials schema, guard |
| `ui` | no | Client manifest |
| `dev` | no | Variables, skills, secrets helpers |
| `flow` | no | Declarative flow graph |
| `templates` | no | Seed / preview templates |
| `requirements` | no | Install requirements |
| `context` | no | Context inject blocks |
| `documents` | no | Document declarations |
| `docs` | no | In-app docs |
| `modules` / `capabilities` | no | Legacy top-level aliases |

## `app`

Typical fields: `app_id`, `name`, `short_name`, `version`,
`description`, `author`, `tags`, `icon`, `color`, `category`,
`quick_prompts`, `attachments`, `features`, `theme`, `mode`, `hidden`,
`identity`, `i18n`. `attachments_mode` and `features` are accepted but have
no effect; the [reference](app-yaml-reference.md#app) says what each one does.

| Field | Notes |
|-------|-------|
| `hidden` | `true` keeps the app out of the user-facing catalog (the home screen, the agents list, the app switcher and the command palette). The app stays fully installed and runnable when opened directly by its id, useful for an internal agent reached only from another surface (e.g. an assistant docked inside another app). Default `false`. |

## `runtime`

| Field | Notes |
|-------|-------|
| `mode` | `conversation` (default), `one_shot`, `background` or `voice`. `pipeline` is refused: chain steps with a top-level `flow:`. |
| `entry_agent` | Default agent id |
| `max_turns`, `timeout` | Most tool steps and longest time in one turn, **applied only when the app declares `modes`**. Without modes they have no effect: cap tool steps with `agents[].max_tool_iterations` (default 500). |
| `workdir`, `workdir_mode` | Session workspace |
| `modes`, `default_mode` | Named mode overlays (`ModeDef`) |
| `input`, `output` | Shape of a `one_shot` app's input and output; refused in other modes |
| `max_sessions_per_user` | How many conversations one person may keep open at once |
| `max_concurrent_activations` | How many runs of this app happen at once; it can only tighten the server's own limit, never raise it |
| `payload_schema` | Accepted; no effect in this version |
| `context` | Context window policy |
| `direct_modules` | Accepted; no effect in this version: with `discovery`, a listed module is still found through `search_tools` |
| `tool_injection` | `direct` / `compact_direct` / `discovery` / `focused` - see the [reference](app-yaml-reference.md#runtime) |
| `hooks`, `middleware` | Lifecycle hooks. Background wake-ups (cron/webhook/telegram/...) are armed under `tools.modules.channels`, not here - see below. |
| `max_stop_retries` | How many times a `stop` hook may refuse the end of a turn and send the agent back to work. Default `1` |
| `workbench`, `workbench_max_chars`, `workbench_reflection`, `workbench_error_memory`, `watchers`, `default_channel`, `session_mode` | Accepted; no effect in this version |
| `flow` | Refused: the install stops with an error. The flow engine reads only the top-level `flow:` block. |
| `mid_turn_messages` | `queue` (default): a message sent during a turn waits for the next one. `inject`: the running turn reads it |
| `session_titles` | `false` turns off the automatic title of this app's conversations, which costs one model call per conversation. Default `true`. With it off, the client names its conversations itself |
| `locked` | Publisher-fixed settings applied on every install (`byok` today) - see [Locked settings](../reference/runtime/locked.md) |
| `sub_agents` | The limits of this app's sub-agents, all optional - see below |

### Sub-agents

The runtime sets no limit on sub-agents: each app chooses its own, and an app
that sets none has none.

A sub-agent starts with the task it is given and with the client context of
the turn that started it: the `context` the host sent with the user's message
(who the user is, their organisation, their own rules, the screen). It does
not get the conversation itself unless it is started with `inherit_context`.

```yaml
runtime:
  sub_agents:
    max_depth: 2          # levels of sub-agents; 0 = no limit
    max_parallel: 20      # runs working at once in one conversation; 0 = no limit
    max_runs: 500         # runs one conversation may start; 0 = no limit
    run_timeout: 120      # seconds one run may take; 0 = none
    run_max_tokens: 200000  # tokens (in + out) one run may use; 0 = none
```

| Setting | Without it | When reached |
| --- | --- | --- |
| `max_depth` | Sub-agents start no sub-agents of their own (one level). | The spawn is refused; the agent reads why. |
| `max_parallel` | Every run works at once. | Further runs wait their turn with status `queued`. |
| `max_runs` | No limit. | The spawn (or the whole batch) is refused. |
| `run_timeout` | No limit. | The run ends `failed`, its error naming `run_timeout`. |
| `run_max_tokens` | No limit. | The run stops after the call that crosses it and ends `failed`, its error naming `run_max_tokens`. |

The server's own `runtime.max_agent_depth` and `runtime.max_agents_per_session`
bound every app when its operator sets them; they are unset by default.

### What wakes a background app

`tide-background` arms one listener per entry under
`tools.modules.channels.config.providers`. Seven adapters:
`cron`, `webhook`, `rss`, `telegram`, `discord`, `whatsapp`,
`connector`. See [Channels](40-channels.md). For people who talk with an agent on
WhatsApp or Telegram, use a `conversation` app and a
[messaging channel](../howtos/connect-a-channel.md) instead.

### Durable project knowledge

A context section, not a runtime field:
`context.sections[].builtin: memory_index` injects
`.tide/memory/` every turn and lets the agent write to it. See
[Project memory](33-rules.md).

## `agents[]`

Each agent has identity (`id`, `role`, ...), `brain`, `system_prompt`,
module grants, and related fields from `schema.Agent`. Brain backends
are resolved by the LLM stack (OpenAI-compatible, Anthropic, ...).

### The model a conversation runs on

A conversation runs on its agent's `brain.model`. Change the model in
`app.yaml` and every conversation moves to it at its next turn, unless a
model was chosen for that conversation (a model picked in the chat, or
given when the conversation was created). That choice stays until it is
changed or cleared.

`runtime.model_follows_app: true` puts every conversation back on the
app's model before each turn, and drops a model chosen for it:

```yaml
runtime:
  model_follows_app: true
```

Use it when users never pick a model, so a model change in `app.yaml`
always reaches everyone. Up to TideRT 0.2.0, recording a conversation's
context window also kept the conversation on the model it started with;
set `model_follows_app` to move those conversations too.

### The tools an agent sees first

With `runtime.tool_injection: focused`, an agent starts each turn with a
short list of tools, its core, and finds the others with `search_tools`.
`runtime.tool_focus` sets that core for the whole app:

```yaml
runtime:
  tool_injection: focused
  tool_focus:
    core: [search_entities, open_page]
    budget: 12000          # tokens the loaded tools may take
    add_used: at_compaction  # found tools join the list at the next compaction (default: immediately)
    max_idle_searches: 4     # stop searching after 4 searches that led to no call (default: 0, no limit)
```

`add_used: at_compaction` keeps the list the same for the whole turn, so the
provider's prompt cache holds; see
[Tool search](../reference/runtime/tool-search.md#keep-the-list-put-add_used).

An agent that does different work can have its own core. It replaces the
app's for that agent only, so a coordinator keeps a short list while a
specialist sees its own tools at once and never searches for them:

```yaml
agents:
  - id: mail_writer
    role: specialist
    tool_focus:
      core: [find_deal, get_deal_communication_context, gmail_get_thread, gmail_create_draft]
```

Without a budget, an agent's core uses the default budget. An agent only
ever sees the tools its capabilities grant it, whatever its core names.

## `tools`

```yaml
tools:
  modules:
    filesystem: {}
    bash: {}
    scheduler: {}
  capabilities:
    default_policy: auto   # or approve / deny policies as implemented
    grant:
      - module: filesystem
      - module: bash
```

Background triggers (cron, webhook, RSS, Telegram, Discord, WhatsApp,
connector) are a separate module, not a `tools` sibling: see
[`tools.modules.channels`](40-channels.md).

### `tools.modules.<id>` (`ModuleBlock`)

| Key | Role |
|-----|------|
| `config` | Module-specific map (also accepts unknown keys folded into config) |
| `setup` | `[{action, params}]` run at bootstrap |
| `constraints` | e.g. `allowed_actions`, `blocked_actions` |
| `middleware` | Module middleware entries |
| `credential` | Credential reference |
| `editable` | Publisher opt-in letting installers customize this module's own config - unset/false (default) means the installer's app settings never show a tab for it at all. See [Let installers customize a module](../howtos/let-installers-customize-modules.md) |

YAML alias: `workspace` under modules/grants (file I/O intent) is
rewritten to `filesystem`. The Git module remains registered as
`workspace` in the runtime.

## `security`

```yaml
security:
  credentials_schema: {}
  guard: {}                # a decision model checks some calls
```

See [Credentials](../reference/runtime/credentials.md) and [Guard](43-guard.md).

## Minimal valid sketch

```yaml title="app.yaml"
schema_version: 1
app:
  app_id: hello
  name: Hello
  version: "0.1.0"
agents:
  - id: main
    role: assistant
    brain:
      provider: ollama
      model: qwen2.5:7b-16k
      backend: openai_compat
      config:
        base_url: http://localhost:11434/v1
        api_key: ollama
    system_prompt: "Be concise."
tools:
  modules:
    filesystem: {}
  capabilities:
    grant:
      - module: filesystem
```

## Related

- [YAML building blocks](../concepts/yaml-surface.md)
- [Tools](04-tools.md)
- [Modules](/docs/reference/modules/)
- [Client manifest](44-client-manifest.md)
