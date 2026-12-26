---
id: operate
title: Alerts, analysis and settings
sidebar_label: Alerts and analysis
---

# Alerts, analysis and settings

## Alerts

![Alerts: rules, channels and what was sent](/img/gateway/alerts.webp)

An alert is a **rule** that the gateway checks in the background, and a
**channel** it tells when the rule crosses its threshold, and again when it is
back under.

**Channels** are a webhook, a Slack incoming webhook, or a Telegram bot (its
token from BotFather and the chat id to post in). **Send a test** checks a
channel right away. Their URLs and tokens are encrypted like provider keys.

**Rules** watch one of four things over a window of minutes:

| Watch | Fires when |
| --- | --- |
| Failed steps | Tool calls, model calls and turns that ended on an error reach the threshold. |
| Spend | What model calls cost reaches the threshold, in dollars. |
| Problems agents report | An agent reports a problem with its `report_problem` tool. Every new report is sent while the rule fires. |
| Bad ratings | Your application sends a rating of -1 to `/v1/feedback`. Every new one is sent while the rule fires. |

A rule can be limited to one app and can remind you every few minutes while
it stays above the threshold.

![The New alert rule dialog](/img/gateway/dialog-rule.webp)

Set `TIDE_GATEWAY_DASHBOARD_URL` to the dashboard's address so that each alert
links to the traces behind it. Rules are checked every 60 seconds
(`TIDE_GATEWAY_ALERTS_INTERVAL_S`). **What was sent** keeps every alert with
the channel's answer.

Failed steps, reports and ratings come from traces, so these rules need
`TIDE_GATEWAY_TRACES=true`.

Through the API:

```bash
curl -X POST http://127.0.0.1:8002/admin/alerts/channels \
  -H "Authorization: Bearer $TIDE_GATEWAY_ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"name": "Ops webhook", "kind": "webhook", "secret": "https://hooks.example.com/tide-alerts"}'

curl -X POST http://127.0.0.1:8002/admin/alerts/rules \
  -H "Authorization: Bearer $TIDE_GATEWAY_ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"name": "Spend above $20 in an hour", "kind": "cost", "threshold": 20,
       "window_minutes": 60, "channel_id": 1, "repeat_minutes": 60}'
```

`kind` is `failures`, `cost`, `reports` or `bad_feedback`. For a channel, the
URL or bot token goes in `secret`; a Telegram channel also takes the chat id
in `target`.

## Analyze

### Pivot

![Pivot table: tokens by provider and model](/img/gateway/pivot.webp)

Cross any two dimensions (user, app, provider, model, day, served-by…) on any
measure (cost, requests, tokens, errors, cache hits, failovers). The presets
on top are the questions people ask most: cost per user and app, requests per
app and day, tokens per provider and model.

### Compare

![Compare: re-price past traffic on other models](/img/gateway/compare.webp)

Pick an alias and up to 12 other models: the gateway re-prices the alias's
real traffic over the window at each candidate's prices, so you see what the
same work would have cost elsewhere.

### Experiments

![Experiments: cost per message by version, and every experiment](/img/gateway/experiments.webp)

Calls sent with `X-Runtime-Version` are plotted as cost per message for each
release; calls sent with `X-Runtime-Experiment` and `X-Runtime-Variant` are
grouped by experiment and compared variant by variant.

### Datasets and replays

A **dataset** is a set of past conversations kept as test cases. Add one from
a trace, a session, a failure or a bad rating with **Add to a dataset**.

A **replay** (enterprise) plays a dataset again on a new version of your
agent, and shows each message beside what it cost and did the first time.

## Audit

![Audit: the timeline of plan, model and provider changes](/img/gateway/audit.webp)

The timeline of plan, model and provider changes: what was created, modified
or removed, and when. It can be filtered by kind and exported.

## Diagnostics

![Diagnostics: system info, cache reload and one-shot tests](/img/gateway/diagnostics.webp)

Probes that never touch live traffic: the process's memory and CPU, counts of
providers, models, credentials, routes and plans, a **reload** that applies a
change made directly in the database without a restart, and a one-shot test
call to any alias or route.

## Settings

![Settings, applied on the next request](/img/gateway/settings.webp)

Settings apply on the next request, without a restart, except the ones marked
**restart required**. Some are marked **not wired**: they are shown but have no
effect yet. Today that is the response cache, the cross-provider failover
tuning, the auto-truncation settings and the quota flush interval. Failover itself works; only its
tuning knobs are not wired. **Default margin** (enterprise) is the margin
added to models that have none of their own.
