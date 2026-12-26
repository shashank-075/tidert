---
id: plans-and-quotas
title: Plans and quotas
sidebar_label: Plans and quotas
---

# Plans and quotas

A **plan** sets how much each of its users may consume, and which provider
keys they may consume it from. Every user has exactly one plan: the one you
assign, or else the **default plan**.

![Plans: a default free plan and a pro plan](/img/gateway/plans.webp)

## Create a plan

**Plans → New plan**. The ID cannot change later, because user assignments
refer to it. The limits are written as JSON.

![The New plan dialog](/img/gateway/dialog-plan.webp)

The same plan through the admin API:

```bash
curl -X POST http://127.0.0.1:8002/admin/quota/plans \
  -H "Authorization: Bearer $TIDE_GATEWAY_ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "id": "free",
    "name": "Free",
    "description": "Try the assistant.",
    "is_default": true,
    "quota_def": {
      "requests": {"per_day": 50},
      "cost_usd": {"per_month": 2}
    },
    "allowed_categories": ["free", "pro"]
  }'
```

## Writing limits

A limit is a **metric** and a **window**:

```json
{
  "requests":     {"per_minute": 60, "per_day": 1000},
  "tokens_total": {"per_day": 100000},
  "cost_usd":     {"per_month": 10}
}
```

| Metrics | |
| --- | --- |
| `requests` | Calls. |
| `tokens_total`, `tokens_input`, `tokens_output` | Tokens. |
| `cost_usd` | Dollars, at the price the user is billed. |
| `messages` | Messages. |
| `audio_seconds`, `transcriptions` | Speech models. |

| Windows | Resets |
| --- | --- |
| `per_minute`, `per_hour` | At the start of each minute or hour. |
| `per_day` | At midnight UTC. |
| `per_week` | On Monday, at midnight UTC. |
| `per_month` | On the 1st, at midnight UTC. |
| `per_cycle` | Only when a billing cycle renews it. |

Windows follow the calendar: a `per_day` limit starts again at midnight,
not 24 hours after the first call. The gateway stores the short form above
in its full form, `{"limit": 50, "reset": "fixed_daily"}`.

A plan can also set:

| Field | Effect |
| --- | --- |
| `concurrent_sessions` | How many conversations a user may have open at once. See [Conversations open at once](#conversations-open-at-once). |
| `session_idle_seconds` | How long a conversation stays open after its last call ends, from 1 to 604800. Default 300. |
| `prepaid_only` | Calls are only served while the user's prepaid wallet has money. |
| `models` | Limits for one model alias. See [Limits per model](#limits-per-model). |

## Limits per model

`models` gives a model alias its own limits, with the same metrics, windows
and short form as the plan:

```json
{
  "requests": {"per_day": 1000},
  "models": {
    "big": {"requests": {"per_day": 50}, "cost_usd": {"per_month": 20}}
  }
}
```

Here a user makes up to 1000 calls a day, of which at most 50 to `big`. A
model's limits count only the calls served by that alias, through every
route: `/v1/chat/completions`, `/v1/messages`, `/v1/responses` and
`/v1/embeddings`. They hold even when the user's wallet pays past the plan.
Calls still running count against them, so a burst of parallel calls cannot
pass them.

A call to a model over its limit tries the fallbacks the call lists in
`models`, as a call to an unknown model does. With none left it gets `429`
with `"reason": "model_quota_exceeded"` and the alias in `detail.model`.
Answers served from the response cache cost nothing and are not counted.

## Conversations open at once

A conversation is the calls that carry the same `X-Runtime-Session-Id`
header, or `X-Session-Id`, the same id the [Sessions](./monitor.md) page
groups. A conversation is open while one of its calls is running and for
`session_idle_seconds` after its last call ends.

With `"concurrent_sessions": 2`, a user's third conversation is refused
while two are open, with `429`, the type `concurrent_sessions_exceeded` and a
`Retry-After` that says the earliest a place can free up. A conversation that
is already open is never refused by this limit, a call refused by another
limit opens nothing, and calls without a session id are not counted.

Several gateways on one database share their open conversations through it,
every `TIDE_GATEWAY_QUOTA_FLUSH_INTERVAL_S` seconds. In the moments between
two exchanges, one more conversation than the limit can open on another
gateway. A gateway that stops releases its conversations within three
intervals.

## Which keys a plan may use

`allowed_categories` ties a plan to credential [categories](./models-and-routing.md#categories):

| Value | The plan's users are served by |
| --- | --- |
| absent or `null` | Any active credential. |
| a list, such as `["pro"]` | Only credentials in those categories. |
| `[]` | Nothing: every call is refused with `403` and the code `plan_restriction_no_credential`. |

This is how a free plan stays on free keys while paying users get the paid
ones, with the same model aliases for everyone. The Credentials page shows,
on each key, the plans that can use it.

## Assign a plan

On a user's page, **reassign** moves them to another plan. Through the API:

```bash
curl -X PUT http://127.0.0.1:8002/admin/quota/users/USER_ID \
  -H "Authorization: Bearer $TIDE_GATEWAY_ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"plan_id": "pro"}'
```

The user's page also shows their live counters for every window, and
**reset counters** clears them, along with a block.

## When a user reaches a limit

The call is refused before it reaches a provider, so it costs nothing. The
answer is `429 Too Many Requests` with a `Retry-After` header in seconds, and a
body that says which limit was reached and until when:

```json
{
  "error": {
    "code": "quota_exceeded",
    "type": "quota_exceeded",
    "message": "Plan quota reached. Upgrade your plan to continue."
  },
  "detail": {
    "metric": "requests",
    "window": "per_minute",
    "limit": 2,
    "actual": 7,
    "retry_after": "2026-12-21T23:07:00Z"
  }
}
```

Show `message` to the user as it is, or use `metric`, `window` and
`retry_after` to write your own.

## A cap on the whole gateway

Plans limit each user. To cap the spend of the whole gateway, whoever spends
it, set `TIDE_GATEWAY_GLOBAL_COST_CAP_USD` (and `TIDE_GATEWAY_GLOBAL_COST_PERIOD`
to `daily`; the default is `monthly`). The Overview's **Spend cap** tab shows
how close you are.
