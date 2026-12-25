---
id: security-01-approval
title: "Security 1 - Human-in-the-loop approval"
sidebar_label: "Security 1: Approval"
---

A capability `grant` says "the agent may call this without
asking". A capability `deny` says "never". Between the two sits
**`approve`**: the agent may try, but the call **pauses** until a
human (or an `approval_request` hook) authorises it. The turn
waits, and the user sees a pending approval in the client.

This is the default story for **shell access**, **destructive
operations**, **outbound network calls** in regulated apps. The
agent stays useful but can't act on its own when the consequences
matter.

## How it works

Three pieces compose:

- **`tools.capabilities.approve`** declares which actions need
  permission.
- **`approval_timeout`** (seconds, 30-3600, default 3600) caps how
  long the turn waits. Past it, the request stays pending and the
  turn ends; see [Timeout behaviour](#timeout-behaviour).
- **The TideRT UI** shows a pending approval dialog; the user
  approves or denies, then the agent continues.

When an `approve`-policy action fires, the turn pauses until a
human resolves it in the client.

## The YAML

Save as `approval-bot.yaml`:

```yaml title="app.yaml"
app:
  app_id: approval-bot
  name: Approval Bot
  version: "1.0"

runtime:
  mode: conversation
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
      max_tokens: 256
    system_prompt: |
      You can run Bash commands. Be concise. If a command is
      approved and executes, summarise its output in one
      sentence.

tools:
  modules:
    bash: {}
  capabilities:
    default_policy: auto                     # other actions auto-allowed
    max_risk_level: high                     # accept high-risk actions
    approve:
      - module: bash
        actions: [run]                       # every bash.run call needs OK
        reason: "Shell commands need explicit approval before running."
    approval_timeout: 60                     # auto-deny after 60 s
```

The `approve` block is the only meaningful change. Everything else
is the standard chat scaffolding from the basic tutorials.

## Live transcript

Sample transcript. The user asks the agent to run
Bash and approves the call.

### Step 1 - the agent attempts Bash

```text
> Run Bash to print "hello world".
```

The agent issues the tool call and the security gate intercepts
it. The session records an `approval_request` event carrying the
call and the rule's reason:

```json
{"type": "approval_request",
 "approval": {"kind": "tool_call", "status": "pending",
   "tool_name": "bash.run",
   "tool_params": {"command": "echo hello world"},
   "reason": "Shell commands need explicit approval before running."}}
```

The agent loop is **paused** on this request. No tokens get
billed, no further LLM call happens until the queue resolves.

### Step 2 - the supervisor approves

In the TideRT UI, open the pending approval dialog and click
**Approve** (or Deny). The agent loop then continues.

### Step 3 - the action executes

Final agent reply:

```text
Printed "hello world" successfully.
```

`tool_calls_count: 1`, one Bash call, real output observed
end-to-end. The session went **user → pending approval →
human-in-the-loop OK → action runs → reply** with no other tool
calls.

## Denying instead of approving

The command does not run. In place of its result the agent
receives:

```text
The person declined this action, so it was not run. Do not retry it
and do not try another way to do it. Tell them it was not done and
ask what they want instead. Their reason: not now
```

The last sentence appears only when the person gave a reason. The
agent then tells the user the action was not done.

## Timeout behaviour

`approval_timeout` bounds how long the turn waits, not the request.
When it lapses, nothing is denied: the request stays pending with
no deadline, the agent is told the person has not answered yet and
to stop there, and the turn ends. The worker is freed.

The person can approve or deny at any time afterwards, even the
next day. Approving then starts a new turn in the same session,
and the agent is told to run exactly the approved action and carry
on. Denying gives the agent the declined message above.

The minimum is 30 s, the maximum is 3600 s. A short wait frees the
worker sooner when nobody is watching; a long one keeps the turn
going while a reviewer is on shift.

## Mixing grant / approve / deny

The three policies compose by **action**. A typical production
shape:

```yaml
tools:
  capabilities:
    default_policy: block
    grant:
      - module: filesystem
        actions: [read, glob, grep]      # safe, auto-allowed
    approve:
      - module: filesystem
        actions: [write, edit]           # mutations need OK
      - module: bash
        actions: [run]                  # any shell command needs OK
    deny:
      - module: filesystem
        actions: [delete]                # never, even with approval
```

Resolution order is **deny > approve > grant > default_policy**.
The first match wins. An action listed in `deny` is unreachable
even if a `grant` row also names it. An action listed in
`approve` requires confirmation even if a wildcard `grant` would
have allowed it.

## When to use which

- **`grant`** for everything **read-only** (filesystem read,
  http get, list / browse / search).
- **`approve`** for everything that **mutates state the user
  cares about** (filesystem write/edit/delete, shell, http
  post/put/delete, network egress in sensitive apps).
- **`deny`** for everything **never legitimate** in this app
  (filesystem.delete on a builder, http on an offline app,
  shell on a research-only assistant).

The `approve` flow is the difference between a polished agent
and a runaway one. Adding it to a single dangerous action makes
the agent feel cooperative; adding it to everything makes it
feel paralysed - calibrate.

## Going further

- The full security reference covering the gate chain:
  [Security architecture](../language/11-security.md).
- To approve or deny from your own code: the approvals endpoint of
  the [Conversations API](../api/api-conversations.md#resolve-approvals-questions-and-client-tools),
  or a `gate` action on the `approval_request` hook event
  ([Tool hooks](../language/31-tool-hooks.md)).
- To refuse a shell command by its text instead of asking, gate
  it from a hook: [Tool hooks](../language/31-tool-hooks.md).
