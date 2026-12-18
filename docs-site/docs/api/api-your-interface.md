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
  `event: conversation` carrying the conversation `id` and `message` metadata,
  followed by live turn events until `turn.ended` or `approval.requested`.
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

| Event | Fields in `data` | UI action |
| --- | --- | --- |
| `conversation` | `id`, `agent`, `status`, `message` | Capture the conversation `id` (emitted first when `stream: true` opens or continues a conversation). |
| `turn.started` | `seq`, `at` | Show working indicator and enable the Stop button. |
| `thinking.delta` | `text` | Append to a collapsible reasoning block (omitted when `show_work: false`). |
| `text.delta` | `text` | Append streaming text to the active assistant message. |
| `message` | `id`, `role`, `content`, `reasoning`, `client_message_id`, `attachments`, `from` | Finalize the user or assistant message (`content` holds the full text streamed by `text.delta`, and `reasoning` holds non-streamed thinking blocks when provided). |
| `conversation.updated` | `title` | Update the conversation title in the sidebar as soon as auto-titling completes. |
| `usage.updated` | `input_tokens`, `output_tokens`, `reasoning_tokens`, `cache_read_tokens`, `used_tokens` | Update live step token counters and execution trace metrics during the turn. |
| `context` | `tokens`, `window`, `limit`, `pressure`, `window_known`, `compact_at`, `breakdown` | Update the circular context window gauge and its [part-by-part breakdown](../language/06-context-management.md#what-the-context-is-made-of) (`instructions`, `tools`, `summary`, `recalls`, `user`, `last_user`, `assistant`, `tool_calls`, `tool_results`, `media`, `framing`). Sent after each turn. |
| `tool.call` | `id`, `name`, `tool`, `server`, `intent`, `arguments` | Finalize parsed tool arguments and mark execution active on step `id` (use `intent` when present, or `tool` and `server`). |
| `tool.progress` | `id`, `name`, `tool`, `server`, `status`, `detail`, `output`, `live_tokens` | Upsert or update tool step `id` in real time: `status: "streaming"` arrives immediately as the model begins generating a tool call's JSON arguments (`detail`, `live_tokens`) before `tool.call`, and `status: "running"` streams live command `output` during execution. |
| `tool.result` | `id`, `name`, `tool`, `server`, `status`, `duration_ms`, `output`, `result`, `diff`, `error` | Mark the tool step `completed` or `errored` using `duration_ms` for exact tool execution time. `result` is already parsed when `output` is JSON, and `diff` holds the unified diff on file edits. |
| `turn.retry` | `attempt`, `max`, `message`, `retry_in_ms`, `code` | Update one transient retry banner in place and clear it as soon as the turn resumes or ends. |
| `mode.changed` | `mode`, `label` | Update the active mode selector in the composer. |
| `widget.updated` | `id`, `kind`, `state` | Render or update a declarative UI widget. |
| `preview.updated` | `id`, `url`, `status`, `payload` | Open or refresh a live preview pane. |
| `plan.updated` | `goal` or `todo` (`{id, status, title?}`) | Update the task checklist or goal banner (preserve existing `title` when status-only updates omit `title`). |
| `approval.requested` | `id`, `kind` (`tool_call`, `question`, `client_tool`, `mode_switch`), `response_type` (`answer`, `approval`, `plan`), `action`, `tool`, `server`, `call_id`, `params`, `reason`, `card`, `guard`, `question`, `content`, `steps`, `approve_label`, `deny_label`, `choices`, `allow_custom`, `from`, `to`, `from_label`, `to_label`, `timeout_ms` | Render an approval card, plan review document (`response_type: "plan"`), multiple-choice question, opt-out mode-switch bar, or run a client tool. Stream closes on blocking approvals (`tool_call`, `question`, `client_tool`) when `until=settled` or `stream: true`, and stays open across opt-out `mode_switch` windows. |
| `approval.resolved` | `id`, `decision` (`approved`, `denied`, `answered`), `scope`, `reason` | Collapse the interactive controls and show the recorded outcome (`scope: "session"` when resolved with `approve_always`). |
| `queue.updated` | `action` (`queued`, `started`, `cancelled`, `cleared`), `id`, `client_message_id`, `message`, `position`, `inject` | Update the live queued-messages bar above the composer; cancel any queued item mid-turn via `DELETE /v1/conversations/{id}/queue/{id}`. |
| `agent.started` | `run`, `agent`, `conversation`, `task` | Show a sub-agent activity card. |
| `agent.progress` | `run`, `status`, `current_tool`, `tool_calls`, `duration_ms`, `usage` | Update sub-agent tool count and elapsed duration. |
| `agent.ended` | `run`, `status`, `result`, `error`, `duration_ms`, `usage` | Complete the sub-agent card. |
| `task.updated` | `task_id`, `status`, `tool`, `label`, `elapsed_ms`, `error` | Update background job indicator. |
| `file.changed` | `path`, `action` (`created`, `modified`, `deleted`), `size` | Refresh the workspace file tree or open preview pane. |
| `context.compacted` | `cutoff_seq`, `used_tokens`, `tokens_freed` | Update the context usage indicator. |
| `error` | `code`, `message`, `retryable` | Show a user-safe failure notice; offer Retry when `retryable` is `true`. Log `message` rather than displaying provider internals verbatim. |
| `turn.ended` | `status` (`done`, `errored`, `interrupted`) | Hide the working indicator and re-enable input. |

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

Follow these seven rules in your client state reducer:

1. **Optimistic sidebar entry, background turn indicators, and post-turn auto-title**:
   when opening a new conversation with `stream: true`, insert the session into
   your sidebar as soon as `event: conversation` arrives, using a short preview
   of the user's first prompt when `title` is `""` (so the sidebar never flashes
   a raw UUID). Each entry returned by `GET /v1/conversations` includes `status`
   (`"idle"`, `"running"`, or `"waiting_approval"`), and subscribing to
   `GET /v1/events` streams `turn.started`, `approval.requested`,
   `approval.decided`, `conversation.updated`, and `turn.ended` tagged with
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
3. **Drive token meters and traces from `usage.updated`**: `usage.updated`
   streams exact provider token counts after each model call (`input_tokens`,
   `output_tokens`, `reasoning_tokens`, `cache_read_tokens`, `used_tokens`,
   `max_tokens`, `ratio`). Use `used_tokens` / `max_tokens` for your context
   gauge and sum `input_tokens + output_tokens` per event for your execution
   trace waterfall instead of estimating tokens from string length.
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
   durations.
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

