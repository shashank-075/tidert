---
id: advanced-06-fallback
title: "Advanced 6 - Brain fallback for billing failover"
sidebar_label: "Advanced 6: Fallback"
---

The most common reason a production agent app stops working
mid-conversation isn't a bug - it's the LLM provider refusing the
call. The user's credit ran out, the team's monthly cap was
reached, or the provider is rate-limiting or down. The turn fails
and the session dies.

**Brain fallback** is the answer. Each agent's brain can declare a
`fallback:` block - a complete second brain config - that the
runtime swaps to when the primary cannot be billed, or keeps
refusing. The fallback is typically a different provider entirely (a
free local model, a backup API key, a cheaper plan), so the
session keeps running.

## When the failover triggers

The runtime swaps to the fallback brain in two cases:

- **Billing errors, at once.** The primary's error matches any of
  `insufficient`, `quota`, `balance`, `billing`, `payment`, `402`,
  `exceeded your current quota`, or `budget`: waiting would not
  help, so the switch happens on the first failure.
- **A provider that keeps refusing, after two retries.** Rate
  limits (429), overload and outages (503, provider errors) are
  first retried against the *primary* with backoff; if the
  primary still refuses after two retries, the turn moves to the
  fallback.

Everything else takes its normal path: **auth errors** (401,
invalid API key), **configuration errors** (unknown model, bad
request shape) and **context-overflow** errors never trigger the
fallback.

## The YAML

```yaml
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
      max_tokens: 64

      fallback:                              # ← the new piece
        provider: anthropic
        model: claude-haiku-4-5
        backend: anthropic
        config:
          api_key: "{{secret.ANTHROPIC_API_KEY}}"
        temperature: 0
        max_tokens: 64
```

`fallback:` takes the same shape as `brain:` itself - `provider`,
`model`, `backend`, `config`/`credential`, and its own sampling
settings. Whatever it declares is what runs once it's switched to.

The example above pairs DeepSeek (cheap, fast, sometimes runs dry)
with Claude Haiku on its own key; set both with `tide secret set`.
A common alternative is **the same provider with a different key** -
your team's shared backup key takes over when the per-user key
empties.

## What the runtime actually does

Inside the turn's retry loop, when a call to the primary brain
fails in one of the two cases above, the runtime:

1. Logs the switch (`runtime: llm_fallback`, naming the primary,
   the fallback and the error).
2. Rebuilds the outgoing request around the fallback's provider,
   model, and backend (re-resolving its own API key for BYOK apps).
3. Calls the fallback immediately, without waiting.

This happens **at most once per turn**: if the fallback brain also
fails, that failure takes its own normal path (retried if
transient, surfaced as a turn error otherwise) rather than looping
between brains. There's no cross-turn "stickiness" - the next turn
always starts on the primary again and re-triggers the fallback
fresh if the primary is still failing.

## Verified

With a primary whose endpoint always answers `402 Insufficient
Balance` and a local Ollama model as the fallback, the reply comes
from the fallback and the daemon log shows `runtime: llm_fallback`.
With a primary that always answers `429`, the runtime retries it,
then switches, and the reply again comes from the fallback.

## Picking the right fallback

Three patterns work in practice.

**Same provider, backup key.** Your team has a primary
per-user key (which can drain) and a shared service-account
key (which is throttled but never empty). When the user's key
drains, the shared one takes over. Cheapest to set up, no
provider integration needed.

```yaml
fallback:
  provider: deepseek
  model: deepseek-chat
  backend: openai_compat
  credential:
    ref: deepseek_team_backup        # different credential
    scope: per_app_shared
    provider: deepseek
```

**Cheaper model, same provider.** The primary is a flagship
model; the fallback is the cheapest model on the same provider.
If billing fails (rare but possible), at least the session
keeps running with reduced quality. It does not help with a rate
limit or an outage, which hit every model of the provider.

```yaml
fallback:
  provider: openai
  model: gpt-4o-mini             # cheaper than the primary's gpt-4o
  ...
```

**Different provider entirely.** Most resilient. If the primary
provider has a regional outage or a billing system bug, the
fallback dispatches to a completely separate vendor. Best for
production-critical apps.

```yaml
fallback:
  provider: anthropic
  model: claude-haiku-4-5
  ...
```

The fallback's quality and cost matter less than its
**availability**. A response that's slightly worse than the
primary is better than a session-killing error.

## Composition with other defences

Brain fallback is one of several layers protecting the session
against provider failures. The full stack:

| Layer                    | Catches                                                | Lives in              |
|--------------------------|--------------------------------------------------------|-----------------------|
| Daemon retry loop        | Rate limits and other transient failures - exponential backoff against the *same* brain | The turn's own retry loop |
| **Brain fallback**       | **Billing errors at once; rate limits and outages after two retries** | **`brain.fallback` in YAML** |
| Capability deny          | Action-level rejection (not LLM-related)               | Capability gate 4      |
| Session-level abort       | User-triggered or daemon-triggered cancellation        | `/sessions/{sid}/abort` |

The retry loop rides out short refusals; brain fallback takes
over when the account is drained or the provider keeps refusing.

## Going further

- The full agent brain reference, including the fallback schema:
  [Agents](../language/03-agents.md).
- Model keys stored for an app: [Credentials](../reference/runtime/credentials.md).
