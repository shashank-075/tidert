---
id: api-your-interface
title: Plug in your interface
description: Wire a Web, Desktop, or Terminal interface to TideRT in under 5 minutes using standard fetch and Server-Sent Events with no SDK and no mirror database.
---

# Plug in your interface

Your product owns its interface. TideRT runs everything behind it: the agent,
durable sessions, streaming responses, MCP tools, approvals, workspaces, and
cost limits.

This page shows how to wire a Web, Desktop, or Terminal interface in under
5 minutes using standard HTTP and `fetch`, with no SDK and no mirror chat
database.

:::tip Using a coding agent?
Give Claude Code, Cursor, Codex, or Antigravity two live URLs from your running
runtime:
- `GET /v1/llms.txt`
- `GET /v1/agents/<your-agent-id>/llms.txt` (with a valid `Bearer` token)

Those two text files contain the complete request shapes, SSE events, and your
agent's own client tools, slash commands, and features.
:::

## A chat in five events

A working chat handles five events. Everything else on this page is for when
you want more: tool cards, reasoning, sub-agents, workspaces. You can add it
later, and you can ignore any event you do not handle.

| Event | What it carries | What your interface does |
| --- | --- | --- |
| `conversation` | `id` | Keep the id: every later call names it. First frame of the stream. |
| `text.delta` | `text` | Append the text to the agent's answer. |
| `approval.requested` | `id`, `kind`, `question`, `choices`, `form`... | Show the card and wait for the user. The stream ends here; the answer starts the next one. |
| `error` | `code`, `message`, `retryable` | Show `message`, safe to display as is. Offer Retry when `retryable` is `true`. |
| `turn.ended` | `status`: `done`, `errored` or `interrupted` | The agent is done: let the user type again. |

The whole client, with no SDK, in TypeScript that runs unchanged in
browsers, Node 20+, Bun, Deno, Electron and Tauri:

```ts
const BASE = "https://agents.example.com";
const TOKEN = "<client token from your backend>";

type Event = { type: string; [field: string]: any };

async function* send(path: string, body: object): AsyncGenerator<Event> {
  const res = await fetch(BASE + path, {
    method: "POST",
    headers: { Authorization: `Bearer ${TOKEN}`, "Content-Type": "application/json" },
    body: JSON.stringify({ ...body, stream: true }),
  });
  if (!res.ok || !res.body) throw new Error((await res.json()).error.message);
  const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
  let buffer = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return;
    buffer += value.replace(/\r\n/g, "\n");
    let end: number;
    while ((end = buffer.indexOf("\n\n")) >= 0) {
      const frame = buffer.slice(0, end);
      buffer = buffer.slice(end + 2);
      const type = /^event: ?(.*)$/m.exec(frame)?.[1];
      const data = /^data: ?(.*)$/m.exec(frame)?.[1];
      if (type && data) yield { type, ...JSON.parse(data) };
    }
  }
}

let conversation = "";

async function turn(path: string, body: object, ui: Ui) {
  for await (const event of send(path, body)) {
    switch (event.type) {
      case "conversation": conversation = event.id; break;
      case "text.delta": ui.append(event.text); break;
      case "approval.requested": ui.ask(event); break;
      case "error": ui.fail(event.message, event.retryable); break;
      case "turn.ended": ui.done(event.status); break;
    }
  }
}

interface Ui {
  append(text: string): void;
  ask(card: Event): void;
  fail(message: string, retryable: boolean): void;
  done(status: string): void;
}

export const chat = {
  start: (agent: string, message: string, ui: Ui) =>
    turn("/v1/conversations", { agent, message }, ui),
  say: (message: string, ui: Ui) =>
    turn(`/v1/conversations/${conversation}/messages`, { message, supersede_approvals: true }, ui),
  answer: (card: Event, reply: object, ui: Ui) =>
    turn(`/v1/conversations/${conversation}/approvals/${card.id}`, reply, ui),
};
```

What `reply` holds depends on the card's `kind`:

