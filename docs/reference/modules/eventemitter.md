---
id: eventemitter
title: eventemitter
sidebar_label: eventemitter
description: The helper modules use to publish events on the runtime's event bus. No tools, nothing to declare.
---

# eventemitter

`eventemitter` is not a module an app declares: it has no tools and no
`tools.modules` entry. It is the small helper
(`runtime/internal/infrastructure/modules/eventemitter`) that other modules
call to publish an event on the runtime's event bus when something happens
during a tool call. What it emits can be read from outside the agent, to
watch or debug a running app.

## What an event carries

Each event is published with the event name as both its `topic` and its
`type`, the app id as `source`, the module's own fields as `data`, and the
caller's identity as `metadata`:

```json
{
  "topic": "bash.command.failed",
  "type": "bash.command.failed",
  "source": "shell_runner",
  "data": {"command": "npm test", "exit_code": 1, "duration_ms": 5321},
  "metadata": {
    "session_id": "...",
    "user_id": "...",
    "agent_id": "main",
    "module_id": "bash",
    "timestamp": "2026-12-20T14:05:09Z"
  }
}
```

If no event bus is attached to the call, nothing is published and the tool
call goes on unchanged; publishing never makes a tool call fail.

## Events emitted today

| Event | Emitted by | `data` |
|---|---|---|
| `bash.command.executed` | [bash](bash.md) `run`, exit code 0 | `command`, `exit_code`, `duration_ms` |
| `bash.command.failed` | bash `run`, non-zero exit code | `command`, `exit_code`, `duration_ms` |
| `bash.command.timed_out` | bash `run`, timed out | `command`, `duration_ms` |
| `http.request.success` | [http](http.md), a response was received (any status) | `url`, `method`, `status_code`, `content_type` |
| `http.request.timeout` | http, the request timed out | `url`, `method`, `timeout` |
| `http.request.error` | http, the request failed | `url`, `method`, `error` |
| `<module>.browser.live` | [browser](browser.md) / [web](web.md), live view started or stopped | `active`, `url` (when starting) |
| `<module>.browser.frame` | browser / web, one screencast frame | `frame` (base64 image), `url` |

The browser events are forwarded to the session's live view (as
`web.browser.live` and `web.browser.frame`); the others are only kept in the
recent-events buffer below.

## Reading recent events

The daemon keeps the last 100 events of the last five minutes in memory and
serves them on `GET /api/events/recent`. `since` (RFC 3339) narrows the list;
without it, the last 60 seconds are returned. The buffer holds every
session's events, so when authentication is on only an admin may read it; on
a local runtime without authentication it is open.

```bash
curl "http://localhost:8000/api/events/recent?since=2026-12-20T14:00:00Z"
```

```json
{"events": [{"topic": "bash.command.executed", "...": "..."}], "count": 1}
```

The buffer is a debugging surface, not a store: the oldest events are dropped
when it is full, and nothing is kept across restarts.

## Related

- [bash](bash.md), [http](http.md), [browser](browser.md) - the modules that emit events
- [Module reference](index.md)
