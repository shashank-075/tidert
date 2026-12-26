---
id: models-and-routing
title: Providers, models and routing
sidebar_label: Providers, models and routing
---

# Providers, models and routing

Four pages decide where a call goes: **Providers** (the upstream APIs),
**Credentials** (their keys), **Models** (the aliases your clients call, and
their prices) and **Routing** (which key serves which alias, in which order).
Every change takes effect on the next request, without a restart.

## Providers

![Providers](/img/gateway/providers.webp)

A provider has a slug, an auth type and a compat dialect.

| Auth type | Credential fields |
| --- | --- |
| `api_key` | One key, sent as a bearer token. OpenAI, Anthropic, DeepSeek and most others. |
| `api_key_header` | One key, sent in a header you name. |
| `basic_auth` | User and password. |
| `multi_field` | Several fields, for providers that need more than one secret. |
| `oauth2` | An OAuth client. |
| `aws_bedrock`, `vertex_ai`, `azure_openai` | The cloud account's own fields. |
| `claude_code`, `github_copilot` | A subscription signed in through its own flow. |
| `custom` | Free-form fields. |

The **compat dialect** is the API the provider speaks: `openai`, `anthropic`,
`openai_compat`, `bedrock`, `vertex_ai`, `azure`, `soniox` or `custom`.
`openai_compat` is the dialect for any OpenAI-compatible endpoint, such as
Mistral, Groq, OpenRouter, vLLM or Ollama.

The **Base URL** is where calls go. An `openai_compat` provider needs one:
without it, its calls fail. With another dialect it is optional and replaces
the provider's usual address, for example to go through a proxy.

Two billing options sit on the provider:

- **The provider returns each call's cost in its answer** – for aggregators
  such as OpenRouter or Vercel AI Gateway, the gateway bills what they
  charged instead of computing it from your prices.
- **Forward prompt cache markers** – passes the client's `cache_control`
  markers through, for routers that cache Anthropic prompts.

The base URL of a provider cannot move to another host while it has active
credentials: revoke or rotate them first, so that a key is never sent to a host
it was not meant for.

## Credentials

![Credentials: masked values, tier, plans that use each key, and dispatch state](/img/gateway/credentials.webp)

Each credential is encrypted with its own data key, itself encrypted with
the gateway's master key (`TIDE_GATEWAY_MASTER_KEY`). The dashboard
receives masked values only; nothing can read a key back once stored.

Each row shows the credential's **tier**, the plans that can use it, whether it
is idle or serving, and how many calls it has handled. The row actions test the
key against the provider, rotate it, change its tier, disable it and delete it.

## Models

![Models: aliases, providers, real model ids and prices per 1k tokens](/img/gateway/models.webp)

A model is an **alias** that clients send in the `model` field, bound to a
provider and a **real model id**. `GET /v1/models` lists the aliases, with
their description, context window and prices, so that client apps can build a
model picker.

| Field | Meaning |
| --- | --- |
| Kind | `chat`, or an audio, image or video modality, which decides the endpoint it serves. |
| $/1k input, output | The token prices used to compute each call's cost. |
| $/1k cache read, cache write | Prices for cached input. Leave 0 when the provider does not bill them. |
| $ per minute | Audio and video models. |
| $ per image, $ per web search | Image models and models with built-in search. |
| Long-prompt prices | Higher prices that apply to the whole request once its input passes a size. |
| Cost source | Your prices, or what the provider charged when it says so. |
| Price multiplier | Multiplies the cost before it is billed (1 = the cost). |
| Margin % | *Enterprise.* Added on top of the cost. Empty uses the gateway default from Settings. |
| Context window, max output | Shown to clients; also used by the dashboard to plot context use. |
| Reasoning | Marks models that think before they answer. |

The **Test** button in the dialog sends a short message through the model
before you save it.

### Transcription models

A model of kind `audio` answers `POST /v1/audio/transcriptions`, with OpenAI's
request and answer, whichever provider is behind it:

```bash
curl "$GATEWAY/v1/audio/transcriptions" -H "Authorization: Bearer $TOKEN" \
  -F file=@voice.ogg -F model=soniox/stt-async-v5 \
  -F language=fr,en -F "terms=Nova Reyes" -F "terms=Le Dôme"
```

| Field | Meaning |
| --- | --- |
| `language` | The language spoken, or several (`fr,en`, or the field repeated) when you do not know which. |
| `terms` | Names and words to spell right. Repeat the field, or give one per line. |
| `prompt` | What the recording is about. |

With the `openai` and `openai_compat` dialects, several languages leave the
provider to detect the one spoken, and `terms` joins the prompt. With `soniox`,
each goes to Soniox's own field.

Soniox works on uploaded files: the gateway uploads the recording, waits for
the transcript, then deletes both at Soniox, also after an error. The call is
billed on the duration Soniox measured, at the model's **$ per minute**.

