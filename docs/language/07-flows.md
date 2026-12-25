---
id: flows
---

# Flows

A **flow** is a declarative orchestration graph for an app: nodes
(agents, tools, decisions, gates, ...) chained by conditional edges.
When a `flow:` block is present at the top level of the YAML, the
runtime drives the app along the explicit graph instead of relying
on the agents' system prompts to coordinate themselves via
`Agent` tool calls.

The schema is enforced at compile time (unknown keys forbidden on node types). Cross-references (node ids, agent ids, tool names,
reachability, cycles) are validated when the app is compiled.

## Why flows?

Two coordination paradigms exist in TideRT:

- **Implicit** - the coordinator agent decides who to call next via
  the `Agent` tool (`agent_spawn` module). Flexible but every
  decision costs an LLM round-trip.
- **Explicit (flow)** - the graph IS the orchestration. Agents are
  invoked by the flow engine; routing is decided by literal
  expressions or human approval, not by an LLM call. Deterministic,
  cheap, easier to audit.

Use a flow when:
- You can describe the workflow as a graph (triage → specialist →
  approval → output).
- The routing rules are deterministic (regex on user input,
  simple boolean expressions).
- You want a human gate at a specific point.
- You want fan-out / fan-in with a known join policy.

Stick to the implicit pattern when:
- The workflow is genuinely free-form (open-ended chat).
- The coordinator needs to make judgment calls about who's the
  right specialist for a given message.

## YAML structure

`flow:` is a **top-level block** in v2 (`AppDefinition.flow`) - put
it there, side-by-side with the other top-level blocks, not under
`runtime:`. A graph declared under `runtime.flow` is rejected at
compile time (`runtime.flow is never read by the flow engine`) -
nothing reaches the flow engine from there.

```yaml
flow:
  id: support_main                # required, unique within the app
  entry: triage                   # required, must be a declared node id
  description: "Support triage with refund gate"
  max_iterations: 100             # 0 = no cap (acyclic only); REQUIRED ≥ 1 if any cycle
  nodes:
    - id: triage
      type: agent
      agent: triage_bot
      params:
        user_message: "{{event.payload.message}}"
      routes:
        - { when: "category == 'refund'", to: refund }
        - { when: "category == 'tech'",   to: tech_support }
        - { when: "default",              to: end }
      on_error:
        - { match: "TimeoutError", to: triage_retry }
        - { default: true,         to: end }

    - id: refund
      type: agent
      agent: refund_specialist
      routes:
        - { to: gate }

    - id: gate
      type: approval
      message: "Confirm refund request?"
      choices: [approve, reject]
      routes:
        - { when: "approvals.gate == 'approve'", to: send_refund }
        - { when: "default",                     to: end }

    - id: send_refund
      type: tool
      tool: http.request
      params:
        method: POST
        url: "{{secret.REFUND_WEBHOOK}}"
        body: '{"to":"{{event.payload.from}}","body":"Refund approved"}'
      routes:
        - { to: end }

    - id: tech_support
      type: agent
      agent: tech_specialist
      routes:
        - { to: end }
```

## `FlowConfig` fields

The top-level `flow:` block.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `id` | string (min 1) | yes | Flow identifier, unique within the app. |
| `entry` | string (min 1) | yes | Starting node id. Must be a declared node. |
| `description` | string | no | Free-form summary. |
| `max_iterations` | int ≥ 0 | conditional | Per-flow cap on total node visits. `0` = no cap (only valid for acyclic flows). **Required ≥ 1 when the graph has any cycle** to prevent infinite loops at runtime. |
| `nodes` | list[FlowNode] (min 1) | yes | Nodes that compose the graph. |

Compiling a flow checks:

- Every `routes[].to` and `on_error[].to` references either a
  declared node or the literal sentinel `"end"`.
- Every agent node's `agent` references a declared `agents[].id`.
- Every tool node's `tool` is a real `module.action` FQN reachable
  from the declared modules.