| `kind` | Show | Send as `reply` |
| --- | --- | --- |
| `question` | `question`, then `choices` as buttons, a `form`, or a text box | `{"answer": "..."}`, `{"answer": ["...", "..."]}` when `allow_multiple` is `true`, `{"answer": {...}}` for a `form`; `{"decision": "deny"}` to skip. See [Question](#question-kind-question). |
| `tool_call` | `action` and `reason`: what the agent wants to do | `{"decision": "approve"}` or `{"decision": "deny"}` |
| `mode_switch` | a bar: `from_label` to `to_label`, applied after `timeout_ms` | nothing to accept, and the stream goes on; `{"decision": "deny"}` cancels the switch |
| `client_tool` | nothing: your code runs the tool | `{"output": ...}`. Only agents given [your own tools](#a-tool-your-interface-runs) send it. |

`say` with `supersede_approvals: true` lets the user type instead of answering
a card: the runtime declines what was waiting and starts the new turn.

## Architecture: direct client token or backend proxy

Choose one of two transport topologies:

1. **Direct client token (`eut_...`)**: your backend mints a 1-hour client
   token with `POST /v1/users/{id}/token` and hands it to your Web, Desktop, or
   Terminal client. The client streams SSE directly from TideRT.
2. **Backend proxy (`sk_...` + `Runtime-User`)**: your client calls your
   backend, and your backend forwards requests to TideRT with `sk_...` and
   `Runtime-User: <user_id>`, injecting trusted server context along the way.

Every endpoint and event shape below is identical in both topologies.

## 1. Issue a client token on your backend

```bash
curl -X POST https://agents.example.com/v1/users/user_482/token \
  -H "Authorization: Bearer $TIDE_SECRET_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "ttl": 3600,
    "claims": {"tier": "pro"},
    "agents": ["my-assistant"],
    "mcp_tokens": {
      "product-mcp": {"access_token": "ya29...", "expires_in": 3600}
    }
  }'
```

Pass the returned `token` (`eut_...`) to your client. When the user signs out
of your product, call `POST /v1/users/user_482/sign-out` to revoke it
immediately.

## 2. Configure the UI from the agent manifest

Fetch `GET /v1/agents/{agent}` once on startup so your interface renders the
exact controls declared in `app.yaml` without hardcoding prompts or feature
flags:

```bash
curl https://agents.example.com/v1/agents/my-assistant \
  -H "Authorization: Bearer $TOKEN"
```

```json
{
  "id": "my-assistant",
  "name": "Event Ops",
  "description": "Manage doors, schedules, and artist riders.",
  "kind": "chat",
  "icon_url": "/v1/agents/my-assistant/icon",
  "interface": {
    "greeting": "How can I help with tonight's schedule?",
    "quick_prompts": [
      {"label": "Tonight's doors", "message": "Show door times for tonight"}
    ],
    "slash_commands": [
      {"command": "/rider", "description": "Check an artist rider"}
    ],
    "client_tools": [
      {"name": "open_schedule", "description": "Navigate to an event schedule", "display": false, "timeout": 60}
    ],
    "attachments": {
      "enabled": true,
      "categories": ["image", "document"],
      "max_file_bytes": 33554432,
      "max_files": 10
    },
    "workdir_mode": "none",
    "default_mode": "plan",
    "modes": [
      {"id": "plan", "label": "Plan", "description": "Inspect and propose a plan first", "default": true},
      {"id": "act", "label": "Act", "description": "Execute approved changes"}
    ],
    "models": [
      {"id": "anthropic/claude-sonnet-4-5", "default": true}
    ],
    "features": {
      "show_work": true,
      "thinking": true,
      "subagents": false,
      "workspace": false,
      "user_skills": true,
      "voice": true,
      "one_shot": false,
      "agent_can_switch_mode": true,
      "connectors_required": []
    }
  }
}
```

## 3. Stream a turn in one request

Set `"stream": true` on `POST /v1/conversations` (first message),
`POST /v1/conversations/{id}/messages` (follow-up turns), and
`POST /v1/conversations/{id}/approvals/{approval}` (resuming after an approval,
question, or client tool). Every turn streams over one HTTP round trip.

Open a conversation and stream the first answer:

```bash
curl -N https://agents.example.com/v1/conversations \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "agent": "my-assistant",
    "message": "Move the doors to 21:00",
    "stream": true,
    "agents": "all",
    "client": {"surface": "web", "tools": ["open_schedule"]},
    "context": {"page": "/events/42", "selected": "Friday night"}
  }'
```

Send the next message on the same conversation:

```bash
curl -N https://agents.example.com/v1/conversations/$CONVERSATION_ID/messages \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "message": "And open the bar at 20:30",
    "client_message_id": "msg_01JFQ8",
    "supersede_approvals": true,
    "stream": true,
    "agents": "all"
  }'
```

Key request fields:

- **`stream: true`**: responds directly as `text/event-stream`. On
  `POST /v1/conversations` and `POST .../messages`, the first SSE frame is
  `event: conversation`: the conversation as `GET /v1/conversations/{id}`
  returns it, with `status: "running"` and `message` (`id`, `client_message_id`,
  `role`, `queued`) for the message just sent. When it opens the conversation,
  it also carries `user`. Live turn events follow until `turn.ended` or
  `approval.requested`. If the message cannot be sent, the frame keeps the
  conversation's own `status`, has no `message`, and an `event: error` ends the
  stream; the conversation exists all the same.
- **`supersede_approvals: true`**: if the conversation was paused on pending
  approvals or questions and the user types a new instruction instead of
  clicking Approve, the runtime declines the stale approvals automatically
  before starting the new turn.
- **`client_message_id`**: caller-generated ID echoed back on the `message`
  event so optimistic UI bubbles reconcile cleanly and retries never duplicate
  a turn.
- **`client`**: `{ "surface": "web" | "desktop" | "terminal" | "mobile" | "api", "tools": [...] }`
  tells the agent which surface is connected and which client tools are ready.
- **`context`**: arbitrary JSON (up to 16 KB) describing the active screen or
  selection, shown to the agent for this turn and forwarded to MCP servers with
  `forward_context: true` in `_meta.client_context`.
- **`agents: "all"`**: multiplexes sub-agent events onto the same stream.

## 4. Render each SSE event

Every SSE frame has an `event:` line and a `data:` JSON line carrying `seq`
(journal sequence number) and `at` (RFC 3339 UTC timestamp). Top-level
conversation events also carry `id: <seq>` for `Last-Event-ID` resumption.

This table is the full list of what `/v1` sends today. New events, fields and
values may be added in any release, never removed or renamed (see
[the `/v1` promise](../versioning.md#the-v1-api)): ignore what you do not
know.

| Event | Fields in `data` | UI action |
| --- | --- | --- |
| `conversation` | `id`, `agent`, `status`, `title`, `created_at`, `last_seq`, `pending_approvals`, `context_window`, `usage`, `message`, `user` (on open only) | Capture the conversation `id` and reconcile the optimistic bubble with `message.client_message_id` (emitted first when `stream: true` opens or continues a conversation; never on `/events`). |
| `turn.started` | `seq`, `at` | Show working indicator and enable the Stop button. |
| `thinking.delta` | `text` | Append to a collapsible reasoning block (omitted when `show_work: false`). |
| `text.delta` | `text` | Append streaming text to the active assistant message. |
| `message` | `role` (`user` or `assistant`), `content`, `reasoning`, `client_message_id`, `attachments`, `from` | Finalize the user or assistant message (`content` holds the full text streamed by `text.delta`, and `reasoning` holds non-streamed thinking blocks when provided). A user message always has `client_message_id`: yours, or one the runtime makes when you sent none. `attachments` lists `{hash, mime, size, name}`. `from` (`{agent, conversation, kind}`, `kind` being `agent_message` or `agent_reply`) marks a message another agent wrote into this conversation: it has `role: "user"`, but no person wrote it. |
| `conversation.updated` | `title` | Update the conversation title in the sidebar as soon as auto-titling completes. |
| `usage.updated` | `input_tokens`, `output_tokens`, `reasoning_tokens`, `cache_read_tokens`, `cache_write_tokens`, `used_tokens` | Sent once per turn, after its last model call. The first five are the turn's totals over all its model calls; `used_tokens` is the prompt plus the answer of the last call. A field that is zero is left out. |
| `context` | `tokens`, `window`, `limit`, `pressure`, `window_known`, `compact_at`, `breakdown` | Update the circular context window gauge and its [part-by-part breakdown](../language/06-context-management.md#what-the-context-is-made-of) (`total`, `instructions`, `tools`, `summary`, `recalls`, `user`, `last_user`, `assistant`, `tool_calls`, `tool_results`, `media`, `framing`; `exact` is `false` while a part is still being counted). Sent each time the context changes, so several times in a turn. `window` and `compact_at` are left out while the model's window is unknown (`window_known: false`); `limit` and `pressure` are then `0`. |
| `tool.call` | `id`, `name`, `tool`, `server`, `intent`, `arguments` | Finalize parsed tool arguments and mark execution active on step `id` (use `intent` when present, or `tool` and `server`). |
| `tool.progress` | `id`, `name`, `tool`, `server`, `status`, `detail`, `live_tokens`, `progress`, `total` | `status: "running"`: the tool says how far it has gone, `progress` out of `total` when it knows it, with a short text in `detail`. `status: "streaming"`: the model is writing a call's arguments, before `tool.call`, with the same `id` and `name`; `detail` is a short preview (a path, a command) and `live_tokens` grows. Upsert the step by `id`. Inside `run_parallel`, each finished sub-call also sends one, `id` being `<call id>:<index>` and `status` `completed` or `errored`. A command's output is not streamed: it arrives in `tool.result`. |
| `tool.result` | `id`, `name`, `tool`, `server`, `status` (`completed` or `errored`), `duration_ms`, `output`, `result`, `diff`, `files`, `screen`, `error` | Mark the tool step done. `duration_ms` is the tool's own run time, without an approval wait. `result` is already parsed when `output` is JSON, and `diff` holds the unified diff on file edits. A call the user denied ends here with `status: "errored"` and an `error` that says so. |
| `turn.retry` | `attempt`, `max`, `message`, `retry_in_ms`, `code` | Update one transient retry banner in place and clear it as soon as the turn resumes or ends. `attempt` is the try about to start, after `retry_in_ms` (2 for the first retry), out of `max` tries in all; `code` and `message` are those of the [`error` event](#error-codes-on-the-error-event). |
| `mode.changed` | `mode`, `label` | Update the active mode selector in the composer. |
| `widget.updated` | `id`, `kind`, `state` | Reserved: no part of the runtime sends it today. |
| `preview.updated` | `id`, `url`, `status`, `payload` | Reserved: no part of the runtime sends it today. |
| `plan.updated` | `goal` or `todo` (`{id, status, title?}`, `status` being `pending`, `in_progress`, `completed`, `done` or `blocked`) | Update the task checklist or goal banner (preserve existing `title` when status-only updates omit `title`). |
| `approval.requested` | `id`, `kind` (`tool_call`, `question`, `client_tool`, `mode_switch`), `response_type` (`answer`, `approval`, `plan`, `connect`, `secret`), `action`, `tool`, `server`, `call_id`, `params`, `risk`, `reason`, `card`, `guard`, `question`, `content`, `steps`, `approve_label`, `deny_label`, `choices`, `recommended`, `allow_multiple`, `allow_custom`, `min_select`, `max_select`, `default`, `placeholder`, `multiline`, `accept_files`, `connector`, `secret_key`, `help_url`, `form`, `from`, `to`, `from_label`, `to_label`, `timeout_ms` | Render an approval card, plan review document (`response_type: "plan"`), multiple-choice question, opt-out mode-switch bar, or run a client tool. A question's fields and how to answer it are in [Question](#question-kind-question). Stream closes on blocking approvals (`tool_call`, `question`, `client_tool`) when `until=settled` or `stream: true`, and stays open across opt-out `mode_switch` windows. |
| `approval.resolved` | `id`, `decision` (`approved`, `denied`, `answered`), `scope`, `reason` | Collapse the interactive controls and show the recorded outcome (`scope: "session"` when resolved with `approve_always`). |
| `queue.updated` | `action` (`queued`, `started`, `cancelled`, `cleared`), `id`, `client_message_id`, `message`, `position`, `inject`, `attachment_count` | Update the live queued-messages bar above the composer; cancel any queued item mid-turn via `DELETE /v1/conversations/{id}/queue/{id}`. |
| `agent.started` | `run`, `child_conversation`, `child_agent`, `agent`, `conversation`, `parent_run`, `task` | Show a sub-agent activity card. `child_conversation` is the run's own conversation: open it to follow the run and answer its questions ([Sub-agents](./api-conversations.md#sub-agents)). |
| `agent.progress` | `run`, `child_conversation`, `child_agent`, `agent`, `conversation`, `parent_run`, `status`, `current_tool`, `tool_calls`, `duration_ms`, `usage` | Update sub-agent tool count and elapsed duration. |
| `agent.ended` | `run`, `child_conversation`, `child_agent`, `agent`, `conversation`, `parent_run`, `status`, `result`, `error`, `tool_calls`, `duration_ms`, `usage` | Complete the sub-agent card. |
| `task.updated` | `task_id`, `status` (`running`, `completed`, `errored`, `cancelled`), `tool`, `label`, `error` | Every `bash.run` and `http.download` runs as a task, so each sends `running` then its end, next to its `tool.call` and `tool.result`. One still running after two minutes moves to the background: the turn goes on, and its later `task.updated` tells when it ends. |
| `file.changed` | `path`, `action` (`created`, `modified`, `deleted`), `size` | A file of the conversation folder changed through the `/v1` file routes (an upload, a write, a move, a delete). A file the agent writes with its tools shows in that tool's `tool.result` (`diff`, `files`) instead. |
| `context.compacting` | `cutoff_seq`, `reason`, `strategy`, `used_tokens` | Show an animated `Compacting context...` status step inside the active turn rollup header and composer status bar while compaction runs. |
| `context.compacted` | `cutoff_seq`, `used_tokens`, `tokens_freed` | Clear the compacting spinner, record the completed compaction step, and update the context usage gauge. |
| `error` | `code`, `message`, `retryable` | Show a user-safe failure notice (`message` is already sanitized for user display, e.g. `daemon_restarted`); offer a one-click Retry when `retryable` is `true`. The codes are [listed below](#error-codes-on-the-error-event). |
| `turn.ended` | `status` (`done`, `errored`, `interrupted`) | Hide the working indicator and re-enable input. |

### Error codes on the `error` event

`retryable` is `true` only for `rate_limited`, `service_unavailable`,
`network_error`, `timeout`, `provider_error`, `session_busy`, `turn_stalled`
and `daemon_restarted`: sending the same message again may work. Every other
code needs a change first.

| `code` | Meaning |
| --- | --- |
| `model_key_missing` | The agent's model key is not set: `tide secret set <agent> <NAME>`, or a BYOK credential is missing. |
| `auth_error` | The provider refused the key or token. |
| `insufficient_balance`, `subscription_required` | The account's balance or subscription stops the call. |
| `model_not_found_at_provider`, `model_not_in_gateway_catalog`, `model_not_provided_by_tide`, `model_unavailable` | The model name is wrong, or the gateway or provider does not serve it. |
| `context_overflow` | The conversation no longer fits the model's window. |
| `invalid_argument` | The provider rejected the request's parameters. |
| `permission_denied` | A permission check refused the step. |
| `provider_refused`, `provider_error` | The provider refused the request or failed. |
| `rate_limited` | The provider limits the rate; wait a moment. |
| `network_error` | The provider could not be reached. |
| `service_unavailable` | The service is unavailable for now. |
| `session_busy` | Another turn holds the conversation. |
| `turn_stalled` | A tool or model call made no progress within the safety window. |
| `agent_loop_killed` | The agent kept calling the same failing tool; the turn was stopped. |
| `daemon_restarted` | The runtime restarted before the turn finished. |
| `join_refused`, `member_unavailable` | On a channel conversation, a member could not join or answer. |
| `internal_error` | Anything else; `message` says what happened. |
| `agent_error` | An error recorded without a code; `message` says what happened. |

For an end user of a published agent, the `message` of a billing,
configuration or authentication error is "This assistant is not available
right now.", never its cause.

### Show the screen of a tool

When an MCP server has [`screens: true`](../language/04d-mcp.md#tools-that-show-a-screen),
the `tool.result` of a tool that has a page carries
`screen: {uri, result}`. To show it:

1. Read the page. The answer holds its HTML in `result.contents[0].text`,
   and the sites it may reach in `result.contents[0]._meta.ui.csp`:

   ```bash
   curl -X POST "$RUNTIME_URL/v1/conversations/$CONVERSATION/screens/$CALL_ID" \
     -H "Authorization: Bearer $USER_TOKEN" -H "Content-Type: application/json" \
     -d '{"method":"resources/read","params":{"uri":"ui://shop/board.html"}}'
   ```

2. Display it in a sandboxed frame, on another origin than your
   application, with a content security policy made from that list. The
   page is code you did not write: never insert it in your own page. The
   `AppBridge` of the `@modelcontextprotocol/ext-apps` package speaks
   with the page.
3. Give the page the arguments of the `tool.call`, then `screen.result`.
4. Send each `tools/call` and `resources/read` of the page to the same
   route, and give the page the `result` of the answer.

The page only reaches the MCP server of its own call. Its calls follow
the agent's rules: one that needs an approval sends `approval.requested`,
and the route answers after the user decides. A refused call answers `422`
with `tool_failed`.

What the page writes to the conversation (`ui/message`) is a message of
the user: send it with `POST /v1/conversations/{conversation}/messages`,
after asking them.

### Clean tool names and parsed results

MCP and module tool events carry both the raw identifier (`name`, such as
`mcp_shop__update_events`) and normalized `server` (`"shop"`) plus `tool`
(`"update_events"`), so clients never write regex parsers for tool prefixes.
Internal runtime orchestration and plan-state calls (`context_builder.*`,
`agent_spawn.agent`, `memory.set_goal`, `memory.task_create`, and
`memory.task_update`) are filtered out of `tool.*` events and `parts[]`
automatically unless you pass `?internal=true` on `/events`, because `/v1`
surfaces sub-agents and task checklists directly through `agent.*` and
`plan.updated` (`goal` and `todo`). Dock a single collapsible live task bar
directly above your composer input during active turns (hidden when `todos` is
empty, collapsed by default to highlight the active task and `done/total`
counter, expandable on click, and auto-dismissed once the turn finishes or is
cancelled) so progress remains visible while the conversation scrolls without
cluttering the input after completion.

### State reducer rules that prevent UI glitches

Follow these eight rules in your client state reducer:

1. **Optimistic sidebar entry, background turn indicators, and post-turn auto-title**:
   when opening a new conversation with `stream: true`, insert the session into
   your sidebar as soon as `event: conversation` arrives, using a short preview
   of the user's first prompt when `title` is `""` (so the sidebar never flashes
   a raw UUID). Each entry returned by `GET /v1/conversations` includes `status`
   (`"idle"`, `"running"`, or `"waiting_approval"`), and subscribing to
   `GET /v1/events` streams `turn.started`, `approval.requested`,
   `approval.resolved`, `conversation.updated`, and `turn.ended` tagged with
   `"conversation": "<id>"` across all user sessions so your history sidebar
   keeps live running spinners and auto-generated titles updated even when the
   user switches to another conversation. Automatic session titling runs
   asynchronously 1 to 5 seconds *after* `turn.ended` closes a `stream: true`
   response; if you do not keep `GET /v1/events` open, re-fetch
   `GET /v1/conversations/{id}` 2 to 5 seconds after the first turn completes
   while `title` is still empty.
2. **Coalesce `turn.retry` in place**: transient provider errors (`429`, `502`,
   `503`, network timeouts) emit `turn.retry` before each backoff sleep. Update
   one active retry banner in place (`attempt` / `max`, `retry_in_ms`) rather
   than pushing a new timeline item per retry, and clear that banner on the next
   `thinking.delta`, `text.delta`, `tool.call`, `error`, or `turn.ended`.
   Permanent upstream `4xx` errors (`model_unavailable` for `410`,
   `model_not_found_at_provider` for `404`, `invalid_argument` for `400`/`422`)
   skip retries and emit `error` with `retryable: false` immediately.
3. **Separate the context window gauge from cumulative turn token totals**:
   `event: context` (`tokens`, `window`, `pressure`, `breakdown`) measures how
   full the *current* model prompt window is right now — drive your circular
   context gauge directly from `event: context` so it updates automatically
   after every step without requiring a click. By contrast, `usage.updated`
   arrives once at the end of a turn with its token totals (`input_tokens`,
   `output_tokens`, `reasoning_tokens`, `cache_read_tokens`,
   `cache_write_tokens`), and `GET /v1/conversations/{id}/messages?include=parts` attaches
   aggregated per-turn `usage` (`input_tokens`, `output_tokens`, `llm_calls`,
   `reasoning_tokens`, `cache_read_tokens`) to each `role: "user"` message so
   historical reloads and per-turn trace summaries always display exact input
   AND output token totals (never `0` output tokens after reopening a past
   session).
4. **Render `message.reasoning` when `thinking.delta` was not streamed**:
   models or gateways that return reasoning in one block instead of streaming
   deltas attach it to `message.reasoning` (when `features.show_work` is `true`).
   If no `thinking.delta` arrived during the turn, render `message.reasoning`
   above the assistant text.
5. **Handle `kind: "mode_switch"` on `approval.requested`**: when an agent
   requests a mode transition (`from` -> `to`), show an opt-out draining bar
   above the composer (`from_label`, `to_label`, `timeout_ms`, optional
   `reason`). Because `mode_switch` auto-applies after `timeout_ms` unless
   cancelled, the turn SSE stream stays open; let the user cancel the
   transition by posting `{"decision": "deny"}` to
   `/v1/conversations/{id}/approvals/{id}`.
6. **Roll up multi-step agentic loops between any opening text and the final response**:
   when a turn invokes tools or sub-agents, keep any opening assistant text and
   answered `kind: "question"` cards emitted *before* the first tool call
   visible above the turn rollup (so text or clarifications already shown on
   screen never vanish when the first tool starts), fold all loop steps
   (reasoning blocks, mid-loop narration messages between tool calls,
   explorations, shell commands, and per-file unified diffs) into one
   collapsed-by-default turn summary header displaying total step count,
   duration, and consolidated created/modified/deleted file counts (`+add -del`),
   and render pending approvals, `kind: "question"` cards, and the trailing
   final assistant conclusion directly visible below. While the turn is still
   running (or paused on a pending approval), keep every `text.delta` and
   `message` emitted after the first tool call inside the turn rollup (showing a
   steady composing indicator on the rollup header) and promote the trailing
   assistant conclusion below the rollup only once `turn.ended` settles the
   turn, so intermediate narrations between tool calls never pop out below the
   rollup and jump back in. Upsert tool steps by `id` on the earliest
   `tool.progress` (`status: "streaming"`) as well as `tool.call` so the
   animated rollup header appears right below any opening announcement with zero
   silent gap while the model generates large tool arguments (and fall back to a
   `Working...` rollup header if a turn remains `running` ~350 ms after opening
   `text.delta` pauses while internal plan updates or model reasoning run).
   Measure each individual tool step's duration from `tool.result.duration_ms`
   (or `tool.call` `at` to `tool.result` `at`, never from the earlier
   `tool.progress` `streaming` timestamp), and measure the turn rollup's overall
   duration from active wall-clock turn time (`turn.started` to `turn.ended`
   minus any paused approval or question interval) rather than summing tool
   durations. Keep scroll bottom padding dynamically matched to your floating
   composer + docked banner height and auto-scroll while the user is near the
   bottom so active tool steps and streaming deltas never slip behind the input
   box.
7. **Settle all in-flight state cleanly on Stop (`POST .../cancel`) and serialize relaunch**:
   when the user clicks Stop (`POST /v1/conversations/{id}/cancel`), abort your
   active SSE `AbortController` immediately, finalize any streaming reasoning or
   assistant text, transition running tools and sub-agents to `"cancelled"`,
   clear transient retry banners, mark pending approvals resolved, and render a
   compact `Turn stopped` banner with a one-click `Retry` action on the latest
   turn. On the server, `/cancel` supersedes pending approvals, emits
   `event: turn.ended` with `{"status": "interrupted"}`, and sets
   `turn_status: "interrupted"` on `GET /v1/conversations/{id}` until the next
   turn starts. Always await any in-flight `/cancel` request before sending the
   next `POST .../messages` so a fast Stop-then-Send never collides with the
   aborting turn.
8. **Distinguish upstream LLM retries from client-to-daemon disconnects**:
   handle both network layers cleanly above the composer:
   - *Upstream provider retry (`event: turn.retry`)*: the SSE connection to
     TideRT is healthy while the daemon backs off against an upstream LLM error
     (`429`, `503`, network timeout). Render a calm status pill above the
     composer (`Retrying (2/4) in 3s...`) and clear it on the next progress
     event.
   - *Client-to-daemon disconnect or daemon restart*: if the `fetch` SSE stream
     or `GET /v1/events` drops unexpectedly, display a `Reconnecting to
     runtime...` banner above the composer, probe `GET /v1/me` with jittered
     exponential backoff (`500 ms -> 1 s -> 2 s -> 5 s`), then re-hydrate
     `GET /v1/conversations/{id}/messages?include=parts` and resume
     `GET /v1/conversations/{id}/events?since=<last_seq>&until=settled&agents=all`.
     If the daemon itself restarted while a turn was running, `last_error`
     reports `code: "daemon_restarted"` (`retryable: true`) with a user-safe
     message so your UI can offer a clean one-click `Retry`.

## 5. Approvals, questions, and client tools

All three human-in-the-loop and client-side interactions pause the turn with
`approval.requested` and resume via
`POST /v1/conversations/{id}/approvals/{approval}`. Passing `"stream": true` on
that `POST` streams the rest of the turn immediately.

### Tool approval (`kind: "tool_call"`)

```json
{
  "id": "6b7f...",
  "kind": "tool_call",
  "action": "mcp_shop.update_events",
  "server": "shop",
  "tool": "update_events",
  "call_id": "call_92",
  "params": {"doors": "21:00"},
  "card": "Change Friday night doors from 20:00 to 21:00"
}
```

Render `card` (or `reason` / `guard` when present) with Approve and Reject:

```bash
curl -N -X POST https://agents.example.com/v1/conversations/$ID/approvals/$APPROVAL \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"decision":"approve","stream":true}'
```

To reject with feedback the agent can act on:

```json
{"decision": "deny", "reason": "Not confirmed with the artist yet", "stream": true}
```

### Question (`kind: "question"`)

The agent asks the user something with its `ask_user` tool (the app grants it
with `- { module: context_builder, tools: [ask_user] }` under
`tools.capabilities.grant`). The turn waits, and the question arrives as
`approval.requested` with `kind: "question"`. The same object is in the
conversation's `pending_approvals` while it waits, and in the `approval` parts
of `GET /v1/conversations/{id}/messages?include=parts` afterwards, so a page
reloaded in the middle shows the same form.

```json
{
  "id": "0bbbb298-...",
  "kind": "question",
  "response_type": "answer",
  "action": "",
  "params": {},
  "question": "Pick two colours",
  "choices": ["red", "green", "blue"],
  "allow_multiple": true,
  "allow_custom": true,
  "min_select": 2,
  "max_select": 2,
  "default": "red",
  "placeholder": "or type one",
  "multiline": true,
  "accept_files": true,
  "created_at": "2026-12-25T03:29:07Z"
}
```

A field without a value is left out. Ignore `action` and `params`, which
serve tool approvals.

| Field | Type | Meaning |
| --- | --- | --- |
| `id` | string | The question's id: answer at `POST /v1/conversations/{id}/approvals/{question id}`. |
| `question` | string | The text to show. |
| `response_type` | string | `answer` (the user answers), `approval` (the user approves or rejects what `content` shows), `plan` (the user reviews a plan, see [Plan review](#plan-review-and-multi-plan-revisions-kind-question-response_type-plan)), `connect` (the user connects a service, see [Connect a service](#connect-a-service-response_type-connect)) or `secret` (the user gives a key, see [Give a secret](#give-a-secret-response_type-secret)). |
| `content` | string, Markdown | With `answer`: a text for the user to edit in place; their answer is the edited text. With `approval`: what they approve. With `plan`: the plan. |
| `choices` | array of strings | Options to tap. |
| `allow_multiple` | boolean | With `choices`: several may be picked. |
| `min_select`, `max_select` | integer | With `allow_multiple`: how many picks, at least and at most. |
| `recommended` | string | With `choices`: the option the agent suggests. |
| `allow_custom` | boolean | With `choices` or `form`: the user may also type an answer that is not offered. Present on every question that has `choices` or `form`. |
| `default` | string | Prefill the answer with it. |
| `placeholder` | string | Hint shown in the empty answer field. |
| `multiline` | boolean | The answer is long: offer a text area. |
| `accept_files` | boolean | The user may answer with photos or files, see [Answer with files](#answer-with-files). |
| `form` | array of fields | Several answers at once, see [Forms](#forms). |
| `connector` | string | With `connect`: the id of the connector to connect. |
| `secret_key` | string | With `secret`: the name the value is stored under, such as `STRIPE_API_KEY`. |
| `help_url` | string | With `secret`: a page that tells the user where to find the value. |
| `approve_label`, `deny_label` | string | Button texts for `approval` and `plan`, 40 characters at most. |
| `steps` | array | With `plan`: `[{"title": "...", "detail": "..."}]`, `detail` optional. |
| `created_at` | string | When it was asked. |
| `turn_ended` | boolean | In `pending_approvals` only: no turn waits for it any more (see below). |

#### Answer

`POST /v1/conversations/{id}/approvals/{question id}`. Send `answer` in the
shape of the question: a string, an array of strings for several choices, or
an object for a form. It implies `"decision": "approve"`. Add `"stream": true`
or `"wait": <seconds>` to follow the turn that goes on.

| Question | Body | What the agent reads |
| --- | --- | --- |
| Typed or one choice | `{"answer": "Yes, by email"}` | the text |
| Several choices (`allow_multiple: true`) | `{"answer": ["Paris, France", "Lyon"]}` | `User selected: Paris, France, Lyon`; a single pick reads as that pick |
| `content` to edit | `{"answer": "<the edited text>"}` | the text, and whether it differs from `content` |
| `form` | `{"answer": {"shop_name": "Awa Shop", "opening_year": 2019}}`: one key per field `name` | each value, typed by its field (see [Forms](#forms)) |
| `response_type: "approval"` | `{"decision": "approve"}` or `{"decision": "deny"}`, with an optional `reason` | approved or rejected, with the `reason` |
| Skipped by the user | `{"decision": "deny"}`, with an optional `reason` | that the user skipped it, which tells it not to ask again |

The runtime refuses an answer that does not fit its question, with `422` and
the field at fault, before the agent sees it:

| Sent | `fields` |
| --- | --- |
| An array to a question without `allow_multiple: true` choices, or an object to a question without `form` | `answer` |
| Fewer picks than `min_select`, more than `max_select`, or a pick outside `choices` when `allow_custom` is `false` | `answer` |
| An object without a `required` field of the form, or with it empty (`""`, `null`, `[]`) | `answer.<field name>` |
| A form value that does not fit its field (see [Forms](#forms)) | `answer.<field name>` |
| A number, a boolean, or an array holding something other than strings | `answer` |

Clients written before arrays and objects were accepted keep working: the
picks joined with commas in one string (`"red, green"`), and the form object
encoded as a JSON string, are read as before and checked by nothing. A pick
that itself contains a comma cannot be told apart from two picks in that
older form: send an array.

#### Forms

Each field of `form` is an object. The runtime fills `name` and turns the type
names an agent may write (`string`, `int`, `yesno`, `whatsapp`, `dropdown`...)
into the ones below before the question reaches you.

| Field key | Meaning |
| --- | --- |
| `name` | Key of this field in the answer object. Always present. |
| `label` | Text to show; show `name` when absent. |
| `type` | `text`, `textarea`, `number`, `integer`, `boolean`, `select`, `multiselect`, `email`, `url`, `date`, `time`, `phone`, `location`, `hours`, `password`, `range`, `rating` or `photo`. Absent: a text field, or a `select` when `options` is given. Another value is passed as the agent wrote it: show a text field. |
| `options` | Strings to choose from for `select` and `multiselect`; for `photo`, image URLs to show as pictures. |
| `required` | The user must fill it. |
| `description` | Help text under the field. |
| `placeholder`, `default` | As on the question, for this field. |
| `allow_custom` | `select` and `multiselect`: a value not in `options` is accepted. |
| `min`, `max`, `step` | `number`, `range`, `rating`. |
| `min_length`, `max_length`, `pattern` | Text fields: length bounds and a regular expression. |
| `country`, `countries` | `phone`: the default country (ISO code such as `CI`) and the only countries offered. |

Sent as an object, the answer must hold every `required` field. A field left
empty (`""`, `null` or `[]`) is not checked further. The runtime refuses a
filled value that does not fit its field, with `422` and
`fields["answer.<name>"]` saying what it expects:

| Field | Value accepted |
| --- | --- |
| `number`, `range`, `rating` | A number, or a string that reads as one (`"4.5"`), within `min` and `max` |
| `integer` | The same, with no fractional part |
| `boolean` | `true`, `false`, or one of the strings `true`, `yes`, `1`, `on`, `y`, `false`, `no`, `0`, `off`, `n` |
| `select` | A string; one of `options` when `allow_custom` is `false` |
| `multiselect` | An array of strings; each one of `options` when `allow_custom` is `false` |
| `email` | A bare address, such as `awa@example.com` (not `Awa <awa@example.com>`) |
| `url` | An absolute URL, such as `https://example.com` or `mailto:awa@example.com` |
| `date` | `YYYY-MM-DD` |
| `time` | `HH:MM` or `HH:MM:SS` |
| `text`, `textarea`, `password` | A string |

Any text value is also held to `min_length` and `max_length`, counted in
characters, and to `pattern`, which must match the whole value. A `pattern`
the runtime cannot read as RE2 (Go) syntax, such as one with a lookahead, is
not checked: check it in your form. `phone`, `location`, `hours` and `photo`
values are checked only against those three keys. A key that is not a field of
the form reaches the agent as sent.

In the answer object, `number`, `range` and `rating` values are read as
numbers, `integer` as whole numbers and `boolean` as true or false, so
`"2019"` reaches the agent as `2019`. Every other value reaches it as you send
it: a `photo` field's value is the chosen URL, or `"none"`.

#### Answer with files

On a question with `accept_files: true`, upload the files with `POST /v1/files`
and send them as a message with `"mid_turn_mode": "answer"`:

```json
{
  "message": "red and blue",
  "mid_turn_mode": "answer",
  "attachments": [{ "hash": "c414cd0e...", "name": "red.png" }]
}
```

The text answers the question and the files reach the agent in the same turn.
A message sent without `"mid_turn_mode": "answer"` answers no question: it
waits in the queue until the question is answered.

#### Connect a service (`response_type: "connect"`)

The agent asks the user to connect one of the agent's connectors with its
`request_connection` tool, which the app grants only by naming it:
`- { module: context_builder, tools: [request_connection] }`. `connector` names a server declared under
`tools.modules.mcp` with a per-user `auth` (`oauth2` or `host_token`), as
listed by `GET /v1/agents/{agent}/connectors`, and `question` says why.

```json
{
  "id": "c401dc66-...",
  "kind": "question",
  "response_type": "connect",
  "question": "Connect your CRM so I can read your clients",
  "connector": "crm"
}
```

1. Connect it with `POST /v1/agents/{agent}/connectors/{connector}/connect`
   (see [User connectors](./api-agents-and-files.md#user-connectors)).
2. Approve the card: `{"decision": "approve"}`. While the connector is not
   connected for this user, the approval is refused with `409
   connector_not_connected`, and the card stays open.
3. If the user gives up, send `{"decision": "deny"}`, with an optional `reason`.

The agent then reads that the connector is connected, or that the user did
not connect it.

#### Give a secret (`response_type: "secret"`)

The agent asks the user for a key or a token with its `request_secret` tool, granted only by naming it
(`tools: [request_secret]`). Show a masked field, with `placeholder` as its
label and `help_url` as a link when there is one.

```json
{
  "id": "60a0f7af-...",
  "kind": "question",
  "response_type": "secret",
  "question": "I need your Stripe key to read payments",
  "placeholder": "Stripe secret key",
  "secret_key": "STRIPE_API_KEY",
  "help_url": "https://dashboard.stripe.com/apikeys"
}
```

Approve with the value in `secret`:

```json
{"secret": "sk_live_...", "stream": true}
```

The runtime stores it for the user who owns the conversation, under
`secret_key`, where the agent's app reads it as `{{secret.STRIPE_API_KEY}}`.
The value is never written to the conversation, its events or its history,
and the agent only learns that it was saved. `secret` is required to approve
(`422` without it), refused on any other question, and limited to 16384
bytes; `answer` is refused on this card, since an answer is recorded. Send
`{"decision": "deny"}` if the user does not give it.

#### A question no one answers

The agent waits one hour (3600 seconds) unless its `ask_user` call sets another `timeout`.
Then its turn ends, and the question stays in `pending_approvals` with
`turn_ended: true`: an answer given later starts a new turn with it.

### Plan review and multi-plan revisions (`kind: "question"`, `response_type: "plan"`)

When an agent submits an implementation plan via `ask_user` with
`response_type: "plan"`, `approval.requested` (and hydrated `parts[]` entries)
carries `question` (plan title), `content` (full Markdown document), optional
`steps` (`[{title, detail?}]`), `approve_label`, and `deny_label`. Multiple
plans can be submitted across a single conversation (for example, after a
revision request or for a second feature later in the session); each plan keeps
its own `id`, status, and edited content in history.

- **Approve (with optional in-place Markdown edits and atomic mode switch)**:
  pass `"decision": "approve"`, optional `"answer"` containing the user's edited
  Markdown document, and optional `"mode"` (such as `"build"`) so the runtime
  switches modes and resumes execution immediately. `mode` is accepted only on a
  plan approval or a `mode_switch` (`422` on any other action), and the previous
  mode is restored when the approval itself fails:

```json
{
  "decision": "approve",
  "answer": "## Architecture\n1. Use SQLite session store...",
  "mode": "build",
  "stream": true
}
```

- **Request changes**: pass `"decision": "deny"` with `"reason"` explaining what
  to revise (or send a normal user message with `"supersede_approvals": true`).
  The agent remains in `plan` mode and submits a revised plan.

### A tool your interface runs

Actions that mutate local UI state (opening a drawer, highlighting rows,
reading editor selection, running a local CLI helper) are declared under
`ui.client_tools` in `app.yaml`:

```yaml
ui:
  client_tools:
    - name: open_cart
      description: Open the customer's cart drawer.
      parameters:
        type: object
        properties:
          item: {type: string}
      timeout: 60
```

When the agent invokes `open_cart`, your stream receives `approval.requested`
with `kind: "client_tool"`, `tool: "open_cart"`, and `params: {"item": "rice"}`.
Execute the handler locally and return structured JSON (or string) in `output`:

```json
{"output": {"opened": true, "item_count": 3}, "stream": true}
```

If the local handler fails, return `{"error": "Cart unavailable", "stream": true}`
(the same as `{"decision": "deny", "reason": "Cart unavailable"}`): the agent
reads that the tool failed and why. The agent waits `timeout` seconds (60 when
unset); past it, the request is closed as `expired` and the agent goes on
without the tool. `output` reaches the agent as text (a JSON value as its JSON
text): it takes up to 100 000 characters (`422` beyond) and the agent reads the
first 64 KB. `error` and `reason` take at most 1 000 characters.

A tool declared with `display: true` asks nothing of your interface: no
`approval.requested` is sent and the agent goes on at once. Render it from its
`tool.call` event (`name`, `arguments`).

## 6. Stop or manage queued messages

Stop an active turn:

```
POST /v1/conversations/{id}/cancel
```

The active stream closes cleanly with `turn.ended` (`status: "interrupted"`).
If the user sent messages while a turn was running (`queued: true`), inspect or
remove queued items with `GET /v1/conversations/{id}/queue` and
`DELETE /v1/conversations/{id}/queue/{entry}`.

## 7. Reload a screen without a mirror database

On page refresh, app restart, or conversation switch, fetch assembled UI
messages directly from TideRT:

```
GET /v1/conversations/{id}/messages?include=parts
```

The response includes the conversation metadata (`status`, `last_seq`,
`pending_approvals`, `context_window` with `compacting: true` when compaction is
in flight, `goal`, `todos`) and `data`, where every user message carries its
`client_message_id` when it was sent with one, per-turn
`usage` (`input_tokens`, `output_tokens`, `llm_calls`, optional
`reasoning_tokens` and `cache_read_tokens`) and every message carries an ordered
`parts` array (`thinking`, `tool` with parsed `result`, `subagent`, `text`,
`approval`, `attachment`). Each `approval` part carries `status` (`"pending"`,
`"approved"`, `"denied"`, or `"answered"`), and resolved `kind: "question"`
parts retain `question` alongside `reason` (the submitted answer) so your UI
renders interactive controls only when `status === "pending"` and a compact
answered summary otherwise.

1. Render `data` and `pending_approvals` directly into your state store.
2. If `status === "running"`, attach to the live tail from `last_seq`:
   `GET /v1/conversations/{id}/events?since=<last_seq>&until=settled&agents=all`.

Nothing is lost and no events are replayed twice.

## 8. Wire a workspace or coding IDE (modes, local `workdir`, diffs, and review)

When `interface.features.workspace` is `true`, you can wire a multi-pane IDE
(file explorer, code viewer/editor, unified diff reviewer, dynamic mode picker,
model and reasoning effort selectors, and trace waterfall) with four extra
calls:

1. **Bind a local repository (local dev / desktop IDE) or use an isolated workspace (SaaS)**:
   - In multi-tenant SaaS, omit `workdir`; TideRT provisions an isolated
     per-conversation workspace automatically.
   - On a local single-user daemon (`auth.enabled: false`, `server.cloud: false`),
     mint the local token with `"allow_workdir": true` on
     `POST /v1/users/{id}/token`, with a key made by `tided key create` on that
     machine (`GET /v1/me` reports `"allow_workdir": true` so your UI knows
     local directory inspection is enabled). Any other daemon or key answers
     `403 workdir_forbidden`.
   - **Pre-conversation folder picker, Git branch badge, one-click `git init`, and empty-chat `@file` autocomplete**:
     Before any conversation exists, call:
     - `GET /v1/workspace?workdir=/Users/ada/projects/checkout` to list child
       `directories` (`name`, `path`, `is_git_repo`, `is_project`), with
       `workdir`, `name`, `is_project`, `parent`, `home`, and `git` (`is_repo`,
       `branch`, `head`, `root`, and `detached: true` on a detached head). `git`
       is absent when the folder is not in a Git repository.
     - `POST /v1/workspace/git-init` with `{"workdir": "/Users/ada/projects/new-app"}`
       when `git` is absent so the user can initialize a Git repository and its
       diff baseline in one click (`201 Created`, returning `initialized: true`
       and `git`).
     - `GET /v1/workspace/files?workdir=/Users/ada/projects/checkout&q=...` to
       populate `@file` mentions and the workspace file tree on an empty chat.
       Each file has `path`, `size`, `modified_at` and `type`, a media type
       read from the extension by a table that is the same on every machine:
       code and text files have a `text/...` type (`text/typescript`,
       `text/x-go`, `text/markdown`...) or `application/json`,
       `application/yaml` or `application/toml`; an unknown extension is
       `application/octet-stream`. Paths with a hidden segment (`.env`,
       `.git/...`) are never listed or read.
     - `GET /v1/workspace/files/content?workdir=/Users/ada/projects/checkout&path=src/index.ts`
       to preview source files before opening a session.
   - Pass `"workdir": "/path/to/repo"` and the selected `"mode"` on
     `POST /v1/conversations`:

   ```json
   {
     "agent": "code-agent",
     "workdir": "/Users/ada/projects/checkout",
     "mode": "build",
     "model": "glm-5.3",
     "message": "Fix the token rotation check and run the test suite",
     "client": {"surface": "desktop", "tools": ["open_diff", "open_file"]},
     "stream": true,
     "agents": "all"
   }
   ```

2. **Switch mode, model, reasoning effort, or compact context**:
   - Pass `"mode": "<mode_id>"` on `POST /v1/conversations/{id}/messages` to
     switch into any mode listed in `interface.modes` on the next turn.
   - Call `PATCH /v1/conversations/{id}` with
     `{"model": "...", "reasoning_effort": "high", "title": "..."}` to change
     model, reasoning effort (`none`, `minimal`, `low`, `medium`, `high`,
     `xhigh`), or title. It is accepted at any time: a turn already running
     keeps its model, and the next turn uses the new one.
   - Call `POST /v1/conversations/{id}/compact` when `context_window.ratio`
     grows high to compact older turns and refresh `used_tokens`.
   - Drive your context gauge directly from `event: context` frames during
     streaming turns (`tokens`, `window`, `limit`, `pressure`, `compact_at`,
     `window_known`, and `breakdown`). The runtime measures the context in the
     background after each assistant step and each tool batch, and once more
     before `turn.ended` or a blocking `approval.requested`, so your gauge stays
     live without manual clicks and the agent never waits for it. Call
     `GET /v1/conversations/{id}/context` on conversation load or turn
     settlement when your popover also displays the per-tool `tool_list` schema
     weights. It answers at once with the last measure; when that measure is
     older than the conversation, or the conversation was just loaded from
     disk, a fresh one follows as an `event: context` frame.

3. **Keep the file tree and diff viewer in sync**:
   - Refresh `GET /v1/conversations/{id}/files` whenever `file.changed` arrives
     (and once on the opening `event: conversation` frame). Paths use
     normalized forward slashes (`src/auth/token.ts`), so split on `/` to render
     a collapsible directory tree sorted folders-first, then alphabetically.
   - Fetch pending unified diffs from `GET /v1/conversations/{id}/files/diff`:

   ```json
   {
     "data": [
       {
         "path": "src/token.mjs",
         "status": "modified",
         "validation": "pending",
         "additions": 4,
         "deletions": 1,
         "diff": "@@ -12,4 +12,7 @@\n+  if (generation < activeGeneration) {\n+    return { ok: false, code: 'token_revoked' }\n+  }\n"
       }
     ],
     "files": [ ... ],
     "diff": "@@ -12,4 +12,7 @@ ...",
     "count": 1
   }
   ```

   - **Two diff UI rules**:
     1. Use each item's `path` field for the diff card header (`src/token.mjs`),
        because per-file `diff` hunks can start directly at `@@ ... @@` without
        `--- a/...` or `+++ b/...` lines.
     2. Trust `data` from `GET /v1/conversations/{id}/files/diff` as the source
        of truth for pending edits: once it returns `data: []` (or items with
        `validation: "approved"`), render an empty "No pending changes" state
        rather than falling back to historical `tool.result.diff` strings from
        completed tool calls.

4. **Accept, revert, or commit changes (`POST /v1/conversations/{id}/files/review`)**:
   - Accept all pending workspace edits: `{"action": "approve"}` (or pass
     `"paths": ["src/token.mjs"]` to accept specific files).
   - Revert all pending workspace edits back to baseline: `{"action": "reject", "all": true}`. A reject without `paths` and without `all` is refused. When the workspace is the user's own Git repository, `all` is refused too, because its pending changes may be the user's own: name the paths.
     (or pass `"paths": ["src/token.mjs"]` for specific files).
   - Commit pending workspace edits in Git: `{"action": "commit", "message": "feat: enforce token generation"}`
     (with optional `"paths"`).
   - Bring one file back to an approved revision: `{"action": "revert", "path": "src/token.mjs", "revision": 2}`.
     The content of that revision is written as a new pending change, which
     the user then approves or rejects; the history is kept. The revisions
     come from `GET /v1/conversations/{id}/files/history?path=src/token.mjs`:
     `data` lists them oldest first, each with `revision` (the number `revert`
     takes), `message`, `approved_at`, `additions` and `deletions`.
   - Re-fetch `GET /v1/conversations/{id}/files/diff` and
     `GET /v1/conversations/{id}/files` after the `200 OK` response.

5. **Branch on user message edit and organize multi-session history**:
   - Every message returned by `GET /v1/conversations/{id}/messages` (with or
     without `?include=parts`) and every `event: message` SSE frame carries its
     monotonic integer `seq`. To let a user edit an earlier prompt in place,
     call `POST /v1/conversations/{id}/fork` with
     `{"before_seq": message.seq, "title": currentTitle}` (which preserves an
     explicit user repository `workdir` while copying auto-managed workspaces)
     and immediately stream the revised prompt on the returned conversation ID.
   - Group your conversation sidebar into `Running`, `Unread`, and `Idle` by
     combining `status` (`"idle" | "running" | "waiting_approval"`) and
     `next_cursor` pagination from `GET /v1/conversations?limit=50&cursor=...`
     with live background `turn.started`, `approval.requested`, and `turn.ended`
     frames on `GET /v1/events` (marking any non-active conversation `unread`
     when `turn.ended` or `approval.requested` arrives for it in the background,
     and clearing `unread` when the user opens it).

### End-to-end blueprint for a full coding IDE

Every feature of a full desktop or web coding assistant maps 1:1 onto `/v1`
without private endpoints:

| IDE component | Endpoints & SSE events |
| --- | --- |
| **Auth & local daemon broker** | `tided key create --agent <id> --origin ...` -> local broker mints `POST /v1/users/{id}/token` (`allow_workdir: true` on local single-user daemon); `GET /v1/me` & `PATCH /v1/me` (`timezone`, `locale`). |
| **Folder picker & Git status bar** | `GET /v1/workspace?workdir=...` (`directories`, `git.branch`, `git.head`); one-click `POST /v1/workspace/git-init` when `git` is absent. |
| **History sidebar (`Running` / `Unread` / `Idle`)** | `GET /v1/conversations?q=...&limit=50&cursor=...` + background `GET /v1/events` (`turn.started`, `approval.requested`, `conversation.updated`, `turn.ended`); per-row `...` menu for `PATCH` rename, `POST .../fork`, `GET .../export?format=markdown`, and `DELETE`. |
| **Composer (`@file`, `/slash`, modes, effort, voice)** | `@file` from `GET /v1/workspace/files` (empty chat) or `GET /v1/conversations/{id}/files`; `/slash` and dynamic `modes` + `models` from `GET /v1/agents/{agent}`; `reasoning_effort` via `PATCH /v1/conversations/{id}`; attachments via `POST /v1/files`; dictation via `POST /v1/audio/transcriptions`. |
| **Live turn rollup, compaction & retry banners** | `stream: true` on `POST /v1/conversations`, `POST .../messages`, and `POST .../approvals/{id}`; `thinking.delta`, `tool.progress` (`streaming` / `running`), `tool.call`, `tool.result`, `context.compacting` / `context.compacted`, `turn.retry`, `mode.changed`, and opt-out `approval.requested` (`kind: "mode_switch"`). |
| **Plan & Markdown artifact viewer** | `approval.requested` (`kind: "question"`, `response_type: "plan"`, `content`, `steps`) + historical `approval` parts in `?include=parts`; approve with edited Markdown `answer` and atomic `mode: "build"`. Dock live `plan.updated` (`goal`, `todo`) checklist above the composer during execution. |
| **Context gauge & per-turn trace waterfall** | Live context ring from `event: context` + `GET /v1/conversations/{id}/context` (`breakdown.tool_list`); per-turn trace grouped by user turn using `usage.updated` (live) and `message.usage` (`input_tokens`, `output_tokens`, `llm_calls`) + `parts[]` tool `duration_ms` on `?include=parts`. |
| **Workspace explorer & diff review** | `GET|PUT /v1/conversations/{id}/files/content`, `POST .../files/ops`, `GET .../files/diff` (`data`, `files`, `diff`), `GET .../files/history?path=...`, and `POST .../files/review` (`approve`, `reject` with `paths` on user Git repos or `all: true` on managed workspaces, `commit`, `revert` with a `revision` from `files/history`). |

### Packaging a Desktop sidecar (Tauri / Electron) or local Web broker

Because TideRT refuses any request carrying a project secret key (`sk_...`) and a
browser/WebView `Origin` header (`403 server_only`), never pass `sk_...` into
WebView JavaScript. Instead, keep `sk_...` inside the native host process (Rust
in Tauri, Main process in Electron, or a tiny dev-server middleware) and hand
only an `eut_...` client token to the UI:

1. **First-boot sidecar config (`runtime.yaml`) and project key creation**:
   ```yaml
   server:
     host: 127.0.0.1
     port: 18920
     public_base_url: http://127.0.0.1:18920
     cors_origins:
       - http://localhost:5173
       - tauri://localhost
       - http://tauri.localhost
       - https://tauri.localhost
   public_api:
     enabled: true
   database:
     driver: sqlite
     dsn: "/path/to/app-data/runtime.db"
   sessions:
     root: "/path/to/app-data/sessions"
   apps:
     root: "/path/to/app-data/apps"
     env:
       all: true
     install:
       - "/path/to/app-data/agent-bundle/code-agent"
   ```

   Mint the local operator key once before starting `tided -config runtime.yaml`:
   ```bash
   tided -config runtime.yaml key create --agent code-agent \
     --origin http://localhost:5173 \
     --origin tauri://localhost \
     --origin http://tauri.localhost \
     --origin https://tauri.localhost
   ```

2. **Native IPC token broker (no `Origin` header)**: when the WebView boots and
   invokes your IPC command (for example `invoke("get_runtime_session")` in
   Tauri), the native host calls `POST http://127.0.0.1:18920/v1/users/local/token`
   with `Authorization: Bearer sk_...` and
   `{"ttl": 86400, "allow_workdir": true, "agents": ["code-agent"]}`, then
   returns `{ baseUrl: "http://127.0.0.1:18920", token: "eut_..." }` to the
   WebView. From that point on, the WebView talks directly to
   `http://127.0.0.1:18920/v1/*` with `Authorization: Bearer eut_...`.

### Reference `app.yaml` for a multi-mode coding agent

Drop this manifest into `agent-bundle/code-agent/app.yaml` (or install it with
`tide install ./code-agent`) to enable dynamic `plan` / `build` modes,
interactive Markdown plan reviews, live task checklists, sub-agents, workspace
diffs, and IDE client tools. Its model comes from the runtime's environment
(`TIDE_LLM_MODEL`, `TIDE_LLM_API_KEY`, `TIDE_LLM_BASE_URL`): allow these names
in the runtime's config (`apps.env.allow`), set them where `tided` runs, and
recompile the app with `tide app-reload code-agent` after a restart. To start
from the terminal with a key set by `tide secret set`, follow
[Build a coding assistant](../howtos/build-a-coding-assistant.md).

```yaml
schema_version: 1

app:
  app_id: code-agent
  name: Code Studio
  version: "1.0.0"
  category: coding
  description: "Multi-mode coding assistant powered by TideRT /v1."
  attachments: [document, image]

dev:
  allow_user_skills: true

ui:
  greeting: "Select a repository or describe what to build."
  features:
    attachments: true
    slash_commands: true
    skills: true
    tasks_panel: true
    tools_panel: true
    show_work: true
  thinking:
    visible: true
  workspace:
    default_open: true
    shown_views: [code, changes]
  client_tools:
    - name: open_file
      description: "Open a workspace file in the IDE editor pane."
      timeout: 15
      parameters:
        type: object
        properties:
          path: { type: string }
          line: { type: integer }
        required: [path]
    - name: open_diff
      description: "Focus the unified diff review panel in the IDE."
      timeout: 15
      parameters:
        type: object
        properties:
          path: { type: string }

runtime:
  mode: conversation
  entry_agent: main
  workdir_mode: auto
  mid_turn_messages: inject
  default_mode: build
  agent_can_switch_mode: true
  context:
    max_tokens: 128000
    strategy: summarize
    auto_compact: true
  modes:
    plan:
      label: "Plan"
      description: "Read-only codebase exploration and structured architecture planning"
      tool_grants:
        - { module: filesystem, tools: [read, glob, grep] }
        - { module: vcs, tools: [git_status, git] }
        - { module: lsp, tools: [diagnostics] }
        - { module: web, tools: [search, fetch] }
      system_prompt: |
        Explore in read-only mode, clarify ambiguities via ask_user(response_type: "answer"),
        then submit a structured Markdown blueprint (diagrams, tables, file plan) via
        ask_user(response_type: "plan"). Once approved, switch to build mode and execute.
    build:
      label: "Build"
      description: "Full editing, shell execution, and sub-agent delegation"
      system_prompt: |
        Track multi-step work with memory.set_goal, memory.task_create, and memory.task_update.
        Edit with filesystem.edit, surface changes via open_diff, and verify with bash.run.

agents:
  - id: main
    role: coordinator
    brain:
      provider: openai
      backend: openai_compat
      model: "{{env.TIDE_LLM_MODEL}}"
      config:
        api_key: "{{env.TIDE_LLM_API_KEY}}"
        base_url: "{{env.TIDE_LLM_BASE_URL}}"
    delegate_to:
      - id: explorer
        instructions: "Delegate fast read-only repository searches to explorer."
    modules: [filesystem, bash, vcs, lsp, web, memory, agent_spawn, context_builder]
  - id: explorer
    role: specialist
    specialty: "Fast read-only codebase search and symbol tracing."
    brain:
      provider: openai
      backend: openai_compat
      model: "{{env.TIDE_LLM_MODEL}}"
      config:
        api_key: "{{env.TIDE_LLM_API_KEY}}"
        base_url: "{{env.TIDE_LLM_BASE_URL}}"
    modules:
      - filesystem: [read, glob, grep]
      - vcs: [git_status, git]

tools:
  modules:
    filesystem: {}
    bash: {}
    vcs: {}
    lsp: {}
    web: {}
    memory: {}
    agent_spawn: {}
  capabilities:
    default_policy: auto
    approval_on_message: answer
    grant:
      - module: filesystem
      - module: bash
      - module: vcs
      - module: lsp
      - module: web
      - module: memory
      - module: agent_spawn
      - { module: context_builder, tools: [ask_user, run_parallel, background_run, use_skill] }
    approve:
      - { module: filesystem, tools: [delete], reason: "Confirm permanent file deletion" }
      - { module: vcs, tools: [commit_push, open_pr], reason: "Confirm pushing commits or opening a PR" }
```

## Minimal zero-SDK TypeScript client (~30 lines)

This reader uses standard Web Streams (`fetch` + `TextDecoder`) and runs
unmodified in modern browsers, Electron/Tauri, Node 20+, Bun, and Deno:

```ts
export interface StreamEvent {
  type: string;
  seq?: number;
  [key: string]: unknown;
}

export async function* streamTurn(
  url: string,
  token: string,
  init: RequestInit = {},
): AsyncGenerator<StreamEvent> {
  const res = await fetch(url, {
    ...init,
    headers: {
      Authorization: `Bearer ${token}`,
      Accept: "text/event-stream",
      ...(init.body ? { "Content-Type": "application/json" } : {}),
      ...init.headers,
    },
  });
  if (!res.ok || !res.body) {
    throw new Error(`HTTP ${res.status}: ${await res.text()}`);
  }
  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let buf = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return;
    buf += decoder.decode(value, { stream: true }).replace(/\r\n/g, "\n");
    let cut: number;
    while ((cut = buf.indexOf("\n\n")) >= 0) {
      const frame = buf.slice(0, cut);
      buf = buf.slice(cut + 2);
      const type = /^event:\s*(.+)$/m.exec(frame)?.[1];
      const data = /^data:\s*(.+)$/m.exec(frame)?.[1];
      if (type && data) yield { type, ...JSON.parse(data) };
    }
  }
}
```

Usage across the entire lifecycle:

```ts
// 1. Open and stream
for await (const ev of streamTurn(`${BASE}/v1/conversations`, token, {
  method: "POST",
  body: JSON.stringify({ agent: "my-assistant", message: "Hello", stream: true }),
})) {
  if (ev.type === "conversation") conversationId = String(ev.id);
  if (ev.type === "text.delta") process.stdout.write(String(ev.text));
}

// 2. Follow-up message
for await (const ev of streamTurn(`${BASE}/v1/conversations/${conversationId}/messages`, token, {
  method: "POST",
  body: JSON.stringify({ message: "Next step", supersede_approvals: true, stream: true }),
})) {
  if (ev.type === "text.delta") process.stdout.write(String(ev.text));
}
```

## Surface checklist: Web, Desktop, and Terminal

| Concern | Web browser | Desktop (Electron / Tauri / native) | Terminal / CLI |
| --- | --- | --- | --- |
| **Auth** | `eut_...` with project `origins` allowlist, or BFF proxy with `sk_...` | `eut_...` (no `Origin` header required) | `eut_...` or `sk_...` (internal tools) |
| **`client.surface`** | `"web"` | `"desktop"` | `"terminal"` |
| **File upload (`POST /v1/files`)** | `multipart/form-data` (`FormData`) or raw `Blob` | `multipart/form-data` or raw bytes | Raw file stream with `--data-binary @file` and `?name=` |
| **OAuth connectors** | Popup or redirect to `authorize_url`, `connect` called with `credentials: "include"` | System browser, with a `return_url` on `http://localhost:<port>` and `POST .../complete` | Print `authorize_url` with a `return_url` on localhost, or deposit `access_token` via `POST .../connect` |
