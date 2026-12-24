---
id: lsp
title: lsp Module
sidebar_label: lsp
description: Live code diagnostics via Language Server Protocol.
---

# lsp

Live diagnostics (errors/warnings) for code, via Language Server Protocol
subprocesses or CLI fallbacks - so an agent editing code can catch mistakes
before the user does. Built-in probes cover common languages (Python,
TypeScript, Go, Rust, …); those are the *target* languages for diagnostics, not
TideRT's own implementation language.

:::tip Exact tools and parameters
**`catalog.describe_module lsp`** returns the real tools and every parameter,
from the live registry.
:::

Tools, at a glance: `diagnostics`, `notify_change`, `reload_app`. Note
`reload_app` is the self-build tool: it recompiles the session's own app from
disk and makes it live for the next test - refusing if the bundle still has
compile errors.

## Config worth knowing

```yaml
tools:
  modules:
    lsp:
      config:
        settle_seconds: 10
        disable_builtins: false
        # servers:
        #   pyright:
        #     command: pyright-langserver --stdio
        #     extensions: [".py", ".pyi"]
```

## A working app

Compiles as-is. The brain calls the provider directly with your key; on a runtime connected to a TideRT gateway, use a model the gateway serves instead (see [where the model runs](../../language/03-agents.md#where-the-model-runs-directly-or-through-your-gateway)).

```yaml
app:
  app_id: code_helper
  name: Code Helper
runtime:
  mode: conversation
  entry_agent: main
agents:
  - id: main
    system_prompt: |
      Help edit code. After changes, check diagnostics for errors and reload
      the app when needed.
    brain:
      provider: openai
      backend: openai_compat
      model: gpt-4.1
      config:
        api_key: "{{secret.OPENAI_API_KEY}}"
        base_url: https://api.openai.com/v1
tools:
  modules:
    lsp: {}
    filesystem: {}
  capabilities:
    grant:
      - module: filesystem
        tools: [read, edit, write, glob, grep]
      - module: lsp
        tools: [diagnostics, notify_change, reload_app]
```

## Related

- Language overview: [LSP](../../language/27-lsp.md)
- Post-edit hooks: [Tool Hooks](../../language/31-tool-hooks.md)
