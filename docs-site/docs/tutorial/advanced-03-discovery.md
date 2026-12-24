---
id: advanced-03-discovery
title: "Advanced 3 - Discovery mode for large toolsets"
sidebar_label: "Advanced 3: Discovery"
---

Earlier tutorials assume **direct** tool injection: every tool's
full JSON schema is visible up front. That works for small apps.
Large toolsets waste context and make the model pick worse tools.

**Discovery mode** keeps `context_builder` meta-tools visible and
hides most domain tools behind search. The agent finds a tool with
`search_tools`, learns params with `get_tool`, then calls
`execute_tool` (or calls the tool by name when the runtime routes
it).

Catalog meta-tools in this build:

- `search_tools`
- `get_tool`
- `execute_tool`
- `run_parallel`
- `background_run`
- `use_skill`
- `ask_user`

Force the mode with:

```yaml
runtime:
  tool_injection: discovery   # or direct | compact_direct
```

Otherwise the runtime picks from context budget vs tool schema size.
See [Tools](../language/04-tools.md).

## Minimal app sketch

```yaml title="app.yaml"
schema_version: 1
app:
  app_id: discovery-demo
  name: Discovery demo
  version: "0.1.0"

runtime:
  mode: conversation
  tool_injection: discovery

agents:
  - id: main
    role: worker
    brain:
      provider: ollama
      model: qwen2.5:7b-16k
      backend: openai_compat
      config:
        base_url: http://localhost:11434/v1
        api_key: ollama
    system_prompt: |
      Prefer search_tools when you are unsure which tool exists.
      Call get_tool before first use of an unfamiliar tool.

tools:
  modules:
    filesystem: {}
    bash: {}
    web: {}
```

`qwen2.5:7b-16k` is `qwen2.5:7b` with a 16384-token window, made as
shown in [Getting started](../language/01-getting-started.md). With
Ollama's default 4096-token window, this app's first request is already
cut: the model sees part of its instructions and answers nothing.

## Related

- [Tools](../language/04-tools.md)
- [Built-in tools](../language/04b-builtin-tools.md)
- [context_builder](../reference/modules/context_builder.md)
