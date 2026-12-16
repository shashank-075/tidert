---
id: security-06-sandbox
title: "Security 6 - defense in depth beyond the app"
sidebar_label: "Security 6: Beyond the app"
---

TideRT's security model has two layers, both of which run
in-process and are described in full in
[Security Architecture](../language/11-security.md):

1. **`tools.capabilities`** - the gate chain that decides which
   actions an agent can call (grant / approve / deny / risk caps).
   See [tutorials 1-2](security-01-approval.md) and the full gate
   list in [Security](../language/11-security.md#how-a-tool-call-is-gated---the-gate-chain).
2. **Tool hooks** - a `gate` action on `tool_start` refuses a granted
   tool, or a shell command by its text. See
   [Tool hooks](../language/31-tool-hooks.md).

Both run as regular Go code in the same process as the agent loop.
A bug in either, or an exploit chain that defeats both, reaches the
underlying OS without further checks. For a process/kernel
isolation boundary on top of that, run the daemon itself inside a
container, VM, or your own sandboxing wrapper.

`runtime.workdir_mode` (see
[App Configuration](../language/02-app-config.md)) resolves and
creates the directory an agent's filesystem tools default to.