- If any cycle is reachable, either that node's own `max_iterations`
  or the flow-level `max_iterations` is ≥ 1 - otherwise it's a
  compile error.

A node unreachable from `entry` currently compiles without error;
nothing walks the graph to flag orphans.

## Node types

Eight discriminated variants. Each inherits four common fields:

| Common field | Description |
|--------------|-------------|
| `id` | Unique within the flow. |
| `description` | Surfaced as the canvas tooltip. |
| `routes` | Outgoing edges, tried in order. On a `decision` node the first one whose `when` equals the expression's value wins, and a `default: true` entry is kept as a fallback no matter where it sits. On every other node type, evaluation stops at the *first* entry that matches at all - including a catch-all - so on those, `default: true` must be the last entry or later conditions never get a chance. |
| `on_error` | Error-handling edges. Regex-matched entries are checked in order; a `default: true` entry is remembered as the fallback wherever it sits and only used if nothing else matched. |

### `agent` - run a declared agent

| Field | Required | Description |
|-------|----------|-------------|
| `type: agent` | yes | Discriminator. |
| `agent` | yes | `agents[].id` to execute. |
| `params.task` (alias `params.user_message`) | no | Templated message passed to the agent. Empty `params` falls back to the previous step's text, then to the inbound event message. |
| `params.memory_seed` | no | Templated; seeds the agent's memory for this run. |

The agent runs for exactly one turn (system prompt + user input →
response). The response is added to the flow context under
`<node_id>.output` so downstream routes can read it.

### `tool` - direct tool invocation, no LLM

| Field | Required | Description |
|-------|----------|-------------|
| `type: tool` | yes | Discriminator. |
| `tool` | yes | FQN, e.g. `web.search` or `http.request`. |
| `params` | no | Parameters; supports `{{templates}}`. |

The tool's response lands in the flow context under
`<node_id>.result`.

### `parallel` - fan-out, join, continue

| Field | Required | Description |
|-------|----------|-------------|
| `type: parallel` | yes | Discriminator. |
| `branches` | yes | List of `{ to: <node_id> }` entries (at least 1 - an empty list is rejected as a step that would report success without running anything). Each `to` is the head of a concurrent branch. |
| `join` | no | Join policy (default = wait for all). |

Join policy fields:

| Field | Default | Description |
|-------|---------|-------------|
| `type` | `"all"` | `all` (wait for every branch), `any` / `first` (continue on first complete), `count` / `min` (wait for `min` branches). |
| `min` | `0` | How many branches to wait for when `type` is `count` or `min`. Below 1 it's silently treated as 1; above the branch count it's clamped to the branch count. |
| `timeout` | `60.0` (seconds, > 0) | Wall-clock cap. Branches still running when it elapses are cancelled and treated as failed. |

```yaml
- id: gather
  type: parallel
  branches:
    - { to: search_web }
    - { to: search_db }
    - { to: search_docs }
  join:
    type: count           # continue when 2 of 3 branches return
    min: 2
    timeout: 15.0
  routes:
    - { to: synthesize }
```

### `approval` - human-in-the-loop gate