A model with billing history cannot be deleted, because its past calls still
refer to it: **archive** it instead. It disappears from `/v1/models` and its
history stays.

## Routing

![Routing: routes per alias in priority order, with their health](/img/gateway/routing.webp)

Without any route, an alias is served by a credential of its own provider.
Routes let you choose:

- **which credential** serves an alias, and in which order: priority 0 is the
  primary, then 1, 2 and so on;
- **another provider** as a fallback (`cross-provider`): the route carries its
  own provider and real model id, so `default` can be `gpt-6-luna` at OpenAI
  and fall back to `claude-sonnet-5.5` at Anthropic.

![Adding a route](/img/gateway/dialog-route.webp)

### What happens when a route fails

The gateway tries the routes in priority order and returns the first answer.
The `X-Runtime-Attempts` response header says how many routes it tried and
`X-Runtime-Provider` which one answered.

A route that fails too many times in a row is marked **blocked** and skipped.
How many failures that takes depends on its credential's
[category](#categories): 3 for `pro` keys, 1 for `free` keys, 5 for
`enterprise` keys. The route stays out for its category's cooldown (30 seconds
for `pro` and `free`, 60 for `enterprise`) and comes back on its own when the
cooldown ends; the gateway looks at blocked routes every 5 seconds.

Every minute the gateway also asks each provider for its model list with each
active key. A key the provider refuses (401 or 403) or reports out of credit
(402) is blocked for 15 minutes, before a user's call reaches it. You can also
act by hand:

| Action | Effect |
| --- | --- |
| Probe | Checks the route now. |
| Test | Sends a real message through it. |
| Unblock now | Puts it back in rotation immediately. |
| Make primary | Moves it to priority 0. |

With a `pro` primary route pointing at an unreachable host and a working route
behind it, the first three calls answer with `X-Runtime-Attempts: 2`; from the
fourth, the dead route is blocked and calls answer in one attempt.

A provider that accepts the connection and then sends nothing is cut off too,
so a call never waits on a dead route:

- **Streamed calls** wait at most `first_token_timeout_ms` (30 s by default) for
  the provider's first token, then go to the next route. The last route is
  never cut off: with nowhere left to go, its answer is still worth waiting for.
- **Calls that are not streamed** get their whole answer at once, so the time a
  long answer takes cannot be told from a dead provider. They are bounded by
  `response_timeout_ms` (300 s by default). For a fast hand-over on these
  calls, turn on the race below.

Both are set per [category](#categories).

## Categories

![Credential categories: how each tier handles failures](/img/gateway/categories.webp)

A category is a tier of credentials, with its own failure policy:

| Category | Fails before block | Cooldown | Max attempts |
| --- | --- | --- | --- |
| `free` | 1 | 30 s | 10 |
| `pro` | 3 | 30 s | 3 |
| `enterprise` | 5 | 60 s | 5 |

Free keys are blocked on their first error and the gateway moves on, trying up
to 10 alternatives, so that a rate-limited free key never reaches the caller.
Paid keys are given more chances before they are set aside. You can edit these
values and add your own categories.

A category also sets how long its keys may keep a caller waiting:

| Setting | Default | Effect |
| --- | --- | --- |
| `first_token_timeout_ms` | 30000 | A streamed call with no first token by then goes to the next route. 0 means no limit. |
| `response_timeout_ms` | 300000 | The longest a call that is not streamed may take. It cannot exceed `TIDE_GATEWAY_PROVIDER_TIMEOUT_S`. |
| `auto_race` | off, on for `free` | Races the routes of a call, streamed or not, see below. |
| `race_after_ms` | 0 | With `auto_race`, how long the first route runs alone before the next one starts. |
| `max_inflight` | 0 | The most calls a key serves at once; above it, calls go to the next route. 0 means no limit. |
| `auth_block_s` | 300 | How long a key its provider refused (401, 403) is set aside, in seconds, when the model has another route. |
| `out_of_credit_block_s` | 3600 | How long a key out of credit (402) is set aside, in seconds. |

A key set aside is tried again once its time is up, by the next call or by the
probe that checks every key each minute, which uses the same durations. A
rate-limited key is set aside for `default_cooldown_s`.

With `auto_race`, the first route starts alone; if it has not answered after
`race_after_ms`, the next route starts beside it, the first answer is returned
and the other call is cancelled. For a streamed call, the answer is the first
token: the route that sends it first is streamed to the client. A route that
fails hands over at once. With `race_after_ms` at 0, both start together. A
cancelled call may still be charged by its provider for what it had already
generated, so a race costs more than a plain call; it is on by default only for
`free` keys. A call that is not streamed can also ask for a race of up to 4
routes with the `X-Runtime-Race-Count` header.

Plans use categories to decide which keys their users may consume: see
[Plans and quotas](./plans-and-quotas.md).
