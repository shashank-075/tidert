---
id: security
title: Security Architecture
sidebar_position: 11
---

TideRT decides what an agent may do in one block of the YAML, checked
before every tool call:

| Block | Source | Layer | What it controls |
|-------|--------|-------|------------------|
| `tools.capabilities` | `CapabilitiesConfig` | Application - runs in-process before every tool call | Which actions the agent can call, with grant / approve / deny / risk gates. |

Every field on this page maps to real code in the
daemon.

## `tools.capabilities` - application security

`CapabilitiesConfig`. Optional -
absence means dev/test mode (no enforcement). Production apps should
declare it explicitly.

```yaml
tools:
  capabilities:
    default_policy: auto              # auto | approve | block
    max_risk_level: medium            # low | medium | high
    grant:
      - { module: filesystem, actions: [read, glob, grep] }
      - { module: web,        actions: [search] }
    approve:
      - { module: bash,      actions: [run] }
      - { module: filesystem, actions: [write, edit] }
    deny:
      - { module: workspace,  actions: [delete] }
      - { module: web,        actions: [download] }
    approval_timeout: 300             # seconds, [30, 3600]; 3600 when unset
    hidden_modules: []                # ids hidden from the agent index
    hidden_actions: []                # specific actions hidden
```

The compiler validates each `(module, action)` pair against the
loaded action registry - mistyped or non-existent actions raise a
compile error.

