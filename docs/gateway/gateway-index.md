---
id: gateway-index
title: Model gateway
sidebar_label: Overview
---

# Model gateway

The TideRT gateway sits between your agents and the model providers. Every
model call goes through it, so it is the one place where you choose which
models exist, hold the provider keys, decide who may spend how much, and see
what every call did and cost.

![The gateway dashboard: spend, requests, tokens and active users over the last 30 days](/img/gateway/overview.webp)

## What it does

| Feature | What you get |
| --- | --- |
| **One API for every provider** | Clients call an OpenAI-compatible API (`/v1/chat/completions`, `/v1/models`) with a stable alias such as `default` or `fast`. The gateway turns the alias into a real model at a real provider. |
| **Keys stay in one place** | Provider keys are encrypted at rest and never leave the gateway. The dashboard only ever shows masked values. |
| **Failover** | An alias can have several routes, possibly at different providers. When the first one fails, the next one answers, and a route that keeps failing is set aside for a while before it is tried again. |
| **Cost per call** | Each call is priced from the tokens it used and the prices you set, then attributed to a user, an app, a session and an agent. |
| **Plans and quotas** | Plans cap requests, tokens or dollars per minute, hour, day, week or month. A call past the cap is refused with `429` before it reaches a provider. |
| **Traces** | Every call, and every step an agent reports, can be recorded and opened in the dashboard: the messages, the tool calls, the context size and what each part cost. |

The gateway is a single Go binary (`tide-gateway`) with its own database
(SQLite for one machine, PostgreSQL for several instances). The dashboard is a
web app that talks to the gateway's admin API. The quickstart runs it as its
own service; from the release after v0.6.2 the gateway can also serve it itself
(`TIDE_GATEWAY_DASHBOARD`).

## How the runtime uses it

The TideRT runtime does not hold provider keys. Its workers send every model
call to the gateway (`TIDE_WORKERS__LLM__GATEWAY_URL`), signed with a
short-lived token that the runtime issues and the gateway checks against the
runtime's public keys (`TIDE_GATEWAY_AUTH_ISSUERS`). The quickstart wires both
sides for you.

Other clients, such as your own backend, a script or a coding tool, call the
same API with a gateway API key.

`/v1/messages` (the Anthropic Messages API), `/v1/responses` and
`/v1/embeddings` are served too, since v0.6.0.

## In this section

- [Get started](./get-started.md): run the gateway, add a provider, a key and a model, and make the first call.
- [Monitor](./monitor.md): the Overview, Traces, Sessions, Usage, Users and Apps pages, and the headers that attribute a call.
- [Providers, models and routing](./models-and-routing.md): credentials, prices, failover and credential tiers.
- [Plans and quotas](./plans-and-quotas.md): limits per user and what a refused call looks like.
- [Access](./access.md): API keys and their scopes, runtime tokens, the admin key.
- [Alerts and analysis](./operate.md): alerts, pivot tables, comparisons, experiments, audit and settings.
- [Configuration](./configuration.md): every environment variable that matters.

## Open source and enterprise

Everything on these pages is Apache-2.0, except three parts that belong to the
enterprise edition and are marked as such: Stripe billing and products, margins
on top of the provider cost, and evaluation runs (the Replays page).
