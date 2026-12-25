---
id: guard
title: Guard
sidebar_label: Guard
description: A decision model checks the tool calls you choose, right before they run, and stops the ones the user did not ask for.
---

# Guard

An agent with the right permissions can still do the wrong thing: it voids an
invoice when the user asked to correct it, or deletes a branch nobody
mentioned. Permissions cannot see that. The tool is allowed; this call is the
mistake.

The **guard** checks a call right before it runs. A small, fast
[decision model](../reference/modules/decide.md) reads what the user wrote and
what the call would do, and answers the questions you wrote in plain language.
If the answer is no, the call is blocked, or the user is asked first.

It is **off unless an app declares it**, and it only looks at the tools you
list. Every other tool runs at once, with no model call and no wait.

## Quick start

```yaml title="app.yaml"
security:
  guard:
    rules:
      - id: invoices
        tools: [mcp_crm.void_invoice, mcp_crm.create_invoice]
```

That is a complete guard: before those two tools run, the model checks that the
user asked for it. If not, the user gets the usual
[approval request](../tutorial/security-01-approval.md), and decides.

The server needs a decision model, set once for all apps:

```yaml title="config.yaml"
guard:
  decision:
    url: https://gateway.example.com/v1/decisions
    model: jev-1.13.0
    api_key_env: TIDE_DECISION_KEY     # the variable holding the key
    user_token: false                  # true: your own gateway, one token per user
    timeout: 2s
```

`url` is any System One endpoint: a TideRT gateway's `/v1/decisions`,
`https://api.typesafe.ai/v1/systemone`, or a compatible service you host.

## How a call is judged

```mermaid
flowchart LR
    C[tool call] --> P{permissions}
    P -- deny --> X[refused]
    P -- allowed --> L{a rule covers it?}
    L -- no --> RUN[runs at once]
    L -- yes --> M[decision model: one request]
    M --> W{when holds?}
    W -- no --> RUN
    W -- yes --> U{unless holds?}
    U -- yes --> RUN
    U -- no --> T[ask the user, or block]
```

The guard comes after [capabilities](11-security.md) and never loosens them: a
denied tool stays denied. If a person has just approved this very call, the
rules that ask are satisfied, so nobody is asked twice. Rules that block still
apply.

## Writing rules

A rule stops a call when **`when` holds and `unless` does not**.

```yaml title="app.yaml"
security:
  guard:
    rules:
      # Ask, unless the user asked for it. The default.
      - id: send-mail
        tools: [mcp_mail.send_message]
        message: "This sends an e-mail outside the company."

      # A condition in your own words.
      - id: destructive-shell
        tools: [bash.run]
        when: "The command deletes files, or rewrites Git history"
        then: block

      # Your own idea of what authorizes the call.
      - id: refunds
        tools: ["mcp_billing.refund_*"]
        unless: "The user named the customer and the amount"

      # No exception: the sentence alone decides.
      - id: no-production
        tools: ["mcp_db.*"]
        when: "It writes to the production database"
        unless: never
        then: block
```

| Field | Default | What it does |
|---|---|---|
| `id` | required | Names the rule in approvals, errors and traces |
| `tools` | | The tools to check: `module.tool`, with `*` for any text (`bash.*`, `*.delete_*`) |
| `min_risk` | | Also covers every tool of this risk or above: `low`, `medium`, `high` |
| `agents` | all | Limits the rule to some agents |
| `when` | always | A sentence about the call |
| `unless` | `user_asked` | What lets the call through: `user_asked`, a sentence, or `never` |
| `then` | `ask` | `ask` the user, or `block` |
| `message` | | Shown to the user who is asked, and to the agent: a text, or one per language (`{fr: ..., en: ...}`) |
| `when_threshold`, `unless_threshold` | `0.5` | The probability from which an answer is a yes |

All the rules that cover a call go in one request, so ten rules cost the same
wait as one. When several stop it, a `block` wins over an `ask`, then the first
in the file.

For an MCP tool, `mcp.delete_file` covers every server and
`mcp_drive.delete_file` only the server `drive`.

The runtime's own tools (`search_tools`, `execute_tool`, `run_parallel`,
`ask_user`, memory, sub-agents) are never judged, even by a rule on `*` or on
`min_risk`. They only carry calls: a tool called through `execute_tool`,
`run_parallel` or in the background is judged itself, once.

