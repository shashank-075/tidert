---
id: memory
title: memory Module
sidebar_label: memory
description: Session goal, tasks, and durable facts re-injected every turn.
---

# memory

Cognitive working memory for a session: a goal, a task list, and
durable facts. Declared as a **system catalog module**, built into
the runtime directly - there is no separate memory package to
configure beyond `tools.modules.memory: {}`.

| Property | Value |
|----------|-------|
| Module id | `memory` |
| Tools | `set_goal`, `remember`, `task_create`, `task_update` |

## Tools

| Tool | Short alias (typical) | Purpose |
|------|----------------------|---------|
| `set_goal` | | Set the session high-level goal. |
| `remember` | `Remember` | Store a durable fact for this conversation; it survives compaction. |
| `task_create` | `TaskCreate` | Add one plan step (`subject`, optional `description`). |
| `task_update` | `TaskUpdate` | Update a step status (`pending` / `in_progress` / `completed` / `blocked`). |

```yaml
tools:
  modules:
    memory: {}
  capabilities:
    default_policy: auto
    grant:
      - module: memory
```

There is **no** `kv_backend` / Redis config block on this module in
the Go catalog. Persistence details follow the session store of
the running daemon.

## Related

- Language overview: [Cognitive memory](../../language/05-memory.md)
- Memory beyond the visible context and across conversations: [Recall](../../language/06-context-management.md#recall-memory-beyond-the-visible-context)
- Durable file-backed memory: [Project memory](../../language/33-rules.md)
