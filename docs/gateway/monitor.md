---
id: monitor
title: Monitor calls, sessions and spend
sidebar_label: Monitor
---

# Monitor calls, sessions and spend

The **Monitor** pages answer three questions: what is happening right now,
where did the money go, and what exactly did this agent do. The screenshots
on this page come from a gateway in production; names, emails and messages
were replaced before they were taken.

The pages that sum a period have a period picker with a custom range, and
most have a **vs previous** switch that compares each figure with the period
before. The ranges fit the page: Usage goes from 24 hours to all time, Overview
from 7 days, Traces from 1 hour to 7 days.

## Attribute every call

The gateway always knows **who** called: the owner of the API key, or the
user named in the runtime's token. Everything else comes from request headers,
which the TideRT runtime sets for you and which any other client can send:

| Header | What it groups calls by |
| --- | --- |
| `X-Runtime-App-Id` | The app or product. Falls back to `X-App-Id`, then `X-Title`. |
| `X-Runtime-Session-Id` | One conversation. Falls back to `X-Session-Id`. |
| `X-Runtime-Run-Id` | One run of an agent inside a session. |
| `X-Runtime-Agent-Id` and `X-Runtime-Agent-Role` | Which agent made the call, in a multi-agent app. |
| `X-Runtime-End-User` | The end user behind a project identity, when one key serves many people. |
| `X-Runtime-Version`, `X-Runtime-Experiment`, `X-Runtime-Variant` | A release or an A/B test, compared on the Experiments page. |
| `traceparent` | Joins the call to an existing W3C trace. |

The older `X-TideRT-` prefix is still accepted for each of them.

Images, speech, videos, decisions and realtime sessions are filed by app,
session, run, agent and end user, as chat is. A decision that gets no answer is
recorded too, at no cost, with the reason.

## Overview

![Overview: spend, requests, tokens, active users and cache, with the live panel](/img/gateway/overview.webp)

The top row sums the period: spend, requests, tokens (input, output and how
much was read from the provider's cache) and active users. Below it, four tabs:

- **Live** – calls in flight, calls per minute, spend and latency over the last
  60 seconds, and the conversations that made a model call in the last
  5 minutes.
- **Anomalies** – users whose spend yesterday was far from their usual level
  over the 14 days before.
- **Spend cap** – progress towards the gateway-wide cap, when one is set
  (`TIDE_GATEWAY_GLOBAL_COST_CAP_USD`).
- **Health** – the gateway's own services and the state of each provider key.

Further down: spend per day, the top users by spend and the spend by app.

![Spend per day, top users and spend by application](/img/gateway/overview-2.webp)

## Traces

![The Traces list, filtered on one model](/img/gateway/traces.webp)

A trace is one turn: the user's message and every model call and tool call it
caused. The list shows who, which app, how long, how many steps, how many
errors and what it cost. Filter it by user, app, session, model or errors only,
or search inside the recorded content.

The **Tools**, **Models**, **Failures** and **Feedback** tabs above the list
regroup the same calls: which tools fail or flood the context, which models are
slow, every failed step, and the ratings users gave.

### One trace

![A trace: the waterfall of model and tool calls, with cost and context size](/img/gateway/trace.webp)

The header sums the turn and points out what stands out: failures, a tool
called many times, the share of input read from cache, the peak context and the
slowest call. The waterfall shows each step on a time axis, with its cost and
how much context it added. Click a step to see its input and output (when
`TIDE_GATEWAY_TRACES_CONTENT=true`).

The **Context** tab plots the context sent on each model call against the
model's window:

![Context sent on each model call](/img/gateway/trace-context.webp)

The **Cost** tab splits the money by agent, by model, and between fresh input,
cache reads, cache writes and output:

![Cost split by agent, by model and by token kind](/img/gateway/trace-cost.webp)

**Add this turn to a dataset** saves it for later analysis, and **Export JSON**
downloads the whole trace.

## Sessions

![Sessions: one row per conversation](/img/gateway/sessions.webp)

A session is a whole conversation: all the traces sent with the same
`X-Runtime-Session-Id`. The list shows its user, app, turns, agents, tokens,
cost and errors.

A session page starts with **why it cost what it cost**: the split between the
answers the user saw and the calls the agent made for itself (summaries, titles),
what could be saved, and whether the cache worked.

![A session: what the cost is made of, and what could be saved](/img/gateway/session.webp)

Below, the context sent on every call over the whole conversation, the cost of
each message, and every model call in order:

![Context over the conversation and every model call](/img/gateway/session-2.webp)

## Usage

![Usage: billed amount, provider cost, margin and cost per request](/img/gateway/usage.webp)

Usage is the accounting view, refreshed every minute: what your users were
billed, what the providers charged, the margin between them, and the cost per
request. Then timelines and top lists by user, provider and model, latency
percentiles per provider, errors per provider and an hour-by-weekday heatmap.
Every table can be exported.

Each call's duration and the time to its first streamed token are kept to the
nanosecond, and averages and percentiles are computed from those exact values.
`GET /admin/usage/latency-stats` and `GET /v1/usage/me/latency-stats` return
them as `p50_ns`, `p95_ns`, `p99_ns`, `max_ns` and `first_token_p50_ns`,
`first_token_p95_ns`, `first_token_p99_ns`, next to `p50_ms`, `p95_ms`,
`p99_ms` and `max_ms`, the same values rounded to whole milliseconds. Calls
recorded before this version kept only whole milliseconds, cut rather than
rounded, and are counted as such.

![Tokens by provider and by model, cost timeline and latency per provider](/img/gateway/usage-2.webp)

## Users

![Users: everyone the gateway served, with their plan](/img/gateway/users.webp)

Every person who made a call, with their plan, their wallet and when they were
first and last seen. A user's page shows their quota counters for every window,
lets you move them to another plan or reset their counters, and projects their
spend for the rest of the period.

![One user: plan, live quota counters and prepaid wallet](/img/gateway/user.webp)

## Apps

![Apps: requests, tokens, cost, users, agents and sessions per app](/img/gateway/apps.webp)

One row per `X-Runtime-App-Id`, with its requests, tokens, cost, users, agents,
sessions and average latency. Open an app to see its own users, agents and
conversation depth.
