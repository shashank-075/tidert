---
id: browser
title: browser Module
sidebar_label: browser
description: Drive a real browser session - open, act, read.
---

# browser

Drive a real browser: `open` a page, `act` on it (click, type), `read` the parts
that matter. It holds a session and can change pages, so it is its own
capability - distinct from [web](web.md) (search/fetch of the public web).

:::tip Exact tools and parameters
**`catalog.describe_module browser`** returns the real tools and every
parameter, from the live registry.
:::

Tools, at a glance: `open`, `act`, `read`.

## Safety switches (config)

```yaml
tools:
  modules:
    browser:
      config:
        actions: none     # "none" = look only, never touch; anything else = acting allowed
        profile: false    # true = use the user's visible login profile
        submit: false     # true = the agent may press a control that posts a form
```

- `actions` is a binary switch: `none` = look-only; any other value = acting is
  allowed.
- Whether a human is asked before an action is **not** decided here - the app
  opts into that with `tools.capabilities.approve` on `browser.act`, the same
  approval gate every tool uses.
- `submit` is the one commit-shaped action gated separately: off by default, and
  only the app (never the agent) can turn it on.

## A working app

Compiles as-is. The brain calls the provider directly with your key; on a runtime connected to a TideRT gateway, use a model the gateway serves instead (see [where the model runs](../../language/03-agents.md#where-the-model-runs-directly-or-through-your-gateway)).

```yaml
app:
  app_id: browser_pilot
  name: Browser Pilot
runtime:
  mode: conversation
  entry_agent: main
agents:
  - id: main
    system_prompt: |
      Drive a real browser to complete web tasks: open a page, act on it
      (click, type), and read the parts that matter.
    brain:
      provider: openai
      backend: openai_compat
      model: gpt-4.1
      config:
        api_key: "{{secret.OPENAI_API_KEY}}"
        base_url: https://api.openai.com/v1
tools:
  modules:
    browser:
      config:
        actions: act
  capabilities:
    grant:
      - module: browser
        tools: [open, act, read]
```

## Related

- [web](web.md) - search + fetch (no session)
- [Security / capabilities](../../language/11-security.md) - the `approve` gate
