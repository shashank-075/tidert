---
id: tutorial-02-memory
title: "2. Conversation with memory"
sidebar_label: "2. Memory"
---

In step 1 you deployed a stateless echo bot. In this step you give
the agent **working memory**: it can record facts the user shares
and have them re-injected into its context on later turns.

The change is small: add the `memory` module under `tools.modules`.
The agent gains four memory tools, `memory__remember`,
`memory__set_goal`, `memory__task_create` and `memory__task_update`,
and calls them when it judges something is worth keeping. Memory tools
are the runtime's own: no capability rule blocks or grants them.

## Prerequisites

Same as step 1: a running daemon and the `tide` CLI installed. This
page uses DeepSeek; once the app is installed, give it its key with
`tide secret set memory-bot DEEPSEEK_API_KEY`. To use another provider
or a local model, swap the `brain` block as in
[Using different providers](../language/01-getting-started.md#using-different-providers).

## The YAML

Save this as `memory-bot.yaml`:

```yaml title="app.yaml"
app:
  app_id: memory-bot
  name: Memory Bot
  version: "1.0"

runtime:
  mode: conversation
  context:
    max_tokens: 64000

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
      temperature: 0.3
      max_tokens: 256
    system_prompt: |
      You are a helpful assistant. When the user tells you something
      worth keeping (a name, a preference, an ongoing task), call the
      Remember tool with a short fact. Stored facts are automatically
      re-injected into your context on later turns.

tools:
  modules:
    memory: {}
  capabilities:
    default_policy: auto

ui:
  greeting: "Hi! Tell me anything; I'll remember the bits that matter."
```

## Deploy and chat

```bash
tide install memory-bot.yaml
tide secret set memory-bot DEEPSEEK_API_KEY
tide chat memory-bot
```

`runtime.context.max_tokens` is the size a conversation may reach
before the runtime summarizes its oldest messages; without it the
runtime never compacts. Keep it at or below the window of your model.

## Live transcript

Two real turns against a running daemon, with the verbatim
output captured by the live test client. The model is the
DeepSeek `deepseek-chat` configured above.

### Turn 1

```text
> My name is Alex and I prefer terse replies.
Noted.
```

The agent fired one tool call before answering:

```text
memory__remember(content="User's name is Alex. Prefers terse replies.")
```

### Turn 2

```text
> What's my name?
Alex.
```

No tool call this turn: the fact was still in the agent's window
from turn 1, so it answered directly. When the live conversation
gets compacted out, the `memory` module re-injects the relevant
stored facts into the next turn's system context automatically.

The two-line replies aren't styled by the doc; the system prompt
asked for terse, and the model obliged. To replay the same trace:

```bash
tide chat memory-bot
> My name is Alex and I prefer terse replies.
> What's my name?
```

## What changed vs step 1

One line under `tools.modules`, plus the context size under
`runtime`:

```yaml
tools:
  modules:
    memory: {}                # adds the memory tools
```

That's it. The agent now sees `memory__remember`, `memory__set_goal`,
`memory__task_create` and `memory__task_update` in its tool list and
calls them when relevant. `default_policy: auto` lets it run the tools
of other modules without asking; it changes nothing for memory tools.

## Going further

- **Persistence**: facts and the goal live in the session's own
  event log, the same durable store as the rest of the
  conversation - they survive compaction and daemon restarts for
  that session. There's no separate config to enable this and no
  `kv_backend` / database option on the module; a *new* session
  still starts with empty memory. See the
  [memory module reference](../reference/modules/memory.md).
- **Working memory + goals**: tell the agent its overall goal at
  session start and it will use `memory__set_goal` and
  `memory__task_create` to keep track. See the [memory module reference](../reference/modules/memory.md).

Next: [3. Add a tool](03-add-a-tool.md): give
the agent the ability to read your files.
