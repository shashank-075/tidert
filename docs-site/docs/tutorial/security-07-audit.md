---
id: security-07-audit
title: "Security 7 - Audit trail in the UI"
sidebar_label: "Security 7: Audit"
---

# Security 7 - Audit trail

When a permission gate or a hook **rejects** a tool call, TideRT
keeps a trail you can review from the app session UI: what was
attempted, when, and why it was refused.

## What you look at as an app author

| Place | What you see |
|-------|----------------|
| Session transcript | The tool call, the rejection / gate message, later turns |
| Session activity / events in the TideRT UI | Ordered tool and hook activity for that chat |
| Credential settings (operators) | Who created or refreshed vault entries |

You do not need HTTP tooling for day-to-day app debugging: open
the session that failed and read the rejected tool call.

## Reproduce a rejection

Add a gate to any app that has the `bash` module:

```yaml title="app.yaml"
runtime:
  hooks:
    - id: no-rm-rf
      "on": tool_start
      condition:
        type: all_of
        conditions:
          - { type: tool_name, match: "bash.run" }
          - { type: content_contains, keyword: "rm -rf" }
      action:
        type: gate
        allow: false
        reason: "Remove specific paths, not the tree."
```

Reinstall it, then ask the agent to run `rm -rf ./build`. In the
session UI you should see the attempted `bash.run` and the hook's `reason`.

## What to put in YAML for clearer audits

- Give hooks stable `id` values.
- Put a clear `reason` on `deny` / `gate` actions.
- Prefer explicit `tools.capabilities` grants so unexpected tools
  never appear.

## Related

- [Security language](../language/11-security.md)
- [Tool hooks](../language/31-tool-hooks.md)
- [Gates tutorial](security-02-gates.md)
