---
id: workspace
title: workspace Module
sidebar_label: workspace
description: Git-backed change tracking (baseline, diff, approve, ...).
---

# workspace

Git-backed change tracking for a session workdir. Registered as
`workspace` in tided.

> YAML alias: declaring `workspace` under `tools.modules` for
> **file I/O** is rewritten to [filesystem](filesystem.md). This
> page is the Git module.

## Tools

| Tool | Purpose |
|------|---------|
| `baseline` | Init shadow repo / starting state |
| `changes` | List pending changes |
| `diff` | Diff one path |
| `history` | Approval history for a file |
| `approve` / `approve_hunks` | Approve paths or hunks |
| `reject` / `reject_hunks` | Reject paths or hunks |
| `commit` | Commit approved changes |
| `revert` / `revert_commit` | Restore / revert |
| `log` | Approval log |

## Related

- [filesystem](filesystem.md)
