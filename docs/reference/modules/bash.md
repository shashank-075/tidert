---
id: bash
title: bash Module
sidebar_label: bash
description: Run shell commands from the session workdir.
---

# bash

Run real shell commands from the agent's workdir - `npm`, `git`, `python`, build
tools, anything a developer would type. Shell state (cwd, env, activated venvs)
persists across calls within a session, like a real terminal.

:::tip Exact tools and parameters
**`catalog.describe_module bash`** returns the real tool and every parameter,
from the live registry. Use it instead of trusting a list here.
:::

Tool, at a glance: `run`.

## Gotchas that matter

- **Long-running processes** (dev servers, watchers, `tail -f`, REPLs) must use
  `background_run` (a `context_builder` tool), never a foreground `bash.run` -
  a foreground long-runner freezes the turn until timeout. Never append a
  trailing `&`.
- `pty: true` for commands that need a real terminal (`docker run -it`, `ssh`,
  `npm login`).
- `run` is `RiskHigh` and irreversible - gate it with
  `tools.capabilities.approve` if the app should confirm before running.

## A working app

Compiles as-is. The brain calls the provider directly with your key; on a runtime connected to a TideRT gateway, use a model the gateway serves instead (see [where the model runs](../../language/03-agents.md#where-the-model-runs-directly-or-through-your-gateway)).

```yaml
app:
  app_id: shell_runner
  name: Shell Runner
runtime:
  mode: conversation
  entry_agent: main
agents:
  - id: main
    system_prompt: |
      Run shell commands to build and inspect the project. Use background_run
      for long-lived processes like dev servers, never a foreground command.
    brain:
      provider: openai
      backend: openai_compat
      model: gpt-4.1
      config:
        api_key: "{{secret.OPENAI_API_KEY}}"
        base_url: https://api.openai.com/v1
tools:
  modules:
    bash: {}
  capabilities:
    grant:
      - module: bash
        tools: [run]
```

## Related

- [filesystem](filesystem.md) - structured file read/write/edit
- [Primitives](../../language/04c-primitives.md)