| Field | Required | Description |
|-------|----------|-------------|
| `type: approval` | yes | Discriminator. |
| `message` | yes (min 1) | Question shown to the user. Rendered through `{{...}}` - see [Flow context](#flow-context---what-nodes-can-read). |
| `choices` | no (default `["approve", "reject"]`, min 2) | Selectable answers. |

The user's pick is recorded as
`approvals.<node_id> = <choice>` in the flow context. Downstream
routes branch on it:

```yaml
- id: gate
  type: approval
  message: "Approve refund of $1200?"
  choices: [approve, reject, escalate]
  routes:
    - { when: "approvals.gate == 'approve'",  to: send_refund }
    - { when: "approvals.gate == 'escalate'", to: human_review }
    - { when: "default",                      to: end }
```

The flow pauses on this node - the runtime broadcasts the approval
request via the approval queue, and resumes when the user picks
one of the choices.

### `decision` - pure routing, no LLM, no tool

| Field | Required | Description |
|-------|----------|-------------|
| `type: decision` | yes | Discriminator. |
| `expr` | yes (min 1) | Expression evaluated against the flow context; routes match on the result. |

```yaml
- id: route_by_priority
  type: decision
  expr: "ticket.priority"
  routes:
    - { when: "p0", to: emergency_responder }
    - { when: "p1", to: senior_specialist }
    - { when: "default", to: standard_queue }
```

### `transform` - reshape data, no LLM, no tool

| Field | Required | Description |
|-------|----------|-------------|
| `type: transform` | yes | Discriminator. |
| `params` | yes (min 1 field) | The fields to build. Each value is rendered through `{{...}}`. A transform with no field stops the install. |

The result is the JSON object of those fields. Later nodes read it as
`{{<node_id>.output}}`, and a template that names a field the
transform does not build stops the install.

```yaml
- id: shape
  type: transform
  params:
    summary: "{{triage.output}}"
    source: "inbox"
  routes:
    - { default: true, to: file_it }
```

### `decide` - answer questions with the decision model

| Field | Required | Description |
|-------|----------|-------------|
| `type: decide` | yes | Discriminator. |
| `params.questions` | yes | The questions, by name, in the shape of the [`decide` module](../reference/modules/decide.md): `type` (`noul` or `choice`), `instructions`, and `criteria` for a `choice`. |
| `params.state` | no | What the model reads. Rendered through `{{...}}`. Empty: the previous step's text. |
| `params.model` | no | A decision model for this node instead of the server's `workers.llm.decision_model`. |

The node asks the gateway's `/v1/decisions` once. Each answer becomes a
field routes can test: a `choice` gives the option id, a `noul` the
probability of a yes, and `<name>_confidence` comes with it when the
model gives one. `decided` is `true` when the model answered.

When the model cannot answer, or the questions or the state are
missing, the node still completes, with `decided: false` and the
reason in `decide_error`, so only a `default` route matches: the flow
never stops on a decision.

```yaml
- id: triage
  type: decide
  params:
    state: "{{event.message}}"
    questions:
      kind:
        type: choice
        instructions: What is this message?
        criteria: {client: a customer request, spam: junk}
      urgent: {type: noul, instructions: Is it urgent?}
  routes:
    - { when: "kind == 'client'", to: answer_client }
    - { default: true, to: archive }
```

### `terminal` - end of a flow path

| Field | Required | Description |
|-------|----------|-------------|
| `type: terminal` | yes | Discriminator. |
| `params.output` | no | Final output returned by this path. Rendered through `{{...}}` - see [Flow context](#flow-context---what-nodes-can-read). Empty falls back to the previous step's text. An `output:` written directly on the node is refused when the app compiles. |

Terminal nodes typically have empty `routes` (the flow stops). If
they do declare routes they continue as a sub-flow continuation
point - the runtime treats the path as ended for the caller's
purposes regardless.

The literal `"end"` sentinel is also accepted in
`routes[].to` to terminate a path without declaring an explicit
terminal node:

```yaml
- id: triage
  type: agent
  agent: triage
  routes:
    - { when: "category == 'refund'", to: refund }
    - { when: "default",              to: end }
```

## Routes and edges

### `FlowRoute`

The standard outgoing edge.

| Field | Default | Description |
|-------|---------|-------------|
| `when` | `"default"` | Condition expression or the sentinel `"default"`. |
| `to` | *required* | Target node id, or `"end"`. |

On a `decision` node the first `when` that equals the node's
expression value wins, and a `default: true` (or `when: "default"`,
or an empty `when`) entry is kept as the fallback wherever it sits.
On every other node type, entries are tried top-to-bottom and
evaluation **stops at the first one that matches at all** -
including a catch-all - so there `default: true` needs to be the
last entry, or later conditions are never reached.

Routes are evaluated top-to-bottom in declaration order. The
expression syntax is intentionally NOT validated at the schema
layer - it's validated by the runtime expression engine when the
flow runs.

### `FlowOnErrorRoute`

Error-handling edge.

| Field | Default | Description |
|-------|---------|-------------|
| `match` | `null` | Regex matched against the runtime error type or message. |
| `default` | `false` | Catch-all clause, kept as the fallback wherever it sits among `on_error` entries; used only if no `match` matched. |
| `to` | *required* | Target node when this clause matches. |

```yaml
- id: call_api
  type: tool
  tool: http.request
  # params should include method, e.g. method: GET

  params: { url: "..." }
  on_error:
    - { match: "TimeoutError",        to: retry_with_backoff }
    - { match: "AuthenticationError", to: refresh_credentials }
    - { default: true,                to: error_log }
  routes:
    - { to: parse_response }
```

## Reachability and cycles

Compiling a flow verifies:

- Every `to` target exists (declared node or `"end"`).
- If the graph has a cycle, `max_iterations` (flow-level or on the
  node that closes the cycle) must be ≥ 1. Acyclic graphs may keep
  `max_iterations: 0` (no cap).

A node that nothing routes to still compiles - reachability from
`entry` isn't checked.

The runtime enforces `max_iterations` per session - when the visit
counter hits the cap, the current path is forced to `"end"` and an
event is logged.

## Flow context - what nodes can read

Every node sees a small dict-like context populated as the flow
progresses:

| Path | Notes |
|------|-------|
| `event.*` | The triggering event: `event.payload.*`, `event.event_id`, `event.provider`, `event.adapter`, `event.message`, `event.timestamp`. |
| `<node_id>.output` | An `agent` or `transform` step's output, by node id. |
| `<node_id>.result` | A `tool` step's result, by node id. |
| `<node_id>.<field>` | A specific field from that step's JSON output/result, if it parsed as an object. |
| `secret.<name>` | Same secret resolver as compile-time `{{secret.x}}`. |
| `approvals.<node_id>` | The choice picked at that `approval` node. |
| `error.*` | `error.node` / `error.type` / `error.message`, set only while routing through an `on_error` clause. |
| a bare field name | Falls back to a field on the *last* `agent` step's parsed JSON output (no node id needed). |

Append `| json` to dump a value as JSON instead of its plain-text
form, e.g. `{{ticket | json}}`.

Every `routes[].when` / `expr` expression, `flow.approval`'s
`message`, `flow.terminal` / `flow.end_chat`'s `output`, and every
`agent` / `tool` / `transform` step's `params` can reference these
via `{{...}}`. `system_prompt` (agent or mode override) is a
**separate, compile-time-only** resolver - it never sees this flow
context, see [App config](02-app-config.md).

## Compile-time guarantees

Compiling a flow catches these common authoring mistakes before
deploy:

- Unknown agent reference → `unknown agent 'foo' on flow node
  'bar'`.
- Unknown tool FQN → `unknown tool 'module.bad' on flow node 'X'`.
- Dangling `routes[].to` / `on_error[].to` → `unknown target 'Y'
  on flow node 'X'`.
- Cyclic flow without a cap → `flow has cycles but max_iterations=0`.
- `parallel` step with zero branches → rejected as a step that
  would report success without running anything.

A node that no route ever points to still compiles - nothing walks
the graph from `entry` to flag it as unreachable.

## Cross-references

- App-config top-level blocks:
  [App Configuration](02-app-config.md#top-level-blocks-appdefinition)
- Multi-agent without flow (implicit coordination):
  [Multi-Agent](12-multi-agent.md)
- Tool hooks fired around node execution:
  [Tool Hooks](31-tool-hooks.md)
- Capabilities applied to flow nodes:
  [Security](11-security.md)
