---
id: advanced-13-locking-down
title: "Advanced 13 - Locking down the toolset (3 mechanisms)"
sidebar_label: "Advanced 13: Locking down tools"
---

You almost never want every loaded module's full action set
exposed to the agent. Some tools are dangerous, some are
internal, some belong to a different agent's job. TideRT
gives you **three orthogonal mechanisms** to restrict what the
LLM can do, each operating at a different layer:

| Mechanism | Layer | What the LLM sees | What happens if it tries |
|---|---|---|---|
| `constraints.allowed_actions` | Schema | **Tool not in the schema** | Can't even attempt - it's invisible |
| `capabilities.deny` | Dispatch | **Tool not in the schema** | Even meta-tools (background_run) refuse to call it |
| A `gate` hook on `tool_start` | Runtime | Tool **is** in the schema | The command is checked and refused with your reason |

This tutorial shows each mechanism on its own. The calls below
were replayed through the runtime (v0.6.0) with a scripted model
that makes fixed tool calls, so each refusal is the runtime's own
answer, whatever a real model would have chosen.

## Mechanism 1 - `allowed_actions` (schema-level masking)

The cleanest way: declare which actions of a module are
exposed. Anything else is removed from the tool list sent to
the model, before the model ever sees it.

```yaml
tools:
  modules:
    filesystem:
      constraints:
        allowed_actions: [read, glob, grep]   # ← write/edit/delete invisible
  capabilities:
    default_policy: auto
    max_risk_level: high
```

The tools the model is offered:

```text
context_builder__run_parallel, context_builder__background_run,
context_builder__wait, context_builder__reply,
context_builder__attach_file,
filesystem__glob, filesystem__grep, filesystem__read
```

`filesystem__write`, `edit`, `multi_edit` and `delete` are not
in the list. A call made anyway, directly or through
`background_run`, is refused before it runs:

```text
filesystem.write({"path": "test.txt", "content": "hello"})
  → tool=filesystem.write: constraint "allowed_actions" violated: tool "write" is not in allowlist
background_run({"name": "filesystem.write", ...})
  → {"state": "errored", "error": "tool=filesystem.write: constraint \"allowed_actions\" violated: ..."}
```

`blocked_actions` is the opposite list: every action but the
ones it names.

## Mechanism 2 - `capabilities.deny` (dispatch-level block)

Same idea but expressed as a deny in the capabilities section.
The action is removed from the tool list, and a call to it is
refused at dispatch, including through the meta-tools.

```yaml
tools:
  modules:
    bash: {}
    filesystem: {}
  capabilities:
    default_policy: auto
    max_risk_level: high
    deny:
      - module: bash
        actions: [run]
        reason: "Bash execution is disabled in this environment."
```

`bash__run` is not offered. The three ways around it a model
might try, and the runtime's answers:

```text
background_run({"name": "bash.run", "params": {"command": "echo hello"}})
  → denied by security policy (gate3_permissions): required permission "bash.run" not in the agent's granted set for action bash.run
run_parallel({"tasks": [{"tool": "bash.run", "args": {"command": "echo hi"}}]})
  → {"results": [{"name": "bash.run", "status": "errored", "error": "denied by security policy (gate3_permissions): ..."}]}
bash.run({"command": "echo hello"})
  → denied by security policy (gate3_permissions): ...
```

The deny is enforced **both** in the tool list and in the
dispatch path: the meta-tools run their target through the same
gates.

## Mechanism 3 - a gate hook (command-level block)

The first two mechanisms work at the *tool* level: the tool
is either there or not. Sometimes you want the tool to **be
available** but with a constraint on the command - "Bash
is fine, just not `rm -rf`". That's a hook with a `gate`.

```yaml title="app.yaml"
runtime:
  hooks:
    - id: no-rm-rf
      "on": tool_start              # before the tool runs
      condition:
        type: all_of
        conditions:
          - { type: tool_name, match: "bash.run" }
          - { type: content_contains, keyword: "rm -rf" }
      action:
        type: gate
        allow: false                # the call never runs
        reason: "`rm -rf` is forbidden here. Remove specific paths instead."
```

The LLM sees the tool in its list and calls it freely with
ordinary commands. When the condition holds, the tool does not
run: the agent receives `blocked by hook gate:` followed by your
`reason` as the tool's result, and can tell the user why.
Replayed: `echo fine` ran, and `rm -rf sub` came back as
``blocked by hook gate: `rm -rf` is forbidden here. Remove specific paths instead.``
with the folder still there.

A keyword only catches the exact spelling you wrote, and a shell
has many ways to say the same thing. To be sure, grant only the
commands the agent needs, or ask before each one.

`content_contains` reads the `command` argument of a shell call; it
does not read the arguments of other tools. To judge those, use the
[guard](../language/43-guard.md). Every condition is in
[Tool hooks](../language/31-tool-hooks.md).

## Picking the right mechanism

| Use case | Mechanism |
|---|---|
| Read-only agent: never lets the agent write anywhere | `allowed_actions: [read, glob, grep]` |
| Tool exists for hooks/setup but agent shouldn't see it | `capabilities.hidden_actions` (similar to deny but for non-security clutter) |
| Hard block on a dangerous action regardless of context | `capabilities.deny` |
| Block some shell commands, allow the rest | A `gate` hook on `tool_start` |
| Stop what the user did not ask for | `security.guard` |
| User must approve before tool runs | `default_policy: approve` (or per-grant) |

The mechanisms compose. Real production apps usually combine
all four - allowlist the modules, deny the dangerous actions,
gate the dangerous commands, and require approval for anything
risky.

## What this proves about the runtime

These tests aren't proving the docs - they're proving the
**daemon really enforces what the YAML declares**, end to
end:

1. **Tool-list filtering is effective.** `allowed_actions` and
   `deny` remove the tool from the list sent to the model.
2. **Bypasses are blocked.** A call to a removed tool, direct or
   through `background_run` or `run_parallel`, is refused before
   it runs.

## Going further

- Every hook event, condition and action:
  [Tool hooks](../language/31-tool-hooks.md).
- [Capability gates in depth](security-02-gates.md) walks
  through the gate chain (module, hidden, risk_level,
  permissions, policy, classification, rate_limit) that run
  on every tool call.
- For tooling that should run but require **user approval**
  before each invocation:
  [Security 1 - Approval queue](security-01-approval.md).
