---
id: api-conversations
title: Conversations
description: Complete HTTP and SSE reference for conversations, assembled message parts, approvals, sub-agents, queues, compaction, branching, tasks, and memory.
---

# Conversations

Every conversation belongs to one end user:

- With a client bearer token (`eut_...`) or a token exchanged at
  `POST /oauth/token` (a signed JWT), the user is encoded in the token.
- With a project secret key (`sk_...`), pass `Runtime-User: <your-user-id>` on
  every request.

Accessing a conversation owned by another user or another project always
returns `404 conversation_not_found`.

## Open a conversation (`POST /v1/conversations`)

Start a conversation and either wait for the JSON result (`wait`), return
immediately (`wait: 0`), or stream SSE events in the same HTTP connection
(`stream: true`):

```bash
curl https://agents.example.com/v1/conversations \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "agent": "my-shop-42be",
    "message": "Do you have 25 kg bags of rice?",
    "wait": 60
  }'
```

The answer is `201 Created`:

```json
{
  "id": "34428ad3-7050-42e5-a939-dd5a7dfc933d",
  "agent": "my-shop-42be",
  "title": "",
  "status": "completed",
  "last_seq": 1,
  "created_at": "2026-12-17T23:10:00Z",
  "message": { "id": "2", "role": "user", "queued": false },
  "reply": "Yes, 25 kg bags are in stock at 18,000 FCFA.",
  "replies": [
    { "id": "7", "seq": 7, "role": "assistant", "content": "Yes, 25 kg bags are in stock at 18,000 FCFA.", "created_at": "2026-12-17T23:10:04Z" }
  ],
  "pending_approvals": [],
  "user": { "id": "user_482", "created": true, "...": "..." }
}
```

`message` is the opening message, `reply` the agent's last answer and
`replies` every answer of the turn. `user` appears with a project secret key,
`"created": true` when this request created the user. `title` is empty until
the automatic title arrives (below). `last_seq` is read when the conversation
is made, before the turn runs.

| Field | Rules |
| --- | --- |
| `agent` | Required. Agent ID from `GET /v1/agents`. |
| `model` | Optional model override. A project secret key (`sk_`) or a token exchanged at `POST /oauth/token` may select any gateway model; client tokens (`eut_`) may only select models declared by the agent (`403 model_not_allowed` otherwise). |
| `title` | Optional conversation title, up to 200 characters. |
| `workdir` | Optional absolute working directory path for local developer daemons, admin account keys (`dk_`), or local single-user operator client tokens minted with `"allow_workdir": true`. Rejected with `403 workdir_forbidden` for standard project or client tokens (`sk_`, `eut_`) and on multi-tenant cloud servers. |
| `mode` | Optional initial mode ID dynamically declared in the agent's `app.yaml` (`runtime.modes`) and discovered from `GET /v1/agents/{agent}` (`interface.modes`). Rejected with `422 invalid_request` if the mode is not declared by the agent. |
| `skill` | Optional skill name to activate explicitly on the opening turn. |
| `message` | Optional opening user message, up to 100,000 characters. Without `message` or `attachments`, the conversation is created and no turn runs. |
| `client_message_id` | Optional caller correlation ID (1 to 128 visible ASCII characters) for the opening message. |
| `attachments` | Optional array of up to 10 files from `POST /v1/files` (`{ "hash": "...", "name": "...", "mime": "..." }`). Files alone, with no `message`, open the turn too: a user can send just a photo. `mime` is optional; without it the runtime reads the file's type from its content, so a photo reaches the model as an image. |
| `context` | Optional JSON object (up to 16 KB) visible to the agent for this turn and forwarded to MCP tools with `forward_context: true`. |
| `client` | Optional `{ "surface": "web" \| "desktop" \| "terminal" \| "mobile" \| "api", "tools": ["..."] }`. |
| `focus` | Optional focus/skill narrowing request. |
| `wait` | `0` to `100` seconds to wait for completion when `stream` is `false`. `0` returns immediately with `status: "running"`. |
| `stream` | `true` streams `text/event-stream` directly on this response (requires `message` or `attachments`, mutually exclusive with `wait`). |
| `agents` | Set to `"all"` with `stream: true` to include sub-agent events on the same stream. |

