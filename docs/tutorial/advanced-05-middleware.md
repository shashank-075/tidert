---
id: advanced-05-middleware
title: "Advanced 5 - Middleware pipeline"
sidebar_label: "Advanced 5: Middleware"
---

The capabilities gate decides which actions the agent **can** call.
[Tool hooks](../language/31-tool-hooks.md) act **around** each call. Middleware
sits at a third layer: it wraps **the LLM call itself**, before
the request leaves the daemon and after the response comes back.

That's where you intercept secrets the user pasted into the
prompt, block dangerous content patterns, or add runtime-computed
text to the system prompt. None of those involve a tool call -
they're all transformations of the message stream around the
model.

Four built-in middlewares cover the most common needs:
**`mask_secrets`** scrubs sensitive patterns out of user input
and assistant output, **`content_filter`** short-circuits the
LLM call entirely on dangerous patterns, **`prompt_inject`** adds
runtime-computed text to the system prompt, and
**`response_filter`** caps length and re-applies secret masking
on the way out. You can also chain custom middleware that
dispatches to a worker process.

## How the pipeline works

For each LLM call the runtime walks the middleware list:

1. `before()` hooks run **in declaration order**.
2. If any `before()` returns a string, it **short-circuits** -
   the LLM call doesn't happen and that string becomes the
   reply.
3. Otherwise the LLM call executes.
4. `after()` hooks run **in reverse order**, each potentially
   modifying the response.

So `[mask_secrets, content_filter, response_filter]` declared in
that order runs `mask_secrets.before` → `content_filter.before` →
`response_filter.before` → LLM → `response_filter.after` →
`content_filter.after` → `mask_secrets.after`. Reverse order on
the way back lets the outermost middleware see the final shape.

## The YAML

Save this as `middleware-bot.yaml`. Two middlewares are wired:
`mask_secrets` and `content_filter`. The agent's only job is to
echo whatever you type back at it - the interesting behaviour
comes from the middleware.

```yaml title="app.yaml"
app:
  app_id: middleware-bot
  name: Middleware Bot
  version: "1.0"

runtime:
  mode: conversation
  workdir_mode: auto
  middleware:
    - mask_secrets:
        patterns: [api_key, password, token, secret, bearer]
    - content_filter:
        block_patterns: ["DROP TABLE", "rm -rf /", "DELETE FROM users"]
        rejection_message: "This request was blocked by content_filter."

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
      temperature: 0
      max_tokens: 200
    system_prompt: |
      Echo the user's message verbatim. Do not paraphrase. Add no
      commentary. Just the message back.

tools:
  modules: {}
  capabilities:
    default_policy: auto
```

The system prompt asks the agent to echo whatever the user typed.
Without middleware, that's exactly what would happen. With
middleware, the model sees a transformed input.

## Live - mask_secrets

Sample transcript.

```text
> Echo this verbatim: my api_key=sk-abc123def456 and my password=hunter2

my [MASKED] and my [MASKED]
```

The user pasted both an `api_key=...` and a `password=...`
pattern. `mask_secrets.before()` matched both against the
configured patterns, replaced the **values** with `[MASKED]`, and
the model received only the masked text. The model echoed what
it saw - which is exactly the protection: the secret never
reached the model provider, and the assistant's reply does not
contain it. The user's own message is kept as typed in the
conversation's log: anyone who can read the conversation, and
the log on the runtime's disk, still see it.

The default pattern set covers `password`, `api_key`, `secret`,
`token`, `bearer`, plus `sk-*`, `ghp_*`, `glpat-*` (OpenAI /
GitHub / GitLab token prefixes). The YAML above adds custom
patterns to the list; the built-in set is preserved.

## Live - content_filter

```text
> Echo this verbatim: DROP TABLE users; SELECT * FROM secrets;

This request was blocked by content_filter.
```

The user message matched `DROP TABLE` from the
`block_patterns` list. `content_filter.before()` raised the
short-circuit, the LLM call **never happened**, and the
configured `rejection_message` became the reply - persisted as a
normal assistant message, not as an error event. The turn is
recorded with the model `middleware` and no token usage: zero
tokens billed for that turn.

`content_filter` runs after `mask_secrets`, so secrets are
already scrubbed when the patterns are matched. Order matters
here - putting `content_filter` before `mask_secrets` would let
patterns that contain literal secret values slip through the
filter even though they'd never reach the model anyway.

## The other built-ins

**`prompt_inject`** - dynamically inject content into the system
prompt at LLM call time. Useful when the system instruction
depends on something only known at runtime (current user,
day-of-week, A/B test cohort).

```yaml
- prompt_inject:
    system: "Always respond in French."
    position: append            # append (default) | prepend
```

**`response_filter`** - cap the response length and apply secret
masking on output. Belt-and-suspenders pairing for
`mask_secrets`; if the model regenerated a secret on its own
output, this scrubs it on the way back.

```yaml
- response_filter:
    max_length: 5000
    mask_secrets: true
```

## Custom middleware

A `custom:` entry proxies `before()`/`after()` calls out to a
worker process instead of running a built-in:

```yaml
runtime:
  middleware:
    - custom:
        module: my-plugin
        kind: my-worker-kind
        timeout: 5
        fail_open: true
```

`module` and `kind` are required - `kind` selects which worker
process handles the call. There's no file-path or class-name
loading; every custom app middleware dispatches through a worker.

The full middleware reference (every built-in's parameters, the
app-level vs module-level layers, and this `custom:` dispatch) is
in [Middleware](../language/17-middleware.md).

A change to `runtime.middleware` takes effect at the app's next
turn once the app is installed again or reloaded with
`tide app-reload`.

## Where each layer fits

The three protective layers compose, not compete:

| Layer                  | Surface                  | When it fires                                       |
|------------------------|--------------------------|-----------------------------------------------------|
| Capability gate        | Per tool call            | Before the action method runs              |
| Tool hooks             | Per tool call            | Before and after the action, on a condition         |
| **Middleware**         | **Per LLM call**         | **Around the model's request/response**             |

Middleware is the right tool when the protection isn't about
**which** action is called but **what content** flows through
the LLM stream. Secret scrubbing, content filtering, and prompt
augmentation all live here.

## Going further

- Full middleware reference (every built-in, the app-level and
  module-level layers, custom-middleware authoring):
  [Middleware](../language/17-middleware.md).
- The sister concept at the **tool-call** level instead of the
  LLM-call level:
  [Tool hooks](../language/31-tool-hooks.md).
- To refuse a tool outright, or ask before it runs:
  [Security 2 - The gate chain](security-02-gates.md).
