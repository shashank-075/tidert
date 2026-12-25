---
id: tutorial-05-background
title: "5. Background mode"
sidebar_label: "5. Background"
---

The first four tutorials all ran in `runtime.mode: conversation` -
the agent only thinks when a user types something. **Background
mode** flips that: TideRT wakes the agent on a schedule or when
an external event arrives. No human in the loop.

The smallest background app declares one channel provider and a
one-line prompt the provider uses to wake the agent.

## Prerequisites

Same local TideRT setup as the previous tutorials, and a DeepSeek key
set with `tide secret set daily-monitor DEEPSEEK_API_KEY` once the app
is installed.

Schedules and webhooks are run by `tide-background`, a second program
shipped next to `tided`. The starting config does not run it. Turn it
on in `~/.tide/config.yaml`, then restart the runtime:

```yaml title="~/.tide/config.yaml"
background:
  manage: true
```

The runtime then starts it, watches it, and stops it with itself. It
listens on `http://127.0.0.1:8090`; set `background.ops_url` to move
it. An app's schedules are handed to `tide-background` when the app is
installed: install, or install again, once it runs.

## The YAML

Save this as `daily-monitor.yaml`. The app fires on a cron at 09:00
on weekdays.

```yaml title="app.yaml"
app:
  app_id: daily-monitor
  name: Daily Monitor
  version: "1.0"

runtime:
  mode: background
  workdir_mode: auto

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
    system_prompt: |
      You are a background monitor. Each time you wake up, reply
      with one short status line. Do not ask questions; the user
      is not online when you fire.

tools:
  modules:
    channels:
      config:
        providers:
          morning_check:
            adapter: cron
            enabled: true
            config:
              schedule: "0 9 * * 1-5"     # 09:00 Mon-Fri
            activation:
              agent: main
              message: "Time for the daily check. Reply with: monitor running."
              session: per_event
              reply: none
  capabilities:
    default_policy: auto
```

What arms the app is the **channel provider**, not `runtime.mode`
alone: `tide-background` reads
`tools.modules.channels.config.providers` and arms one listener per
entry. A background app without a provider compiles but never
fires - the daemon says so (`TRT-E0407`).

Two new things vs the previous tutorials:

- **`runtime.mode: background`** - the app is event-driven, not
  chat-driven.
- **`tools.modules.channels.config.providers`** - the activation
  source. This one is a `cron` provider. For webhooks and chat
  networks, see [Channels](../language/40-channels.md).

## Deploy

```bash
tide install daily-monitor.yaml
tide secret set daily-monitor DEEPSEEK_API_KEY
```

After install, TideRT arms the cron provider (the runtime's log says
`background: trigger pushed`). At 09:00 on
weekdays the agent wakes with the activation `message` as input.

## Try it without waiting for cron

For a faster feedback loop while learning, temporarily change the
schedule to every minute (`"* * * * *"`), re-install, and list the
sessions each fire opens:

```bash
tide sessions daily-monitor
```

Then restore the weekday schedule, or stop the app with
`tide disable daily-monitor`: its schedules and other triggers pause until
`tide enable daily-monitor`, which brings back each of them as it was (one
you paused yourself stays paused). `tide uninstall` removes them.

You can also keep a conversation-mode sibling app that uses
`scheduler.schedule` from a chat turn (see
[scheduler](../reference/modules/scheduler.md)) if you want an
interactive demo.

## What a successful wake looks like

When the provider fires, the agent should reply with a short status
line such as `monitor running.` Session history for
`daily-monitor` shows the activation message and that reply.

`tide-background` records each fire as a run. Read them from its own
address, with the token the runtime created for it:

```bash
curl -s "http://127.0.0.1:8090/ops/runs?app=daily-monitor" \
  -H "Authorization: Bearer $(cat ~/.tide/bg-ops.token)"
```

