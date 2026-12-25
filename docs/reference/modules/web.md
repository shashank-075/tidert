---
id: web
title: web Module
sidebar_label: web
description: Search the web and fetch pages as clean text.
---

# web

Answer from the live web: `search` finds sources, `fetch` pulls a page back as
clean text/markdown (not raw HTML). This is the module for research and
question-answering; for driving a page interactively use [browser](browser.md),
for raw API calls use [http](http.md).

:::tip Exact tools and parameters
**`catalog.describe_module web`** returns the real tools and every parameter
(including `fetch`'s content-extraction options), from the live registry.
:::

Tools, at a glance: `search`, `fetch`. Extraction is a `fetch` parameter, not a
separate tool.

## Config worth knowing

The default search backend is DuckDuckGo (no API key). Module `config` can set
`search_backend`, `search_fallback`, a domain allow/blocklist, `cache_ttl`,
`fetch_timeout`, `max_content_length` and per-backend `api_keys` - see
`catalog.describe_module web` and the config schema it returns.

## A working app

Compiles as-is. The brain calls the provider directly with your key; on a runtime connected to a TideRT gateway, use a model the gateway serves instead (see [where the model runs](../../language/03-agents.md#where-the-model-runs-directly-or-through-your-gateway)).

```yaml
app:
  app_id: web_researcher
  name: Web Researcher
runtime:
  mode: conversation
  entry_agent: main
agents:
  - id: main
    system_prompt: |
      Answer questions from the live web: search for sources, fetch the best
      pages as clean text, then write the answer with links.
    brain:
      provider: openai
      backend: openai_compat
      model: gpt-4.1
      config:
        api_key: "{{secret.OPENAI_API_KEY}}"
        base_url: https://api.openai.com/v1
tools:
  modules:
    web:
      config:
        search_backend: duckduckgo
  capabilities:
    grant:
      - module: web
        tools: [search, fetch]
```

## Related

- [http](http.md) - raw HTTP verbs and requests
- [browser](browser.md) - interactive browser control