When the agent calls `ask_user`, `approval.requested` carries `question`,
`choices`, and `allow_custom`:

```json
{
  "id": "0b1b...",
  "kind": "question",
  "question": "Notify the artist?",
  "choices": ["Yes, by email", "Yes, by SMS", "No"],
  "allow_custom": true
}
```

Submit the user's answer directly with `answer` (which implies
`decision: "approve"`):

```json
{"answer": "Yes, by email", "stream": true}
```

Send `{"decision": "deny", "stream": true}` if the user dismisses the question.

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
  plan approval (`422` on any other action), and the previous mode is restored
  when the approval itself fails:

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

If the local handler fails, return `{"decision": "deny", "reason": "Cart unavailable", "stream": true}`.
Tools declared with `display: true` render purely for display and do not block
the agent.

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
`pending_approvals`, `context_window`, `goal`, `todos`) and `data`, where every
message carries an ordered `parts` array (`thinking`, `tool` with parsed
`result`, `subagent`, `text`, `approval`, `attachment`). Each `approval` part
carries `status` (`"pending"`, `"approved"`, `"denied"`, or `"answered"`), and
resolved `kind: "question"` parts retain `question` alongside `reason` (the
submitted answer) so your UI renders interactive controls only when
`status === "pending"` and a compact answered summary otherwise.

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
     `POST /v1/users/{id}/token` (`GET /v1/me` reports `"allow_workdir": true`
     so your UI knows local directory inspection is enabled).
   - **Pre-conversation folder picker, Git branch badge, and empty-chat `@file` autocomplete**:
     Before any conversation exists, call:
     - `GET /v1/workspace?workdir=/Users/ada/projects/checkout` to list child
       `directories` (`name`, `path`, `is_git_repo`, `is_project`), `parent`,
       `home`, and `git` (`is_repo`, `branch`, `head`, `detached`, `root`).
     - `GET /v1/workspace/files?workdir=/Users/ada/projects/checkout&q=...` to
       populate `@file` mentions and the workspace file tree on an empty chat.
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
   - Call `PATCH /v1/conversations/{id}` while idle with
     `{"model": "...", "reasoning_effort": "high", "title": "..."}` to change
     model, reasoning effort (`none`, `minimal`, `low`, `medium`, `high`,
     `xhigh`), or title.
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
     frames on `GET /v1/events`.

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
  const decoder = new TextDecoder();
  let buf = "";
  for await (const chunk of res.body as unknown as AsyncIterable<Uint8Array>) {
    buf += decoder.decode(chunk, { stream: true }).replace(/\r\n/g, "\n");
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
| **OAuth connectors** | Popup or redirect to `authorize_url` | System browser + localhost or deep-link callback | Print `authorize_url` in terminal or deposit `access_token` via `POST .../connect` |
