---
id: api-your-interface
title: Plug in your interface
---

# Plug in your interface

Your product keeps its own screens. The runtime holds everything behind them:
the agent, its sessions, the live answer, your tools, the approvals, the costs.
This page is what a chat screen needs: what to send, which events come back,
and how to show each one. A product in production follows exactly this path.

Before you start you have:

- an agent installed (its `app.yaml`), with your tools over MCP
  ([MCP](../language/04d-mcp.md));
- a way to call the API for one of your users: your secret key with the
  `Runtime-User` header, or the user's own token exchanged for a runtime token
  ([Users](./api-users.md)).

Keep the key or the token on your server. Your screen talks to your server,
your server talks to the runtime: that is also where you add what the agent
should know about the moment (the page, the selection) as `context`.

## 1. Send a message

The first message opens the conversation:

```bash
curl https://your-host/v1/conversations \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"agent":"my-assistant","message":"Move the doors to 21:00","wait":0,
       "context":{"page":"/events/42","selected":"Friday night"}}'
```

The answer carries the conversation `id`. The next ones:

```bash
curl https://your-host/v1/conversations/$ID/messages \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"content":"And the bar at 20:30","wait":0}'
```

`wait: 0` returns at once: the answer comes through the events below.
`message.id` in the answer is the number of your user's message in the
conversation (the `seq` of its event), so your screen can tell which turn
answers which message. It is `"0"` when the message waits behind a turn still
running (`queued: true`): wait for `turn.ended` before sending, or match it by
its text when its event comes.

`context` is shown to the agent for this turn, and forwarded to your MCP
tools in `_meta.client_context` when the server sets `forward_context`.

## 2. Follow the answer

```
GET /v1/conversations/{id}/events?since=<seq>&until=settled
```

