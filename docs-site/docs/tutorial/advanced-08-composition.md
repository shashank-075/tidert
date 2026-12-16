---
id: advanced-08-composition
title: "Advanced 8 - App composition with call_app"
sidebar_label: "Advanced 8: Composition"
---

A multi-agent app fans work out across **specialists inside one
app**. App composition fans work out across **separate, fully
deployed apps**. Each app can be deployed, versioned, and
sandboxed independently; the **`call_app`** primitive lets one
agent invoke another app in `one_shot` mode and read back its
result as a tool call.

This is the right shape when:

- The downstream app is **shared** across several callers (a
  translator used by 5 different products).
- The downstream app needs its **own credentials** (a Stripe
  refunder app that holds the Stripe key separately from
  every caller).
- The downstream app has a **different security profile** -
  stricter sandbox, different permissions.
- You want **independent versioning** - upgrading the
  downstream app upgrades it for every caller without
  touching the callers.

## How call_app works

`call_app` is a built-in action exposed by the
`context_builder` module (auto-loaded). The agent calls it
with `app_id` (target app) and `input` (text or structured
payload for the target's `runtime.input`).

The runtime:

1. Looks up the target app on the daemon. The target must be
   **deployed** and in **`one_shot` mode**.
2. Spawns a fresh session for the target with the input as
   the user message.
3. Runs the target to completion (or until its `timeout` /
   `max_turns` cap).
4. Returns the target's `runtime.output` as the call_app
   result.

The caller sees one tool call (`CallApp`) in its session log.
The target's session log is independent - one row per call,
reachable through the daemon's session-history API for that app.

## The two YAMLs

### Target - `translator-app.yaml`

```yaml title="app.yaml"
app:
  app_id: translator-app
  name: Translator App
  version: "1.0"

runtime:
  mode: one_shot                        # required for call_app targets
  workdir_mode: none
  max_turns: 2
  timeout: 60
  input:
    type: text
    description: "English text to translate"
    required: true
  output:
    type: text
    description: "French translation"

agents:
  - id: main
    role: assistant
    brain:
      provider: deepseek
      model: deepseek-chat
      backend: openai_compat
      credential:
        ref: deepseek_main
        scope: per_user
        provider: deepseek
      config:
        api_key: "{{env.DEEPSEEK_API_KEY}}"
        base_url: https://api.deepseek.com/v1
      temperature: 0
      max_tokens: 256
    system_prompt: |
      Translate the user's input to French. Output only the
      translation, no preamble, no quotes.

tools:
  modules: {}
  capabilities:
    default_policy: auto
```

The `runtime.input` and `runtime.output` blocks are the
contract: callers pass text, the app produces text. JSON
schemas can be declared in `output.schema` for stricter
validation.

### Caller - `composer-bot.yaml`

```yaml title="app.yaml"
app:
  app_id: composer-bot
  name: Composer Bot
  version: "1.0"

runtime:
  mode: conversation
  workdir_mode: auto
  max_turns: 4
  timeout: 60

agents:
  - id: main
    role: assistant
    brain:
      provider: deepseek
      model: deepseek-chat
      backend: openai_compat
      credential:
        ref: deepseek_main
        scope: per_user
        provider: deepseek
      config:
        api_key: "{{env.DEEPSEEK_API_KEY}}"
        base_url: https://api.deepseek.com/v1
      temperature: 0
      max_tokens: 300
    system_prompt: |
      You are a coordinator. To translate any English text to
      French, call call_app with app_id="translator-app" and
      pass the text as input. After getting the result, present
      it to the user with the prefix "FR:". Be concise.

tools:
  modules: {}
  capabilities:
    default_policy: auto
    grant:
      - module: context_builder           # the meta module
        actions: [call_app]                # explicit grant for composition
```

`call_app` shows up whenever the daemon has app-to-app calling
wired up - it's a meta-tool, so it bypasses the capability gate
chain entirely (`meta_tool_bypass`, see
[Security architecture](../language/11-security.md#what-never-reaches-the-gate-chain-at-all))
and can't be restricted via `grant`/`deny`. The `grant` row above
is harmless but not what makes it available.

## Live transcript

Sample transcript, with both apps deployed:

```text
> Translate to French: "The world is changing fast."

FR: Le monde change rapidement.
```

The captured tool call:

`tool_calls_count: 1` from the composer's perspective. Inside
that single tool call, a complete LLM call against the
translator app ran (the translator made zero tool calls of its
own - it just formed the translation directly).

The composer received `output: "Le monde change rapidement."`
back, prepended `"FR: "` per its system prompt, and replied to
the user.

## Independent sessions

The translator app's session is **separate** from the composer's.
Two consequences:

- The translator does **not** see the composer's conversation
  history. It only sees the `input` it was passed.
- The translator's tool calls don't count against the composer's
  `max_turns`. The composer used 1 turn (the CallApp); the
  translator used 1 turn internally. They don't sum.

This isolation is the whole point. The composer can call the
translator a thousand times in a long session without the
translator's context window growing.

## Sequential chains (not pipeline mode)

`runtime.mode: pipeline` is **not executed** — the compiler rejects it.
For a fixed chain without an LLM picking the next app, use a
[`flow:` graph](../language/07-flows.md) (agent/tool nodes + routes)
or keep calling one-shot apps via `call_app` from a thin coordinator.

## Resilience patterns

A composer app gets resilient when it pairs `call_app` with
**brain fallback** ([Advanced 6](advanced-06-brain-fallback.md)):
the composer's primary brain might fail with 402, but the call
to the target app uses the target's own brain config (with its
own fallback). One billing failure on the composer's side
doesn't kill calls to the target - the call_app dispatch lives
inside the agent loop's billing-failover scope.

For network-class failures (target app crashed mid-call,
network partition), `call_app` returns `success: false` with a
structured error and the composer's agent sees it as a normal
tool failure. There's no built-in auto-retry for this - the
system prompt has to tell the agent
to retry the call itself, or let the agent decide what to do
based on the error message.

## Going further

- The full app-composition reference (input/output schemas,
  pipeline mode, error semantics):
  [Composition](../language/22-composition.md).
- The `context_builder` module that exposes `call_app` plus
  the discovery meta-tools:
  [context_builder reference](../reference/modules/context_builder.md).
