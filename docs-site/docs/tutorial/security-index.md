---
id: security-index
title: Security tutorials
sidebar_label: Security (intro)
---

The basic tutorials gave you an app that runs. The advanced
tutorials gave you primitives that scale (sub-agent isolation,
discovery, hooks). The **security tutorials** focus on
the layer that decides **what an agent is permitted to do** and
**when a human is in the loop**.

Read them after the seven base tutorials. Each one ends with a
real live transcript showing the security layer firing - either
by blocking, by pausing for approval, or by filtering tools out
of the agent's view before it ever gets the chance to call them.

| Tutorial                                                                       | What it teaches                                                              |
|--------------------------------------------------------------------------------|------------------------------------------------------------------------------|
| [Security 1 - Human-in-the-loop approval](security-01-approval.md)             | The `approve` capability policy: pause + supervisor confirms                 |
| [Security 2 - The gate chain](security-02-gates.md)                  | Full gate sequence; live demo of `max_risk_level` filtering                   |
| [Security 4 - Hidden actions vs deny](security-04-hidden-vs-deny.md)           | When to hide an action from the LLM vs deny it everywhere                    |
| [Security 5 - Credentials vault and scopes](security-05-credentials.md)        | Three scopes, the typed install-form schema, NaCl secretbox encryption       |
| [Security 6 - Defense in depth beyond the app](security-06-sandbox.md)         | What the two layers cover, and where to add isolation outside TideRT      |
| [Security 7 - Audit log and observability](security-07-audit.md)               | Reading the persistent event log to debug rejections and trace decisions     |

## Where security lives in a TideRT app

A production app stacks **independent surfaces**, each with
its own block in the YAML and its own enforcement layer:

| Block                            | Layer                | What it controls                                              |
|----------------------------------|----------------------|---------------------------------------------------------------|
| `tools.capabilities`             | Application gate     | Which actions the agent can call (grant / approve / deny)    |
| `runtime.hooks` with a `gate`     | Around each call     | Refusing a tool, or a shell command by its text               |
| `security.credentials_schema`    | Vault contract       | Which credentials the app expects, with typed fields         |

The first two layers compose. A call passes only if both
layers say yes. Capabilities catch wrong actions, a gate catches
wrong **commands**.

## What "security" actually means here

Two threat models, two sets of tools.

**The agent itself is the threat**. The model misinterprets the
user, hallucinates a tool call, gets prompt-injected through a
file it just read. Defences: capability policy (gate 4), the
risk-level cap (gate 2), per-agent module
restriction ([Advanced 1](advanced-01-sub-agent-isolation.md)).

**A specific tool call is the threat**. A `Bash` invocation that
asks for `rm -rf`, an `http.request` to `169.254.169.254`, a
`filesystem.delete` on the user's project. Defences: approval
flow ([Security 1](security-01-approval.md)), classification
gates (gate 5).

The gate chain ([Security 2](security-02-gates.md)) is
the dispatch sequence both threat models share.

## Going further

- The full security architecture, with every gate and every
  policy field documented:
  [Security architecture](../language/11-security.md).
- Credentials vault, encrypted at rest with NaCl `secretbox`
  under a single local key:
  [Credentials](../reference/runtime/credentials.md).
- Checking that the user asked for a call, with a decision model:
  [Guard](../language/43-guard.md).
- Every hook condition and the `gate` action:
  [Tool hooks](../language/31-tool-hooks.md).

For complementary reading: the
[advanced tutorials](advanced-index.md) cover sub-agent
isolation and hooks - both directly tied to the
security story.
