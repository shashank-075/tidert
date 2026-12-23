---
id: composition
title: App Composition
sidebar_position: 22
---

# App Composition

Two ways to combine agents and steps in TideRT. Each serves a
different shape of workflow.

| Pattern | Mechanism | When to use |
|---------|-----------|-------------|
| **`flow:` graph** | In-app workflow (agents, tools, IF, parallel). Prefer this for linear/branching automation. | Background or conversation apps that need deterministic routing. |
| **Multi-agent** | One app declares a coordinator + specialists in `agents:`. | Cohesive team behind one app; specialists share workspace + memory with the coordinator. |

> **`runtime.mode: pipeline` / `runtime.pipeline`** — schema legacy only. The
> daemon does **not** execute pipeline mode. The compiler rejects it; migrate to
> a `flow:` graph.

An agent does not call another installed app: each app runs on its own.
To reuse a capability across apps, expose it as an MCP server or a module
and load it in each app that needs it.

## Pattern 1 - sequential chains → use `flow:` (not `pipeline`)

`runtime.mode: pipeline` / `runtime.pipeline[]` are **legacy schema only**.
The compiler rejects them; the daemon never executes them.

For a fixed chain of agents/tools (ETL-shaped), declare a [`flow:`
graph](07-flows.md) with `tool` / `agent` nodes and linear routes

```yaml title="app.yaml (preferred)"
runtime:
  mode: conversation
  entry_agent: extractor

flow:
  id: chain
  entry: extract
  nodes:
    - id: extract
      type: agent
      agent: extractor
      routes:
        - { default: true, to: classify }
    - id: classify
      type: agent
      agent: classifier
      routes:
        - { default: true, to: done }
    - id: done
      type: terminal
```

Migrate any YAML that still has `mode: pipeline` to the shape above.

## Pattern 2 - Multi-agent inside one app

For tightly-coupled coordination where the specialists share
workspace, memory, and the agent loop, declare them under
`agents:` and use the `Agent(...)` tool to spawn from the
coordinator. A module is instantiated once per app, not once per
agent - whatever modules the app declares (`memory`, `filesystem`,
and any other), the coordinator and every specialist talk to the
same instance, so they see the same files and the same memory
state. `agents[].modules` can still restrict which of those a
given specialist can *use*, but doesn't give it a private copy.

This is documented in detail in [Multi-Agent](12-multi-agent.md);
the relevant block is `agents[].delegate_to`, `agents[].pool`, and the `agent_spawn.agent` tool with its 7
modes.

## Choosing between the two

| Need | Pick |
|------|------|
| Sub-task needs the **coordinator's workspace + memory + shell session**. | Multi-agent (sub-agents share the app's module instances). |
| **Strictly linear** workflow with stable step boundaries. | A `flow:` graph. |
| **Agent decides at runtime** which specialist handles a task. | Multi-agent (`delegate_to` lists who it may call). |
| Coordinator should **fan-out in parallel** to N specialists, each in its own context window. | Multi-agent (`pool.max_workers` + parallel `Agent(...)` in the same turn). |
| Conditional routing (`if X then app_A else app_B`), approval gates, decision nodes. | [`flow:` block](07-flows.md). |

## Cross-references

- App-config block reference for `runtime:`:
  [App Configuration → runtime](02-app-config.md#runtime)
- Multi-agent + `Agent` tool:
  [Multi-Agent](12-multi-agent.md)
- Declarative orchestration graph:
  [Flows](07-flows.md)