### Fields

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `default_policy` | `auto \| approve \| block` | `approve` | What a call that no `grant`, `approve` or `deny` entry matches does. `auto`: it runs. `approve`: it waits for a person. `block`: the tool is not offered to the agent. The compiler also accepts `grant`, `deny` and `hidden`, but in this version they block every such call, like `block`. Without a `capabilities` block at all, every call runs. |
| `max_risk_level` | `low \| medium \| high` | `medium` | Tools whose declared risk is above it are not offered to the agent, unless a `grant` or `approve` entry covers them: a `grant` of a whole module covers all its tools. With `low`, `filesystem` offers only `read`, `glob` and `grep`. |
| `grant` | list[CapabilityGrant] | `[]` | Explicit allows. |
| `approve` | list[CapabilityGrant] | `[]` | Each call pauses for user approval. |
| `deny` | list[CapabilityGrant] | `[]` | Hard block. |
| `approval_timeout` | int [30, 3600] | `3600` | Seconds the turn waits for an answer. Past it the request stays pending and the turn ends; it is not denied. |
| `approval_on_message` | `wait` \| `answer` | `wait` | What a message the user writes does to a card that waits. `wait`: the message is held until they decide. `answer`: the card closes, the action is not run, and the agent reads the message at once. |
| `hidden_modules` | list[string] | `[]` | Modules hidden from the agent index but still callable from hooks. |
| `hidden_actions` | list[CapabilityGrant] | `[]` | Specific actions hidden but executable internally. |
| `visitors.allow` | list[CapabilityGrant] | none | The only tools run for [a person who writes to one of your users](../howtos/connect-a-channel.md#choose-what-the-people-who-write-may-use). |
| `visitors.functions` | list[string] | none | The app's own functions run for them, by name. |

`CapabilityGrant` is `{module: str, actions: list[str], reason:
str}` (`tools:` also works as an alias for `actions:` - both are
merged if both are present). Empty `actions` means "all actions on
the module". `reason` is human-readable, surfaced on `deny` events.
An entry can also be the short form `filesystem` or `filesystem.read`.
Any other key in an entry is a compile error (`TRT-E0101`): an entry
written `{module: filesystem, actions: [write], policy: ask}` is
refused, because the list it sits in, not a key, decides whether the
call runs, waits for a person or is blocked.

### How a tool call is gated - the gate chain

Every tool call not otherwise bypassed (see below) passes through
the same in-order gate sequence; the first `deny` decision stops the
chain, and a resolved `approve` at gate 4 pauses the call for
approval instead of denying. The audit log records
the decision with the gate name.

Real order - note **1c runs between 1a and 1b**, not after:

| Gate | Code label | Triggers when... |
|------|------------|-------------------|
| 0 | `gate0_inactive` | The app is installed but disabled (`tide disable <app>`). |
| 1d | `gate1d_visitor` | The turn is for a visitor, and the tool is not in `visitors`. Checked first, the app's own functions included. |
| 1a | `gate1a_module` | The agent's per-agent `modules` restriction leaves the module out. |
| 1c | `gate1c_mcp_server` | Module is `mcp_<server>` and the app has an `allowed_servers` list that doesn't include `<server>`. No-op if the app declares no MCP server allowlist. |
| 1b | `gate1b_hidden` | The action is in `hidden_actions`, or its module in `hidden_modules`. |
| 2 | `gate2_risk` | Action's declared risk exceeds `max_risk_level`, with no explicit grant or per-action policy. |
| 3 | `gate3_permissions` | Action declares a required permission and no `grant` or `approve` entry names it. Among the built-in modules only `bash.run` declares one. |
| 4 | `gate4_policy` | Resolved action policy is `block` (denied) or `approve` (paused for HITL). |
| 5 | `gate5_classification` | The tool's declared `data_classification` ranks above `max_data_classification`. A static comparison, not a scan of the params; no built-in module declares one. |
| 6 | `gate6_rate_limit` | Checked after the chain passes, and when gate 4 asks for approval: the `rate_limits` window is exceeded. |

> **Common gotcha — declaring a module is not granting it.** Putting a module
> under `tools.modules` makes it *available*; it does NOT permit its actions.
> A tool that declares a required permission (e.g. `bash.run`) is denied at
> **gate 3** unless that permission is in the agent's granted set — either an
> explicit `grant` entry for the module, or a matching `approve`. The error is
> `denied by security policy: required permission "bash.run" not in the agent's
> granted set`. This bites even when `default_policy: auto`, because gate 3 runs
> before the default policy (gate 4): the default only decides actions that
> declare NO required permission (those pass gate 3 freely — which is why
> `filesystem`, with none declared, works ungranted while `bash` does not).
> **Fix:** add the module to `tools.capabilities.grant`. If it should run
> unattended (a background app, or a Build-mode agent tool), grant it outright;
> if a human should confirm each call, put it under `approve` instead.
>
> ```yaml
> tools:
>   modules:
>     bash: {}            # available…
>   capabilities:
>     grant:
>       - module: bash    # …and now actually permitted (bash.run passes gate 3)
> ```

### What never reaches the gate chain at all

`RunGates` checks three bypass categories **before** the gate chain
runs - none of these can be blocked via `tools.capabilities.deny`,
`hidden_actions`, or `max_risk_level`, because they never reach
gate 0:

| Bypass | What it covers | Why |
|--------|-----------------|-----|
| `system_module_bypass` | `context_builder`, `llm_provider`, `index` | Internal infrastructure, not user-facing tools. |
| `runtime_internal_bypass` | `memory`, `agent_spawn` | Runtime-internal subsystems, intercepted by the dispatcher before capability checks apply. |
| `meta_tool_bypass` | `search_tools`, `get_tool`, `execute_tool`, `run_parallel`, `background_run`, `use_skill`, `ask_user`, `agent` | Meta-tools dispatched by the runtime itself. The gates apply to the **target** tool reached via `execute_tool`, not to the dispatcher call. |

A hook's own tool calls (`module_action`, `module_action_inject`)
do not go through the gate chain either. They run in the session's
workspace like the agent's calls, and an action in
`tools.capabilities.deny` is refused to them; `grant`, `approve`,
`hidden_*` and `max_risk_level` do not apply, since the app's
author wrote the hook.

If you need to restrict memory or agent-spawn behavior, do it via
module absence, module-level constraints,
or the module's own config - not `tools.capabilities.deny`, which
has no effect on these two.

### Resolving a policy

At gate 4, resolution order:

1. **Explicit deny** in `tools.capabilities.deny` matching this
   `(module, action)` pair → `block`.
2. **Explicit approve** in `tools.capabilities.approve` → `approve`
   (wait for user OK).
3. **Explicit grant** in `tools.capabilities.grant` →
   `auto` (allowed, no friction).
4. **App-level `default_policy`** - final fallback when nothing
   above matched (`approve` when the app declares `tools.capabilities`
   without it; with no `capabilities` block at all, every call runs).

There is no per-grant override of the app-level default - a
`CapabilityGrant` only has `module`, `tools`/`actions`, and `reason`;
matching one always resolves to `auto`.

When the resolved policy is `approve`, the session records an
`approval_request` and the turn waits. The user approves or denies;
on approval the call runs, on denial the agent is told the action
was not done. An `approval_request` hook with a `gate` action can
decide instead of a person. If no answer comes within
`approval_timeout` seconds, nothing is denied: the request stays
pending, the agent stops, and the turn ends. Approving it later,
even the next day, starts a new turn that runs the action.

People often type instead of clicking ("yes, but only for this
client"). With `approval_on_message: answer`, that message is the
answer: every card waiting in the conversation closes, nothing is
run, and the agent reads the message in the same turn. The agent is
told that the action was not refused; if the user still wants it, it
asks again on a new card, with what they changed. A message never
approves an action, even "yes, go ahead": only a decision on the card
does. The cards of a sub-agent belong to its own conversation and are
not closed by a message to its parent.

### Risk levels

Every action declares a `risk_level` (`low`, `medium`, `high`)
in its decorator. `max_risk_level` caps what an
agent can call without an explicit grant - useful when you want to
allow most things but block destructive operations everywhere
without listing them one by one.

```yaml
tools:
  capabilities:
    max_risk_level: low               # only "low" actions auto-allowed
    grant:
      - { module: bash, actions: [run] }   # explicit grant bypasses the cap
```

A `high`-risk action (e.g. `filesystem.delete`, `bash.run` in some
configurations) without an explicit grant is denied at gate 2.

### Hidden vs denied

| | `hidden_modules` / `hidden_actions` | `deny` |
|-|------------------------------------|--------|
| Visible to the agent | No (not in the tool index) | No (not in the tool index) |
| Callable from a hook | Yes | No |
| If the model calls it anyway | Refused; `security_decision` event, gate `gate1b_hidden` | Refused; `security_decision` event, gate `gate4_policy` |

Use `hidden_*` to declutter the agent's toolset without breaking
internal automation. Use `deny` when the action must NEVER fire,
internal or not.

## Audit trail

Every gate decision on a tool call is appended as a
`security_decision` event into that call's own **session** event
log - the same durable log that holds the session's messages and
tool calls, not a separate global table:

| Field | Description |
|-------|-------------|
| `app_id` | Identifier of the deployed app. |
| `agent_id` | Which agent the call was on. |
| `session_id` | Active session. |
| `user_id` | The user the call ran for. |
| `module` / `action` | The (module, action) pair. |
| `risk_level` | Effective risk level used during gating. |
| `params` | The call's parameters, secrets redacted. |
| `decision` | `allow`, `deny`, or `needs_approval`. |
| `gate` | The gate that produced the decision. |
| `reason` | Human-readable explanation. |
| `caller` | `llm` for a call the model made. |

There's no admin-wide audit query API - a decision lives in the
session it happened in, reviewed the same way as any other event
in that session's transcript / activity view. See
[Security 7 - Audit trail](../tutorial/security-07-audit.md) for
what that looks like from the app-author side.

## Cross-references

- Block-level reference: [App Configuration](02-app-config.md)
  - `tools.capabilities`.
- Checking that the user asked for a call: [Guard](43-guard.md).
- Refusing a shell command by its text: [Tool hooks](31-tool-hooks.md),
  action `gate`.
- Credentials vault (separate from the gate engine):
  [credentials.md](../reference/runtime/credentials.md).
- Per-module security knobs (filesystem path sandboxing, web egress
  filtering, ...): [Module reference](/docs/reference/modules/).
- Who can see and run an installed app (debug vs production
  visibility, install ownership):
  [Install visibility](45-multi-tenant.md).
