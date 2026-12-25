---
id: http
title: http Module
sidebar_label: http
sidebar_position: 6
description: Call HTTP APIs - verbs, generic request, download, upload.
---

# http

Call REST/HTTP APIs directly (no browser): read with `get`, change with
`post`/`put`/`patch`/`delete`, or use the generic `request` when you need full
control of method, headers, body and auth. `download`/`upload` move files.

:::tip Exact tools and parameters
**`catalog.describe_module http`** returns the real tools and every parameter,
from the live registry. This page is the *why and when*; the catalog is the
*what*.
:::

Tools, at a glance: `get`, `post`, `put`, `patch`, `delete`, `head`, `request`,
`download`, `upload`. The verb tools are convenience wrappers; `request` takes a
`method` and does anything the verbs do.

## When to use which

- A plain read or write to a known endpoint → the matching verb (`get`, `post`, …).
- Unusual method, custom headers/auth, or streaming → `request`.
- Fetching *readable page content* (search results, articles) → prefer
  [web](web.md) `fetch`, which returns clean text rather than raw bytes.

## A working app

Compiles as-is. The brain calls the provider directly with your key; on a runtime connected to a TideRT gateway, use a model the gateway serves instead (see [where the model runs](../../language/03-agents.md#where-the-model-runs-directly-or-through-your-gateway)).

```yaml
app:
  app_id: api_caller
  name: API Caller
runtime:
  mode: conversation
  entry_agent: main
agents:
  - id: main
    system_prompt: |
      Call REST APIs on the user's behalf: GET to read, POST/PUT/PATCH to
      change, download files when asked. Use request for anything unusual.
    brain:
      provider: openai
      backend: openai_compat
      model: gpt-4.1
      config:
        api_key: "{{secret.OPENAI_API_KEY}}"
        base_url: https://api.openai.com/v1
tools:
  modules:
    http: {}
  capabilities:
    grant:
      - module: http
        tools: [get, post, put, patch, delete, head, request, download, upload]
```

## Related

- [web](web.md) - search + fetch readable content
- [browser](browser.md) - interactive browser control