A `text/event-stream`. Every event has an `id:` line (its `seq`, the position
in the conversation's journal), an `event:` line (its type) and a `data:` line
(JSON). Every `data` carries `seq` and `at` (when it happened, RFC 3339).

| `until` | The stream |
| --- | --- |
| *(none)* | Stays open: the events after `since`, then live ones. |
| `settled` | Ends at the first `turn.ended` or `approval.requested` after `since`: one answer, then the request closes. |
| `now` | Sends every event recorded after `since`, then ends. To rebuild a screen. |

To resume after a cut, reconnect with `since` = the last `seq` you received:
nothing is lost, nothing comes twice.

## 3. Show each event

| Event | `data` | Show |
| --- | --- | --- |
| `turn.started` | | The agent is working: a spinner, a Stop button. |
| `message` | `role` (`user` or `assistant`), `content` | A message. For the assistant, the full text of what `text.delta` already wrote. |
| `text.delta` | `text` | Append to the assistant's message being written. |
| `tool.call` | `id`, `name`, `arguments` | A line « Looking up the events… ». |
| `tool.result` | `id`, `name`, `status` (`completed` or `errored`), `output`, `error` | Close that line; `output` is the tool's text (often JSON). |
| `approval.requested` | see below | A card the user answers. The turn waits. |
| `approval.resolved` | `id`, `decision` (`approved`, `denied` or `answered`), `reason` | The card turns into « Approved » or « Rejected: *reason* », or the answer given. `answered`: the user wrote a message instead of deciding (`approval_on_message: answer`); the action was not run, remove the buttons. |
| `context` | `tokens`, `limit`, `pressure`, `compact_at`, `breakdown` | A gauge of how full the agent's memory is, and [what fills it](../language/06-context-management.md#what-the-context-is-made-of). Sent after each turn. |
| `error` | `code`, `message`, `retryable` | The turn failed. Show your own sentence; offer to retry when `retryable`. |
| `turn.ended` | `status`: `done`, `errored` or `interrupted` | The agent is done: hide the spinner, enable sending. |
| `agent.started` | `run`, `agent`, `conversation`, `task` | The agent handed a task to a sub-agent: a card « Writer · Draft the reply to Lena ». |
| `agent.progress` | `run`, `status`, `current_tool`, `tool_calls`, `duration_ms`, `usage` | Each time it calls the model or a tool: update the card. Nothing arrives while it waits on the model; show the elapsed time from `agent.started`. |
| `agent.ended` | `run`, `status` (`completed`, `failed` or `cancelled`), `result`, `error`, `duration_ms`, `usage` | The sub-agent is done: close the card with its result. |

`error.message` comes from the model provider or the runtime: log it, do not
show it as is to your users.

### Tools found by search

An agent that finds its tools by search still shows, in `tool.call` and
`tool.result`, the tool it ran (`mcp_<server>.<tool>`) with its own
parameters. The runtime's own `context_builder__*` calls (search, list) also
come through: hide them, or show them as « Looking for a tool… ».

### An approval card

```json
{ "id": "6b7f…", "kind": "tool_call", "action": "mcp_shop.update_events",
  "call_id": "chatcmpl-tool-…", "params": {},
  "card": "Change the doors of Friday night\nDoors · 20:00 → 21:00" }
```

`card` is the text your own MCP server wrote for this call (`approval_card` on
the server: the runtime asks it before showing the card). Show it, with
Approve and Reject (and a field for the reason). `call_id` is the `tool.call`
it belongs to.

```bash
curl -X POST https://your-host/v1/conversations/$ID/approvals/$APPROVAL \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"decision":"deny","reason":"Not agreed with the artist yet"}'
```

The agent reads the reason and answers with it.

### A question

When the agent asks your user something (`ask_user`), the event is an
approval of `kind: "question"`:

```json
{ "id": "0b1b…", "kind": "question", "question": "Tell the artist?",
  "choices": ["Yes, by mail", "Yes, by phone", "No"], "allow_custom": true }
```

Show the question with its `choices` as buttons, and a text field when
`allow_custom` is true. Answer with `approve` and the answer as `reason`:

```json
{ "decision": "approve", "reason": "No" }
```

`deny` means the user skipped it.

### A tool your interface runs

Some actions belong to your screen: open the cart, scroll to a product,
fill a form. Declare them in the manifest, with the parameters the
agent sends:

```yaml
ui:
  client_tools:
    - name: open_cart
      description: Open the customer's cart in the shop's page.
      parameters:
        type: object
        properties:
          item: {type: string}
      timeout: 60          # seconds the agent waits for your answer
```

When the agent calls one, the event is an approval of
`kind: "client_tool"`, with the tool in `action` and its `params`:

```json
{ "id": "1354…", "kind": "client_tool", "action": "open_cart",
  "params": { "item": "rice" } }
```

Run it, then answer with `approve` and what happened as `reason` (the
agent reads it), or `deny` with the reason it could not be done:

```json
{ "decision": "approve", "reason": "cart opened with 1 bag of rice" }
```

With no answer before `timeout`, the agent is told the app did not
answer and goes on without it. A tool declared with `display: true` is
only shown: the agent does not wait for an answer.

### A message from another agent

When an agent hands a task to another app's agent, or gets its answer, that
message carries `from`: the agent that wrote it and the conversation it came
from. Show it as that agent's message, not the user's. See
[Let agents talk to each other](../howtos/agents-talk-to-each-other.md).

### A sub-agent's work

A sub-agent works in its own conversation: `conversation` in `agent.started`.
Open it like any other: its messages, its events as they happen, its approvals,
Stop. See [Sub-agents](./api-conversations.md#sub-agents).

## 4. Stop

```
POST /v1/conversations/{id}/cancel
```

The turn ends with `turn.ended` `status: "interrupted"`.

## 5. Reload the screen

Read the whole conversation with `?since=0&until=now` and replay the events
through the same code as above: the screen comes back exactly as it was,
answered cards and questions included. If the last turn has not ended (no
`turn.ended` after the last `turn.started`, and no open approval), follow it
live with `?since=<last seq>&until=settled`.

## A minimal reader

```js
// On your server (Node 18+): one answer, as events.
async function* events(base, token, id, since, until = "settled") {
  const res = await fetch(`${base}/v1/conversations/${id}/events?since=${since}&until=${until}`, {
    headers: { Authorization: `Bearer ${token}`, Accept: "text/event-stream" },
  });
  if (!res.ok) throw new Error(`events: ${res.status}`);
  const decoder = new TextDecoder();
  let buffer = "";
  for await (const chunk of res.body) {
    buffer += decoder.decode(chunk, { stream: true });
    let end;
    while ((end = buffer.indexOf("\n\n")) >= 0) {
      const block = buffer.slice(0, end);
      buffer = buffer.slice(end + 2);
      const type = /^event: (.+)$/m.exec(block)?.[1];
      const data = /^data: (.+)$/m.exec(block)?.[1];
      if (type && data) yield { type, ...JSON.parse(data) };
    }
  }
}
```

Keep the last `seq` you passed to your screen: it is the `since` of the next
request.