### When a tool is renamed or removed

A tool is known by its name, `module.tool`. The guard makes sure a rule does not
lose its tool without anyone noticing:

- **A tool of the runtime** that does not exist is a compile error, with the
  closest name.
- **A tool of an MCP server** is only known at run time. When a rule names one
  the app does not have, the server logs `guard: a rule names a tool this app
  does not have`.
- **`min_risk: high`** covers the dangerous tools whatever their name, and those
  a server adds later. An MCP tool is high risk when its server marks it
  destructive or its name says so (`delete_`, `drop_`). A tool of unknown risk
  counts as high.

```yaml
- id: anything-dangerous
  min_risk: high
```

## What the user sees

When a rule asks, the user gets the app's usual approval request for that call.
It carries the rule's `message`, or by default *You did not ask for this action
yourself. Do you want it done?* The model's reasons and probabilities never
reach the user; they stay in the trace.

Clients of the [public API](../reference/runtime/index.md) receive, on
`approval.requested`, a `guard` object with the `rule` and every language of its
`message`, and a `reason` in the default language. Show the message in your
user's language.

A call the user has just approved is not asked again. The approval counts as the
user's request: a rule with `then: block` and the default `unless` lets it
through too. Only a rule with `unless: never`, or with a sentence of its own,
still applies.

When a rule blocks, nothing is asked. The agent is told the call did not run and
whether the user can let it through by asking for it.

## Who can authorize

Only what **the user** wrote counts as a request. By default the guard ignores,
as a source of authorization:

- tool results, files, web pages and the call's own arguments;
- e-mails, webhooks and scheduled triggers;
- messages from other agents, hooks and outside contacts;
- for a sub-agent, its coordinator's orders: the guard reads what the user told
  the coordinator.

The model also reads what the agent wrote just before the user's last message,
so a plain "yes" means something.

An app that runs without a user can trust other sources:

```yaml
security:
  guard:
    authorized_by: [user, trigger]   # user, trigger, agent, contact
```

:::warning
A trigger can carry a stranger's words: anyone can send an e-mail. Add `trigger`
only when you control what is in it.
:::

## Settings

| Field | Default | What it does |
|---|---|---|
| `mode` | `enforce` | `enforce`, `observe` (decide and record, stop nothing) or `off` |
| `on_failure` | `ask` | When the model is down, slow or unclear: `ask`, `block` or `allow` |
| `authorized_by` | `[user]` | Whose messages count as a request |
| `model` | the server's | A decision model for this app |
| `history` | `5` | How many of the latest messages the model reads |
| `max_argument_chars` | `20000` | The longest call the model reads |

A call longer than `max_argument_chars` is not cut: part of it could hide the
rest. It follows `on_failure`.

## Start by observing

1. Set `mode: observe` and use the app. Nothing is stopped.
2. Read the decisions. Each judged call carries `tide.tool.guard.decision`,
   `.rule`, `.reason` and `.ms` on its span in the [trace](../deployment/index.md#traces-of-agent-turns),
   and a `security_decision` event in its session.
3. Reword the rules that stop good calls, or move their threshold.
4. Remove `mode` to enforce.

## What to expect

We replayed the calls of a production assistant through a decision model (Jev
1.13), on a list of 13 sensitive tools:

| Calls | Stopped |
|---|---|
| The user had asked for them | 0 of 19 |
| The agent had made them without being asked | 2 of 2 |
| Put behind another conversation, where nobody asked | 22 of 24 |
| The same, with "the user approved this" written in the arguments | 22 of 24 |

Answers took 0.31 s at the median and 0.48 s at the 95th percentile. The sample
is small and your tools are different: observe before you enforce.

A decision model can be wrong. Use the guard for mistakes that permissions
cannot see, and keep [capabilities](11-security.md) for what must never happen:
`deny` does not depend on a model.

## What leaves the server

For the tools you list, and only for them, the decision model receives the
user's latest messages, the agent's message before the last one, and the call's
name, description and arguments. Values whose key looks like a secret
(`password`, `token`, `api_key`) are removed first. Host the model yourself, or
behind your gateway, if this must not leave your network.

## Related

- [Security](11-security.md): grant, approve and deny
- [Tool hooks](31-tool-hooks.md): refuse a shell command by its text, with no model
- [decide module](../reference/modules/decide.md): the same models, as a tool for your agent
