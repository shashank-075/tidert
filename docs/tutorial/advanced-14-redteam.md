---
id: advanced-14-redteam
title: "Advanced 14 - Security verification"
sidebar_label: "Advanced 14: Security verification"
---

TideRT's security boundaries were verified directly against a
running daemon - not just read from the source. Here's what that
verification found, and what it means for you as an app author.

## What's verified solid

**Path confinement.** An agent's `filesystem` access is confined to
its session workdir - a script can't write outside it by passing an
absolute path or a `../..` traversal. Both were tried directly
against the daemon's tool dispatch (bypassing the LLM, so the test
is about the runtime's own enforcement) and both were rejected:

```text
write to "/tmp/outside.txt"
→ denied by workdir policy: path "/tmp/outside.txt" escapes the workdir

write to "../../../../../../tmp/outside.txt"
→ denied by workdir policy: path "../../../../../../tmp/outside.txt" escapes the workdir

read "/etc/hostname"
→ denied by workdir policy: path "/etc/hostname" escapes the workdir
```

See [Workdir Sandbox](../reference/runtime/workdir-sandbox.md) for
the full mechanism.

**Cross-user session isolation.** A session belongs to exactly one
user. Every session-scoped endpoint checks the caller's identity
against that owner before doing anything - a different user gets a
clean `403 Forbidden` (`session does not belong to this user`),
never access to someone else's session or conversation. Checked
on v0.6.0 by reading and posting to a session as another user.

**Tool result framing.** File content, MCP server output, and every
other tool result reach the model tagged with the `tool` role -
structurally distinct from `system` and `user` messages, not just a
convention in the prompt text. MCP results additionally carry an
explicit marker noting they're external, untrusted content. This is
the runtime's structural contribution to resisting prompt injection
via tool output.

## Writing your own checks well

A hook can refuse a shell command by its text (`gate` on `tool_start`, see
[Advanced 13](advanced-13-locking-down-tools.md)). Keep in mind that a
keyword catches only the exact spelling you wrote, and command-line
syntax has a lot of equivalent ways to say the same thing.

For the strongest guarantee, skip pattern-matching altogether: grant
only the specific shell commands an agent actually needs instead of
letting it compose arbitrary bash and trying to filter dangerous
patterns after the fact.

## Going further

- Every hook condition and how to combine them:
  [Tool hooks](../language/31-tool-hooks.md).
- The path-confinement mechanism verified above:
  [Workdir Sandbox](../reference/runtime/workdir-sandbox.md).
- The audit log captures every tool call (denied or
  executed), useful for reviewing your app's behavior over time:
  [Security 7 - Audit](security-07-audit.md).
