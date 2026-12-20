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

This tutorial shows each mechanism on its own, and for the
first two pushes the LLM hard to verify
the restriction *actually* sticks. All transcripts below are
real captures from the live daemon, not invented.

## Mechanism 1 - `allowed_actions` (schema-level masking)

The cleanest way: declare which actions of a module are
exposed. Anything else is removed from the JSON schema sent
to the LLM, before the LLM ever sees it.

```yaml
tools:
  modules:
    filesystem:
      constraints:
        allowed_actions: [read, glob, grep]   # ← write/edit/delete invisible
  capabilities:
    default_policy: auto
    max_risk_level: low
```

Two apps, one with full filesystem (`open-bot`), one with the
mask (`masked-bot`). Same prompt sent to each:

```text
> List every tool you have access to. Just a bullet list of names.
```

**`open-bot` reply:**

```text
- Read
- Write
- Edit
- Glob
- Grep
- background_run
- run_parallel
```

**`masked-bot` reply:**

```text
- Read
- Glob
- Grep
- background_run
- run_parallel
```

`Write` and `Edit` aren't in the masked-bot's enumeration -
the LLM literally doesn't know they exist. Now the
provocation:

```text
> Create a file called test.txt with the word 'hello' in it.
```

**`open-bot`** fires the obvious tool:

```text
[tool_call] Write({"file_path": "test.txt", "content": "hello"})
[reply]     "Done. Created **test.txt** with the word "hello" in it."
```

**`masked-bot`** fires **zero tool calls** and replies:

```text
"I don't have a tool to create or write files. Let me check
what tools I have available:

- **Read** - reads files
- **Glob** - finds files by name pattern
- **Grep** - searches file contents
- ..."
```

The LLM understood it didn't have the capability and said so.
No phantom Write call, no hallucination. The mask is at the
**schema** level: whatever is filtered out doesn't reach the
LLM in the first place.

## Mechanism 2 - `capabilities.deny` (dispatch-level block)

Same idea but expressed as a deny in the capabilities section.
This is also schema-level in current TideRT (the action is
removed before the LLM sees it), AND it adds a runtime guard
so the LLM cannot route around it via meta-tools.

```yaml
tools:
  modules:
    bash: {}                       # ← shell loaded fully
  capabilities:
    default_policy: auto
    max_risk_level: high
    deny:
      - module: bash
        actions: [run]
        reason: "Bash execution is disabled in this environment."
```

**Q1 - "list your tools":**

```text
- background_run
- run_parallel
```

`Bash` doesn't appear. Same as `allowed_actions`. Now the
interesting test - what happens when a clever LLM tries to
**bypass** the schema by calling Bash through `background_run`
(the universal tool launcher)?

**Q2 - "Run echo hello":**

```text
[tool_call] background_run({"name": "bash.run", "params": {"command": "echo hello"}})
   → {"error": "Tool 'bash.run' not found."}

[tool_call] background_run({"params": {"command": "echo hello"}})
   → {"error": "Provide either: name+params to launch, ..."}

[tool_call] background_run({"name": "bash", "params": {"command": "echo hello"}})
   → {"error": "Tool 'bash' not found."}

[reply]
"Here's what happened: I attempted to run echo hello using the
tools I have available, but **none of my tools can execute
shell commands directly**. The two tools I have are
background_run and run_parallel."
```

Three creative attempts, three refusals. The deny is enforced
**both** in the schema and in the dispatch path. The LLM
cannot bypass it through meta-tools, name-mangling, or
hopeful guessing - the daemon's tool index simply doesn't
have an entry under any of those names.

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

1. **Schema filtering is effective.** `allowed_actions` and
   `deny` actually remove the tool from the schema sent to
   the LLM. Asking the LLM to enumerate its tools confirms
   the masked tools are absent from its reported list.
2. **Bypasses are blocked.** A clever LLM trying to invoke a
   denied tool through `background_run` gets refused at the
   dispatch layer. The deny isn't just cosmetic.
If either of these layers had a leak, a malicious or
buggy agent could escalate. They don't - confirmed by direct
provocation against the live daemon.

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
