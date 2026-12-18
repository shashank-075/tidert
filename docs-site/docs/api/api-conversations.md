---
id: api-conversations
title: Conversations
---

# Conversations

Talk to an agent from your server, for one of your users. Every call below
needs your secret key and the `Runtime-User` header: a conversation always
belongs to a user.

## The agents you can use

```bash
curl https://agents.example.com/v1/agents -H "Authorization: Bearer sk_..."
```

```json
{ "data": [ { "id": "my-shop-42be", "name": "Kora", "description": "…", "kind": "chat" } ], "next_cursor": null }
```

- `GET /v1/agents/{id}`: one agent.
- `GET /v1/agents/lookup?name=Kora`: by name, ignoring case and accents. Several
  agents with that name answer `409 agent_ambiguous` with their ids.

## Open a conversation and get the answer

```bash
curl https://agents.example.com/v1/conversations \
  -H "Authorization: Bearer sk_..." \
  -H "Runtime-User: user_482" \
  -H "Content-Type: application/json" \
  -d '{"agent":"my-shop-42be","message":"Do you have rice?","wait":60}'
```

```json
{
  "id": "34428ad3-7050-42e5-a939-dd5a7dfc933d",
  "agent": "my-shop-42be",
  "status": "completed",
  "reply": "Yes! 25 kg bags at 18 000 FCFA…",
  "replies": [ { "id": "212", "role": "assistant", "content": "Yes! 25 kg bags…" } ],
  "pending_approvals": []
}
```

| Field | |
| --- | --- |
| `agent` | Required: an id from `GET /v1/agents`. |
| `model` | Optional: the model this conversation runs on, a model id your gateway knows (`anthropic/claude-haiku-5.5`). Without it, the agent's own model. |
| `message` | The first message (optional). |
| `wait` | 0 to 100 seconds to wait for the answer. `0` returns at once with `status: "running"`. |
| `stream` | `true` answers with the conversation's events as they happen, in the same request. Needs a `message`; not with `wait`. |
| `title` | Optional, up to 200 characters. |
| `context` | Optional object (up to 16 KB) the agent knows about the moment: page, cart, order… |

`status` is `completed` (the agent answered), `running` (still working when
`wait` ended: read the messages later), or `waiting_approval` (the agent waits
for a decision, see below).

If the first message is refused (for example the user's plan is used up), the
conversation is still created and `message_error` says why.

## Stream the answer in the same request

With `"stream": true` the request stays open and carries the answer word by
word, as `text/event-stream`. The first event is `conversation`, with the same
fields as the JSON answer above (its `id` included); then come the same events
as `GET /v1/conversations/{id}/events`, until `turn.ended` or
`approval.requested`. One request instead of two: the first word reaches your
user one network round trip sooner.

```bash
curl -N https://your-host/v1/conversations \
  -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
  -d '{"agent":"my-shop-42be","message":"Do you have rice?","stream":true}'
```

If the message is refused, the stream carries one `error` event after
`conversation`, then ends.

## Follow every conversation

`GET /v1/events` streams, as `text/event-stream`, the events of every
conversation of the account behind the key, as they happen: a message, a tool
call, an approval asked, a turn that ends. Each event carries `conversation`
and `agent`, so an application that works for its users (a task board, a CRM)
can react without opening one stream per conversation. A sub-agent's events
carry `parent`, the conversation that started it. `?agent=` keeps one
agent's conversations; `?deltas=true` adds the words of the answers as they
are written. A connected application needs `conversations:read`. The stream is
live only: after a reconnection, read a conversation's messages to catch up.

## Continue it

```bash
curl https://agents.example.com/v1/conversations/34428ad3-…/messages \
  -H "Authorization: Bearer sk_..." -H "Runtime-User: user_482" \
  -H "Content-Type: application/json" \
  -d '{"content":"I take two bags","wait":60}'
```

Same answer shape. Over the user's plan or the project's ceiling, you get
`429 quota_reached` with the plan, the limit and when it resets; the agent does
not run and nothing is billed.

## Read

| Call | |
| --- | --- |
| `GET /v1/conversations` | The user's conversations, newest first (`agent`, `limit`, `cursor`). |
| `GET /v1/conversations/{id}` | Its `status` and the actions waiting for a decision. |
| `GET /v1/conversations/{id}/messages` | The user's and the agent's messages (`after` = a message id, `limit`). |
| `GET /v1/conversations/{id}/context` | How full its context is (`tokens`, `limit`, `pressure`, `compact_at`) and [what it is made of](../language/06-context-management.md#what-the-context-is-made-of) (`breakdown`, `null` until the first turn has been measured). |

A conversation of another user, or of another project, answers `404`: it does
not exist for you.

## Sub-agents

An agent can hand tasks to sub-agents, which work at the same time. Each
sub-agent's run is a conversation of its own, owned by the same user, with an
id that starts with `sub_`.

```bash
curl https://agents.example.com/v1/conversations/34428ad3-…/agents \
  -H "Authorization: Bearer sk_..." -H "Runtime-User: user_482"
```

```json
{
  "data": [
    { "run": "writer#3fa9c1d2e4", "agent": "writer", "conversation": "sub_MzQ0Mjhh…",
      "status": "completed", "task": "Draft the reply to Lena", "result": "Hi Lena, …",
      "tool_calls": 2, "duration_ms": 4200, "usage": { "input_tokens": 1800, "output_tokens": 240 },
      "started_at": "…", "ended_at": "…" }
  ],
  "next_cursor": null
}
```

`status` is `queued` (waiting for a free slot, see the app's `runtime.sub_agents.max_parallel`), `running`, `completed`, `failed` (with `error`) or `cancelled`.
`result` is the start of the sub-agent's answer; its messages hold all of it.

Every call on a conversation works on a run: `GET /v1/conversations/{id}`
(with `parent` and `run`), its messages, its events as they happen, its
approvals, and `cancel`, which stops that sub-agent only. A run takes no new
message and is deleted with its parent: both answer `409 subagent_conversation`.

The parent's events say when a run starts and ends: `agent.started`,
`agent.progress` each time it calls the model or a tool, `agent.ended`.

### Every sub-agent on one stream

To follow what the sub-agents do (their messages, tool calls, approvals)
without one connection per run, open the parent's events with
`agents=all`:

```bash
curl -N "https://agents.example.com/v1/conversations/34428ad3-…/events?agents=all&until=settled" \
  -H "Authorization: Bearer sk_..." -H "Runtime-User: user_482"
```

The stream carries the parent's events as usual, and every event of its
sub-agents, at any depth, in the order they happened. A sub-agent's event
adds `conversation` (its `sub_` id) and `path` (the runs from the parent
down to it), and has no `id:` line:

```
event: tool.call
data: {"seq":4,"conversation":"sub_MzQ0Mjhh…","path":["writer#3fa9c1d2e4"],"name":"gmail_create_draft",…}
```

`since` and `Last-Event-ID` are the parent's sequence numbers: on resume,
the stream sends the parent's events after it and the sub-agents' events
written since that point. `until=settled` ends on the parent's turn end or
approval request, after the sub-agent events that came before it; a
sub-agent's own turn end never ends the stream.

## Stop, decide, delete

| Call | |
| --- | --- |
| `POST /v1/conversations/{id}/cancel` | Stops the agent's current work. |
| `POST /v1/conversations/{id}/approvals/{approval}` | `{"decision":"approve"}` or `{"decision":"deny","reason":"…"}` for an action the agent asked to confirm (booking, ordering…). The ids are in `pending_approvals`. |
| `DELETE /v1/conversations/{id}` | Deletes it from disk, with the conversations of its sub-agents. |
