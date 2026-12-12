---
id: memory
---

# Cognitive Memory

Session working memory: a goal, a task list, and durable facts.
`memory` is a **system catalog module**, built into the runtime
directly - there is no separate memory module to configure beyond
`tools.modules.memory: {}`.

## Tools (catalog)

| Action | Purpose |
|--------|---------|
| `memory.set_goal` | Set the session high-level goal. |
| `memory.remember` | Store a durable fact (typically aliased `Remember`). |
| `memory.task_create` | Add one plan step. |
| `memory.task_update` | Update a step status. |

```yaml
tools:
  modules:
    memory: {}
  capabilities:
    default_policy: auto
    grant:
      - module: memory
```

```json
{"name": "Remember", "arguments": {"content": "Prefer go test ./..."}}
```

## What the agent sees

The goal, the tasks and the saved facts are shown to the agent at the
start of every turn, under "Working memory". Compaction never removes
them. When there are many, only the 20 most recent facts are shown.

This memory belongs to one conversation: a new conversation starts with
an empty one. To let an agent remember what a user said in earlier
conversations, use [recall with `memory: shared`](06-context-management.md#memory-shared-across-a-users-conversations).

## Other kinds of memory

| Need | Feature |
|------|---------|
| Facts the agent decides to keep, in this conversation | This module |
| Anything said earlier in this conversation, brought back when it matters | [Recall](06-context-management.md#recall-memory-beyond-the-visible-context) |
| What the same user said in earlier conversations with the app | [`memory: shared`](06-context-management.md#memory-shared-across-a-users-conversations) |
| Notes kept in files of the project, across sessions | [Project memory](33-rules.md) |

## Cross-references

- Module page: [memory](../reference/modules/memory.md)
- Context injection: [App Configuration](02-app-config.md)