```json
{
  "count": 1,
  "runs": [
    {
      "adapter": "cron",
      "app_id": "daily-monitor",
      "attempt": 1,
      "duration_ms": 1609,
      "ended_at": "2026-12-23T03:51:03.587314059Z",
      "id": "c801bc3e-e021-4929-9dbf-55351fe94126",
      "job_id": "936e9572-f1d1-4b1b-8623-7d513a9478d0",
      "outcome": "ok",
      "provider": "morning_check.a027184a55211cd2",
      "session_id": "bg-936e9572-f1d1-4b1b-8623-7d513a9478d0",
      "started_at": "2026-12-23T03:51:01.977573124Z",
      "trigger_id": "trg-58d1c87193541167",
      "user_id": "alex"
    }
  ]
}
```

The agent woke up, ran, and finished with `outcome: "ok"`. A failed
fire has `outcome: "failed"` and an `error`.

## Other adapter types

`cron` is the simplest. `tools.modules.channels.config.providers`
accepts several other adapters; pick the one that matches your
event source - see [Channels](../language/40-channels.md) for the
full field list of each:

| Adapter    | What it watches                       | Example use                            |
|------------|----------------------------------------|-----------------------------------------|
| `cron`     | Time of day / day of week             | Daily digest, hourly poll              |
| `webhook`  | An incoming HTTP POST                 | GitHub webhook handler                 |
| `rss`      | An RSS/Atom feed, polled              | "When a new post lands, summarize it"  |
| `telegram` | A Telegram bot's messages             | Telegram assistant                     |
| `discord`  | A Discord bot's messages              | Discord assistant                      |
| `whatsapp` | WhatsApp (Meta Cloud API)             | WhatsApp assistant                     |
| `connector`| A connector event                     | "On new Slack message in #alerts, ..." |

Each adapter's event payload is exposed to the agent's prompt
template as `{{event.payload.X}}` (or the normalized
`{{event.message}}` on the chat-shaped adapters) - see
[Channels → Template variables](../language/40-channels.md#template-variables).

## Wiring multiple providers

A single app can declare several providers. Each targets an agent
with its own `message` template and gets its own activation log:

```yaml
tools:
  modules:
    channels:
      config:
        providers:
          morning_check:
            adapter: cron
            enabled: true
            config:
              schedule: "0 9 * * 1-5"
            activation:
              agent: main
              message: "Daily 09:00 check. Read the inbox, summarise."
              reply: none

          alert_webhook:
            adapter: webhook
            enabled: true
            config:
              inbound_path: /hooks/alerts
              auth: none
            activation:
              agent: main
              message: "Alert received: {{event.payload.title}}. Investigate."
              reply: auto
```

V1 arms seven adapters: `cron`, `webhook`, `rss`, `telegram`,
`discord`, `whatsapp`, `connector`. Anything else is declared but
never listened to.

To let people talk with an agent on WhatsApp or Telegram, do not use a
background app: see [Your agent on WhatsApp](../howtos/whatsapp-agent.md) and
[Your agent on Telegram](../howtos/telegram-agent.md).

See [Channels](../language/40-channels.md) for payload fields and
filtering options you can set in YAML.

## When to use background mode

- The agent does **work without a human** (digests, monitors,
  ingestion pipelines, scheduled reports).
- The work is triggered by **external events** (new file, new
  message, webhook).
- You want **multiple parallel users**, each with their own
  continuous thread across repeated activations - set the channel
  provider's `activation.session` to a per-user template (e.g.
  `"{{event.payload.user_id}}"`). The default, `per_event`, already
  gives every fire its own fresh session (safe for concurrent users,
  but no memory between fires); a template groups one user's events
  into the same recurring session instead. Avoid `session: shared` -
  it pins every event from that provider to one fixed session id, so
  all users' activations land in the same thread. See
  [Background sessions](../language/38-background-sessions.md).

For interactive chat-driven apps, stay on `runtime.mode:
conversation`. Mixed apps can host both - a chat surface plus a
cron provider that posts a daily summary into the same session.

Next: [Deploying](07-deploying.md).
