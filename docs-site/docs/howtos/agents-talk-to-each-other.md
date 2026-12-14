---
id: agents-talk-to-each-other
title: Let agents talk to each other
---

# Let agents talk to each other

An agent can hand a task to the agent of another app, and get the answer
back without waiting for it.

```mermaid
sequenceDiagram
    participant U as Your user
    participant A as Agent A (shop)
    participant R as Runtime
    participant B as Agent B (stock)
    U->>A: "Order 3 bags of rice"
    A->>R: ask_agent(app_id: stock, new_session: true)
    R-->>A: message_id, session_id
    A-->>U: "Delegated to the stock agent"
    R->>B: the task, in a new conversation
    B->>R: reply(message_id, "3 bags reserved")
    R->>A: "[@stock replied] 3 bags reserved"
    A-->>U: "Your 3 bags are reserved"
```

## Scope

| | |
|---|---|
| Who can talk | The apps of **one owner**, on **one runtime**. A message to another owner's session is refused. |
| Who can be reached | Any app of that owner, or only the apps in `messaging.allowed_targets`. |
| Approvals | Unchanged: a delegated agent runs its tools under its own grants and approvals. |
| Loops | A chain of asks (A→B→A→…) stops after `runtime.agent_message_max_hops` hops. |
| Silence | An ask with no answer after `runtime.agent_message_timeout` comes back to the asker as timed out. |

## Turn it on

The asking app grants the tools:

```yaml
messaging:
  allowed_targets: [stock]        # optional: who this app may ask
tools:
  capabilities:
    grant:
      - module: context_builder
        tools: [ask_agent, reply]
```

An asked app answers with `reply` when it grants it or has other tools.
Otherwise its final message goes back to the asker as the answer.

## The agent's tools

| Tool | What it does |
|---|---|
| `ask_agent` | Ask another app's agent. `app_id` + `new_session: true` starts a new conversation for the task; `app_id` alone reaches its running conversation; `session_id` targets one conversation. Returns `message_id` and the `session_id` that works on it. |
| `reply` | Answer a request, with its `message_id`. |
| `check_agent` | Where a request stands: `pending`, `running`, `answered`. |
| `list_agents` | The apps this agent may ask. |
| `list_agent_sessions` | The open conversations of another app, to target one. |
| `cancel_agent` | Stop a request and stop waiting for it. |

## In your interface

A message another agent wrote arrives in the conversation with `from`, in
`GET /v1/conversations/{id}/messages` and in the `message` event:

```json
{ "role": "user", "content": "[@stock replied]\n\n3 bags reserved",
  "from": { "agent": "stock", "conversation": "713f9de0-…", "kind": "agent_reply" } }
```

Show it as the other agent's message, not the user's. `from.conversation`
is the conversation it came from: open it to show that agent's work.
`kind` is `agent_message` for a request and `agent_reply` for an answer.

## Runtime settings

| Setting | Default | `0` means |
|---|---|---|
| `runtime.agent_message_max_hops` | `8` | no bound |
| `runtime.agent_message_timeout` | `30m` | never times out |
