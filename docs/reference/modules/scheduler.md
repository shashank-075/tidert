---
id: scheduler
title: scheduler Module
sidebar_label: scheduler
description: Recurring session wake-ups via 5-field cron (tide-background).
---

# scheduler

Registered module. One agent tool:
**`schedule`**.

At each cron fire, tide-background re-runs **this session** with
an injected user message. The agent keeps accumulated session
context. Schedules are durable across restarts.

> **Not for building a standalone timer app.** `scheduler` schedules a wake-up
> of the **current chat session** — a "remind me every morning" inside a
> conversation. To build an autonomous app that runs on a schedule (a
> background app that does X every minute/hour/day), do NOT grant this module:
> use a **`cron` channel** on a `runtime.mode: background` app instead — see
> [Channels](../../language/40-channels.md). Rule of thumb: an app on a timer →
> `mode: background` + a `cron` channel; a reminder inside a chat → `scheduler`.

| Property | Value |
|----------|-------|
| Module id | `scheduler` |
| Version | `1.0.0` |
| Tools | `schedule` |
| Blank-imported by | `cmd/tided` |

## Enable in an app

```yaml
tools:
  modules:
    scheduler: {}
  capabilities:
    grant:
      - module: scheduler
```

Optional module config (also overridable via env):

| Field | Default / env | Meaning |
|-------|---------------|---------|
| `background_url` | `TIDE_BG_URL` or `http://127.0.0.1:8090` | Background ops base URL |
| `ops_token` | `TIDE_BG_OPS_TOKEN` | Bearer token for ops |
| `default_reply` | `auto` | Default `reply` when the tool omits it |

## Tool: `schedule`

| Param | Type | Required | Description |
|-------|------|----------|-------------|
| `schedule` | string | yes | 5-field cron: minute hour day-of-month month day-of-week |
| `message` | string | yes | Instruction injected as the user message each fire |
| `context` | string | no | Extra context alongside the message |
| `reply` | string | no | `auto`, `none`, or `stream` |
| `reports` | boolean | no | Dated downloadable folder per run under attachments |

Example cron strings: `0 9 * * *` (09:00 daily), `*/15 * * * *`
(every 15 minutes), `0 9 * * 1-5` (weekdays 09:00).

The handler POSTs to `{background_url}/ops/schedules` with
`app_id`, `session_id`, owner, and the params above. On success it
returns confirmation and metadata (`id`, `next_run`, `schedule`).

`schedule` takes a recurring 5-field cron expression and a session
message - it is not a one-shot `when: "in 5m"` / ISO-timestamp
scheduler.

For app-level channel cron / webhook triggers, see
[Channels](../../language/40-channels.md). For HTTP schedule
management outside the agent, use the automations / background ops
API.

## Related

- [Execution primitives](../../language/04c-primitives.md)
- [Background sessions](../../language/38-background-sessions.md)