`status` is one of `idle`, `running`, `waiting_approval`, `completed`, or
`failed` (accompanied by `last_error`). When `stream: true` is set, the first
SSE frame is `event: conversation` containing the created conversation object,
followed by live turn events until `turn.ended` or `approval.requested`.

Automatic session titling runs asynchronously in the background 1 to 5 seconds
after the first turn completes (`turn.ended`) whenever `title` was omitted on
creation, appending a `conversation.updated` (`{"title": "..."}`) event to the
journal. Clients that close their stream on `turn.ended` can either subscribe to
`GET /v1/events` or re-read `GET /v1/conversations/{id}` a few seconds after the
opening turn finishes to update the sidebar title without a page reload.

## List, search, read, update, and delete

| Endpoint | Purpose |
| --- | --- |
| `GET /v1/conversations` | List the user's conversations, newest first (`id`, `agent`, `title`, `status`, `updated_at`, where `status` is `"idle"`, `"running"`, or `"waiting_approval"`). Query parameters: `agent`, `q` (case-insensitive title and content search), `limit` (1 to 100), `cursor`. |
| `GET /v1/conversations/{id}` | Read conversation metadata: `status`, `title`, `model`, `mode`, `reasoning_effort`, `workdir` (local/admin host callers only), `last_seq`, `pending_approvals`, `child_approvals` (the questions of its [sub-agents](#sub-agents) at work), `context_window` (`used_tokens`, `max_tokens`, `limit`, `ratio`, `compact_at`, `window_known`, `compactions`, `breakdown`), `goal`, `todos`, `widgets`, `previews`, and `last_error`. |
| `GET /v1/conversations/{id}/context` | Read how full the conversation's context is (`tokens`, `window`, `limit`, `available`, `pressure`, `compact_at`, `window_known`, `compactions`) and [what it is made of](../language/06-context-management.md#what-the-context-is-made-of) (`breakdown`, including `tool_list` heaviest-first when work is visible). |
| `PATCH /v1/conversations/{id}` | Update `title` (1 to 200 chars), `model`, and/or `reasoning_effort` (`none`, `minimal`, `low`, `medium`, `high`, `xhigh`) on idle conversations. |
| `DELETE /v1/conversations/{id}` | Permanently delete the conversation and all of its sub-agent conversations. Answers `200` with `{"id": "...", "deleted": true}`. |

## Send a message (`POST /v1/conversations/{id}/messages`)

```bash
curl -N https://agents.example.com/v1/conversations/34428ad3-.../messages \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "message": "Order two bags",
    "client_message_id": "cmsg_01",
    "supersede_approvals": true,
    "stream": true
  }'
```

| Field | Rules |
| --- | --- |
| `message` | User text (up to 100,000 characters). `content` is accepted as an alias for backward compatibility. Required unless `attachments` is non-empty. |
| `mode` | Optional dynamic mode ID from `interface.modes` to switch the conversation into on this turn. Rejected with `422 invalid_request` if the mode is not declared by the agent. |
| `skill` | Optional skill name to invoke explicitly on this turn. |
| `mid_turn_mode` | Optional behavior when a turn is already running: `"queue"` (run after current turn), `"inject"` (deliver into the running turn), or `"answer"` (answer a waiting question or approval card immediately). |
| `attachments` | Up to 10 files uploaded via `POST /v1/files`, as on creation. A message may be files alone. |
| `context` | Optional per-turn JSON object (up to 16 KB). |
| `client` | Optional `{ "surface": "...", "tools": [...] }`. |
| `client_message_id` | Optional printable ASCII correlation ID (1 to 128 chars) echoed on the user `message` event and deduplicated across retries. |
| `supersede_approvals` | When `true`, automatically denies any open `pending_approvals` on the conversation before dispatching the new turn. A message sent again with the same `client_message_id` leaves them open. |
| `keep_approvals` | When `true`, the message answers no question and closes no approval: for text your server sends, not the person. Refused with `409 answer_pending` while a turn waits for a decision. Approvals whose turn has ended (`turn_ended: true` in `pending_approvals`) stay open. Not with `supersede_approvals`. |
| `wait` | `0` to `100` seconds when `stream` is `false`. |
| `stream` | `true` streams SSE events directly on this response (`event: conversation` first, then turn events until `turn.ended` or `approval.requested`). |
| `agents` | `"all"` multiplexes sub-agent events when `stream: true`. |

If a turn is already running on the conversation, a non-streaming send queues
the message (`queued: true`); with `stream: true`, the stream stays attached
until that queued turn executes and settles.

The answer names the message it recorded:

```json
{
  "conversation": "8c99531c-...",
  "status": "running",
  "message": {
    "id": "0",
    "role": "user",
    "queued": true,
    "client_message_id": "3dd366d5-...",
    "queue_id": "9e270476-...",
    "position": 1
  }
}
```

`client_message_id` is yours, or the one the runtime made when you sent none.
A queued message has `id: "0"`: it has no place in the conversation until its
turn starts. `queue_id` is the entry to cancel it with
(`DELETE /v1/conversations/{id}/queue/{queue_id}`), and `position` its place
in the queue, 1 being next.

## Read messages and assembled UI parts (`GET /v1/conversations/{id}/messages`)

By default, `GET /v1/conversations/{id}/messages` returns flat `{ id, seq, role, content, attachments, from, created_at }`
entries, oldest first (`after=<message_id>`, `limit=1..100`, 50 by default).
`attachments` (`hash`, `mime`, `size`, `name`) appears on a message that
carries files, and a message of files alone is listed with `content: ""`.
`client_message_id` appears on every user message, yours or one the runtime
made when you sent none, so an interface
that reloads after a lost connection knows which of its pending bubbles were
recorded; it is the same with `include=parts`.

Both forms list the whole conversation, also after its context was
summarized: a summary shortens what the model reads, never what your users
see.

Pass `?include=parts` to retrieve assembled UI turns ready to render without a
client-side mirror database:

```bash
curl "https://agents.example.com/v1/conversations/34428ad3-.../messages?include=parts&limit=50" \
  -H "Authorization: Bearer $TOKEN"
```

```json
{
  "id": "34428ad3-...",
  "agent": "my-shop-42be",
  "status": "completed",
  "last_seq": 28,
  "pending_approvals": [],
  "context_window": { "used_tokens": 3420, "max_tokens": 200000, "ratio": 0.0171, "compactions": 0 },
  "data": [
    {
      "id": "10",
      "seq": 10,
      "role": "user",
      "content": "Refund invoice #42",
      "attachments": [{ "hash": "9f86...", "name": "invoice.pdf", "mime": "application/pdf", "size": 18420 }],
      "usage": {
        "input_tokens": 2980,
        "output_tokens": 145,
        "llm_calls": 2,
        "cache_read_tokens": 2100
      },
      "parts": [
        { "type": "text", "text": "Refund invoice #42" },
        { "type": "attachment", "hash": "9f86...", "name": "invoice.pdf", "mime": "application/pdf", "size": 18420 }
      ]
    },
    {
      "id": "27",
      "role": "assistant",
      "content": "Invoice #42 (190 EUR) has been refunded.",
      "parts": [
        { "type": "thinking", "text": "Checking order #42 before requesting refund approval." },
        {
          "type": "tool",
          "id": "call_1",
          "name": "mcp_shop.get_invoice",
          "server": "shop",
          "tool": "get_invoice",
          "status": "completed",
          "input": { "id": 42 },
          "result": { "id": 42, "amount": 190, "currency": "EUR" },
          "duration_ms": 84
        },
        {
          "type": "approval",
          "id": "ap_1",
          "kind": "tool_call",
          "action": "mcp_shop.refund_invoice",
          "server": "shop",
          "tool": "refund_invoice",
          "status": "approved",
          "card": "Refund invoice #42 (190 EUR)",
          "params": { "id": 42 }
        },
        { "type": "text", "text": "Invoice #42 (190 EUR) has been refunded." }
      ]
    }
  ],
  "next_cursor": null
}
```

Every `parts[]` item has a `type` discriminator: `thinking`, `tool`,
`subagent`, `approval`, `text`, or `attachment`. A field without a value is
left out, and a field not listed here may be added later: ignore it.

| `type` | Fields |
| --- | --- |
| `text` | `text` |
| `thinking` | `text`, the model's reasoning |
| `attachment` | `hash`, `name`, `mime`, `size`: a file the user sent, downloaded with `GET /v1/files/{hash}?conversation={id}` |
| `tool` | `id` (the call id, the same as on `tool.call` and `tool.result`), `name`, `tool`, `server`, `intent`, `status`, `input`, `output`, `result`, `diff`, `files`, `error`, `duration_ms`, `started_at`, `ended_at`. `status` is `streaming` while the model writes the call, `pending` while it runs, then `completed` or `errored`; a call still open when its turn ended reads `cancelled`. `files` lists the files the tool gave the user, as on `tool.result`. |
| `approval` | the fields of [`approval.requested`](./api-your-interface.md#4-render-each-sse-event) it was made from (`id`, `kind`, `action`, `tool`, `server`, `call_id`, `params`, `card`, `guard`, `reason`, `question`, `response_type`, `content`, `steps`, `approve_label`, `deny_label`, `choices`, `recommended`, `allow_multiple`, `allow_custom`, `form`), plus `status`, `created_at` and `resolved_at` |
| `subagent` | the fields of a [sub-agent run](#sub-agents): `run`, `agent`, `conversation`, `parent_run`, `status`, `task`, `result`, `error`, `current_tool`, `tool_calls`, `duration_ms`, `usage`, `started_at`, `ended_at` |

Each `role: "user"` item also
includes aggregated per-turn `usage` (`input_tokens`, `output_tokens`,
`llm_calls`, plus optional `reasoning_tokens` and `cache_read_tokens`) covering
all model calls executed during that turn, while `context_window` reports the
current prompt window occupancy (`used_tokens`, `max_tokens`, `ratio`,
`compactions`, the number of times the conversation's context was
summarized, and `"compacting": true` whenever compaction is in flight).
`max_tokens` and `ratio` appear only when the model's window is known
(`window_known: true`): the window is the one the app sets, or the one the
gateway's catalog lists for the model. On
`approval` parts, `status` uses the same canonical values as
`approval.resolved` (`"pending"`, `"approved"`, `"denied"`, or `"answered"`),
and resolved `kind: "question"` parts preserve both `question` (the agent's
original prompt) and `reason` (the user's submitted answer) so reloaded history
renders a read-only answered summary rather than an active form. Internal
runtime discovery calls are omitted automatically, and workspace paths inside
tool arguments are relativized to the conversation folder.

## Stream events (`GET /v1/conversations/{id}/events`)

Attach or reconnect to a conversation's SSE journal:

```
GET /v1/conversations/{id}/events?since=<seq>&until=<mode>&agents=all
```

| Query / Header | Behavior |
| --- | --- |
| `since` / `Last-Event-ID` | Replay every event with `seq > since` before switching to live tail. Defaults to `0`. |
| `until=settled` | Close automatically on the first `turn.ended` or `approval.requested` after `since`. |
| `until=now` | Replay stored events after `since` and close immediately. |
| *(no `until`)* | Keep the connection open for live events indefinitely (heartbeats keep proxies alive). |
| `agents=all` | Include live and replayed events from all child sub-agents on the same stream. |
| `internal=true` | Include internal runtime tool-discovery calls (`context_builder.*`, `agent_spawn.agent`). |

### Follow all user conversations (`GET /v1/events`)

`GET /v1/events` streams live events across every conversation belonging to the
authenticated account or end user (an account key `dk_...`,
`sk_` with `Runtime-User`, `eut_...`, or a token exchanged at
`POST /oauth/token`). Each frame includes `conversation`, `agent`, and optional
`parent`. Filter by `?agent=<id>` and pass `?deltas=true` to include live
`text.delta` frames.

## Resolve approvals, questions, and client tools

```
POST /v1/conversations/{id}/approvals/{approval}
```

| Field | Rules |
| --- | --- |
| `decision` | `"approve"`, `"approve_always"` (allow matching tool actions for the remainder of the session; emits `scope: "session"` on `approval.resolved`), or `"deny"`. Optional when `answer` or `output` is provided (defaults to `"approve"`). |
| `reason` | Optional text explanation passed back to the agent (for rejections or manual notes). |
| `answer` | Convenience field for `kind: "question"` approvals: a string (an answer chosen or typed by the user, or the user-edited Markdown plan document when `response_type: "plan"`), an array of strings for a question with `allow_multiple: true` choices, or an object keyed by field `name` for a `form`. See [Answer](./api-your-interface.md#answer) for each shape and the `422` errors. |
| `mode` | Optional target mode ID from `interface.modes` (accepted on `response_type: "plan"` approvals to switch mode — for example from `"plan"` to `"build"` — and resume execution atomically; `422` on non-plan approvals). |
| `secret` | The value a question with `response_type: "secret"` asks for. It is stored for the conversation's user and never recorded in the conversation; required to approve that question and refused on any other. See [Give a secret](./api-your-interface.md#give-a-secret-response_type-secret). |
| `output` | Convenience field for `kind: "client_tool"` approvals (arbitrary JSON value or string returned to the agent as the tool result). |
| `error` | Convenience field for `kind: "client_tool"` failures (implies `decision: "deny"` with `error` passed back as `reason`). |
| `wait` | `0` to `100` seconds to wait for the resumed turn when `stream` is `false`. |
| `stream` | `true` streams the resumed turn as `text/event-stream` on this response. |
| `agents` | `"all"` includes sub-agent events when `stream: true`. |

A decision sent again, for example after a lost response, returns what followed the
first one. The opposite decision on a resolved approval returns `404`.

## Tools called by a turn

The response of a request with `wait` lists the calls of the turn in `tool_calls`, in order and without their results:

```json
{
  "tool_calls": [
    { "id": "call_7", "name": "office.get_show", "server": "office", "tool": "get_show", "status": "completed",
      "input": { "id": "7" }, "duration_ms": 120 }
  ]
}
```

It is absent if there are none, or if the app hides its work. `GET /v1/conversations/{id}/messages?include=parts` has
the results.

## Files given by tools

A tool can [give the user a file](../reference/modules/mcp.md#files-for-the-user).
It is listed in `files`, on the `tool.result` event and on the response of a request
with `wait`:

```json
{
  "files": [
    { "hash": "9f86...", "name": "invoice-42.pdf", "mime": "application/pdf", "size": 18420 }
  ]
}
```

Download it with `GET /v1/files/{hash}?conversation={id}`.

## Sub-agents

An agent can hand a task to a sub-agent. Each run of a sub-agent has its own
conversation, whose id starts with `sub_`. You follow that conversation exactly
like a main one: read its messages, follow its events, answer its questions.

### List the runs

`GET /v1/conversations/{id}/agents` lists the runs of a conversation in the
order they started (`limit` 1 to 200, 50 by default; `cursor` = `next_cursor`):

```bash
curl https://agents.example.com/v1/conversations/34428ad3-.../agents \
  -H "Authorization: Bearer $TOKEN"
```

```json
{
  "data": [
    {
      "run": "writer#3fa9c1d2e4",
      "agent": "writer",
      "conversation": "sub_MzQ0Mjhh...",
      "status": "completed",
      "task": "Draft the reply to Lena",
      "result": "Hi Lena, ...",
      "tool_calls": 2,
      "duration_ms": 4200,
      "usage": { "input_tokens": 1800, "output_tokens": 240 },
      "started_at": "2026-12-17T23:11:00Z",
      "ended_at": "2026-12-17T23:11:04Z"
    }
  ],
  "next_cursor": null
}
```

`status` is `queued`, `running`, `completed`, `failed`, or `cancelled`.
`ended_at` and `result` appear once the run ends, `error` when it failed,
`current_tool` while it runs a tool, and `parent_run` for a sub-agent started
by another sub-agent.

### Know when a run starts

The parent's stream says when a run starts, moves on and ends, with
`agent.started`, `agent.progress` and `agent.ended`. Each of them carries:

| Field | What it is |
| --- | --- |
| `run` | The run's id, such as `writer#3fa9c1d2e4`. |
| `child_conversation` | The run's own `sub_` conversation. The same on every stream. |
| `child_agent` | The sub-agent's id. The same on every stream. |
| `conversation` | On the parent's own stream, the run's `sub_` conversation. On the family stream and on `GET /v1/events`, the conversation the event belongs to: the parent's. |
| `agent` | On `GET /v1/events`, the parent's agent. On the other streams, the sub-agent. |

Read `child_conversation` and `child_agent`: they never change with the
stream.

### Follow a run like a main conversation

Use the `sub_` id in place of a conversation id. Every route that reads works
the same way:

- `GET /v1/conversations/{sub_id}`: its `status`, `pending_approvals`, `todos`
  and the rest.
- `GET /v1/conversations/{sub_id}/messages?include=parts`: its messages, tool
  calls and cards.
- `GET /v1/conversations/{sub_id}/events`: its live events.
- `GET /v1/conversations/{sub_id}/export`, `/files`, `/context`, `/memory`,
  `/tasks`, `/queue`: as for any conversation.

There are three ways to follow a run's events. Pick one:

| Stream | What you get |
| --- | --- |
| `GET /v1/conversations/{sub_id}/events` | The run's events only. |
| `GET /v1/conversations/{id}/events?agents=all` (or `agents: "all"` with `stream: true`) | The parent's events and those of every run under it, on one stream. Each event has `conversation` (the conversation it belongs to) and `path` (the run ids from the parent down to it). |
| `GET /v1/events` | Every conversation of the user. Each event has `conversation`, `agent`, and `parent` for a run. |

### Answer a run's questions

A sub-agent asks its questions in its own conversation. The question arrives
as `approval.requested` on all three streams above. On the family stream and on
`GET /v1/events`, its `conversation` is the run's `sub_` id.

Answer it on the run's conversation, as you would on a main one:

```bash
curl -X POST https://agents.example.com/v1/conversations/sub_MzQ0Mjhh.../approvals/ap-42 \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"decision": "approve"}'
```

The run's question is in the run's `pending_approvals`, not in the parent's.
The parent lists it in `child_approvals`, with the conversation to answer it on:

```json
{
  "id": "34428ad3-...",
  "status": "running",
  "pending_approvals": [],
  "child_approvals": [
    {
      "conversation": "sub_MzQ0Mjhh...",
      "run": "writer#3fa9c1d2e4",
      "agent": "writer",
      "approval": { "id": "ap-42", "kind": "question", "question": "Send the draft to Lena now?" }
    }
  ]
}
```

`child_approvals` holds the questions of every run still working under the
conversation, at any depth. It is empty when none waits, and absent on a run.
Answer each question on its own `conversation`, never on the parent's.

### Send a message to a run while it works

A run takes messages while it works, as a main conversation does with
`mid_turn_mode: "inject"`. The run reads the message at its next step:

```bash
curl -X POST https://agents.example.com/v1/conversations/sub_MzQ0Mjhh.../messages \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"message": "Use a warmer tone", "client_message_id": "m-warm"}'
```

```json
{
  "conversation": "sub_MzQ0Mjhh...",
  "status": "running",
  "message": {
    "id": "0",
    "role": "user",
    "queued": true,
    "client_message_id": "m-warm",
    "queue_id": "3b5cd8fa-4455-40db-ac8e-2ed9e9c1dced",
    "position": 1
  }
}
```

The answer comes at once. Follow the run's events to see what it does with
the message: `queue.updated` with `action: "started"` when the run reads it,
then its tool calls and its text.

- The same `client_message_id` sent again returns the same message: it is
  never queued twice. Once the run has read it, `queued` is `false` and `id` is
  its id in the run's conversation.
- If the run ends just before its next step, it reads the message in one more
  step. If it ends before, the message is cancelled, and `queue.updated` with
  `action: "cancelled"` on the run's stream says so. A message is never lost
  without an event.
- `DELETE /v1/conversations/{sub_id}/queue/{queue_id}` takes a message back
  before the run reads it.

| Answer | When |
| --- | --- |
| `200` | The run took the message. |
| `404 conversation_not_found` | The run's conversation does not exist yet (the run waits for a free slot or is starting), or belongs to another user. |
| `409 run_not_running` | The run has not received its task yet, or has ended. Write to the parent instead. |
| `422` | `stream`, `wait`, `mode`, `skill`, `supersede_approvals`, or a `mid_turn_mode` other than `inject`. They belong to the parent's turns. |

To answer a run's question, use its approval route, not a message.

### Stop a run

`POST /v1/conversations/{sub_id}/cancel` stops that run alone.

### What a run refuses

The parent drives the run, so these routes answer `409 subagent_conversation`
on a `sub_` conversation. Use the parent instead:

| Route | Why |
| --- | --- |
| `PATCH /v1/conversations/{sub_id}` | Change the parent. |
| `DELETE /v1/conversations/{sub_id}` | Deleting the parent deletes its runs. |
| `PUT .../files/content`, `POST .../files/ops`, `POST .../files/review` | Change files through the parent. |
| `POST .../fork`, `POST .../compact`, `POST .../voice` | Fork, compact or talk to the parent. |

## Queue, compaction, branching, export, and memory

| Endpoint | Purpose |
| --- | --- |
| `POST /v1/conversations/{id}/cancel` | Interrupt the active turn (`turn.ended` with `status: "interrupted"`). |
| `GET /v1/conversations/{id}/queue` | List messages currently waiting in the session queue (`id`, `message`, `position`, `client_message_id`, `created_at`). |
| `DELETE /v1/conversations/{id}/queue/{entry}` | Cancel and remove one queued message before it runs. |
| `POST /v1/conversations/{id}/compact` | Trigger context window compaction (`keep_recent` optional) and return updated token metrics. |
| `POST /v1/conversations/{id}/fork` | Branch a new conversation from the current state or before a journal sequence number (`message.seq`) with `{"before_seq": 24, "title": "Alternative branch"}`. Preserves explicit user repository `workdir` paths untouched while cloning auto-managed session folders. Returns the new conversation view (`201`) with `forked_from`. |
| `GET /v1/conversations/{id}/export` | Download the conversation transcript (`?format=markdown` default, or `?format=json`), or with `?format=events` its recording: the session events of the conversation and of its sub-agents, one JSON object per line (`application/x-ndjson`), as `tided replay -events` reads them. |
| `GET /v1/workspace` | Inspect a local working directory, child `directories`, `parent`, `home`, `is_project`, and `git` (`is_repo`, `branch`, `head`, `detached`, `root`) before opening a conversation (`allow_workdir: true` tokens only). |
| `POST /v1/workspace/git-init` | Initialize a Git repository and diff baseline in a local working directory (`{"workdir": "/abs/path"}`, `allow_workdir: true` tokens only). |
| `GET /v1/workspace/files` | List and search files (`?workdir=...&q=...`) in a local working directory before opening a conversation (`allow_workdir: true` tokens only). |
| `GET /v1/workspace/files/content` | Read a text file (`?workdir=...&path=...`) in a local working directory before opening a conversation (`allow_workdir: true` tokens only). |
| `GET /v1/conversations/{id}/tasks` | List background tasks spawned inside the conversation (`task_id`, `tool`, `label`, `status`, `elapsed_ms`, `error`). |
| `POST /v1/conversations/{id}/tasks/{task}/cancel` | Cancel a running background task. |
| `GET /v1/conversations/{id}/memory` | Read conversation key-value `memory`, extracted `facts`, `goal`, and `todos`. |
| `POST /v1/conversations/{id}/feedback` | Record thumbs up/down feedback on a message: `{"message_id": "27", "rating": "up" \| "down" \| "none"}`. |
| `GET /v1/conversations/{id}/pins` | List pinned messages in the conversation (`message_id`, `text`, `author`, `pinned_at`). |
| `POST /v1/conversations/{id}/pins` | Pin or unpin a message: `{"message_id": "27", "pinned": true, "text": "..."}`. |
| `POST /v1/conversations/{id}/voice` | Open a real-time bidirectional voice room for voice-enabled agents. |
| `POST /v1/conversations/{id}/replay` | Make a new conversation replay a recorded one: its tools answer from the recording. Project secret key only. See [Replay a conversation](../howtos/replay-a-conversation.md). |
| `POST /v1/conversations/{id}/replay/history?before=N` | Give a new conversation the recorded one's history up to its `N`-th message, so the replay starts there. |
| `GET /v1/conversations/{id}/replay` | How the replayed calls found their answers so far. |
| `DELETE /v1/conversations/{id}/replay` | Forget the recording (`204`). |
