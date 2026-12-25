---
id: security-04-hidden
title: "Security 4 - Hidden actions vs deny"
sidebar_label: "Security 4: Hidden vs deny"
---

[Security 1](security-01-approval.md) covered `approve` and
[Security 2](security-02-gates.md) covered the gate sequence. Two
adjacent capability primitives are easy to confuse: **`hidden_actions`**
and **`deny`**. From the LLM's point of view they look identical -
the action is not in the tool list. Internally they behave
differently and you reach for them in different situations.

## The single-line summary

| Field             | Visible to the LLM | Callable from a hook | If the model calls it anyway |
|-------------------|--------------------|----------------------|------------------------------|
| `hidden_actions`  | No                 | **Yes**              | Refused at gate 1b; `security_decision` event, `deny` / `gate1b_hidden` |
| `deny`            | No                 | **No**               | Refused at gate 4; `security_decision` event, `deny` / `gate4_policy` |

`hidden` is a **declutter** mechanism: stop showing the LLM
options it shouldn't reach for, but keep them callable from your
infrastructure. `deny` is a **prohibition**: this action is never
legitimate in this app, by anyone, period.

## Two YAMLs side by side

`hidden-bot.yaml`:

```yaml
tools:
  modules:
    filesystem: {}
  capabilities:
    default_policy: auto
    hidden_actions:                   # filtered from the LLM index
      - module: filesystem
        actions: [glob]
```

`deny-bot.yaml`:

```yaml
tools:
  modules:
    filesystem: {}
  capabilities:
    default_policy: auto
    deny:                             # blocked at gate 4
      - module: filesystem
        actions: [glob]
```

Same structure, one keyword different. Each file builds an app
where the agent has access to all of the filesystem actions
**except** `glob`.

## Live verification

Both apps were installed on a daemon and sent the same message. The
filesystem tools each model received were the same:

```text
filesystem__delete  filesystem__edit  filesystem__grep
filesystem__multi_edit  filesystem__read  filesystem__write
```

`glob` is missing from both: the tool list is built without it,
so the model is never offered the choice.

### Calling it anyway

A model can still produce a call to a tool it was not offered. Each
app refuses it, and the call's result tells the agent why. In
hidden-bot:

```text
denied by security policy (gate1b_hidden): action filesystem.glob is in hidden_actions (LLM-invisible)
```

In deny-bot:

```text
denied by security policy (gate4_policy): action explicitly denied by capabilities.deny
```

Both attempts leave a `security_decision` event in the session.

### From a hook

The difference shows when a hook calls the action. With this hook
added to each app:

```yaml
runtime:
  hooks:
    - id: glob-from-hook
      "on": turn_start
      action: {type: module_action_inject, module: filesystem, action: glob, params: {pattern: "*"}}
```

hidden-bot runs the glob in the session's workspace and injects
its result. deny-bot refuses it, and the daemon logs:

```text
WRN hook: action failed hook_id=glob-from-hook action=module_action_inject err="denied by capabilities.deny: filesystem.glob"
```

## Why pick one over the other

**Use `hidden_actions` when:**

- A hook needs to call the action but you don't want the LLM to
  attempt it independently. The classic case is `lsp.diagnostics`:
  a post-write hook calls it; the LLM never should.
- You want to **declutter** a wide module. Loading a module for
  one action exposes all of its actions; hide the ones you don't
  want the LLM to consider.

**Use `deny` when:**

- The action is **never** legitimate in this app, regardless of
  caller. `filesystem.delete` on a builder app, `http.request` on
  an offline assistant, `bash.run` on a research-only bot.
- You want a **future-proof block**. A hook you write later is
  refused too, not only the model.

Either way, every attempt by the model appends a
`security_decision` event into that call's own session - see
[Security 7 - Audit trail](security-07-audit.md).

The two compose. A row in `deny` plus the same action in
`hidden_actions` keeps it from the model (stopped at gate 1b) and
from hooks (stopped by the deny).

## How they interact with grant

Resolution order at gate 4 is fixed:

```text
deny  >  approve  >  grant  >  default_policy
```

A row in `deny` always wins. A row in `approve` requires user
confirmation. A row in `grant` auto-allows. The `default_policy`
catches anything not matched.

`hidden_actions` is gate 1b, which runs before gate 4: a hidden
action stays out of the model's reach whatever `grant` says, and
the tool list is built without it.

So the canonical "hide and deny" pattern is:

```yaml
tools:
  capabilities:
    default_policy: auto
    grant: []                         # nothing extra
    deny:
      - module: filesystem
        actions: [delete]             # never callable from anywhere
    hidden_actions:
      - module: filesystem
        actions: [delete]             # also stay out of the LLM's view
```

With both rows, a model's attempt stops at gate 1b and is recorded
as `gate1b_hidden`; the `deny` row is what also refuses hooks.

## Going further

- The gate sequence, including gate 1b (hidden) and gate 4
  (deny): [Security 2 - Gates](security-02-gates.md).
- The full capability schema:
  [Security architecture](../language/11-security.md).
- For the related concept of **per-agent module restriction**
  (a different mechanism that hides actions per-agent rather
  than per-app):
  [Advanced 1 - Sub-agent isolation](advanced-01-sub-agent-isolation.md).
