---
id: channels
title: channels Module
sidebar_label: channels
description: What brings messages and events to an app.
---

# channels

Catalog / background concern. Adapters are declared in app YAML
under `tools.modules.channels.config.providers`.

| Property | Value |
|----------|-------|
| Module id | `channels` |
| Agent tools in catalog | **none** |
| Adapters you declare under `providers:` | `webhook`, `cron`, `rss`, `telegram`, `discord`, `whatsapp`, `connector` |

There's also an internal `primitives` adapter name in the wired-adapter
list, but it isn't something you add to `providers:` - declaring
`adapter: primitives` on a provider compiles and is silently a
no-op. The real primitives bridge (daemon-internal events -
`ports.EventBus` - flowing into background apps) is armed globally
whenever the daemon has its own URL configured, independent of any
per-app provider declaration.

The agent has no tool to send a message: it answers, and the channel delivers. Your server
can [write first](../../howtos/connect-a-channel.md#6-write-first).

To let people talk with an agent, declare a `channel:` rather than an `adapter:`. See
[Your agent on WhatsApp](../../howtos/whatsapp-agent.md),
[Your agent on Telegram](../../howtos/telegram-agent.md) and
[Connect a messaging channel](../../howtos/connect-a-channel.md).

Language reference: [Channels](../../language/40-channels.md).
